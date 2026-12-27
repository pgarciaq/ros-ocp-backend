package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// Task 10 performance fixtures are matched set-based populations, not row-at-a-
// time test helpers. Baseline SQL is copied verbatim from accepted base
// 82342f1038b0fe24a3a088c3b8e0df23a91aae69 and runs against the same final
// schema/data. The final statement and arguments are captured from the real
// HTTP handler through pgx's query tracer; the performance gate does not
// maintain a second copy of the final query.
const (
	task10PerfOrg     = "org-task10-ordering-perf"
	task10PerfCluster = "550e8400-e29b-41d4-a716-44665544f010"
	task10PerfWorkMem = "16MB" // production guide minimum; docs-site operations
)

type task10CapturedQuery struct {
	SQL  string
	Args []any
}

type task10QueryCapture struct {
	mu      sync.Mutex
	queries []task10CapturedQuery
}

func (c *task10QueryCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	c.queries = append(c.queries, task10CapturedQuery{
		SQL:  data.SQL,
		Args: append([]any(nil), data.Args...),
	})
	c.mu.Unlock()
	return ctx
}

func (c *task10QueryCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *task10QueryCapture) reset() {
	c.mu.Lock()
	c.queries = nil
	c.mu.Unlock()
}

func (c *task10QueryCapture) take() []task10CapturedQuery {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append([]task10CapturedQuery(nil), c.queries...)
	c.queries = nil
	return out
}

func task10CapturedListQuery(t testing.TB, queries []task10CapturedQuery, table string) task10CapturedQuery {
	t.Helper()
	for _, query := range queries {
		if strings.Contains(query.SQL, "FROM "+table) && strings.Contains(query.SQL, "ORDER BY") {
			return query
		}
	}
	t.Fatalf("captured %s list query not found in %d statements", table, len(queries))
	return task10CapturedQuery{}
}

func task10TracedPool(t testing.TB, pool *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(pool.Config().ConnString())
	require.NoError(t, err)
	cfg.MaxConns = 4
	cfg.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(traced.Close)
	return traced
}

func task10ExecAttested(t testing.TB, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}))
}

