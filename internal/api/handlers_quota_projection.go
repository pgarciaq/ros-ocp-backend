package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/notifications"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

type quotaProjectionParams struct {
	term      string
	engine    string
	reproject bool
}

func resolveQuotaListProjection(c echo.Context) (quotaProjectionParams, error) {
	rawTerm := strings.TrimSpace(queryparams.FirstFilter(c, "term"))
	dbTerm := engine.DefaultQuotaContainerTerm()
	if rawTerm != "" {
		normalized, err := queryparams.NormalizeRecommendationTermFilter(rawTerm)
		if err != nil {
			return quotaProjectionParams{}, err
		}
		dbTerm = normalized
	}

	engines, err := queryparams.CollectEngineFilterValues(c)
	if err != nil {
		return quotaProjectionParams{}, err
	}
	eng := engine.DefaultQuotaContainerEngine()
	switch len(engines) {
	case 0:
	case 1:
		eng = engines[0]
	default:
		return quotaProjectionParams{}, fmt.Errorf("only one engine filter is allowed")
	}

	return quotaProjectionParams{
		term:      dbTerm,
		engine:    eng,
		reproject: engine.NeedsQuotaReprojection(dbTerm, eng),
	}, nil
}

// quotaCurrencyLoader resolves the request's stored currency only when a
// real (non-repair) reprojection actually needs it. Missing-authority and
// no-hard rows are synthetic repairs and must not trigger cost/currency I/O.
type quotaCurrencyLoader func() string

func applyQuotaListReprojection(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	cfg engine.QuotaRecConfig,
	projection quotaProjectionParams,
	items []QuotaRecommendationListItem,
	currency string,
	loadCurrency quotaCurrencyLoader,
) ([]QuotaRecommendationListItem, error) {
	out, _, err := projectQuotaListItems(ctx, pool, orgID, cfg, projection, items, currency, loadCurrency, false)
	return out, err
}

// projectQuotaListItems reprojects from authoritative digest operands. When
// withRecs is true it also returns the exact rec used for each changed item,
// so detail does not have to reconstruct a lossy snapshot from its DTO.
func projectQuotaListItems(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	cfg engine.QuotaRecConfig,
	projection quotaProjectionParams,
	items []QuotaRecommendationListItem,
	currency string,
	loadCurrency quotaCurrencyLoader,
	withRecs bool,
) ([]QuotaRecommendationListItem, []engine.QuotaRec, error) {
	if !projection.reproject || len(items) == 0 {
		return items, nil, nil
	}
	currencyLoaded := loadCurrency == nil
	if loadCurrency == nil {
		loadCurrency = func() string { return currency }
	}

	byCluster := make(map[string][]int)
	for i, item := range items {
		if item.ClusterUUID == "" || item.Namespace == "" {
			continue
		}
		byCluster[item.ClusterUUID] = append(byCluster[item.ClusterUUID], i)
	}

	out := make([]QuotaRecommendationListItem, len(items))
	copy(out, items)
	var recs []engine.QuotaRec
	if withRecs {
		recs = make([]engine.QuotaRec, len(items))
	}

	for clusterUUID, indexes := range byCluster {
		namespaceSet := make(map[string]struct{}, len(indexes))
		for _, idx := range indexes {
			namespaceSet[out[idx].Namespace] = struct{}{}
		}
		roster := libquota.NamespaceRoster{Names: make([]string, 0, len(namespaceSet))}
		for namespace := range namespaceSet {
			roster.Names = append(roster.Names, namespace)
		}
		snapshots, err := engine.QueryNamespaceQuotaSnapshotsForNamespaces(ctx, pool, orgID, clusterUUID, roster)
		if err != nil {
			return nil, nil, err
		}
		byKey := make(map[string]engine.NamespaceQuotaSnapshot, len(snapshots))
		hasAuthoritativeHard := false
		for _, snap := range snapshots {
			byKey[snap.Namespace+"\x00"+snap.QuotaName] = snap
			hasAuthoritativeHard = hasAuthoritativeHard || snap.HasHardLimits()
		}

		// Missing and no-hard rows are synthetic repairs: they must not query
		// container aggregates, fetch cost data, or price stale state.
		var aggregates map[string]engine.ContainerQuotaAggregate
		if hasAuthoritativeHard {
			aggregates, err = engine.QueryContainerQuotaAggregates(ctx, pool, orgID, clusterUUID, projection.term, projection.engine)
			if err != nil {
				return nil, nil, err
			}
		}
		costLoaded := false
		var costData *costdata.ClusterCostData
		for _, idx := range indexes {
			item := out[idx]
			snap, ok := byKey[item.Namespace+"\x00"+item.QuotaName]
			var rec engine.QuotaRec
			switch {
			case !ok:
				rec = engine.RepairNamespaceQuotaMissingAuthority(
					orgID, clusterUUID, namespaceCurrentStateFromItem(item), cfg,
				)
			case !snap.HasHardLimits():
				rec = engine.RepairNamespaceQuotaNoHard(orgID, clusterUUID, snap, cfg)
			default:
				if !currencyLoaded {
					currency = loadCurrency()
					currencyLoaded = true
				}
				if !costLoaded {
					costData = engine.FetchRecommendationCostData(ctx, orgID, clusterUUID)
					costLoaded = true
				}
				rec = engine.ReprojectQuotaRec(orgID, clusterUUID, snap, aggregates[item.Namespace], cfg, costData)
			}
			rec.Currency = currency
			if withRecs {
				recs[idx] = rec
			}
			out[idx] = quotaListItemFromRec(item, rec)
		}
	}
	return out, recs, nil
}

