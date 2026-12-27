package pgrec

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// ErrQuotaCurrentConflict marks a snapshot-existing current key that was
// concurrently deleted, a snapshot-absent key that was concurrently inserted,
// or a key present in an earlier logical-run snapshot but absent now. Callers
// must abort the whole write transaction; retrying from a fresh snapshot is
// only safe with the carried existing-key set.
var ErrQuotaCurrentConflict = errors.New("quota current recommendation key conflict")

type quotaQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// QueryNamespaceQuotaRecommendationKeys reads the current key set for one
// tenant/cluster. The caller chooses pool or transaction so normal runs and
// reconciliation can share the same snapshot as their writes.
func QueryNamespaceQuotaRecommendationKeys(
	ctx context.Context, q quotaQueryer, orgID, clusterUUID string,
) (map[NamespaceQuotaRecommendationKey]struct{}, error) {
	rows, err := q.Query(ctx, `
		SELECT namespace, quota_name
		FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("query namespace quota current keys: %w", err)
	}
	defer rows.Close()
	out := make(map[NamespaceQuotaRecommendationKey]struct{})
	for rows.Next() {
		var key NamespaceQuotaRecommendationKey
		key.OrgID, key.ClusterUUID = orgID, clusterUUID
		if err := rows.Scan(&key.Namespace, &key.QuotaName); err != nil {
			return nil, fmt.Errorf("scan namespace quota current key: %w", err)
		}
		out[key] = struct{}{}
	}
	return out, rows.Err()
}

// QueryClusterQuotaRecommendationKeys is the cluster-grain equivalent.
func QueryClusterQuotaRecommendationKeys(
	ctx context.Context, q quotaQueryer, orgID, clusterUUID string,
) (map[ClusterQuotaRecommendationKey]struct{}, error) {
	rows, err := q.Query(ctx, `
		SELECT cluster_quota_name
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("query cluster quota current keys: %w", err)
	}
	defer rows.Close()
	out := make(map[ClusterQuotaRecommendationKey]struct{})
	for rows.Next() {
		var key ClusterQuotaRecommendationKey
		key.OrgID, key.ClusterUUID = orgID, clusterUUID
		if err := rows.Scan(&key.ClusterQuotaName); err != nil {
			return nil, fmt.Errorf("scan cluster quota current key: %w", err)
		}
		out[key] = struct{}{}
	}
	return out, rows.Err()
}

var quotaRecommendationUpdateAssignments = []string{
	"cpu_request_hard_millicores = @cpu_request_hard",
	"cpu_limit_hard_millicores = @cpu_limit_hard",
	"memory_request_hard_bytes = @memory_request_hard",
	"memory_limit_hard_bytes = @memory_limit_hard",
	"cpu_request_used_millicores = @cpu_request_used",
	"cpu_limit_used_millicores = @cpu_limit_used",
	"memory_request_used_bytes = @memory_request_used",
	"memory_limit_used_bytes = @memory_limit_used",
	"storage_request_hard_bytes = @storage_request_hard",
	"storage_request_used_bytes = @storage_request_used",
	"storage_request_recommended_bytes = @storage_request_recommended",
	"pods_hard = @pods_hard",
	"pods_used = @pods_used",
	"pods_recommended = @pods_recommended",
	"cpu_request_recommended_millicores = @cpu_request_recommended",
	"cpu_limit_recommended_millicores = @cpu_limit_recommended",
	"memory_request_recommended_bytes = @memory_request_recommended",
	"memory_limit_recommended_bytes = @memory_limit_recommended",
	"headroom_basis_points = @headroom_bp",
	"cpu_request_utilization_bp = @cpu_request_utilization_bp",
	"cpu_limit_utilization_bp = @cpu_limit_utilization_bp",
	"memory_request_utilization_bp = @memory_request_utilization_bp",
	"memory_limit_utilization_bp = @memory_limit_utilization_bp",
	"utilization_storage_request_bp = @storage_utilization_bp",
	"utilization_pods_bp = @pods_utilization_bp",
	"cpu_freed_millicores = @cpu_freed",
	"memory_freed_bytes = @memory_freed",
	"storage_freed_bytes = @storage_freed",
	"pods_freed = @pods_freed",
	"estimated_savings_cents = @estimated_savings_cents",
	"currency = @currency",
	"recommendation_type = @recommendation_type",
	"risk_level = @risk_level",
	"notification_codes = @notification_codes",
	"quota_id = @quota_id",
	"last_observed_at = @last_observed_at",
	"used_semantics = @used_semantics",
	"used_input_mask = @used_input_mask",
	"object_count_hard = @object_count_hard",
	"object_count_used = @object_count_used",
	"capacity_complete = @capacity_complete",
	"expl_headroom_bp = @expl_headroom_bp",
	"expl_container_cpu_sum_mc = @expl_container_cpu_sum_mc",
	"expl_container_mem_sum_bytes = @expl_container_mem_sum_bytes",
	"expl_signal_c_cpu_used_mc = @expl_signal_c_cpu_used_mc",
	"expl_max_utilization_bp = @expl_max_utilization_bp",
	"expl_risk_level = @expl_risk_level",
	"expl_recommendation_reason = @expl_recommendation_reason",
	"updated_at = NOW()",
}