func task10SeedNamespaceRows(t testing.TB, pool *pgxpool.Pool, org string, rows int) {
	t.Helper()
	task10ExecAttested(t, pool, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_limit_hard_millicores,
			memory_request_hard_bytes, memory_limit_hard_bytes,
			storage_request_hard_bytes, pods_hard,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_used_bytes, pods_used,
			cpu_request_recommended_millicores, cpu_limit_recommended_millicores,
			memory_request_recommended_bytes, memory_limit_recommended_bytes,
			storage_request_recommended_bytes, pods_recommended,
			cpu_request_utilization_bp, cpu_limit_utilization_bp,
			memory_request_utilization_bp, memory_limit_utilization_bp,
			utilization_storage_request_bp, utilization_pods_bp,
			cpu_freed_millicores, memory_freed_bytes,
			storage_freed_bytes, pods_freed,
			estimated_savings_cents, currency,
			recommendation_type, risk_level, last_observed_at,
			used_semantics, capacity_complete
		)
		SELECT $1, $2::uuid, 'ns-' || lpad(g::text, 7, '0'), 'budget',
			1000 + (g % 1000), 2000 + (g % 1000),
			1073741824 + g, 2147483648 + g,
			4096 + g, 100 + (g % 100),
			CASE WHEN g % 23 = 0 THEN NULL ELSE 100 + (g % 900) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 200 + (g % 900) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 104857600 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 209715200 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1024 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1 + (g % 50) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 500 + (g % 400) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1000 + (g % 400) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 524288000 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1073741824 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 2048 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1 + (g % 40) END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 37) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 41) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 43) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 47) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 53) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 59) % 20000 END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 100 + (g % 100) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1048576 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 512 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1 + (g % 5) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE (g * 7919) % 100000000 END,
			'USD',
			CASE WHEN g % 23 = 0 THEN 'unknown' ELSE 'tighten' END,
			CASE g % 19
				WHEN 0 THEN 'unknown'
				WHEN 1 THEN 'high'
				WHEN 2 THEN 'medium'
				WHEN 3 THEN 'low'
				ELSE 'none'
			END,
			NOW(),
			CASE WHEN g % 10 = 0 THEN 0 ELSE 1 END,
			CASE WHEN g % 23 = 0 OR g % 10 = 0 THEN FALSE ELSE TRUE END
		FROM generate_series(1, $3) AS g`, org, task10PerfCluster, rows)
}

func task10SeedClusterRows(t testing.TB, pool *pgxpool.Pool, org string, rows int) {
	t.Helper()
	task10ExecAttested(t, pool, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name, namespaces,
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			storage_request_hard, pods_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			storage_request_used, pods_used,
			cpu_request_recommended, cpu_limit_recommended,
			memory_request_recommended, memory_limit_recommended,
			storage_request_recommended, pods_recommended,
			utilization_cpu_request_percent, utilization_memory_request_percent,
			utilization_storage_request_percent, utilization_pods_percent,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents,
			recommendation_type, risk_level,
			used_semantics, capacity_complete
		)
		SELECT $1, $2::uuid, 'crq-' || lpad(g::text, 7, '0'), 'ns-a',
			1000 + (g % 1000), 2000 + (g % 1000),
			1073741824 + g, 2147483648 + g,
			4096 + g, 100 + (g % 100),
			CASE WHEN g % 23 = 0 THEN NULL ELSE 100 + (g % 900) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 200 + (g % 900) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 104857600 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 209715200 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1024 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1 + (g % 50) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 500 + (g % 400) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1000 + (g % 400) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 524288000 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1073741824 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 2048 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1 + (g % 40) END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 37) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 43) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 53) % 20000 END,
			CASE WHEN g % 23 = 0 OR g % 29 = 0 THEN NULL ELSE (g * 59) % 20000 END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 100 + (g % 100) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1048576 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 512 + g END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE 1 + (g % 5) END,
			CASE WHEN g % 23 = 0 THEN NULL ELSE (g * 7919) % 100000000 END,
			CASE WHEN g % 23 = 0 THEN 'unknown' ELSE 'tighten' END,
			CASE g % 19
				WHEN 0 THEN 'unknown'
				WHEN 1 THEN 'high'
				WHEN 2 THEN 'medium'
				WHEN 3 THEN 'low'
				ELSE 'none'
			END,
			CASE WHEN g % 10 = 0 THEN 0 ELSE 1 END,
			CASE WHEN g % 23 = 0 OR g % 10 = 0 THEN FALSE ELSE TRUE END
		FROM generate_series(1, $3) AS g`, org, task10PerfCluster, rows)
}

func task10SeedTrendRows(t testing.TB, pool *pgxpool.Pool, org string, rows int) {
	t.Helper()
	task10ExecAttested(t, pool, `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			memory_request_hard, memory_request_used,
			used_semantics
		)
		SELECT $1, $2::uuid, 'trend-ns', 'budget',
			DATE '2020-01-01' + (g - 1),
			1000 + (g % 1000), 100 + (g % 900),
			1073741824 + g, 104857600 + g,
			0
		FROM generate_series(1, $3) AS g`, org, task10PerfCluster, rows)
}

func task10ResetPerfRows(t testing.TB, pool *pgxpool.Pool, org string) {
	t.Helper()
	for _, table := range []string{
		"quota_recommendation_sets",
		"cluster_quota_recommendation_sets",
		"daily_namespace_quota_digests",
	} {
		task10ExecAttested(t, pool, `DELETE FROM `+table+` WHERE org_id = $1`, org)
	}
}