func applyClusterQuotaListReprojection(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	cfg engine.QuotaRecConfig,
	projection quotaProjectionParams,
	items []ClusterQuotaRecommendationListItem,
	currency string,
	loadCurrency quotaCurrencyLoader,
) ([]ClusterQuotaRecommendationListItem, error) {
	out, _, err := projectClusterQuotaListItems(ctx, pool, orgID, cfg, projection, items, currency, loadCurrency, false)
	return out, err
}

// projectClusterQuotaListItems is the cluster-grain counterpart of
// projectQuotaListItems. The recs slice is populated only on request.
func projectClusterQuotaListItems(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	cfg engine.QuotaRecConfig,
	projection quotaProjectionParams,
	items []ClusterQuotaRecommendationListItem,
	currency string,
	loadCurrency quotaCurrencyLoader,
	withRecs bool,
) ([]ClusterQuotaRecommendationListItem, []engine.ClusterQuotaRec, error) {
	if !projection.reproject || len(items) == 0 {
		return items, nil, nil
	}
	currencyLoaded := loadCurrency == nil
	if loadCurrency == nil {
		loadCurrency = func() string { return currency }
	}

	byCluster := make(map[string][]int)
	for i, item := range items {
		if item.ClusterUUID == "" || item.ClusterQuotaName == "" {
			continue
		}
		byCluster[item.ClusterUUID] = append(byCluster[item.ClusterUUID], i)
	}

	out := make([]ClusterQuotaRecommendationListItem, len(items))
	copy(out, items)
	var recs []engine.ClusterQuotaRec
	if withRecs {
		recs = make([]engine.ClusterQuotaRec, len(items))
	}

	for clusterUUID, indexes := range byCluster {
		snapshots, err := engine.QueryLatestClusterQuotaSnapshots(ctx, pool, orgID, clusterUUID)
		if err != nil {
			return nil, nil, err
		}
		snapByName := make(map[string]engine.ClusterQuotaSnapshot, len(snapshots))
		for _, snap := range snapshots {
			snapByName[snap.ClusterQuotaName] = snap
		}
		aggByRoster := make(map[string]engine.NamespaceQuotaClusterAggregate)
		costLoaded := false
		var costData *costdata.ClusterCostData

		for _, idx := range indexes {
			item := out[idx]
			snap, ok := snapByName[item.ClusterQuotaName]
			var rec engine.ClusterQuotaRec
			switch {
			case !ok:
				// No authoritative cluster digest means no authoritative roster or
				// operands; repair from the stored current row. In particular, do
				// not call ReprojectClusterQuotaRec on a zero snapshot.
				rec = engine.RepairClusterQuotaMissingAuthority(
					orgID, clusterUUID, clusterCurrentStateFromItem(item), cfg,
				)
			case !snap.HasHardLimits():
				rec = engine.RepairClusterQuotaNoHard(orgID, clusterUUID, snap, cfg)
			default:
				if !currencyLoaded {
					currency = loadCurrency()
					currencyLoaded = true
				}
				roster := libquota.ParseNamespaceRoster(snap.Namespaces)
				rosterKey := snap.Namespaces
				nsAgg, cached := aggByRoster[rosterKey]
				if !cached {
					nsAgg, err = engine.QueryReprojectedNamespaceQuotaAggregateForNamespaces(
						ctx, pool, orgID, clusterUUID, roster, projection.term, projection.engine, cfg,
					)
					if err != nil {
						return nil, nil, err
					}
					aggByRoster[rosterKey] = nsAgg
				}
				if !costLoaded {
					costData = engine.FetchRecommendationCostData(ctx, orgID, clusterUUID)
					costLoaded = true
				}
				rec = engine.ReprojectClusterQuotaRec(orgID, clusterUUID, snap, nsAgg, cfg, costData)
			}
			if withRecs {
				recs[idx] = rec
			}
			out[idx] = clusterQuotaListItemFromRec(item, rec, currency)
		}
	}
	return out, recs, nil
}