var clusterQuotaRecommendationUpdateAssignments = []string{
	"namespaces = @namespaces",
	"recommendation_type = @recommendation_type",
	"risk_level = @risk_level",
	"cpu_request_hard = @cpu_request_hard",
	"cpu_request_used = @cpu_request_used",
	"cpu_request_recommended = @cpu_request_recommended",
	"cpu_limit_hard = @cpu_limit_hard",
	"cpu_limit_used = @cpu_limit_used",
	"cpu_limit_recommended = @cpu_limit_recommended",
	"memory_request_hard = @memory_request_hard",
	"memory_request_used = @memory_request_used",
	"memory_request_recommended = @memory_request_recommended",
	"memory_limit_hard = @memory_limit_hard",
	"memory_limit_used = @memory_limit_used",
	"memory_limit_recommended = @memory_limit_recommended",
	"storage_request_hard = @storage_request_hard",
	"storage_request_used = @storage_request_used",
	"storage_request_recommended = @storage_request_recommended",
	"pods_hard = @pods_hard",
	"pods_used = @pods_used",
	"pods_recommended = @pods_recommended",
	"utilization_cpu_request_percent = @utilization_cpu_request_percent",
	"utilization_memory_request_percent = @utilization_memory_request_percent",
	"utilization_storage_request_percent = @utilization_storage_request_percent",
	"utilization_pods_percent = @utilization_pods_percent",
	"savings_cpu_millicores_freed = @savings_cpu_millicores_freed",
	"savings_memory_bytes_freed = @savings_memory_bytes_freed",
	"savings_storage_bytes_freed = @savings_storage_bytes_freed",
	"savings_pods_freed = @savings_pods_freed",
	"estimated_savings_cents = @estimated_savings_cents",
	"notification_codes = @notification_codes",
	"used_semantics = @used_semantics",
	"used_input_mask = @used_input_mask",
	"object_count_hard = @object_count_hard",
	"object_count_used = @object_count_used",
	"capacity_complete = @capacity_complete",
	"expl_headroom_bp = @expl_headroom_bp",
	"expl_ns_quota_cpu_sum_mc = @expl_ns_quota_cpu_sum_mc",
	"expl_ns_quota_mem_sum_bytes = @expl_ns_quota_mem_sum_bytes",
	"expl_base_cpu_mc = @expl_base_cpu_mc",
	"expl_max_utilization_bp = @expl_max_utilization_bp",
	"expl_recommendation_reason = @expl_recommendation_reason",
	"updated_at = NOW()",
}

func updateSQL(table string, assignments []string, where string) string {
	return `UPDATE ` + table + ` SET ` + strings.Join(assignments, ", ") + ` WHERE ` + where
}

var quotaRecommendationUpdateSQL = updateSQL(
	"quota_recommendation_sets",
	quotaRecommendationUpdateAssignments,
	"org_id = @org_id AND cluster_uuid = CAST(@cluster_uuid AS uuid) AND namespace = @namespace AND quota_name = @quota_name",
)

var clusterQuotaRecommendationUpdateSQL = updateSQL(
	"cluster_quota_recommendation_sets",
	clusterQuotaRecommendationUpdateAssignments,
	"org_id = @org_id AND cluster_uuid = CAST(@cluster_uuid AS uuid) AND cluster_quota_name = @cluster_quota_name",
)

// quotaRecommendationInsertSQL is captured before init appends the upsert
// conflict clause. Snapshot-absent keys use a plain INSERT so a concurrent
// inserter produces a unique violation instead of an upsert resurrection.
var quotaRecommendationInsertSQL string
var clusterQuotaRecommendationInsertSQL string

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isSerializationFailure(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40001"
}