// baselineNamespaceOrderSQL is the accepted-base nullable-unaware expression.
// It intentionally keeps zero-filling so the performance comparison measures
// the exact semantic delta rather than an unrelated fixture rewrite.
func task10BaselineNamespaceOrderSQL(orderBy string) string {
	expr := map[string]string{
		"risk_level":                `CASE risk_level WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END`,
		"utilization":               `GREATEST(COALESCE(cpu_request_utilization_bp,0), COALESCE(cpu_limit_utilization_bp,0), COALESCE(memory_request_utilization_bp,0), COALESCE(memory_limit_utilization_bp,0), COALESCE(utilization_storage_request_bp,0), COALESCE(utilization_pods_bp,0))`,
		"estimated_monthly_savings": `estimated_savings_cents`,
	}[orderBy]
	return `
		SELECT cluster_uuid, namespace, quota_name, recommendation_type, risk_level,
			cpu_request_hard_millicores, cpu_limit_hard_millicores,
			memory_request_hard_bytes, memory_limit_hard_bytes,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_hard_bytes, storage_request_used_bytes,
			storage_request_recommended_bytes,
			pods_hard, pods_used, pods_recommended,
			cpu_request_recommended_millicores, cpu_limit_recommended_millicores,
			memory_request_recommended_bytes, memory_limit_recommended_bytes,
			cpu_request_utilization_bp, cpu_limit_utilization_bp,
			memory_request_utilization_bp, memory_limit_utilization_bp,
			utilization_storage_request_bp, utilization_pods_bp,
			cpu_freed_millicores, memory_freed_bytes,
			storage_freed_bytes, pods_freed,
			estimated_savings_cents, currency, notification_codes, last_observed_at
		FROM quota_recommendation_sets
		WHERE org_id = $1
		ORDER BY ` + expr + ` ASC NULLS LAST, cluster_uuid ASC, namespace ASC, quota_name ASC
		LIMIT $2 OFFSET $3`
}

func task10BaselineClusterOrderSQL(orderBy string) string {
	expr := map[string]string{
		"risk_level":                `CASE risk_level WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END`,
		"utilization":               `GREATEST(COALESCE(utilization_cpu_request_percent,0), COALESCE(utilization_memory_request_percent,0), COALESCE(utilization_storage_request_percent,0), COALESCE(utilization_pods_percent,0))`,
		"estimated_monthly_savings": `estimated_savings_cents`,
	}[orderBy]
	return `
		SELECT cluster_uuid, cluster_quota_name, recommendation_type, risk_level,
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			cpu_request_recommended, cpu_limit_recommended,
			memory_request_recommended, memory_limit_recommended,
			storage_request_hard, storage_request_used, storage_request_recommended,
			pods_hard, pods_used, pods_recommended,
			utilization_cpu_request_percent, utilization_memory_request_percent,
			utilization_storage_request_percent, utilization_pods_percent,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents, notification_codes, namespaces
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1
		ORDER BY ` + expr + ` ASC NULLS LAST, cluster_uuid ASC, cluster_quota_name ASC
		LIMIT $2 OFFSET $3`
}

const task10BaselineTrendSQL = `
	SELECT report_date,
		cpu_request_hard,
		cpu_request_used,
		memory_request_hard,
		memory_request_used
	FROM daily_namespace_quota_digests
	WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
		AND report_date >= $4 AND report_date <= $5
	ORDER BY report_date ASC`

type task10ExplainNode struct {
	NodeType           string              `json:"Node Type"`
	ParentRelationship string              `json:"Parent Relationship"`
	ActualTotalTime    float64             `json:"Actual Total Time"`
	SharedHitBlocks    int64               `json:"Shared Hit Blocks"`
	SharedReadBlocks   int64               `json:"Shared Read Blocks"`
	SortSpaceType      string              `json:"Sort Space Type"`
	Plans              []task10ExplainNode `json:"Plans"`
}

type task10ExplainDoc struct {
	Plan          task10ExplainNode `json:"Plan"`
	PlanningTime  float64           `json:"Planning Time"`
	ExecutionTime float64           `json:"Execution Time"`
}

type task10PlanTotals struct {
	ExecutionMS float64
	PlanningMS  float64
	SharedHit   int64
	SharedRead  int64
	DiskSorts   []string
	SubPlans    []string
}

func task10WalkPlan(node task10ExplainNode, totals *task10PlanTotals) {
	if node.SortSpaceType == "Disk" {
		totals.DiskSorts = append(totals.DiskSorts, node.NodeType)
	}
	if node.ParentRelationship == "SubPlan" {
		totals.SubPlans = append(totals.SubPlans, node.NodeType)
	}
	for _, child := range node.Plans {
		task10WalkPlan(child, totals)
	}
}