// namespaceCurrentStateFromItem reconstructs the stored current-row operands
// needed by the shared T4 fail-closed repair builders. The list/detail scan
// keeps the raw presence marker and mask precisely so an absent authoritative
// digest cannot turn into a synthetic all-zero snapshot.
func namespaceCurrentStateFromItem(item QuotaRecommendationListItem) engine.NamespaceQuotaCurrentState {
	semantics := libquota.UsedSemantics(item.rawUsedSemantics)
	state := engine.NamespaceQuotaCurrentState{
		EstimatedSavingsCents: item.rawSavingsCents,
	}
	s := &state.Snapshot
	s.Namespace = item.Namespace
	s.QuotaName = item.QuotaName
	s.UsedSemantics = semantics
	s.UsedInput = libquota.UsedInputMaskFromInt16(item.rawUsedInputMask)
	if item.LastObservedAt != "" {
		s.LastObservedAt, _ = time.Parse(time.RFC3339, item.LastObservedAt)
	}
	if hard := item.QuotaHard; hard != nil {
		s.CPURequestHardMC = int64Value(hard.CPURequestMillicores)
		s.CPULimitHardMC = int64Value(hard.CPULimitMillicores)
		s.MemoryRequestHardBytes = int64Value(hard.MemoryRequestBytes)
		s.MemoryLimitHardBytes = int64Value(hard.MemoryLimitBytes)
		s.StorageRequestHardBytes = int64Value(hard.StorageRequestBytes)
		s.PodsHard = int64Value(hard.Pods)
	}
	if used := item.QuotaUsed; used != nil {
		s.CPURequestUsedMC = libquota.UsedFromStored(used.CPURequestMillicores, semantics)
		s.CPULimitUsedMC = libquota.UsedFromStored(used.CPULimitMillicores, semantics)
		s.MemoryRequestUsedBytes = libquota.UsedFromStored(used.MemoryRequestBytes, semantics)
		s.MemoryLimitUsedBytes = libquota.UsedFromStored(used.MemoryLimitBytes, semantics)
		s.StorageRequestUsedBytes = libquota.UsedFromStored(used.StorageRequestBytes, semantics)
		s.PodsUsed = libquota.UsedFromStored(used.Pods, semantics)
	}
	return state
}

