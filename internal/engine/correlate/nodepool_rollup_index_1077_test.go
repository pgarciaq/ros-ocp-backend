package correlate

// #1077 leg 2: 000209's primary key orders (org_id, cluster_uuid,
// hc_cluster_id, ...), so the evaluators' (org_id, hc_cluster_id, window)
// predicate could use org_id only — every org row inside the pruned
// partitions, scanned once per HC per evaluation cycle. The contract is
// structural, not timing: EXPLAIN must show hc_cluster_id inside an Index
// Cond, which is impossible with the primary key alone (cluster_uuid sits
// between org_id and hc_cluster_id).

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func explainRollupQuery(t *testing.T, pool *pgxpool.Pool, query string, args ...any) string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	var sb strings.Builder
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		sb.WriteString(line)
		sb.WriteString("\n")
	}
	require.NoError(t, rows.Err())
	return sb.String()
}

func TestNodePoolRollupReadIndex_ServesEvaluatorPredicates(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-nodepool-1077"
	hcID := "hc-nodepool-1077"
	otherOrg := "org-nodepool-1077-other"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_nodepool_rollups WHERE org_id IN ($1, $2)`, orgID, otherOrg)
	})

	// Current month so 000209's partitions exist; a second org makes the
	// org predicate selective enough for the planner to prefer an index.
	monthStart := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, ingestion.EnsureNodepoolPartitionsForMonth(ctx, pool, monthStart))

	const (
		pools    = 5
		hours    = 24
		hcs      = 40
		otherHCS = 400
	)
	insert := func(org, hc, poolName string, ws time.Time) {
		_, err := pool.Exec(ctx, `
			INSERT INTO hosted_nodepool_rollups (
				window_start, window_end, org_id, cluster_uuid, hc_cluster_id,
				pool_name, spec_replicas, status_replicas, autoscaling,
				collected_at, source
			) VALUES ($1,$2,$3,$4,$5,$6,2,2,'',$2,'hypershift')
			ON CONFLICT DO NOTHING`,
			ws.UTC(), ws.Add(time.Hour).UTC(), org, testutil.TestClusterUUID, hc, poolName)
		require.NoError(t, err)
	}
	for hc := 0; hc < hcs; hc++ {
		for p := 0; p < pools; p++ {
			for h := 0; h < hours; h++ {
				insert(orgID, fmt.Sprintf("hc-%03d", hc), fmt.Sprintf("pool-%d", p), monthStart.Add(time.Duration(h)*time.Hour))
			}
		}
	}
	for hc := 0; hc < otherHCS; hc++ {
		insert(otherOrg, fmt.Sprintf("other-%03d", hc), "pool-0", monthStart)
	}
	var seeded int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hosted_nodepool_rollups WHERE org_id = $1`, orgID).Scan(&seeded))
	require.Equal(t, hcs*pools*hours, seeded, "fixture rows must land in the queried partition")
	_, err := pool.Exec(ctx, `ANALYZE hosted_nodepool_rollups`)
	require.NoError(t, err)

	start := monthStart
	end := monthStart.AddDate(0, 0, 2)

	for name, query := range map[string]struct {
		sql  string
		args []any
	}{
		"pool day states": {poolDayStatesQuery, []any{orgID, hcID, start, end}},
		"hc worker nodes": {hcWorkerNodesQuery, []any{orgID, hcID}},
	} {
		t.Run(name, func(t *testing.T) {
			plan := explainRollupQuery(t, pool, query.sql, query.args...)
			t.Logf("=== #1077 %s plan:\n%s", name, plan)

			assertRollupPlanServedByReadIndex(t, plan)
		})
	}
}

// assertRollupPlanServedByReadIndex asserts the structural property the read
// index exists for. Two shapes are legal for the empty future partitions a
// month-ranged table carries: a zero-row seq scan, or an index scan that
// costs nothing. Neither is the defect. The defect is the populated partition:
// with 000209's primary key alone the evaluator could reach hc_cluster_id only
// as a post-scan filter, because cluster_uuid sits between org_id and
// hc_cluster_id in the key.
func assertRollupPlanServedByReadIndex(t *testing.T, plan string) {
	t.Helper()
	served := 0
	for _, line := range strings.Split(plan, "\n") {
		switch {
		case strings.Contains(line, "Index Cond:"):
			if strings.Contains(line, "hc_cluster_id") && strings.Contains(line, "org_id") {
				served++
				continue
			}
			// An index that reaches only org_id is the pre-fix shape.
			assert.Fail(t, "the evaluator predicate must reach hc_cluster_id in an Index Cond", line)
		case strings.Contains(line, "Seq Scan on hosted_nodepool_rollups"):
			if strings.Contains(line, "rows=0 ") {
				continue // empty partition: nothing to scan
			}
			assert.Fail(t, "a populated partition must not be sequentially scanned", line)
		}
	}
	assert.Positive(t, served,
		"at least one plan node must be served by (org_id, hc_cluster_id, window) index conditions:\n%s", plan)
}