func task10ExplainOnce(ctx context.Context, pool *pgxpool.Pool, query task10CapturedQuery) (task10PlanTotals, string, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return task10PlanTotals{}, "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL work_mem = '`+task10PerfWorkMem+`'`); err != nil {
		return task10PlanTotals{}, "", err
	}
	if _, err := tx.Exec(ctx, `SET LOCAL jit = off`); err != nil {
		return task10PlanTotals{}, "", err
	}
	rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+query.SQL, query.Args...)
	if err != nil {
		return task10PlanTotals{}, "", err
	}
	defer rows.Close()
	var raw []byte
	for rows.Next() {
		var line []byte
		if err := rows.Scan(&line); err != nil {
			return task10PlanTotals{}, "", err
		}
		raw = append(raw, line...)
	}
	if err := rows.Err(); err != nil {
		return task10PlanTotals{}, "", err
	}
	var doc []task10ExplainDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return task10PlanTotals{}, string(raw), err
	}
	if len(doc) != 1 {
		return task10PlanTotals{}, string(raw), fmt.Errorf("EXPLAIN returned %d documents", len(doc))
	}
	totals := task10PlanTotals{
		ExecutionMS: doc[0].ExecutionTime,
		PlanningMS:  doc[0].PlanningTime,
		// EXPLAIN reports cumulative buffer counters on parent nodes. Summing
		// every node double-counts an added Result node that reports the same
		// buffers as its child. Root counters are the statement total.
		SharedHit:  doc[0].Plan.SharedHitBlocks,
		SharedRead: doc[0].Plan.SharedReadBlocks,
	}
	task10WalkPlan(doc[0].Plan, &totals)
	return totals, string(raw), nil
}

func task10MedianExplainPair(
	t testing.TB,
	pool *pgxpool.Pool,
	baselineQuery, finalQuery task10CapturedQuery,
	runs int,
) (task10PlanTotals, task10PlanTotals, string, string) {
	t.Helper()
	require.GreaterOrEqual(t, runs, 1)
	// Warm both plans before sampling. Alternating direction on each iteration
	// keeps CPU-frequency/load drift from systematically favoring one side.
	_, _, _ = task10ExplainOnce(context.Background(), pool, baselineQuery)
	_, _, _ = task10ExplainOnce(context.Background(), pool, finalQuery)
	baselineResults := make([]task10PlanTotals, 0, runs)
	finalResults := make([]task10PlanTotals, 0, runs)
	var baselinePlan, finalPlan string
	for i := 0; i < runs; i++ {
		if i%2 == 0 {
			baselineTotals, raw, err := task10ExplainOnce(context.Background(), pool, baselineQuery)
			require.NoError(t, err)
			finalTotals, finalRaw, err := task10ExplainOnce(context.Background(), pool, finalQuery)
			require.NoError(t, err)
			baselineResults = append(baselineResults, baselineTotals)
			finalResults = append(finalResults, finalTotals)
			baselinePlan, finalPlan = raw, finalRaw
		} else {
			finalTotals, finalRaw, err := task10ExplainOnce(context.Background(), pool, finalQuery)
			require.NoError(t, err)
			baselineTotals, raw, err := task10ExplainOnce(context.Background(), pool, baselineQuery)
			require.NoError(t, err)
			baselineResults = append(baselineResults, baselineTotals)
			finalResults = append(finalResults, finalTotals)
			baselinePlan, finalPlan = raw, finalRaw
		}
	}
	sort.Slice(baselineResults, func(i, j int) bool { return baselineResults[i].ExecutionMS < baselineResults[j].ExecutionMS })
	sort.Slice(finalResults, func(i, j int) bool { return finalResults[i].ExecutionMS < finalResults[j].ExecutionMS })
	return baselineResults[len(baselineResults)/2], finalResults[len(finalResults)/2], baselinePlan, finalPlan
}

func task10PercentDelta(final, baseline float64) float64 {
	if baseline == 0 {
		if final == 0 {
			return 0
		}
		return 100
	}
	return (final - baseline) * 100 / baseline
}

