package pgrec

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// withQuotaWriteTx is the only recommendation-write transaction boundary.
// One exported write call attests once, writes all rows through the same
// transaction, and commits; there is no pool.Exec fallback or per-row
// attestation.
func withQuotaWriteTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin quota recommendation tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit quota recommendation tx: %w", err)
	}
	return nil
}

type quotaUpsert struct {
	sql  string
	args pgx.NamedArgs
}

var quotaRecommendationChangeColumns = []string{
	"cpu_request_hard_millicores", "cpu_limit_hard_millicores",
	"memory_request_hard_bytes", "memory_limit_hard_bytes",
	"cpu_request_used_millicores", "cpu_limit_used_millicores",
	"memory_request_used_bytes", "memory_limit_used_bytes",
	"storage_request_hard_bytes", "storage_request_used_bytes",
	"storage_request_recommended_bytes",
	"pods_hard", "pods_used", "pods_recommended",
	"cpu_request_recommended_millicores", "cpu_limit_recommended_millicores",
	"memory_request_recommended_bytes", "memory_limit_recommended_bytes",
	"headroom_basis_points",
	"cpu_request_utilization_bp", "cpu_limit_utilization_bp",
	"memory_request_utilization_bp", "memory_limit_utilization_bp",
	"utilization_storage_request_bp", "utilization_pods_bp",
	"cpu_freed_millicores", "memory_freed_bytes",
	"storage_freed_bytes", "pods_freed",
	"estimated_savings_cents", "currency",
	"recommendation_type", "risk_level", "notification_codes",
	"quota_id", "last_observed_at",
	"used_semantics", "used_input_mask",
	"object_count_hard", "object_count_used", "capacity_complete",
	"expl_headroom_bp", "expl_container_cpu_sum_mc", "expl_container_mem_sum_bytes",
	"expl_signal_c_cpu_used_mc", "expl_max_utilization_bp",
	"expl_risk_level", "expl_recommendation_reason",
}

var clusterQuotaRecommendationChangeColumns = []string{
	"namespaces", "recommendation_type", "risk_level",
	"cpu_request_hard", "cpu_request_used", "cpu_request_recommended",
	"cpu_limit_hard", "cpu_limit_used", "cpu_limit_recommended",
	"memory_request_hard", "memory_request_used", "memory_request_recommended",
	"memory_limit_hard", "memory_limit_used", "memory_limit_recommended",
	"storage_request_hard", "storage_request_used", "storage_request_recommended",
	"pods_hard", "pods_used", "pods_recommended",
	"utilization_cpu_request_percent", "utilization_memory_request_percent",
	"utilization_storage_request_percent", "utilization_pods_percent",
	"savings_cpu_millicores_freed", "savings_memory_bytes_freed",
	"savings_storage_bytes_freed", "savings_pods_freed",
	"estimated_savings_cents", "notification_codes",
	"used_semantics", "used_input_mask",
	"object_count_hard", "object_count_used", "capacity_complete",
	"expl_headroom_bp", "expl_ns_quota_cpu_sum_mc", "expl_ns_quota_mem_sum_bytes",
	"expl_base_cpu_mc", "expl_max_utilization_bp", "expl_recommendation_reason",
}

func changedPredicate(table string, columns []string) string {
	parts := make([]string, 0, len(columns))
	for _, column := range columns {
		parts = append(parts, table+"."+column+" IS DISTINCT FROM EXCLUDED."+column)
	}
	return strings.Join(parts, " OR ")
}

