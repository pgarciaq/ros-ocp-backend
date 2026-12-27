package engine

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// QuotaUsedReconciliationTarget is one tenant/cluster pair with authoritative
// quota state or current quota recommendation state. Current-only pairs are
// included so their keys are attested even when there is no derived row.
type QuotaUsedReconciliationTarget struct {
	OrgID       string `json:"org_id"`
	ClusterUUID string `json:"cluster_uuid"`
}

// ListQuotaUsedReconciliationTargets discovers the reconciliation population
// from all four digest/current tables. Empty filters mean all tenants and
// clusters. The sorted result is deterministic so repeated command runs and
// failure reports are comparable.
func ListQuotaUsedReconciliationTargets(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
) ([]QuotaUsedReconciliationTarget, error) {
	rows, err := pool.Query(ctx, `
		SELECT org_id, cluster_uuid::text
		FROM (
			SELECT org_id, cluster_uuid FROM daily_namespace_quota_digests
			UNION
			SELECT org_id, cluster_uuid FROM daily_cluster_quota_digests
			UNION
			SELECT org_id, cluster_uuid FROM quota_recommendation_sets
			UNION
			SELECT org_id, cluster_uuid FROM cluster_quota_recommendation_sets
		) AS quota_state
		WHERE ($1::text = '' OR org_id = $1)
		  AND ($2::text = '' OR cluster_uuid = $2::uuid)
		ORDER BY org_id, cluster_uuid`, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("list quota used reconciliation targets: %w", err)
	}
	defer rows.Close()

	targets := []QuotaUsedReconciliationTarget{}
	for rows.Next() {
		var target QuotaUsedReconciliationTarget
		if err := rows.Scan(&target.OrgID, &target.ClusterUUID); err != nil {
			return nil, fmt.Errorf("scan quota used reconciliation target: %w", err)
		}
		targets = append(targets, target)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate quota used reconciliation targets: %w", err)
	}
	return targets, nil
}
