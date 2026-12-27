package quota

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// NamespaceQuotaCurrentState is the persisted current row needed by the shared
// stale/no-hard repair. Snapshot.LastObservedAt carries last_observed_at.
type NamespaceQuotaCurrentState struct {
	Snapshot NamespaceQuotaSnapshot
	// EstimatedSavingsCents is the stored savings value used only when a
	// strict cost outcome is unavailable (disabled/unconfigured). A genuine
	// recomputation must not turn an unavailable cost source into zero savings.
	EstimatedSavingsCents *int64
}

// ClusterQuotaCurrentState is the cluster-grain equivalent.
type ClusterQuotaCurrentState struct {
	Snapshot ClusterQuotaSnapshot
	// EstimatedSavingsCents is the stored savings value used only when a
	// strict cost outcome is unavailable (disabled/unconfigured).
	EstimatedSavingsCents *int64
}

// QueryNamespaceQuotaCurrentStatesTx reads the full current-state population
// used for stale discovery and update-only writes. It is deliberately
// transaction-scoped: normal runs and reconciliation must use the same
// REPEATABLE READ snapshot as their writes.
func QueryNamespaceQuotaCurrentStatesTx(
	ctx context.Context, tx pgx.Tx, orgID, clusterUUID string,
) ([]NamespaceQuotaCurrentState, error) {
	rows, err := tx.Query(ctx, `
		SELECT namespace, quota_name,
			cpu_request_hard_millicores, cpu_limit_hard_millicores,
			memory_request_hard_bytes, memory_limit_hard_bytes,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_hard_bytes, storage_request_used_bytes,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask, estimated_savings_cents, last_observed_at
		FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("query namespace quota current state: %w", err)
	}
	defer rows.Close()

	var out []NamespaceQuotaCurrentState
	for rows.Next() {
		var state NamespaceQuotaCurrentState
		s := &state.Snapshot
		var cpuReqHard, cpuLimHard, memReqHard, memLimHard *int64
		var cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
		var storageHard, storageUsed, podsHard, podsUsed, objHard, objUsed *int64
		var semantics, inputMask int16
		var oldSavings *int64
		if err := rows.Scan(
			&s.Namespace, &s.QuotaName,
			&cpuReqHard, &cpuLimHard, &memReqHard, &memLimHard,
			&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
			&storageHard, &storageUsed, &podsHard, &podsUsed, &objHard, &objUsed,
			&semantics, &inputMask, &oldSavings, &s.LastObservedAt,
		); err != nil {
			return nil, fmt.Errorf("scan namespace quota current state: %w", err)
		}
		sem := libquota.UsedSemantics(semantics)
		s.CPURequestHardMC = derefInt64(cpuReqHard)
		s.CPULimitHardMC = derefInt64(cpuLimHard)
		s.MemoryRequestHardBytes = derefInt64(memReqHard)
		s.MemoryLimitHardBytes = derefInt64(memLimHard)
		s.CPURequestUsedMC = libquota.UsedFromStored(cpuReqUsed, sem)
		s.CPULimitUsedMC = libquota.UsedFromStored(cpuLimUsed, sem)
		s.MemoryRequestUsedBytes = libquota.UsedFromStored(memReqUsed, sem)
		s.MemoryLimitUsedBytes = libquota.UsedFromStored(memLimUsed, sem)
		s.StorageRequestHardBytes = derefInt64(storageHard)
		s.StorageRequestUsedBytes = libquota.UsedFromStored(storageUsed, sem)
		s.PodsHard = derefInt64(podsHard)
		s.PodsUsed = libquota.UsedFromStored(podsUsed, sem)
		s.ObjectCountHard = derefInt64(objHard)
		s.ObjectCountUsed = libquota.UsedFromStored(objUsed, sem)
		s.UsedSemantics = sem
		s.UsedInput = libquota.UsedInputMaskFromInt16(inputMask)
		state.EstimatedSavingsCents = oldSavings
		out = append(out, state)
	}
	return out, rows.Err()
}

// QueryClusterQuotaCurrentStatesTx is the cluster-grain equivalent.
func QueryClusterQuotaCurrentStatesTx(
	ctx context.Context, tx pgx.Tx, orgID, clusterUUID string,
) ([]ClusterQuotaCurrentState, error) {
	rows, err := tx.Query(ctx, `
		SELECT cluster_quota_name, COALESCE(namespaces, ''),
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask, estimated_savings_cents, updated_at
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("query cluster quota current state: %w", err)
	}
	defer rows.Close()

	var out []ClusterQuotaCurrentState
	for rows.Next() {
		var state ClusterQuotaCurrentState
		s := &state.Snapshot
		var cpuReqHard, cpuLimHard, memReqHard, memLimHard *int64
		var cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
		var storageHard, storageUsed, podsHard, podsUsed, objHard, objUsed *int64
		var semantics, inputMask int16
		var oldSavings *int64
		if err := rows.Scan(
			&s.ClusterQuotaName, &s.Namespaces,
			&cpuReqHard, &cpuLimHard, &memReqHard, &memLimHard,
			&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
			&storageHard, &storageUsed, &podsHard, &podsUsed, &objHard, &objUsed,
			&semantics, &inputMask, &oldSavings, &s.LastObservedAt,
		); err != nil {
			return nil, fmt.Errorf("scan cluster quota current state: %w", err)
		}
		sem := libquota.UsedSemantics(semantics)
		s.CPURequestHardMC = derefInt64(cpuReqHard)
		s.CPULimitHardMC = derefInt64(cpuLimHard)
		s.MemoryRequestHardBytes = derefInt64(memReqHard)
		s.MemoryLimitHardBytes = derefInt64(memLimHard)
		s.CPURequestUsedMC = libquota.UsedFromStored(cpuReqUsed, sem)
		s.CPULimitUsedMC = libquota.UsedFromStored(cpuLimUsed, sem)
		s.MemoryRequestUsedBytes = libquota.UsedFromStored(memReqUsed, sem)
		s.MemoryLimitUsedBytes = libquota.UsedFromStored(memLimUsed, sem)
		s.StorageRequestHardBytes = derefInt64(storageHard)
		s.StorageRequestUsedBytes = libquota.UsedFromStored(storageUsed, sem)
		s.PodsHard = derefInt64(podsHard)
		s.PodsUsed = libquota.UsedFromStored(podsUsed, sem)
		s.ObjectCountHard = derefInt64(objHard)
		s.ObjectCountUsed = libquota.UsedFromStored(objUsed, sem)
		s.UsedSemantics = sem
		s.UsedInput = libquota.UsedInputMaskFromInt16(inputMask)
		state.EstimatedSavingsCents = oldSavings
		out = append(out, state)
	}
	return out, rows.Err()
}