var quotaRecommendationUpsertSQL = `
	INSERT INTO quota_recommendation_sets (
		org_id, cluster_uuid, namespace, quota_name,
		cpu_request_hard_millicores, cpu_limit_hard_millicores,
		memory_request_hard_bytes, memory_limit_hard_bytes,
		cpu_request_used_millicores, cpu_limit_used_millicores,
		memory_request_used_bytes, memory_limit_used_bytes,
		storage_request_hard_bytes, storage_request_used_bytes,
		storage_request_recommended_bytes,
		pods_hard, pods_used, pods_recommended,
		cpu_request_recommended_millicores, cpu_limit_recommended_millicores,
		memory_request_recommended_bytes, memory_limit_recommended_bytes,
		headroom_basis_points,
		cpu_request_utilization_bp, cpu_limit_utilization_bp,
		memory_request_utilization_bp, memory_limit_utilization_bp,
		utilization_storage_request_bp, utilization_pods_bp,
		cpu_freed_millicores, memory_freed_bytes,
		storage_freed_bytes, pods_freed,
		estimated_savings_cents, currency,
		recommendation_type, risk_level, notification_codes,
		quota_id, last_observed_at, used_semantics, used_input_mask,
		object_count_hard, object_count_used, capacity_complete,
		updated_at,` + types.QuotaExplSQLColumns + `
	) VALUES (
		@org_id, CAST(@cluster_uuid AS uuid), @namespace, @quota_name,
		@cpu_request_hard, @cpu_limit_hard,
		@memory_request_hard, @memory_limit_hard,
		@cpu_request_used, @cpu_limit_used,
		@memory_request_used, @memory_limit_used,
		@storage_request_hard, @storage_request_used,
		@storage_request_recommended,
		@pods_hard, @pods_used, @pods_recommended,
		@cpu_request_recommended, @cpu_limit_recommended,
		@memory_request_recommended, @memory_limit_recommended,
		@headroom_bp,
		@cpu_request_utilization_bp, @cpu_limit_utilization_bp,
		@memory_request_utilization_bp, @memory_limit_utilization_bp,
		@storage_utilization_bp, @pods_utilization_bp,
		@cpu_freed, @memory_freed, @storage_freed, @pods_freed,
		@estimated_savings_cents, @currency,
		@recommendation_type, @risk_level, @notification_codes,
		@quota_id, @last_observed_at, @used_semantics, @used_input_mask,
		@object_count_hard, @object_count_used, @capacity_complete,
		NOW(),` + types.QuotaExplNamedPlaceholders + `
	)`

