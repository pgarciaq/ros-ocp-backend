package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

const idleDetectionRecommendationType = "idle_detection"

// maxIdleWorkloadTypeLen matches the Kubernetes name convention limit.
const maxIdleWorkloadTypeLen = 63

// knownWorkloadTypes is the set of Kubernetes workload kinds that are recognized
// by the operator and ingestion pipeline. Excludes sentinel values like "<none>".
// All entries are lowercase to match the ingestion normalization.
var knownWorkloadTypes = map[string]struct{}{
	"deployment":             {},
	"daemonset":              {},
	"statefulset":            {},
	"replicaset":             {},
	"job":                    {},
	"cronjob":                {},
	"deploymentconfig":       {},
	"virtualmachine":         {},
	"virtualmachineinstance": {},
	"barepod":                {},
	"domain":                 {},
}

// IdleDetectionThresholds are tenant-configurable classification thresholds.
type IdleDetectionThresholds struct {
	CPUUtilizationPercent    int64 `json:"cpu_utilization_percent"`
	MemoryUtilizationPercent int64 `json:"memory_utilization_percent"`
	BurstRatio               int64 `json:"burst_ratio"`
	MinimumObservationDays   int   `json:"minimum_observation_days"`
	GPUSMActiveBasisPoints   int64 `json:"gpu_sm_active_basis_points"`
	GPUDRAMActiveBasisPoints int64 `json:"gpu_dram_active_basis_points"`
	ZombieCPUMillicores      int64 `json:"zombie_cpu_millicores"`
	ZombiePeakMillicores     int64 `json:"zombie_peak_millicores"`
}

// IdleDetectionExclusions lists namespaces and workload types never flagged idle.
type IdleDetectionExclusions struct {
	Namespaces    []string `json:"namespaces"`
	WorkloadTypes []string `json:"workload_types"`
}

// IdleDetectionSettings is the idle_detection block in the Settings API.
type IdleDetectionSettings struct {
	Enabled    bool                    `json:"enabled"`
	Thresholds IdleDetectionThresholds `json:"thresholds"`
	Exclusions IdleDetectionExclusions `json:"exclusions"`
}

// IdleDetectionSettingsResponse wraps settings with locked_fields for GET.
type IdleDetectionSettingsResponse struct {
	IdleDetection  IdleDetectionSettings `json:"idle_detection"`
	LockedFields   []string              `json:"locked_fields"`
	SettingsLocked bool                  `json:"settings_locked,omitempty"`
}

// idleDetectionStored is the JSON document in recommendation_thresholds.
type idleDetectionStored struct {
	Enabled                  *bool    `json:"enabled,omitempty"`
	CPUUtilizationPercent    *int64   `json:"cpu_utilization_percent,omitempty"`
	MemoryUtilizationPercent *int64   `json:"memory_utilization_percent,omitempty"`
	BurstRatio               *int64   `json:"burst_ratio,omitempty"`
	MinimumObservationDays   *int     `json:"minimum_observation_days,omitempty"`
	GPUSMActiveBasisPoints   *int64   `json:"gpu_sm_active_basis_points,omitempty"`
	GPUDRAMActiveBasisPoints *int64   `json:"gpu_dram_active_basis_points,omitempty"`
	ZombieCPUMillicores      *int64   `json:"zombie_cpu_millicores,omitempty"`
	ZombiePeakMillicores     *int64   `json:"zombie_peak_millicores,omitempty"`
	ExcludeNamespaces        []string `json:"exclude_namespaces,omitempty"`
	ExcludeWorkloadTypes     []string `json:"exclude_workload_types,omitempty"`
}