func inferredNamespaceApplicability(s NamespaceQuotaSnapshot) libquota.UsedInputMask {
	mask := s.UsedInput
	for _, item := range []struct {
		bit  libquota.UsedInputMask
		hard int64
		used libquota.UsedValue
	}{
		{libquota.UsedInputCPURequest, s.CPURequestHardMC, s.CPURequestUsedMC},
		{libquota.UsedInputCPULimit, s.CPULimitHardMC, s.CPULimitUsedMC},
		{libquota.UsedInputMemoryRequest, s.MemoryRequestHardBytes, s.MemoryRequestUsedBytes},
		{libquota.UsedInputMemoryLimit, s.MemoryLimitHardBytes, s.MemoryLimitUsedBytes},
		{libquota.UsedInputStorageRequest, s.StorageRequestHardBytes, s.StorageRequestUsedBytes},
		{libquota.UsedInputPods, s.PodsHard, s.PodsUsed},
		{libquota.UsedInputObjectCount, s.ObjectCountHard, s.ObjectCountUsed},
	} {
		if item.hard > 0 || item.used.Known {
			mask = mask.With(item.bit)
		}
	}
	return mask
}

func inferredClusterApplicability(s ClusterQuotaSnapshot) libquota.UsedInputMask {
	mask := s.UsedInput
	for _, item := range []struct {
		bit  libquota.UsedInputMask
		hard int64
		used libquota.UsedValue
	}{
		{libquota.UsedInputCPURequest, s.CPURequestHardMC, s.CPURequestUsedMC},
		{libquota.UsedInputCPULimit, s.CPULimitHardMC, s.CPULimitUsedMC},
		{libquota.UsedInputMemoryRequest, s.MemoryRequestHardBytes, s.MemoryRequestUsedBytes},
		{libquota.UsedInputMemoryLimit, s.MemoryLimitHardBytes, s.MemoryLimitUsedBytes},
		{libquota.UsedInputStorageRequest, s.StorageRequestHardBytes, s.StorageRequestUsedBytes},
		{libquota.UsedInputPods, s.PodsHard, s.PodsUsed},
		{libquota.UsedInputObjectCount, s.ObjectCountHard, s.ObjectCountUsed},
	} {
		if item.hard > 0 || item.used.Known {
			mask = mask.With(item.bit)
		}
	}
	return mask
}

func clearNamespaceUsed(s *NamespaceQuotaSnapshot) {
	s.CPURequestUsedMC = libquota.UnknownUsed()
	s.CPULimitUsedMC = libquota.UnknownUsed()
	s.MemoryRequestUsedBytes = libquota.UnknownUsed()
	s.MemoryLimitUsedBytes = libquota.UnknownUsed()
	s.StorageRequestUsedBytes = libquota.UnknownUsed()
	s.PodsUsed = libquota.UnknownUsed()
	s.ObjectCountUsed = libquota.UnknownUsed()
}