// quotaRecommendationUpsert builds the one shared per-row namespace statement.
// Task 8 reconciliation uses this same builder; neither path may hand-copy the
// marker/mask/final-utilization SQL.
func quotaRecommendationUpsert(r quota.QuotaRec) quotaUpsert {
	s := r.Snapshot
	args := pgx.NamedArgs{
		"org_id":                        r.OrgID,
		"cluster_uuid":                  r.ClusterUUID,
		"namespace":                     r.Namespace,
		"quota_name":                    r.QuotaName,
		"cpu_request_hard":              nullableInt64(s.CPURequestHardMC),
		"cpu_limit_hard":                nullableInt64(s.CPULimitHardMC),
		"memory_request_hard":           nullableInt64(s.MemoryRequestHardBytes),
		"memory_limit_hard":             nullableInt64(s.MemoryLimitHardBytes),
		"cpu_request_used":              s.CPURequestUsedMC.Ptr(),
		"cpu_limit_used":                s.CPULimitUsedMC.Ptr(),
		"memory_request_used":           s.MemoryRequestUsedBytes.Ptr(),
		"memory_limit_used":             s.MemoryLimitUsedBytes.Ptr(),
		"storage_request_hard":          nullableInt64(s.StorageRequestHardBytes),
		"storage_request_used":          s.StorageRequestUsedBytes.Ptr(),
		"storage_request_recommended":   nullableInt64(r.Recommended.StorageRequestBytes),
		"pods_hard":                     nullableInt64(s.PodsHard),
		"pods_used":                     s.PodsUsed.Ptr(),
		"pods_recommended":              nullableInt64(r.Recommended.Pods),
		"cpu_request_recommended":       nullableInt64(r.Recommended.CPURequestMillicores),
		"cpu_limit_recommended":         nullableInt64(r.Recommended.CPULimitMillicores),
		"memory_request_recommended":    nullableInt64(r.Recommended.MemoryRequestBytes),
		"memory_limit_recommended":      nullableInt64(r.Recommended.MemoryLimitBytes),
		"headroom_bp":                   r.HeadroomBP,
		"cpu_request_utilization_bp":    r.Utilization.CPURequestBP,
		"cpu_limit_utilization_bp":      r.Utilization.CPULimitBP,
		"memory_request_utilization_bp": r.Utilization.MemoryRequestBP,
		"memory_limit_utilization_bp":   r.Utilization.MemoryLimitBP,
		"storage_utilization_bp":        r.Utilization.StorageRequestBP,
		"pods_utilization_bp":           r.Utilization.PodsBP,
		"cpu_freed":                     nullableInt64(r.CapacityFreed.CPUMillicores),
		"memory_freed":                  nullableInt64(r.CapacityFreed.MemoryBytes),
		"storage_freed":                 nullableInt64(r.CapacityFreed.StorageBytes),
		"pods_freed":                    nullableInt64(r.CapacityFreed.PodsFreed),
		"estimated_savings_cents":       r.PricedSavingsCents(),
		"currency":                      r.Currency,
		"recommendation_type":           r.RecommendationType,
		"risk_level":                    r.RiskLevel,
		"notification_codes":            r.NotificationCodes,
		"quota_id":                      NativeQuotaID(r.ClusterUUID, r.Namespace, r.QuotaName),
		"last_observed_at":              s.LastObservedAt,
		"used_semantics":                int16(quota.UsedSemanticsPresenceV1),
		"used_input_mask":               r.Snapshot.UsedInput.Int16(),
		"object_count_hard":             nullableInt64(s.ObjectCountHard),
		"object_count_used":             s.ObjectCountUsed.Ptr(),
		"capacity_complete":             r.CapacityComplete,
	}
	for key, value := range types.QuotaExplNamedArgs(r.Expl) {
		args[key] = value
	}
	return quotaUpsert{sql: quotaRecommendationUpsertSQL, args: args}
}

var clusterQuotaRecommendationUpsertSQL = `
	INSERT INTO cluster_quota_recommendation_sets (
		org_id, cluster_uuid, cluster_quota_name, namespaces,
		recommendation_type, risk_level,
		cpu_request_hard, cpu_request_used, cpu_request_recommended,
		cpu_limit_hard, cpu_limit_used, cpu_limit_recommended,
		memory_request_hard, memory_request_used, memory_request_recommended,
		memory_limit_hard, memory_limit_used, memory_limit_recommended,
		storage_request_hard, storage_request_used, storage_request_recommended,
		pods_hard, pods_used, pods_recommended,
		utilization_cpu_request_percent, utilization_memory_request_percent,
		utilization_storage_request_percent, utilization_pods_percent,
		savings_cpu_millicores_freed, savings_memory_bytes_freed,
		savings_storage_bytes_freed, savings_pods_freed,
		estimated_savings_cents,
		notification_codes, used_semantics, used_input_mask,
		object_count_hard, object_count_used, capacity_complete,
		updated_at,` + types.ClusterQuotaExplSQLColumns + `
	) VALUES (
		@org_id, CAST(@cluster_uuid AS uuid), @cluster_quota_name, @namespaces,
		@recommendation_type, @risk_level,
		@cpu_request_hard, @cpu_request_used, @cpu_request_recommended,
		@cpu_limit_hard, @cpu_limit_used, @cpu_limit_recommended,
		@memory_request_hard, @memory_request_used, @memory_request_recommended,
		@memory_limit_hard, @memory_limit_used, @memory_limit_recommended,
		@storage_request_hard, @storage_request_used, @storage_request_recommended,
		@pods_hard, @pods_used, @pods_recommended,
		@utilization_cpu_request_percent, @utilization_memory_request_percent,
		@utilization_storage_request_percent, @utilization_pods_percent,
		@savings_cpu_millicores_freed, @savings_memory_bytes_freed,
		@savings_storage_bytes_freed, @savings_pods_freed,
		@estimated_savings_cents,
		@notification_codes, @used_semantics, @used_input_mask,
		@object_count_hard, @object_count_used, @capacity_complete,
		NOW(),` + types.ClusterQuotaExplNamedPlaceholders + `
	)`