func idleEnvLockMap() map[string]string {
	return map[string]string{
		"ROS_IDLE_DETECTION_ENABLED":      "enabled",
		"ROS_IDLE_ZOMBIE_CPU_MILLICORES":  "zombie_cpu_millicores",
		"ROS_IDLE_ZOMBIE_PEAK_MILLICORES": "zombie_peak_millicores",
		"ROS_IDLE_CPU_UTILIZATION_PCT":    "cpu_utilization_percent",
		"ROS_IDLE_MEMORY_UTILIZATION_PCT": "memory_utilization_percent",
		"ROS_IDLE_BURST_RATIO":            "burst_ratio",
		"ROS_IDLE_MIN_OBSERVATION_DAYS":   "minimum_observation_days",
		"ROS_IDLE_EXCLUDE_NAMESPACES":     "exclude_namespaces",
		"ROS_IDLE_EXCLUDE_WORKLOAD_TYPES": "exclude_workload_types",
		"ROS_IDLE_GPU_SM_ACTIVE_BP":       "gpu_sm_active_basis_points",
		"ROS_IDLE_GPU_DRAM_ACTIVE_BP":     "gpu_dram_active_basis_points",
	}
}

func lockedIdleFieldsFromEnv() []string {
	return LockedFieldsFromEnvMap(idleEnvLockMap())
}

func defaultIdleDetectionSettings() IdleDetectionSettings {
	cfg := DefaultIdleConfig()
	gpuDef := GPUIdleConfig{
		Enabled:            true,
		IdleSMActiveBP:     500,
		IdleDRAMActiveBP:   500,
		MinObservationDays: 7,
	}
	if c := config.GetConfig(); c != nil {
		gpuDef.Enabled = c.IdleDetectionEnabled
		if c.IdleGPUSMActiveBP > 0 {
			gpuDef.IdleSMActiveBP = c.IdleGPUSMActiveBP
		}
		if c.IdleGPUDRAMActiveBP > 0 {
			gpuDef.IdleDRAMActiveBP = c.IdleGPUDRAMActiveBP
		}
	}
	return IdleDetectionSettings{
		Enabled: cfg.Enabled,
		Thresholds: IdleDetectionThresholds{
			CPUUtilizationPercent:    cfg.IdleCPUUtilPct,
			MemoryUtilizationPercent: cfg.IdleMemUtilPct,
			BurstRatio:               cfg.BurstRatio,
			MinimumObservationDays:   cfg.MinObservationDays,
			GPUSMActiveBasisPoints:   gpuDef.IdleSMActiveBP,
			GPUDRAMActiveBasisPoints: gpuDef.IdleDRAMActiveBP,
			ZombieCPUMillicores:      cfg.ZombieCPUP95MC,
			ZombiePeakMillicores:     cfg.ZombieCPUPeakMC,
		},
		Exclusions: IdleDetectionExclusions{
			Namespaces:    append([]string(nil), cfg.ExcludeNamespaces...),
			WorkloadTypes: append([]string(nil), cfg.ExcludeWorkloadTypes...),
		},
	}
}

func idleConfigFromSettings(s IdleDetectionSettings) IdleConfig {
	// Zombie thresholds are copied verbatim (#1010). The settings value is
	// already the resolved one (compiled default -> stored overlay -> env lock),
	// so a 0 here is an explicit disable chosen by the tenant or operator, never
	// an "unset" marker. It disables the threshold branch below; an all-zero
	// usage window is still classified zombie by the earlier all-zero rule. An
	// `> 0` guard would turn the explicit disable back into the compiled
	// default, while GET kept reporting the 0.
	out := IdleConfig{
		Enabled:              s.Enabled,
		ZombieCPUP95MC:       s.Thresholds.ZombieCPUMillicores,
		ZombieCPUPeakMC:      s.Thresholds.ZombiePeakMillicores,
		IdleCPUUtilPct:       s.Thresholds.CPUUtilizationPercent,
		IdleMemUtilPct:       s.Thresholds.MemoryUtilizationPercent,
		BurstRatio:           s.Thresholds.BurstRatio,
		MinObservationDays:   s.Thresholds.MinimumObservationDays,
		ExcludeNamespaces:    append([]string(nil), s.Exclusions.Namespaces...),
		ExcludeWorkloadTypes: append([]string(nil), s.Exclusions.WorkloadTypes...),
	}
	cfg := config.GetConfig()
	if cfg != nil {
		if config.EnvPinned("ROS_IDLE_ZOMBIE_CPU_MILLICORES") {
			out.ZombieCPUP95MC = cfg.IdleZombieCPUMillicores
		}
		if config.EnvPinned("ROS_IDLE_ZOMBIE_PEAK_MILLICORES") {
			out.ZombieCPUPeakMC = cfg.IdleZombiePeakMillicores
		}
	}
	return out
}