func clusterCurrentStateFromItem(item ClusterQuotaRecommendationListItem) engine.ClusterQuotaCurrentState {
	semantics := libquota.UsedSemantics(item.rawUsedSemantics)
	state := engine.ClusterQuotaCurrentState{
		EstimatedSavingsCents: item.rawSavingsCents,
	}
	s := &state.Snapshot
	s.ClusterQuotaName = item.ClusterQuotaName
	s.Namespaces = strings.Join(item.Namespaces, ",")
	s.UsedSemantics = semantics
	s.UsedInput = libquota.UsedInputMaskFromInt16(item.rawUsedInputMask)
	if hard := item.QuotaHard; hard != nil {
		s.CPURequestHardMC = int64Value(hard.CPURequestMillicores)
		s.CPULimitHardMC = int64Value(hard.CPULimitMillicores)
		s.MemoryRequestHardBytes = int64Value(hard.MemoryRequestBytes)
		s.MemoryLimitHardBytes = int64Value(hard.MemoryLimitBytes)
		s.StorageRequestHardBytes = int64Value(hard.StorageRequestBytes)
		s.PodsHard = int64Value(hard.Pods)
	}
	if used := item.QuotaUsed; used != nil {
		s.CPURequestUsedMC = libquota.UsedFromStored(used.CPURequestMillicores, semantics)
		s.CPULimitUsedMC = libquota.UsedFromStored(used.CPULimitMillicores, semantics)
		s.MemoryRequestUsedBytes = libquota.UsedFromStored(used.MemoryRequestBytes, semantics)
		s.MemoryLimitUsedBytes = libquota.UsedFromStored(used.MemoryLimitBytes, semantics)
		s.StorageRequestUsedBytes = libquota.UsedFromStored(used.StorageRequestBytes, semantics)
		s.PodsUsed = libquota.UsedFromStored(used.Pods, semantics)
	}
	return state
}