func clusterQuotaRecommendationUpsert(r quota.ClusterQuotaRec) quotaUpsert {
	s := r.Snapshot
	args := pgx.NamedArgs{
		"org_id":                              r.OrgID,
		"cluster_uuid":                        r.ClusterUUID,
		"cluster_quota_name":                  r.ClusterQuotaName,
		"namespaces":                          nullableString(r.Namespaces),
		"recommendation_type":                 r.RecommendationType,
		"risk_level":                          r.RiskLevel,
		"cpu_request_hard":                    nullableInt64(s.CPURequestHardMC),
		"cpu_request_used":                    s.CPURequestUsedMC.Ptr(),
		"cpu_request_recommended":             nullableInt64(r.Recommended.CPURequestMillicores),
		"cpu_limit_hard":                      nullableInt64(s.CPULimitHardMC),
		"cpu_limit_used":                      s.CPULimitUsedMC.Ptr(),
		"cpu_limit_recommended":               nullableInt64(r.Recommended.CPULimitMillicores),
		"memory_request_hard":                 nullableInt64(s.MemoryRequestHardBytes),
		"memory_request_used":                 s.MemoryRequestUsedBytes.Ptr(),
		"memory_request_recommended":          nullableInt64(r.Recommended.MemoryRequestBytes),
		"memory_limit_hard":                   nullableInt64(s.MemoryLimitHardBytes),
		"memory_limit_used":                   s.MemoryLimitUsedBytes.Ptr(),
		"memory_limit_recommended":            nullableInt64(r.Recommended.MemoryLimitBytes),
		"storage_request_hard":                nullableInt64(s.StorageRequestHardBytes),
		"storage_request_used":                s.StorageRequestUsedBytes.Ptr(),
		"storage_request_recommended":         nullableInt64(r.StorageRecommendedBytes),
		"pods_hard":                           nullableInt64(s.PodsHard),
		"pods_used":                           s.PodsUsed.Ptr(),
		"pods_recommended":                    nullableInt64(r.PodsRecommended),
		"utilization_cpu_request_percent":     r.UtilizationCPURequestPercent,
		"utilization_memory_request_percent":  r.UtilizationMemoryRequestPercent,
		"utilization_storage_request_percent": r.UtilizationStorageRequestPercent,
		"utilization_pods_percent":            r.UtilizationPodsPercent,
		"savings_cpu_millicores_freed":        nullableInt64(r.CapacityFreed.CPUMillicores),
		"savings_memory_bytes_freed":          nullableInt64(r.CapacityFreed.MemoryBytes),
		"savings_storage_bytes_freed":         nullableInt64(r.CapacityFreed.StorageBytes),
		"savings_pods_freed":                  nullableInt64(r.CapacityFreed.PodsFreed),
		"estimated_savings_cents":             r.PricedSavingsCents(),
		"notification_codes":                  r.NotificationCodes,
		"used_semantics":                      int16(quota.UsedSemanticsPresenceV1),
		"used_input_mask":                     r.Snapshot.UsedInput.Int16(),
		"object_count_hard":                   nullableInt64(s.ObjectCountHard),
		"object_count_used":                   s.ObjectCountUsed.Ptr(),
		"capacity_complete":                   r.CapacityComplete,
	}
	for key, value := range types.ClusterQuotaExplNamedArgs(r.Expl) {
		args[key] = value
	}
	return quotaUpsert{sql: clusterQuotaRecommendationUpsertSQL, args: args}
}