func gpuIdleConfigFromSettings(s IdleDetectionSettings) GPUIdleConfig {
	gpu := GPUIdleConfig{
		Enabled:            s.Enabled,
		IdleSMActiveBP:     500,
		IdleDRAMActiveBP:   500,
		ZombieSMActiveBP:   gpuZombieThresholdBP,
		ZombieDRAMActiveBP: gpuZombieThresholdBP,
		MinObservationDays: 7,
	}
	if s.Thresholds.GPUSMActiveBasisPoints > 0 {
		gpu.IdleSMActiveBP = s.Thresholds.GPUSMActiveBasisPoints
	}
	if s.Thresholds.GPUDRAMActiveBasisPoints > 0 {
		gpu.IdleDRAMActiveBP = s.Thresholds.GPUDRAMActiveBasisPoints
	}
	if s.Thresholds.MinimumObservationDays > 0 {
		gpu.MinObservationDays = s.Thresholds.MinimumObservationDays
	}
	return gpu
}

// GetIdleDetectionSettingsForAPI returns merged idle detection settings for GET.
func GetIdleDetectionSettingsForAPI(ctx context.Context, pool *pgxpool.Pool, orgID string) (IdleDetectionSettingsResponse, error) {
	settings, err := resolveIdleDetectionSettings(ctx, pool, orgID)
	if err != nil {
		return IdleDetectionSettingsResponse{}, err
	}
	return IdleDetectionSettingsResponse{
		IdleDetection:  settings,
		LockedFields:   LockedFieldsForAPI(idleDetectionRecommendationType, lockedIdleFieldsFromEnv()),
		SettingsLocked: IsSettingsLocked(idleDetectionRecommendationType),
	}, nil
}

func resolveIdleDetectionSettings(ctx context.Context, pool *pgxpool.Pool, orgID string) (IdleDetectionSettings, error) {
	return ResolveThresholdCached(ctx, pool, orgID, idleDetectionRecommendationType, resolveIdleDetectionSettingsUncached)
}

func resolveIdleDetectionSettingsUncached(ctx context.Context, pool *pgxpool.Pool, orgID string) (IdleDetectionSettings, error) {
	result := defaultIdleDetectionSettings()
	if !IsSettingsLocked(idleDetectionRecommendationType) {
		overlay, err := loadIdleDetectionStored(ctx, pool, orgID)
		if err != nil {
			return result, err
		}
		applyIdleStoredOverlay(&result, overlay)
	}
	result = applyIdleEnvLocks(result, config.GetConfig())
	return result, nil
}

