package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

type rateCardFile struct {
	Currency      string                  `json:"currency"`
	MarkupPercent *float64                `json:"markup_percent"`
	Clusters      map[string]clusterRates `json:"clusters"`
}

type clusterRates struct {
	Distribution  string       `json:"distribution"`
	MarkupPercent *float64     `json:"markup_percent"`
	CPU           cpuRates     `json:"cpu"`
	Memory        memoryRates  `json:"memory"`
	GPU           gpuRates     `json:"gpu"`
	Storage       storageRates `json:"storage"`
}

type cpuRates struct {
	DefaultDollarsPerCoreHour float64            `json:"default_dollars_per_core_hour"`
	ByArchitecture            map[string]float64 `json:"by_architecture"`
	ByInstanceType            map[string]float64 `json:"by_instance_type"`

	// Exact micro-cents parsed from the original JSON token. Quota pricing must
	// not round a second time through float64; container pricing keeps using the
	// exported float fields above.
	defaultMicroCents    int64
	defaultMicroCentsSet bool
}

type memoryRates struct {
	DefaultDollarsPerGiBHour float64 `json:"default_dollars_per_gib_hour"`

	defaultMicroCents    int64
	defaultMicroCentsSet bool
}

type gpuRates struct {
	DefaultDollarsPerGPUMonth float64            `json:"default_dollars_per_gpu_month"`
	DollarsPerGPUHour         float64            `json:"dollars_per_gpu_hour"`
	ByModel                   map[string]float64 `json:"by_model"`
}

type storageRates struct {
	DefaultDollarsPerGiBMonth float64 `json:"default_dollars_per_gib_month"`

	defaultMicroCents    int64
	defaultMicroCentsSet bool
}

// UnmarshalJSON preserves the original decimal token for quota pricing while
// leaving the float64 representation available to the container rate path.
func (r *cpuRates) UnmarshalJSON(data []byte) error {
	type plain cpuRates
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = cpuRates(decoded)
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	return r.setExactMicroCents(raw, "default_dollars_per_core_hour")
}

func (r *memoryRates) UnmarshalJSON(data []byte) error {
	type plain memoryRates
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = memoryRates(decoded)
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	return r.setExactMicroCents(raw, "default_dollars_per_gib_hour")
}

func (r *storageRates) UnmarshalJSON(data []byte) error {
	type plain storageRates
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = storageRates(decoded)
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	return r.setExactMicroCents(raw, "default_dollars_per_gib_month")
}

func (r *cpuRates) setExactMicroCents(raw map[string]json.RawMessage, key string) error {
	value, set, err := exactMicroCentsField(raw, key)
	r.defaultMicroCents, r.defaultMicroCentsSet = value, set
	return err
}

func (r *memoryRates) setExactMicroCents(raw map[string]json.RawMessage, key string) error {
	value, set, err := exactMicroCentsField(raw, key)
	r.defaultMicroCents, r.defaultMicroCentsSet = value, set
	return err
}

func (r *storageRates) setExactMicroCents(raw map[string]json.RawMessage, key string) error {
	value, set, err := exactMicroCentsField(raw, key)
	r.defaultMicroCents, r.defaultMicroCentsSet = value, set
	return err
}

func exactMicroCentsField(raw map[string]json.RawMessage, key string) (int64, bool, error) {
	body, ok := raw[key]
	if !ok {
		return 0, false, nil
	}
	var number json.Number
	if err := json.Unmarshal(body, &number); err != nil {
		return 0, false, fmt.Errorf("%s: %w", key, err)
	}
	if number.String() == "" {
		return 0, false, nil
	}
	value, err := decimalMicroCents(number.String())
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", key, err)
	}
	return value, true, nil
}

// decimalMicroCents converts the original JSON decimal to integer
// micro-cents, rounding half away from zero exactly once.
func decimalMicroCents(token string) (int64, error) {
	rat, ok := new(big.Rat).SetString(token)
	if !ok {
		return 0, fmt.Errorf("invalid decimal %q", token)
	}
	scaled := new(big.Rat).Mul(rat, new(big.Rat).SetInt64(types.MicroCentsPerDollar))
	numerator := new(big.Int).Set(scaled.Num())
	denominator := scaled.Denom()
	negative := numerator.Sign() < 0
	numerator.Abs(numerator)

	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(numerator, denominator, remainder)
	if new(big.Int).Lsh(remainder, 1).Cmp(denominator) >= 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	if negative {
		quotient.Neg(quotient)
	}
	if !quotient.IsInt64() {
		return 0, fmt.Errorf("decimal %q overflows micro-cents", token)
	}
	return quotient.Int64(), nil
}