func init() {
	quotaRecommendationInsertSQL = quotaRecommendationUpsertSQL
	clusterQuotaRecommendationInsertSQL = clusterQuotaRecommendationUpsertSQL
	quotaRecommendationUpsertSQL += `
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name) DO UPDATE SET
			cpu_request_hard_millicores = EXCLUDED.cpu_request_hard_millicores,
			cpu_limit_hard_millicores = EXCLUDED.cpu_limit_hard_millicores,
			memory_request_hard_bytes = EXCLUDED.memory_request_hard_bytes,
			memory_limit_hard_bytes = EXCLUDED.memory_limit_hard_bytes,
			cpu_request_used_millicores = EXCLUDED.cpu_request_used_millicores,
			cpu_limit_used_millicores = EXCLUDED.cpu_limit_used_millicores,
			memory_request_used_bytes = EXCLUDED.memory_request_used_bytes,
			memory_limit_used_bytes = EXCLUDED.memory_limit_used_bytes,
			storage_request_hard_bytes = EXCLUDED.storage_request_hard_bytes,
			storage_request_used_bytes = EXCLUDED.storage_request_used_bytes,
			storage_request_recommended_bytes = EXCLUDED.storage_request_recommended_bytes,
			pods_hard = EXCLUDED.pods_hard,
			pods_used = EXCLUDED.pods_used,
			pods_recommended = EXCLUDED.pods_recommended,
			cpu_request_recommended_millicores = EXCLUDED.cpu_request_recommended_millicores,
			cpu_limit_recommended_millicores = EXCLUDED.cpu_limit_recommended_millicores,
			memory_request_recommended_bytes = EXCLUDED.memory_request_recommended_bytes,
			memory_limit_recommended_bytes = EXCLUDED.memory_limit_recommended_bytes,
			headroom_basis_points = EXCLUDED.headroom_basis_points,
			cpu_request_utilization_bp = EXCLUDED.cpu_request_utilization_bp,
			cpu_limit_utilization_bp = EXCLUDED.cpu_limit_utilization_bp,
			memory_request_utilization_bp = EXCLUDED.memory_request_utilization_bp,
			memory_limit_utilization_bp = EXCLUDED.memory_limit_utilization_bp,
			utilization_storage_request_bp = EXCLUDED.utilization_storage_request_bp,
			utilization_pods_bp = EXCLUDED.utilization_pods_bp,
			cpu_freed_millicores = EXCLUDED.cpu_freed_millicores,
			memory_freed_bytes = EXCLUDED.memory_freed_bytes,
			storage_freed_bytes = EXCLUDED.storage_freed_bytes,
			pods_freed = EXCLUDED.pods_freed,
			estimated_savings_cents = EXCLUDED.estimated_savings_cents,
			currency = EXCLUDED.currency,
			recommendation_type = EXCLUDED.recommendation_type,
			risk_level = EXCLUDED.risk_level,
			notification_codes = EXCLUDED.notification_codes,
			quota_id = EXCLUDED.quota_id,
			last_observed_at = EXCLUDED.last_observed_at,
			used_semantics = EXCLUDED.used_semantics,
			used_input_mask = EXCLUDED.used_input_mask,
			object_count_hard = EXCLUDED.object_count_hard,
			object_count_used = EXCLUDED.object_count_used,
			capacity_complete = EXCLUDED.capacity_complete,
			updated_at = NOW(),` + types.QuotaExplUpdateSet + `
		WHERE ` + changedPredicate("quota_recommendation_sets", quotaRecommendationChangeColumns)

	clusterQuotaRecommendationUpsertSQL += `
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name) DO UPDATE SET
			namespaces = EXCLUDED.namespaces,
			recommendation_type = EXCLUDED.recommendation_type,
			risk_level = EXCLUDED.risk_level,
			cpu_request_hard = EXCLUDED.cpu_request_hard,
			cpu_request_used = EXCLUDED.cpu_request_used,
			cpu_request_recommended = EXCLUDED.cpu_request_recommended,
			cpu_limit_hard = EXCLUDED.cpu_limit_hard,
			cpu_limit_used = EXCLUDED.cpu_limit_used,
			cpu_limit_recommended = EXCLUDED.cpu_limit_recommended,
			memory_request_hard = EXCLUDED.memory_request_hard,
			memory_request_used = EXCLUDED.memory_request_used,
			memory_request_recommended = EXCLUDED.memory_request_recommended,
			memory_limit_hard = EXCLUDED.memory_limit_hard,
			memory_limit_used = EXCLUDED.memory_limit_used,
			memory_limit_recommended = EXCLUDED.memory_limit_recommended,
			storage_request_hard = EXCLUDED.storage_request_hard,
			storage_request_used = EXCLUDED.storage_request_used,
			storage_request_recommended = EXCLUDED.storage_request_recommended,
			pods_hard = EXCLUDED.pods_hard,
			pods_used = EXCLUDED.pods_used,
			pods_recommended = EXCLUDED.pods_recommended,
			utilization_cpu_request_percent = EXCLUDED.utilization_cpu_request_percent,
			utilization_memory_request_percent = EXCLUDED.utilization_memory_request_percent,
			utilization_storage_request_percent = EXCLUDED.utilization_storage_request_percent,
			utilization_pods_percent = EXCLUDED.utilization_pods_percent,
			savings_cpu_millicores_freed = EXCLUDED.savings_cpu_millicores_freed,
			savings_memory_bytes_freed = EXCLUDED.savings_memory_bytes_freed,
			savings_storage_bytes_freed = EXCLUDED.savings_storage_bytes_freed,
			savings_pods_freed = EXCLUDED.savings_pods_freed,
			estimated_savings_cents = EXCLUDED.estimated_savings_cents,
			notification_codes = EXCLUDED.notification_codes,
			used_semantics = EXCLUDED.used_semantics,
			used_input_mask = EXCLUDED.used_input_mask,
			object_count_hard = EXCLUDED.object_count_hard,
			object_count_used = EXCLUDED.object_count_used,
			capacity_complete = EXCLUDED.capacity_complete,
			updated_at = NOW(),` + types.ClusterQuotaExplUpdateSet + `
		WHERE ` + changedPredicate("cluster_quota_recommendation_sets", clusterQuotaRecommendationChangeColumns)
}