func applyIdleEnvLocks(base IdleDetectionSettings, cfg *config.Config) IdleDetectionSettings {
	if cfg == nil {
		return base
	}
	if config.EnvPinned("ROS_IDLE_DETECTION_ENABLED") {
		base.Enabled = cfg.IdleDetectionEnabled
	}
	if config.EnvPinned("ROS_IDLE_CPU_UTILIZATION_PCT") {
		if cfg.IdleCPUUtilizationPct > 0 {
			base.Thresholds.CPUUtilizationPercent = cfg.IdleCPUUtilizationPct
		}
	}
	if config.EnvPinned("ROS_IDLE_MEMORY_UTILIZATION_PCT") {
		if cfg.IdleMemUtilizationPct > 0 {
			base.Thresholds.MemoryUtilizationPercent = cfg.IdleMemUtilizationPct
		}
	}
	if config.EnvPinned("ROS_IDLE_BURST_RATIO") {
		if cfg.IdleBurstRatio > 0 {
			base.Thresholds.BurstRatio = cfg.IdleBurstRatio
		}
	}
	if config.EnvPinned("ROS_IDLE_MIN_OBSERVATION_DAYS") {
		if cfg.IdleMinObservationDays > 0 {
			base.Thresholds.MinimumObservationDays = cfg.IdleMinObservationDays
		}
	}
	// Zombie thresholds accept 0 as an explicit disable, so the env value is
	// applied whenever the variable is set — including 0 (#1010). GET then
	// reports the same value the classifier consumes.
	if config.EnvPinned("ROS_IDLE_ZOMBIE_CPU_MILLICORES") {
		base.Thresholds.ZombieCPUMillicores = cfg.IdleZombieCPUMillicores
	}
	if config.EnvPinned("ROS_IDLE_ZOMBIE_PEAK_MILLICORES") {
		base.Thresholds.ZombiePeakMillicores = cfg.IdleZombiePeakMillicores
	}
	if config.EnvPinned("ROS_IDLE_GPU_SM_ACTIVE_BP") {
		if cfg.IdleGPUSMActiveBP > 0 {
			base.Thresholds.GPUSMActiveBasisPoints = cfg.IdleGPUSMActiveBP
		}
	}
	if config.EnvPinned("ROS_IDLE_GPU_DRAM_ACTIVE_BP") {
		if cfg.IdleGPUDRAMActiveBP > 0 {
			base.Thresholds.GPUDRAMActiveBasisPoints = cfg.IdleGPUDRAMActiveBP
		}
	}
	if config.EnvPinned("ROS_IDLE_EXCLUDE_NAMESPACES") {
		base.Exclusions.Namespaces = splitCSVList(cfg.IdleExcludeNamespaces)
	}
	if config.EnvPinned("ROS_IDLE_EXCLUDE_WORKLOAD_TYPES") {
		base.Exclusions.WorkloadTypes = splitCSVList(cfg.IdleExcludeWorkloadTypes)
	}
	return base
}

func loadIdleDetectionStored(ctx context.Context, pool *pgxpool.Pool, orgID string) (*idleDetectionStored, error) {
	if pool == nil {
		return nil, nil
	}
	var raw []byte
	err := pool.QueryRow(ctx, `
		SELECT thresholds FROM recommendation_thresholds
		WHERE org_id = $1 AND recommendation_type = $2`, orgID, idleDetectionRecommendationType,
	).Scan(&raw)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query idle detection settings: %w", err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var stored idleDetectionStored
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("decode idle detection settings: %w", err)
	}
	return &stored, nil
}

func applyIdleStoredOverlay(dest *IdleDetectionSettings, stored *idleDetectionStored) {
	if stored == nil {
		return
	}
	if stored.Enabled != nil {
		dest.Enabled = *stored.Enabled
	}
	if stored.CPUUtilizationPercent != nil {
		dest.Thresholds.CPUUtilizationPercent = *stored.CPUUtilizationPercent
	}
	if stored.MemoryUtilizationPercent != nil {
		dest.Thresholds.MemoryUtilizationPercent = *stored.MemoryUtilizationPercent
	}
	if stored.BurstRatio != nil {
		dest.Thresholds.BurstRatio = *stored.BurstRatio
	}
	if stored.MinimumObservationDays != nil {
		dest.Thresholds.MinimumObservationDays = *stored.MinimumObservationDays
	}
	if stored.GPUSMActiveBasisPoints != nil {
		dest.Thresholds.GPUSMActiveBasisPoints = *stored.GPUSMActiveBasisPoints
	}
	if stored.GPUDRAMActiveBasisPoints != nil {
		dest.Thresholds.GPUDRAMActiveBasisPoints = *stored.GPUDRAMActiveBasisPoints
	}
	if stored.ZombieCPUMillicores != nil {
		dest.Thresholds.ZombieCPUMillicores = *stored.ZombieCPUMillicores
	}
	if stored.ZombiePeakMillicores != nil {
		dest.Thresholds.ZombiePeakMillicores = *stored.ZombiePeakMillicores
	}
	if len(stored.ExcludeNamespaces) > 0 {
		dest.Exclusions.Namespaces = append(dest.Exclusions.Namespaces, stored.ExcludeNamespaces...)
	}
	if len(stored.ExcludeWorkloadTypes) > 0 {
		dest.Exclusions.WorkloadTypes = append(dest.Exclusions.WorkloadTypes, stored.ExcludeWorkloadTypes...)
	}
}