func task10CaptureOrdering(t testing.TB, pool *pgxpool.Pool, eNS, eCRQ *echo.Echo, org string) map[string]task10CapturedQuery {
	t.Helper()
	capture := &task10QueryCapture{}
	traced := task10TracedPool(t, pool, capture)
	database.SetForceTestPool(traced)
	defer database.SetForceTestPool(pool)

	out := make(map[string]task10CapturedQuery, 6)
	for _, orderBy := range []string{"risk_level", "utilization", "estimated_monthly_savings"} {
		query := url.Values{
			"order_by":  {orderBy},
			"order_how": {"asc"},
			"limit":     {"20"},
			"offset":    {"0"},
		}
		capture.reset()
		_, nsMeta := task10GetPage(t, eNS,
			"/api/cost-management/v1/recommendations/openshift/quota", query)
		nsStatements := capture.take()
		require.Len(t, nsStatements, 2, "flat namespace list must issue count + list only")
		require.NotEmpty(t, nsMeta.NextCursor)
		nsQuery := task10CapturedListQuery(t, nsStatements, "quota_recommendation_sets")
		require.Equal(t, []any{org, 21, 0}, nsQuery.Args)
		out["namespace/"+orderBy] = nsQuery

		capture.reset()
		_, crqMeta := task10GetPage(t, eCRQ,
			"/api/cost-management/v1/recommendations/openshift/cluster-quota", query)
		crqStatements := capture.take()
		require.Len(t, crqStatements, 2, "flat cluster-quota list must issue count + list only")
		require.NotEmpty(t, crqMeta.NextCursor)
		crqQuery := task10CapturedListQuery(t, crqStatements, "cluster_quota_recommendation_sets")
		require.Equal(t, []any{org, 21, 0}, crqQuery.Args)
		out["cluster/"+orderBy] = crqQuery
	}
	return out
}

func task10CaptureTrend(t testing.TB, pool *pgxpool.Pool, org string) (task10CapturedQuery, task10CapturedQuery) {
	t.Helper()
	capture := &task10QueryCapture{}
	traced := task10TracedPool(t, pool, capture)
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 89)
	_, err := model.QueryQuotaTrend(context.Background(), traced, org, task10PerfCluster, "trend-ns", start, end)
	require.NoError(t, err)
	statements := capture.take()
	require.Len(t, statements, 1)
	query := task10CapturedListQuery(t, statements, "daily_namespace_quota_digests")
	baseline := task10CapturedQuery{
		SQL:  task10BaselineTrendSQL,
		Args: []any{org, task10PerfCluster, "trend-ns", start, end},
	}
	return query, baseline
}

func task10CheckExplainPair(
	t testing.TB,
	pool *pgxpool.Pool,
	name string,
	baseline, final task10CapturedQuery,
	rows int,
) (task10PlanTotals, task10PlanTotals) {
	t.Helper()
	baselineTotals, finalTotals, baselinePlan, finalPlan := task10MedianExplainPair(t, pool, baseline, final, 9)
	assert.Empty(t, finalTotals.SubPlans, "%s must not add a per-row read subquery", name)
	if rows == 50000 {
		assert.Empty(t, finalTotals.DiskSorts, "%s must not spill a 50K sort to disk", name)
		assert.NotContains(t, finalPlan, "external merge", "%s must not use external merge sort", name)
	}
	t.Logf(
		"task10-plan rows=%d query=%s baseline_ms=%.3f final_ms=%.3f delta=%.1f%% baseline_buffers=%d final_buffers=%d buffer_delta=%.1f%% baseline_plan_ms=%.3f final_plan_ms=%.3f",
		rows, name, baselineTotals.ExecutionMS, finalTotals.ExecutionMS,
		task10PercentDelta(finalTotals.ExecutionMS, baselineTotals.ExecutionMS),
		baselineTotals.SharedHit+baselineTotals.SharedRead,
		finalTotals.SharedHit+finalTotals.SharedRead,
		task10PercentDelta(float64(finalTotals.SharedHit+finalTotals.SharedRead), float64(baselineTotals.SharedHit+baselineTotals.SharedRead)),
		baselineTotals.PlanningMS, finalTotals.PlanningMS,
	)
	if rows == 50000 {
		t.Logf("task10-explain rows=%d query=%s baseline=%s", rows, name, baselinePlan)
		t.Logf("task10-explain rows=%d query=%s final=%s", rows, name, finalPlan)
	}
	return baselineTotals, finalTotals
}