func clearClusterUsed(s *ClusterQuotaSnapshot) {
	s.CPURequestUsedMC = libquota.UnknownUsed()
	s.CPULimitUsedMC = libquota.UnknownUsed()
	s.MemoryRequestUsedBytes = libquota.UnknownUsed()
	s.MemoryLimitUsedBytes = libquota.UnknownUsed()
	s.StorageRequestUsedBytes = libquota.UnknownUsed()
	s.PodsUsed = libquota.UnknownUsed()
	s.ObjectCountUsed = libquota.UnknownUsed()
}

func clearNamespaceApplicability(s *NamespaceQuotaSnapshot) {
	s.CPURequestHardMC = 0
	s.CPULimitHardMC = 0
	s.MemoryRequestHardBytes = 0
	s.MemoryLimitHardBytes = 0
	s.StorageRequestHardBytes = 0
	s.PodsHard = 0
	s.ObjectCountHard = 0
	s.UsedInput = 0
}

func clearClusterApplicability(s *ClusterQuotaSnapshot) {
	s.CPURequestHardMC = 0
	s.CPULimitHardMC = 0
	s.MemoryRequestHardBytes = 0
	s.MemoryLimitHardBytes = 0
	s.StorageRequestHardBytes = 0
	s.PodsHard = 0
	s.ObjectCountHard = 0
	s.UsedInput = 0
}

func syntheticNamespaceRepair(orgID, clusterUUID string, snapshot NamespaceQuotaSnapshot, cfg QuotaRecConfig) QuotaRec {
	clearNamespaceUsed(&snapshot)
	snapshot.UsedSemantics = libquota.UsedSemanticsPresenceV1
	return QuotaRec{
		OrgID:                    orgID,
		ClusterUUID:              clusterUUID,
		Namespace:                snapshot.Namespace,
		QuotaName:                snapshot.QuotaName,
		Snapshot:                 snapshot,
		HeadroomBP:               cfg.HeadroomBasisPoints,
		Currency:                 cfg.Currency,
		RecommendationType:       QuotaRecTypeUnknown,
		RiskLevel:                QuotaRiskUnknown,
		NotificationCodes:        []int16{},
		PublicRecommendationType: QuotaRecTypeUnknown,
		Expl:                     types.QuotaExplanationFactors{RecommendationReason: QuotaReasonUsedUnknown},
	}
}

func syntheticClusterRepair(orgID, clusterUUID string, snapshot ClusterQuotaSnapshot) ClusterQuotaRec {
	clearClusterUsed(&snapshot)
	snapshot.UsedSemantics = libquota.UsedSemanticsPresenceV1
	return ClusterQuotaRec{
		OrgID:                    orgID,
		ClusterUUID:              clusterUUID,
		ClusterQuotaName:         snapshot.ClusterQuotaName,
		Namespaces:               snapshot.Namespaces,
		Snapshot:                 snapshot,
		RecommendationType:       QuotaRecTypeUnknown,
		RiskLevel:                QuotaRiskUnknown,
		NotificationCodes:        []int16{},
		PublicRecommendationType: QuotaRecTypeUnknown,
		Expl:                     types.ClusterQuotaExplanationFactors{RecommendationReason: QuotaReasonUsedUnknown},
	}
}

// RepairNamespaceQuotaMissingAuthority preserves identity, hard limits, and
// inferred applicability from a current key whose latest authoritative digest
// disappeared. Used observations are no longer authoritative and become
// unknown; no new row is ever created for an absent current key.
func RepairNamespaceQuotaMissingAuthority(
	orgID, clusterUUID string, current NamespaceQuotaCurrentState, cfg QuotaRecConfig,
) QuotaRec {
	snapshot := current.Snapshot
	snapshot.UsedInput = inferredNamespaceApplicability(snapshot)
	return syntheticNamespaceRepair(orgID, clusterUUID, snapshot, cfg)
}

// RepairClusterQuotaMissingAuthority is the cluster-grain equivalent.
func RepairClusterQuotaMissingAuthority(
	orgID, clusterUUID string, current ClusterQuotaCurrentState, _ QuotaRecConfig,
) ClusterQuotaRec {
	snapshot := current.Snapshot
	snapshot.UsedInput = inferredClusterApplicability(snapshot)
	return syntheticClusterRepair(orgID, clusterUUID, snapshot)
}

// RepairNamespaceQuotaNoHard applies a newer authoritative all-hard-NULL
// digest. Hard, used, applicability, and derived claim state are all cleared.
func RepairNamespaceQuotaNoHard(
	orgID, clusterUUID string, latest NamespaceQuotaSnapshot, cfg QuotaRecConfig,
) QuotaRec {
	snapshot := latest
	clearNamespaceApplicability(&snapshot)
	return syntheticNamespaceRepair(orgID, clusterUUID, snapshot, cfg)
}

// RepairClusterQuotaNoHard is the cluster-grain equivalent.
func RepairClusterQuotaNoHard(
	orgID, clusterUUID string, latest ClusterQuotaSnapshot, _ QuotaRecConfig,
) ClusterQuotaRec {
	snapshot := latest
	clearClusterApplicability(&snapshot)
	return syntheticClusterRepair(orgID, clusterUUID, snapshot)
}