// WriteQuotaRecommendations writes quota recommendations in one fenced
// transaction. Keys present in the transaction's current-state snapshot use
// update-only semantics; keys absent from that snapshot use plain inserts. A
// concurrent delete/insert aborts the whole call instead of resurrecting a row.
func WriteQuotaRecommendations(ctx context.Context, pool *pgxpool.Pool, recs []quota.QuotaRec) error {
	if len(recs) == 0 {
		return nil
	}
	return withQuotaWriteTx(ctx, pool, func(tx pgx.Tx) error {
		orgID, clusterUUID := recs[0].OrgID, recs[0].ClusterUUID
		existing, err := QueryNamespaceQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		if err != nil {
			return err
		}
		return WriteQuotaRecommendationsTx(ctx, tx, recs, existing, namespaceInsertableKeys(recs, existing))
	})
}

// WriteClusterQuotaRecommendations is the cluster-grain update-only/insert
// counterpart of WriteQuotaRecommendations.
func WriteClusterQuotaRecommendations(ctx context.Context, pool *pgxpool.Pool, recs []quota.ClusterQuotaRec) error {
	if len(recs) == 0 {
		return nil
	}
	return withQuotaWriteTx(ctx, pool, func(tx pgx.Tx) error {
		orgID, clusterUUID := recs[0].OrgID, recs[0].ClusterUUID
		existing, err := QueryClusterQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		if err != nil {
			return err
		}
		return WriteClusterQuotaRecommendationsTx(ctx, tx, recs, existing, clusterInsertableKeys(recs, existing))
	})
}