func TestTask10OrderingAndTrendExplain(t *testing.T) {
	eNS := setupQuotaRecommendationsHandler(t, task10PerfOrg)
	eCRQ := task10EchoForOrg(task10PerfOrg, true)
	pool := database.Pool
	require.NotNil(t, pool)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	for _, size := range []int{4000, 10000, 50000} {
		t.Run(fmt.Sprintf("rows_%d", size), func(t *testing.T) {
			task10ResetPerfRows(t, pool, task10PerfOrg)
			task10SeedNamespaceRows(t, pool, task10PerfOrg, size)
			task10SeedClusterRows(t, pool, task10PerfOrg, size)
			task10SeedTrendRows(t, pool, task10PerfOrg, size)

			queries := task10CaptureOrdering(t, pool, eNS, eCRQ, task10PerfOrg)
			var totalBaselineMS, totalFinalMS float64
			var totalBaselineBuffers, totalFinalBuffers int64
			for _, orderBy := range []string{"risk_level", "utilization", "estimated_monthly_savings"} {
				baselineNS := task10CapturedQuery{
					SQL:  task10BaselineNamespaceOrderSQL(orderBy),
					Args: queries["namespace/"+orderBy].Args,
				}
				nsBaseline, nsFinal := task10CheckExplainPair(t, pool,
					"namespace/"+orderBy, baselineNS, queries["namespace/"+orderBy], size)
				totalBaselineMS += nsBaseline.ExecutionMS
				totalFinalMS += nsFinal.ExecutionMS
				totalBaselineBuffers += nsBaseline.SharedHit + nsBaseline.SharedRead
				totalFinalBuffers += nsFinal.SharedHit + nsFinal.SharedRead

				baselineCRQ := task10CapturedQuery{
					SQL:  task10BaselineClusterOrderSQL(orderBy),
					Args: queries["cluster/"+orderBy].Args,
				}
				crqBaseline, crqFinal := task10CheckExplainPair(t, pool,
					"cluster/"+orderBy, baselineCRQ, queries["cluster/"+orderBy], size)
				totalBaselineMS += crqBaseline.ExecutionMS
				totalFinalMS += crqFinal.ExecutionMS
				totalBaselineBuffers += crqBaseline.SharedHit + crqBaseline.SharedRead
				totalFinalBuffers += crqFinal.SharedHit + crqFinal.SharedRead
			}

			finalTrend, baselineTrend := task10CaptureTrend(t, pool, task10PerfOrg)
			trendBaseline, trendFinal := task10CheckExplainPair(t, pool,
				"trend", baselineTrend, finalTrend, size)
			totalBaselineMS += trendBaseline.ExecutionMS
			totalFinalMS += trendFinal.ExecutionMS
			totalBaselineBuffers += trendBaseline.SharedHit + trendBaseline.SharedRead
			totalFinalBuffers += trendFinal.SharedHit + trendFinal.SharedRead

			latencyDelta := task10PercentDelta(totalFinalMS, totalBaselineMS)
			bufferDelta := task10PercentDelta(float64(totalFinalBuffers), float64(totalBaselineBuffers))
			t.Logf(
				"task10-total rows=%d baseline_ms=%.3f final_ms=%.3f latency_delta=%.1f%% baseline_buffers=%d final_buffers=%d buffer_delta=%.1f%% work_mem=%s jit=off",
				size, totalBaselineMS, totalFinalMS, latencyDelta,
				totalBaselineBuffers, totalFinalBuffers, bufferDelta, task10PerfWorkMem,
			)
			assert.LessOrEqual(t, latencyDelta, 20.0,
				"aggregate final latency regressed >20%% against matched baseline")
			assert.LessOrEqual(t, bufferDelta, 20.0,
				"aggregate final shared-buffer traffic regressed >20%% against matched baseline")
		})
	}
}

