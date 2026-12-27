package quota

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// RecommendClusterQuotas reads cluster-quota digests and produces per-CRQ recommendations.
func RecommendClusterQuotas(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, cfg QuotaRecConfig) ([]ClusterQuotaRec, error) {
	snapshots, err := QueryLatestClusterQuotaSnapshots(ctx, pool, orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	if len(snapshots) == 0 {
		return nil, nil
	}

	nsAggs := make(map[string]NamespaceQuotaClusterAggregate)
	for _, snap := range snapshots {
		if !snap.HasHardLimits() {
			continue
		}
		roster := libquota.ParseNamespaceRoster(snap.Namespaces)
		nsAgg, err := QueryNamespaceQuotaAggregateForNamespaces(ctx, pool, orgID, clusterUUID, roster)
		if err != nil {
			return nil, err
		}
		nsAggs[snap.ClusterQuotaName] = nsAgg
	}

	return libquota.RecommendClusterQuotas(snapshots, nsAggs, orgID, clusterUUID, cfg), nil
}

// ApplyClusterQuotaSavings computes estimated monthly savings in cents.
// CPU and memory use hourly rates; storage uses storage_gb_request_per_month (or usage fallback).
// Pods have no cost-model metric — capacity_freed.pods is reported but not monetized.
// hoursPerMonth should be HoursInMonth(year, month) for the target calendar month.
func ApplyClusterQuotaSavings(recs []ClusterQuotaRec, costData *costdata.ClusterCostData, hoursPerMonth int64) {
	if costData == nil {
		return
	}
	libquota.ApplyClusterQuotaSavings(recs, quotaSavingsRates(costData), hoursPerMonth)
}

// QueryLatestClusterQuotaSnapshots returns the newest digest row per CRQ name.
func QueryLatestClusterQuotaSnapshots(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]ClusterQuotaSnapshot, error) {
	return queryLatestClusterQuotaSnapshots(ctx, pool, orgID, clusterUUID)
}

// QueryLatestClusterQuotaSnapshotsTx is the transaction-scoped variant.
func QueryLatestClusterQuotaSnapshotsTx(ctx context.Context, tx pgx.Tx, orgID, clusterUUID string) ([]ClusterQuotaSnapshot, error) {
	return queryLatestClusterQuotaSnapshots(ctx, tx, orgID, clusterUUID)
}

func queryLatestClusterQuotaSnapshots(ctx context.Context, q rowQueryer, orgID, clusterUUID string) ([]ClusterQuotaSnapshot, error) {
	query := `
		SELECT DISTINCT ON (cluster_quota_name)
			cluster_quota_name, COALESCE(namespaces, ''),
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask, report_date
		FROM daily_cluster_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		ORDER BY cluster_quota_name, report_date DESC`

	rows, err := q.Query(ctx, query, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("query cluster quota snapshots: %w", err)
	}
	defer rows.Close()

	var out []ClusterQuotaSnapshot
	for rows.Next() {
		var s ClusterQuotaSnapshot
		var reportDate time.Time
		var cpuReqHard, cpuLimHard, memReqHard, memLimHard *int64
		var cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
		var storageHard, storageUsed, podsHard, podsUsed, objHard, objUsed *int64
		var semantics, inputMask int16
		if err := rows.Scan(
			&s.ClusterQuotaName, &s.Namespaces,
			&cpuReqHard, &cpuLimHard, &memReqHard, &memLimHard,
			&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
			&storageHard, &storageUsed, &podsHard, &podsUsed, &objHard, &objUsed,
			&semantics, &inputMask, &reportDate,
		); err != nil {
			return nil, fmt.Errorf("scan cluster quota snapshot: %w", err)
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
		s.LastObservedAt = reportDate
		out = append(out, s)
	}
	return out, rows.Err()
}

// QueryNamespaceQuotaAggregateForNamespaces recomputes authoritative namespace
// recommendations for the roster and aggregates them without treating a
// partial SUM as complete. Explicit missing members clear all four resources.
func QueryNamespaceQuotaAggregateForNamespaces(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
) (NamespaceQuotaClusterAggregate, error) {
	return queryNamespaceQuotaAggregateForRoster(
		ctx, pool, orgID, clusterUUID, roster,
		QuotaContainerTerm, QuotaContainerEngine, DefaultQuotaRecConfig(),
	)
}

// WriteClusterQuotaRecommendations upserts cluster-quota recommendations.
func WriteClusterQuotaRecommendations(ctx context.Context, pool *pgxpool.Pool, recs []ClusterQuotaRec) error {
	return pgrec.WriteClusterQuotaRecommendations(ctx, pool, recs)
}
