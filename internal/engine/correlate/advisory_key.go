package correlate

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// advisoryVerdictForWindow returns the verdict currently stored for one
// advisory key, or "" when the key is empty.
//
// #1084: hcp_correlation_advisories is unique on
// (org_id, hc_cluster_id, window_start, management_cluster_uuid) — the key
// carries no verdict — so two rules matching the same window can only keep one
// row. Writers use this to see which verdict they would displace before they
// do, and to report a collision that the uniqueness key cannot express.
func advisoryVerdictForWindow(ctx context.Context, pool *pgxpool.Pool, orgID, hcID, mgmtCluster string, windowStart time.Time) (string, error) {
	var verdict string
	err := pool.QueryRow(ctx, `
		SELECT verdict FROM hcp_correlation_advisories
		WHERE org_id = $1 AND hc_cluster_id = $2
		  AND window_start = $3 AND management_cluster_uuid = $4`,
		orgID, hcID, windowStart.UTC(), mgmtCluster).Scan(&verdict)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return verdict, nil
}