func quotaMicroCents(exact int64, exactSet bool, usd float64) int64 {
	if exactSet {
		return exact
	}
	return dollarsToMicroCents(usd)
}

func loadRateCardFile(env overlayEnv, rateCardFlag string) (*rateCardFile, error) {
	merged := &rateCardFile{Clusters: map[string]clusterRates{}}
	loaded := false
	if user := firstExistingUserFile(env, "rate-card.json", ".rate-card.json"); user != "" {
		if err := mergeRateCardFile(merged, user); err != nil {
			return nil, err
		}
		loaded = true
	}
	if rateCardFlag != "" {
		if err := mergeRateCardFile(merged, rateCardFlag); err != nil {
			return nil, err
		}
		loaded = true
	} else {
		cwd := filepath.Join(env.Cwd, "rate-card.json")
		if fileExists(cwd) {
			if err := mergeRateCardFile(merged, cwd); err != nil {
				return nil, err
			}
			loaded = true
		}
	}
	if !loaded {
		return nil, nil
	}
	if len(merged.Clusters) == 0 {
		return nil, fmt.Errorf("rate card has no clusters map entries")
	}
	return merged, nil
}

func mergeRateCardFile(dst *rateCardFile, path string) error {
	raw, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: explicit CLI/config overlay path
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var src rateCardFile
	if err := json.Unmarshal(raw, &src); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if src.Currency != "" {
		dst.Currency = src.Currency
	}
	if src.MarkupPercent != nil {
		v := *src.MarkupPercent
		dst.MarkupPercent = &v
	}
	if dst.Clusters == nil {
		dst.Clusters = map[string]clusterRates{}
	}
	for id, cluster := range src.Clusters {
		dst.Clusters[id] = cluster
	}
	return nil
}

func resolveClusterIDFromLoad(cfg fileConfig, loaded csv.LoadResult) (string, error) {
	ids := append([]string{}, csv.UniqueClusterIDs(loaded.Rows)...)
	ids = append(ids, csv.UniqueNamespaceClusterIDs(loaded.NamespaceRows)...)
	seen := map[string]struct{}{}
	var uniq []string
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniq = append(uniq, id)
	}
	// #700 ADR-0345: capacity rows carry no cluster id by contract — the
	// manifest fills the csvID slot when rows carry none. The
	// manifest-supplied id must be UUID-shaped (round-10 N3: a crafted
	// local manifest must not silently mislabel the advisory); the
	// attribution source is logged.
	if len(uniq) == 0 {
		if m := loaded.Manifest; m != nil && m.ClusterUUID != "" {
			if _, err := uuid.Parse(m.ClusterUUID); err != nil {
				return "", fmt.Errorf("manifest cluster_id %q is not a UUID", m.ClusterUUID)
			}
			logging.GetLogger().Infof("cluster identity from payload manifest: %s", m.ClusterUUID)
			uniq = append(uniq, m.ClusterUUID)
		}
	}
	return resolveClusterIDs(cfg, uniq)
}

func resolveClusterIDs(cfg fileConfig, ids []string) (string, error) {
	if len(ids) > 1 {
		return "", fmt.Errorf("phase 1 supports one cluster per input; found %v", ids)
	}
	csvID := ""
	if len(ids) == 1 {
		csvID = ids[0]
	}
	yamlID := cfg.ClusterUUID
	if yamlID != "" && csvID != "" && yamlID != csvID {
		return "", fmt.Errorf("cluster_uuid %q disagrees with CSV cluster_id %q", yamlID, csvID)
	}
	if yamlID != "" {
		return yamlID, nil
	}
	return csvID, nil
}