// WriteQuotaRecommendationsTx writes the supplied namespace recommendations
// with update-only semantics for snapshot-existing keys and plain inserts for
// snapshot-absent keys. existing is the current transaction's key set;
// insertable contains only keys absent from every snapshot used by the logical
// run. A zero-row update, a unique violation, or a key outside both sets is a
// whole-transaction conflict.
func WriteQuotaRecommendationsTx(
	ctx context.Context,
	tx pgx.Tx,
	recs []quota.QuotaRec,
	existing map[NamespaceQuotaRecommendationKey]struct{},
	insertable map[NamespaceQuotaRecommendationKey]struct{},
) error {
	seen := make(map[NamespaceQuotaRecommendationKey]struct{}, len(recs))
	for _, rec := range recs {
		key := namespaceKeyForRec(rec)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate namespace recommendation key %s/%s/%s/%s",
				key.OrgID, key.ClusterUUID, key.Namespace, key.QuotaName)
		}
		seen[key] = struct{}{}

		upsert := quotaRecommendationUpsert(rec)
		if _, ok := existing[key]; ok {
			tag, err := tx.Exec(ctx, quotaRecommendationUpdateSQL, upsert.args)
			if err != nil {
				if isSerializationFailure(err) {
					return fmt.Errorf("%w: update namespace %s/%s: %v", ErrQuotaCurrentConflict, rec.Namespace, rec.QuotaName, err)
				}
				return fmt.Errorf("update quota recommendation %s/%s: %w", rec.Namespace, rec.QuotaName, err)
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("%w: namespace %s/%s disappeared after snapshot",
					ErrQuotaCurrentConflict, rec.Namespace, rec.QuotaName)
			}
			continue
		}
		if _, ok := insertable[key]; !ok {
			return fmt.Errorf("%w: namespace %s/%s existed in an earlier snapshot",
				ErrQuotaCurrentConflict, rec.Namespace, rec.QuotaName)
		}
		if _, err := tx.Exec(ctx, quotaRecommendationInsertSQL, upsert.args); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: namespace %s/%s was concurrently inserted",
					ErrQuotaCurrentConflict, rec.Namespace, rec.QuotaName)
			}
			if isSerializationFailure(err) {
				return fmt.Errorf("%w: insert namespace %s/%s: %v", ErrQuotaCurrentConflict, rec.Namespace, rec.QuotaName, err)
			}
			return fmt.Errorf("insert quota recommendation %s/%s: %w", rec.Namespace, rec.QuotaName, err)
		}
	}
	return nil
}

// WriteClusterQuotaRecommendationsTx is the cluster-grain equivalent.
func WriteClusterQuotaRecommendationsTx(
	ctx context.Context,
	tx pgx.Tx,
	recs []quota.ClusterQuotaRec,
	existing map[ClusterQuotaRecommendationKey]struct{},
	insertable map[ClusterQuotaRecommendationKey]struct{},
) error {
	seen := make(map[ClusterQuotaRecommendationKey]struct{}, len(recs))
	for _, rec := range recs {
		key := clusterKeyForRec(rec)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate cluster recommendation key %s/%s/%s",
				key.OrgID, key.ClusterUUID, key.ClusterQuotaName)
		}
		seen[key] = struct{}{}

		upsert := clusterQuotaRecommendationUpsert(rec)
		if _, ok := existing[key]; ok {
			tag, err := tx.Exec(ctx, clusterQuotaRecommendationUpdateSQL, upsert.args)
			if err != nil {
				if isSerializationFailure(err) {
					return fmt.Errorf("%w: update cluster quota %s: %v", ErrQuotaCurrentConflict, rec.ClusterQuotaName, err)
				}
				return fmt.Errorf("update cluster quota recommendation %s: %w", rec.ClusterQuotaName, err)
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("%w: cluster quota %s disappeared after snapshot",
					ErrQuotaCurrentConflict, rec.ClusterQuotaName)
			}
			continue
		}
		if _, ok := insertable[key]; !ok {
			return fmt.Errorf("%w: cluster quota %s existed in an earlier snapshot",
				ErrQuotaCurrentConflict, rec.ClusterQuotaName)
		}
		if _, err := tx.Exec(ctx, clusterQuotaRecommendationInsertSQL, upsert.args); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: cluster quota %s was concurrently inserted",
					ErrQuotaCurrentConflict, rec.ClusterQuotaName)
			}
			if isSerializationFailure(err) {
				return fmt.Errorf("%w: insert cluster quota %s: %v", ErrQuotaCurrentConflict, rec.ClusterQuotaName, err)
			}
			return fmt.Errorf("insert cluster quota recommendation %s: %w", rec.ClusterQuotaName, err)
		}
	}
	return nil
}
func namespaceInsertableKeys(
	recs []quota.QuotaRec, existing map[NamespaceQuotaRecommendationKey]struct{},
) map[NamespaceQuotaRecommendationKey]struct{} {
	out := make(map[NamespaceQuotaRecommendationKey]struct{}, len(recs))
	for _, rec := range recs {
		key := namespaceKeyForRec(rec)
		if _, ok := existing[key]; !ok {
			out[key] = struct{}{}
		}
	}
	return out
}

func clusterInsertableKeys(
	recs []quota.ClusterQuotaRec, existing map[ClusterQuotaRecommendationKey]struct{},
) map[ClusterQuotaRecommendationKey]struct{} {
	out := make(map[ClusterQuotaRecommendationKey]struct{}, len(recs))
	for _, rec := range recs {
		key := clusterKeyForRec(rec)
		if _, ok := existing[key]; !ok {
			out[key] = struct{}{}
		}
	}
	return out
}