func task10BenchmarkSQL(b *testing.B, pool *pgxpool.Pool, query task10CapturedQuery) {
	b.Helper()
	b.ReportAllocs()
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, err := pool.Query(ctx, query.SQL, query.Args...)
		if err != nil {
			b.Fatal(err)
		}
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			b.Fatal(err)
		}
		rows.Close()
	}
}

func BenchmarkTask10QuotaOrdering(b *testing.B) {
	for _, size := range []int{4000, 10000, 50000} {
		b.Run(fmt.Sprintf("rows_%d", size), func(b *testing.B) {
			eNS := setupQuotaRecommendationsHandler(b, task10PerfOrg)
			eCRQ := task10EchoForOrg(task10PerfOrg, true)
			pool := database.Pool
			require.True(b, testutil.ActivateQuotaUsedWriterFenceForTest(b, pool))
			task10ResetPerfRows(b, pool, task10PerfOrg)
			task10SeedNamespaceRows(b, pool, task10PerfOrg, size)
			task10SeedClusterRows(b, pool, task10PerfOrg, size)
			task10SeedTrendRows(b, pool, task10PerfOrg, size)
			queries := task10CaptureOrdering(b, pool, eNS, eCRQ, task10PerfOrg)

			for _, orderBy := range []string{"risk_level", "utilization", "estimated_monthly_savings"} {
				orderBy := orderBy
				b.Run("namespace/"+orderBy+"/final", func(b *testing.B) {
					task10BenchmarkSQL(b, pool, queries["namespace/"+orderBy])
				})
				b.Run("namespace/"+orderBy+"/baseline", func(b *testing.B) {
					task10BenchmarkSQL(b, pool, task10CapturedQuery{
						SQL:  task10BaselineNamespaceOrderSQL(orderBy),
						Args: queries["namespace/"+orderBy].Args,
					})
				})
				b.Run("cluster/"+orderBy+"/final", func(b *testing.B) {
					task10BenchmarkSQL(b, pool, queries["cluster/"+orderBy])
				})
				b.Run("cluster/"+orderBy+"/baseline", func(b *testing.B) {
					task10BenchmarkSQL(b, pool, task10CapturedQuery{
						SQL:  task10BaselineClusterOrderSQL(orderBy),
						Args: queries["cluster/"+orderBy].Args,
					})
				})
			}
		})
	}

	b.Run("cursor_parser_integer", func(b *testing.B) {
		b.ReportAllocs()
		raw := json.RawMessage(`9007199254740993`)
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := model.DecodePaginationSortValue(raw); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("savings_formula_sql", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = quotaNamespaceSavingsSortKeySQL()
			_ = quotaClusterSavingsSortKeySQL()
		}
	})
}

func task10CaptureTrendForBench(b *testing.B, pool *pgxpool.Pool, org string) (task10CapturedQuery, task10CapturedQuery) {
	b.Helper()
	final, baseline := task10CaptureTrend(b, pool, org)
	return final, baseline
}

func BenchmarkTask10QuotaTrend(b *testing.B) {
	for _, size := range []int{4000, 10000, 50000} {
		b.Run(fmt.Sprintf("rows_%d", size), func(b *testing.B) {
			pool := testutil.SetupTestDB(b)
			require.True(b, testutil.ActivateQuotaUsedWriterFenceForTest(b, pool))
			task10ResetPerfRows(b, pool, task10PerfOrg)
			task10SeedTrendRows(b, pool, task10PerfOrg, size)
			finalQuery, baselineQuery := task10CaptureTrendForBench(b, pool, task10PerfOrg)
			b.Run("final", func(b *testing.B) {
				b.ReportAllocs()
				start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
				end := start.AddDate(0, 0, 89)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if _, err := model.QueryQuotaTrend(context.Background(), pool, task10PerfOrg,
						task10PerfCluster, "trend-ns", start, end); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("baseline_sql", func(b *testing.B) {
				task10BenchmarkSQL(b, pool, baselineQuery)
			})
			_ = finalQuery
		})
	}
}