// quotaSavingsRatesForCluster is the one quota rate-card adapter. It converts
// the original decimal dollar rates directly to the shared integer
// micro-cent inputs, rounding each exactly once with half-away-from-zero
// ties. Quota economics deliberately ignore markup; container pricing keeps
// its existing markup path.
func quotaSavingsRatesForCluster(file *rateCardFile, clusterID string) (quota.QuotaSavingsRates, error) {
	if file == nil {
		return quota.QuotaSavingsRates{}, nil
	}
	if clusterID == "" {
		return quota.QuotaSavingsRates{}, fmt.Errorf("cluster_uuid is required when a rate card is present")
	}
	cluster, ok := file.Clusters[clusterID]
	if !ok {
		return quota.QuotaSavingsRates{}, fmt.Errorf("rate card has no cluster %q", clusterID)
	}
	return quota.QuotaSavingsRates{
		CPUCoreHourMicroCents: quotaMicroCents(
			cluster.CPU.defaultMicroCents, cluster.CPU.defaultMicroCentsSet,
			cluster.CPU.DefaultDollarsPerCoreHour,
		),
		MemoryGiBHourMicroCents: quotaMicroCents(
			cluster.Memory.defaultMicroCents, cluster.Memory.defaultMicroCentsSet,
			cluster.Memory.DefaultDollarsPerGiBHour,
		),
		StorageGiBMonthMicroCents: quotaMicroCents(
			cluster.Storage.defaultMicroCents, cluster.Storage.defaultMicroCentsSet,
			cluster.Storage.DefaultDollarsPerGiBMonth,
		),
	}, nil
}

func rateCardForRow(file *rateCardFile, clusterID string, meta csv.RowMeta, hoursPerMonth int64) (*types.RateCard, error) {
	if file == nil {
		return nil, nil
	}
	if clusterID == "" {
		return nil, fmt.Errorf("cluster_uuid is required when a rate card is present")
	}
	cluster, ok := file.Clusters[clusterID]
	if !ok {
		return nil, fmt.Errorf("rate card has no cluster %q", clusterID)
	}
	markup := 0.0
	if file.MarkupPercent != nil {
		markup = *file.MarkupPercent
	}
	if cluster.MarkupPercent != nil {
		markup = *cluster.MarkupPercent
	}
	cpuDollars := lookupCPU(cluster.CPU, meta)
	gpuMonth := lookupGPU(cluster.GPU, meta)
	card := &types.RateCard{
		Currency:                     file.Currency,
		Distribution:                 cluster.Distribution,
		MarkupBasisPoints:            int64(markup * 100),
		CPUMicroCentsPerCoreHour:     dollarsToMicroCents(cpuDollars),
		MemMicroCentsPerGiBHour:      types.RateMicroCentsPerGiBHour(cluster.Memory.DefaultDollarsPerGiBHour),
		StorageMicroCentsPerGiBMonth: types.RateMicroCentsPerGiBMonth(cluster.Storage.DefaultDollarsPerGiBMonth),
	}
	if cluster.GPU.DollarsPerGPUHour > 0 {
		card.GPUMicroCentsPerGPUHour = dollarsToMicroCents(cluster.GPU.DollarsPerGPUHour)
	} else if gpuMonth > 0 && hoursPerMonth > 0 {
		card.GPUMicroCentsPerGPUHour = types.RateMicroCentsPerDollarMonth(gpuMonth) / hoursPerMonth
	}
	return card, nil
}

func lookupCPU(cpu cpuRates, meta csv.RowMeta) float64 {
	if meta.InstanceType != "" {
		if v, ok := cpu.ByInstanceType[meta.InstanceType]; ok {
			return v
		}
	}
	if meta.Arch != "" {
		if v, ok := cpu.ByArchitecture[meta.Arch]; ok {
			return v
		}
	}
	return cpu.DefaultDollarsPerCoreHour
}

func lookupGPU(gpu gpuRates, meta csv.RowMeta) float64 {
	if meta.GPUModel != "" {
		if v, ok := gpu.ByModel[meta.GPUModel]; ok {
			return v
		}
	}
	if gpu.DefaultDollarsPerGPUMonth > 0 {
		return gpu.DefaultDollarsPerGPUMonth
	}
	return 0
}

func dollarsToMicroCents(usd float64) int64 {
	if usd <= 0 {
		return 0
	}
	return int64(math.Round(usd * float64(types.MicroCentsPerDollar)))
}