// UpdateIdleDetectionSettings validates and persists tenant idle detection overrides.
func UpdateIdleDetectionSettings(ctx context.Context, pool *pgxpool.Pool, orgID string, rawUpdate json.RawMessage) error {
	if err := validateIdleDetectionUpdate(rawUpdate); err != nil {
		return err
	}
	var body struct {
		IdleDetection json.RawMessage `json:"idle_detection"`
	}
	if err := json.Unmarshal(rawUpdate, &body); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	if len(body.IdleDetection) == 0 {
		return &ThresholdValidationError{Errors: []string{"idle_detection is required"}}
	}
	var update map[string]json.RawMessage
	if err := json.Unmarshal(body.IdleDetection, &update); err != nil {
		return fmt.Errorf("invalid idle_detection: %w", err)
	}
	if locked := lockedIdleFieldsInUpdate(update); len(locked) > 0 {
		return fmt.Errorf("%w: %v", ErrFieldsLocked, locked)
	}

	overrides, err := loadIdleDetectionOverridesMap(ctx, pool, orgID)
	if err != nil {
		return err
	}
	if overrides == nil {
		overrides = map[string]json.RawMessage{}
	}
	for key, val := range update {
		if key == "thresholds" {
			var th map[string]json.RawMessage
			if err := json.Unmarshal(val, &th); err == nil {
				for tk, tv := range th {
					overrides[tk] = tv
				}
				continue
			}
		}
		if key == "exclusions" {
			var ex struct {
				Namespaces    []string `json:"namespaces"`
				WorkloadTypes []string `json:"workload_types"`
			}
			if err := json.Unmarshal(val, &ex); err == nil {
				if b, err := json.Marshal(ex.Namespaces); err == nil {
					overrides["exclude_namespaces"] = b
				}
				if b, err := json.Marshal(ex.WorkloadTypes); err == nil {
					overrides["exclude_workload_types"] = b
				}
				continue
			}
		}
		overrides[key] = val
	}
	if err := UpsertThresholdOverrides(ctx, pool, orgID, idleDetectionRecommendationType, overrides); err != nil {
		return err
	}
	InvalidateThresholdCache(orgID, idleDetectionRecommendationType)
	return nil
}

func loadIdleDetectionOverridesMap(ctx context.Context, pool *pgxpool.Pool, orgID string) (map[string]json.RawMessage, error) {
	return loadThresholdOverrides(ctx, pool, orgID, idleDetectionRecommendationType)
}