func int64Value(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func quotaListItemFromRec(base QuotaRecommendationListItem, rec engine.QuotaRec) QuotaRecommendationListItem {
	item := base
	item.RecommendationType = rec.RecommendationType
	item.RiskLevel = rec.RiskLevel
	item.QuotaUsed = quotaUsedFromNamespaceSnapshot(rec.Snapshot)
	item.QuotaRecommended = quotaResourceValuesFromBundle(rec.Recommended, rec.RecommendedKnown)
	item.Utilization = quotaUtilFromEngineBP(rec.Utilization)
	item.CapacityFreed = quotaCapacityFreedFromEngine(rec.CapacityFreed, rec.CapacityComplete, item.QuotaUsed)
	// A priced zero is a real savings outcome; an unpriced/ineligible row
	// has no cents value at all. Do not gate on > 0.
	item.EstimatedSavings = money.FormatCentsToAmountPtr(rec.PricedSavingsCents(), rec.Currency)
	item.Notifications = notifications.MapToKruizeFormat(rec.NotificationCodes)
	return item
}

func clusterQuotaListItemFromRec(base ClusterQuotaRecommendationListItem, rec engine.ClusterQuotaRec, currency string) ClusterQuotaRecommendationListItem {
	item := base
	item.RecommendationType = rec.RecommendationType
	item.RiskLevel = rec.RiskLevel
	item.QuotaUsed = quotaUsedFromClusterSnapshot(rec.Snapshot)
	item.QuotaRecommended = clusterQuotaResourceValuesFromBundle(rec.Recommended, rec.StorageRecommendedBytes, rec.PodsRecommended, rec.RecommendedKnown)
	item.Utilization = clusterQuotaUtilFromEngine(rec)
	item.CapacityFreed = quotaCapacityFreedFromEngine(rec.CapacityFreed, rec.CapacityComplete, item.QuotaUsed)
	// Priced zero remains an observed result; nil is unpriced/ineligible.
	item.EstimatedSavings = money.FormatCentsToAmountPtr(rec.PricedSavingsCents(), currency)
	item.Notifications = notifications.MapToKruizeFormat(rec.NotificationCodes)
	return item
}

func quotaExplanationFromRec(rec engine.QuotaRec) *model.QuotaExplanationAPI {
	expl := rec.Expl
	reason := expl.RecommendationReason
	risk := expl.RiskLevel
	var riskPtr *string
	if risk != "" {
		riskPtr = &risk
	}
	// A synthetic repair has no observed explanation operands; its zero
	// headroom and empty risk are absence, not public zero values. Genuine
	// formulas keep an explicitly configured zero headroom.
	var headroom *int32
	if expl.HeadroomBP != 0 || expl.MaxUtilizationBP != nil ||
		expl.ContainerCPUSumMC != nil || expl.ContainerMemSumBytes != nil ||
		expl.SignalCCPUUsedMC != nil {
		headroom = int32Ptr(expl.HeadroomBP)
	}
	return model.BuildQuotaExplanationAPI(
		headroom,
		expl.MaxUtilizationBP,
		expl.ContainerCPUSumMC,
		expl.ContainerMemSumBytes,
		expl.SignalCCPUUsedMC,
		riskPtr,
		&reason,
	)
}

func clusterQuotaExplanationFromRec(rec engine.ClusterQuotaRec) *model.ClusterQuotaExplanationAPI {
	expl := rec.Expl
	reason := expl.RecommendationReason
	var headroom *int32
	if expl.HeadroomBP != 0 || expl.MaxUtilizationBP != nil ||
		expl.NSQuotaCPUSumMC != nil || expl.NSQuotaMemSumBytes != nil || expl.BaseCPUMC != nil {
		headroom = int32Ptr(expl.HeadroomBP)
	}
	return model.BuildClusterQuotaExplanationAPI(
		headroom,
		expl.MaxUtilizationBP,
		expl.NSQuotaCPUSumMC,
		expl.NSQuotaMemSumBytes,
		expl.BaseCPUMC,
		&reason,
	)
}

func quotaResourceValuesFromBundle(bundle engine.QuotaResourceBundle, known libquota.UsedInputMask) *QuotaResourceValues {
	out := &QuotaResourceValues{
		CPURequestMillicores: quotaRecommendedPtr(bundle.CPURequestMillicores, known.Has(libquota.UsedInputCPURequest)),
		CPULimitMillicores:   quotaRecommendedPtr(bundle.CPULimitMillicores, known.Has(libquota.UsedInputCPULimit)),
		MemoryRequestBytes:   quotaRecommendedPtr(bundle.MemoryRequestBytes, known.Has(libquota.UsedInputMemoryRequest)),
		MemoryLimitBytes:     quotaRecommendedPtr(bundle.MemoryLimitBytes, known.Has(libquota.UsedInputMemoryLimit)),
		StorageRequestBytes:  quotaRecommendedPtr(bundle.StorageRequestBytes, known.Has(libquota.UsedInputStorageRequest)),
		Pods:                 quotaRecommendedPtr(bundle.Pods, known.Has(libquota.UsedInputPods)),
	}
	if out.CPURequestMillicores == nil && out.CPULimitMillicores == nil &&
		out.MemoryRequestBytes == nil && out.MemoryLimitBytes == nil &&
		out.StorageRequestBytes == nil && out.Pods == nil {
		return nil
	}
	return out
}

func clusterQuotaResourceValuesFromBundle(bundle engine.QuotaResourceBundle, storageBytes, pods int64, known libquota.UsedInputMask) *ClusterQuotaResourceValues {
	out := &ClusterQuotaResourceValues{
		CPURequestMillicores: quotaRecommendedPtr(bundle.CPURequestMillicores, known.Has(libquota.UsedInputCPURequest)),
		CPULimitMillicores:   quotaRecommendedPtr(bundle.CPULimitMillicores, known.Has(libquota.UsedInputCPULimit)),
		MemoryRequestBytes:   quotaRecommendedPtr(bundle.MemoryRequestBytes, known.Has(libquota.UsedInputMemoryRequest)),
		MemoryLimitBytes:     quotaRecommendedPtr(bundle.MemoryLimitBytes, known.Has(libquota.UsedInputMemoryLimit)),
		StorageRequestBytes:  quotaRecommendedPtr(storageBytes, known.Has(libquota.UsedInputStorageRequest)),
		Pods:                 quotaRecommendedPtr(pods, known.Has(libquota.UsedInputPods)),
	}
	if out.CPURequestMillicores == nil && out.CPULimitMillicores == nil &&
		out.MemoryRequestBytes == nil && out.MemoryLimitBytes == nil &&
		out.StorageRequestBytes == nil && out.Pods == nil {
		return nil
	}
	return out
}

// A recommended resource is emitted only when the formula knows it exactly and
// the result is non-zero. Unknown and known-zero recommendations are both
// absent from JSON and empty in CSV; this differs from quota_used, where an
// observed zero is public and an unknown value is explicit null.
func quotaRecommendedPtr(value int64, known bool) *int64 {
	if !known || value == 0 {
		return nil
	}
	return &value
}

func quotaUtilFromEngineBP(util engine.QuotaUtilizationBP) *QuotaUtilizationPercents {
	out := &QuotaUtilizationPercents{
		CPURequestPercent:     bpToPercentPtrFromInt(util.CPURequestBP),
		CPULimitPercent:       bpToPercentPtrFromInt(util.CPULimitBP),
		MemoryRequestPercent:  bpToPercentPtrFromInt(util.MemoryRequestBP),
		MemoryLimitPercent:    bpToPercentPtrFromInt(util.MemoryLimitBP),
		StorageRequestPercent: bpToPercentPtrFromInt(util.StorageRequestBP),
		PodsPercent:           bpToPercentPtrFromInt(util.PodsBP),
	}
	if out.CPURequestPercent == nil && out.CPULimitPercent == nil &&
		out.MemoryRequestPercent == nil && out.MemoryLimitPercent == nil &&
		out.StorageRequestPercent == nil && out.PodsPercent == nil {
		return nil
	}
	return out
}

func clusterQuotaUtilFromEngine(rec engine.ClusterQuotaRec) *ClusterQuotaUtilizationPercents {
	out := &ClusterQuotaUtilizationPercents{
		CPURequestPercent:     intToPercentPtr(rec.UtilizationCPURequestPercent),
		MemoryRequestPercent:  intToPercentPtr(rec.UtilizationMemoryRequestPercent),
		StorageRequestPercent: intToPercentPtr(rec.UtilizationStorageRequestPercent),
		PodsPercent:           intToPercentPtr(rec.UtilizationPodsPercent),
	}
	if out.CPURequestPercent == nil && out.MemoryRequestPercent == nil &&
		out.StorageRequestPercent == nil && out.PodsPercent == nil {
		return nil
	}
	return out
}

func quotaCapacityFreedFromEngine(
	freed engine.QuotaCapacityFreed, publicComplete bool, used *QuotaUsed,
) *QuotaCapacityFreedResponse {
	return quotaCapacityFreedFromValues(
		freed.CPUMillicores, freed.MemoryBytes, freed.StorageBytes, freed.PodsFreed,
		publicComplete, used,
	)
}

func int32Ptr(v int32) *int32 {
	return &v
}

func bpToPercentPtrFromInt(bp *int) *float64 {
	if bp == nil {
		return nil
	}
	p := float64(*bp) / 100.0
	return &p
}

func intToPercentPtr(v *int) *float64 {
	if v == nil {
		return nil
	}
	p := float64(*v)
	return &p
}