var idleUpdateKeyToEnv = map[string]string{
	"enabled":                      "ROS_IDLE_DETECTION_ENABLED",
	"cpu_utilization_percent":      "ROS_IDLE_CPU_UTILIZATION_PCT",
	"memory_utilization_percent":   "ROS_IDLE_MEMORY_UTILIZATION_PCT",
	"burst_ratio":                  "ROS_IDLE_BURST_RATIO",
	"minimum_observation_days":     "ROS_IDLE_MIN_OBSERVATION_DAYS",
	"gpu_sm_active_basis_points":   "ROS_IDLE_GPU_SM_ACTIVE_BP",
	"gpu_dram_active_basis_points": "ROS_IDLE_GPU_DRAM_ACTIVE_BP",
	"zombie_cpu_millicores":        "ROS_IDLE_ZOMBIE_CPU_MILLICORES",
	"zombie_peak_millicores":       "ROS_IDLE_ZOMBIE_PEAK_MILLICORES",
	"exclude_namespaces":           "ROS_IDLE_EXCLUDE_NAMESPACES",
	"exclude_workload_types":       "ROS_IDLE_EXCLUDE_WORKLOAD_TYPES",
}

// lockedIdleFieldsInUpdate returns the canonical setting names in the update
// that an environment variable pins. The idle-detection body accepts the same
// fields in two shapes — flat, or nested under thresholds/exclusions — so the
// check has to walk both subtrees. Skipping the subtrees let a nested update
// overwrite a locked field, persist it, and still echo the env value on GET
// (#1103). Nested exclusion names map to the stored names GET reports in
// locked_fields, and the result is sorted so the 403 is deterministic.
func lockedIdleFieldsInUpdate(update map[string]json.RawMessage) []string {
	var locked []string
	add := func(name string) {
		envKey, ok := idleUpdateKeyToEnv[name]
		if !ok {
			return
		}
		if config.EnvPinned(envKey) {
			locked = append(locked, name)
		}
	}
	for key, raw := range update {
		switch key {
		case "thresholds":
			var thresholds map[string]json.RawMessage
			if json.Unmarshal(raw, &thresholds) == nil {
				for name := range thresholds {
					add(name)
				}
			}
		case "exclusions":
			var exclusions map[string]json.RawMessage
			if json.Unmarshal(raw, &exclusions) == nil {
				if _, ok := exclusions["namespaces"]; ok {
					add("exclude_namespaces")
				}
				if _, ok := exclusions["workload_types"]; ok {
					add("exclude_workload_types")
				}
			}
		default:
			add(key)
		}
	}
	sort.Strings(locked)
	deduped := locked[:0]
	for _, name := range locked {
		if len(deduped) == 0 || deduped[len(deduped)-1] != name {
			deduped = append(deduped, name)
		}
	}
	return deduped
}

// idleKnownSettingKeys is the setting-name set the flat idle_detection body
// accepts, including the two container keys. The nested shapes reuse it so a
// typo is rejected wherever it appears (#1108): only the flat body used to be
// checked, so `thresholds.<typo>` validated against nothing and was persisted
// as an inert override.
var idleKnownSettingKeys = map[string]struct{}{
	"enabled":                      {},
	"thresholds":                   {},
	"exclusions":                   {},
	"cpu_utilization_percent":      {},
	"memory_utilization_percent":   {},
	"burst_ratio":                  {},
	"minimum_observation_days":     {},
	"gpu_sm_active_basis_points":   {},
	"gpu_dram_active_basis_points": {},
	"zombie_cpu_millicores":        {},
	"zombie_peak_millicores":       {},
	"exclude_namespaces":           {},
	"exclude_workload_types":       {},
}

// idleThresholdKeys is the key set accepted inside the nested `thresholds`
// object — and only there (#1173, V21-LEG1-S08-01). It used to share
// idleKnownSettingKeys, whose top-level names were then flattened to the top
// level by UpdateIdleDetectionSettings: `thresholds.enabled` quietly acted as
// `enabled` under a spelling no documentation offers, while
// `thresholds.thresholds` and `thresholds.exclusions` persisted as keys the
// stored decoder drops. A nested object must validate against its own
// vocabulary, not the flat body's.
var idleThresholdKeys = map[string]struct{}{
	"cpu_utilization_percent":      {},
	"memory_utilization_percent":   {},
	"burst_ratio":                  {},
	"minimum_observation_days":     {},
	"gpu_sm_active_basis_points":   {},
	"gpu_dram_active_basis_points": {},
	"zombie_cpu_millicores":        {},
	"zombie_peak_millicores":       {},
}

// idleKnownExclusionKeys is the key set accepted inside the nested
// `exclusions` object. Anything else used to be dropped by the struct decode
// without a word (#1108).
var idleKnownExclusionKeys = map[string]struct{}{
	"namespaces":     {},
	"workload_types": {},
}

func validateIdleDetectionUpdate(rawUpdate json.RawMessage) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(rawUpdate, &top); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	allowedTop := map[string]struct{}{
		"idle_detection": {},
		"locked_fields":  {},
	}
	v := &FieldValidator{}
	for key := range top {
		if _, ok := allowedTop[key]; !ok {
			v.AddConstraint("body", fmt.Sprintf("unknown field %q", key))
		}
	}
	idleRaw, ok := top["idle_detection"]
	if !ok {
		v.AddConstraint("idle_detection", "is required")
		return v.Result()
	}
	var idle map[string]json.RawMessage
	if err := json.Unmarshal(idleRaw, &idle); err != nil {
		return fmt.Errorf("invalid idle_detection: %w", err)
	}
	for key, val := range idle {
		if _, ok := idleKnownSettingKeys[key]; !ok {
			v.AddConstraint("idle_detection", fmt.Sprintf("unknown field %q", key))
			continue
		}
		validateIdleField(v, key, val)
	}
	return v.Result()
}

func validateIdleField(v *FieldValidator, key string, val json.RawMessage) {
	switch key {
	case "enabled":
		var b bool
		if json.Unmarshal(val, &b) != nil {
			v.AddConstraint(key, "must be a boolean")
		}
	case "thresholds":
		var th map[string]json.RawMessage
		if json.Unmarshal(val, &th) != nil {
			v.AddConstraint("thresholds", "must be an object")
			return
		}
		names := make([]string, 0, len(th))
		for tk := range th {
			names = append(names, tk)
		}
		// Sorted so a body with several unknowns reports them deterministically.
		sort.Strings(names)
		for _, tk := range names {
			if _, ok := idleThresholdKeys[tk]; !ok {
				v.AddConstraint("thresholds."+tk, fmt.Sprintf("unknown field %q", tk))
				continue
			}
			validateIdleThresholdKey(v, "thresholds."+tk, tk, th[tk])
		}
	case "exclusions":
		var exKeys map[string]json.RawMessage
		if json.Unmarshal(val, &exKeys) != nil {
			v.AddConstraint("exclusions", "must be an object")
			return
		}
		unknown := make([]string, 0, len(exKeys))
		for k := range exKeys {
			if _, ok := idleKnownExclusionKeys[k]; !ok {
				unknown = append(unknown, k)
			}
		}
		sort.Strings(unknown)
		for _, k := range unknown {
			v.AddConstraint("exclusions."+k, fmt.Sprintf("unknown field %q", k))
		}
		var ex struct {
			Namespaces    []string `json:"namespaces"`
			WorkloadTypes []string `json:"workload_types"`
		}
		if json.Unmarshal(val, &ex) != nil {
			v.AddConstraint("exclusions", "must be an object")
			return
		}
		validateIdleExcludeNamespaces(v, "exclusions.namespaces", ex.Namespaces)
		validateIdleExcludeWorkloadTypes(v, "exclusions.workload_types", ex.WorkloadTypes)
	case "exclude_namespaces":
		// The flat spelling is documented and applied (it is the key
		// idleDetectionStored reads), so it gets the same rules as the nested
		// one. Before #1173 it fell through to validateIdleThresholdKey, which
		// had no case for it, so any value — including a string where the
		// decoder expects a list — was accepted and stored.
		var list []string
		if json.Unmarshal(val, &list) != nil {
			v.AddConstraint(key, "must be an array of strings")
			return
		}
		validateIdleExcludeNamespaces(v, key, list)
	case "exclude_workload_types":
		var list []string
		if json.Unmarshal(val, &list) != nil {
			v.AddConstraint(key, "must be an array of strings")
			return
		}
		validateIdleExcludeWorkloadTypes(v, key, list)
	default:
		validateIdleThresholdKey(v, key, key, val)
	}
}

func validateIdleExcludeNamespaces(v *FieldValidator, path string, namespaces []string) {
	if len(namespaces) > 50 {
		v.AddConstraint(path, "must have at most 50 entries")
	}
}

func validateIdleExcludeWorkloadTypes(v *FieldValidator, path string, workloadTypes []string) {
	for _, wt := range workloadTypes {
		trimmed := strings.TrimSpace(wt)
		if trimmed == "" {
			v.AddConstraint(path, fmt.Sprintf("invalid workload type %q: must not be empty", wt))
		} else if len(wt) > maxIdleWorkloadTypeLen {
			v.AddConstraint(path, fmt.Sprintf("invalid workload type %q: exceeds maximum length of %d characters", wt, maxIdleWorkloadTypeLen))
		} else if strings.ToLower(trimmed) == "<none>" {
			v.AddConstraint(path, fmt.Sprintf("invalid workload type %q: sentinel values are not allowed", wt))
		} else if strings.ContainsAny(wt, " \t\n\r") {
			v.AddConstraint(path, fmt.Sprintf("invalid workload type %q: must not contain whitespace", wt))
		} else if _, ok := knownWorkloadTypes[strings.ToLower(trimmed)]; !ok {
			v.AddConstraint(path, fmt.Sprintf("invalid workload type %q: must be a recognized Kubernetes workload kind", wt))
		}
	}
}

func validateIdleThresholdKey(v *FieldValidator, path, key string, val json.RawMessage) {
	switch key {
	case "cpu_utilization_percent":
		var n int64
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		v.AddRangeInt64(path, n, 1, 50)
	case "memory_utilization_percent":
		var n int64
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		v.AddRangeInt64(path, n, 1, 50)
	case "burst_ratio":
		var n int64
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		v.AddRangeInt64(path, n, 2, 100)
	case "minimum_observation_days":
		var n int
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		v.AddRangeInt(path, n, 3, 90)
	case "gpu_sm_active_basis_points", "gpu_dram_active_basis_points":
		var n int64
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		v.AddRangeInt64(path, n, 100, 5000)
	case "zombie_cpu_millicores":
		var n int64
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		// 0 is valid and disables the threshold branch (#1010): the classifier
		// tests `p95 < threshold`, so no non-negative P95 can satisfy a 0
		// threshold. An all-zero usage window is still zombie via the earlier
		// all-zero rule.
		v.AddRangeInt64(path, n, 0, 100)
	case "zombie_peak_millicores":
		var n int64
		if json.Unmarshal(val, &n) != nil {
			v.AddConstraint(path, "must be an integer")
			return
		}
		// Likewise 0 disables the peak condition, hence zombie classification.
		v.AddRangeInt64(path, n, 0, 1000)
	default:
		// Fail closed: every caller reaches this switch through an allowlist,
		// so an unhandled key means the allowlist and the switch disagree —
		// the shape #1173 found, where the key passed the check and then
		// validated against nothing.
		v.AddConstraint(path, fmt.Sprintf("unknown field %q", key))
	}
}

// DeleteIdleDetectionSettings removes tenant idle detection overrides.
func DeleteIdleDetectionSettings(ctx context.Context, pool *pgxpool.Pool, orgID string) error {
	_, err := pool.Exec(ctx, `
		DELETE FROM recommendation_thresholds
		WHERE org_id = $1 AND recommendation_type = $2`, orgID, idleDetectionRecommendationType)
	if err != nil {
		return fmt.Errorf("delete idle detection settings: %w", err)
	}
	InvalidateThresholdCache(orgID, idleDetectionRecommendationType)
	return nil
}
