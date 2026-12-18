package correlate

// #1170 read-path legs: S09-03 (the corroborating API read leaves the silent
// path, and the rollup read gets an index that serves its predicate), S09-05
// (the incarnation bound is one grouped aggregate, not a correlated subquery)
// and ENGINE-01 (the rollup read is scoped to the candidate's own reporting
// cluster, so two farms' counter bases never merge).
//
// These are structural assertions, following the #1077 precedent: a plan or a
// statement observation, never a wall-clock timing.

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// rollupReadCounter counts statements that touch the SLO rollup table.
type rollupReadCounter struct {
	mu sync.Mutex
	n  int
}

func (c *rollupReadCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "hosted_api_bucket_rollups") {
		c.mu.Lock()
		c.n++
		c.mu.Unlock()
	}
	return ctx
}

func (c *rollupReadCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *rollupReadCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// tracedPool opens a second pool on the same database with a query tracer. The
// shared pool stays untouched, so the fixture cleanup contract is unchanged.
func tracedPool(t *testing.T, pool *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config()
	cfg.ConnConfig = cfg.ConnConfig.Copy()
	cfg.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(traced.Close)
	return traced
}

// TestZombieStillOnSilentPathSkipsAPIRead_1170 pins S09-03: an idle candidate
// that is still known-and-on is silence — it writes nothing — so it must not
// pay for the corroborating API read. The read used to sit above the
// `stillKnown && !stillOn` early-out: one org-prefix scan of the rollup table
// per idle candidate per hourly cycle, for a verdict never written.
func TestZombieStillOnSilentPathSkipsAPIRead_1170(t *testing.T) {
	org := testutil.TestOrgID + "-p1170-silent"
	pool := zombieFixture(t, org, zMgmt1, zHC1, idleHosted(0, nil), mgmtReq(50))
	ctx := context.Background()

	counter := &rollupReadCounter{}
	traced := tracedPool(t, pool, counter)

	fired, err := RunZombieCycle(ctx, traced)
	require.NoError(t, err)
	assert.Equal(t, 0, fired, "idle but still-on is silence: no advisory")
	assert.Equal(t, 0, counter.count(),
		"the silent still-on path read hosted_api_bucket_rollups; the early-out must come before the corroborating read")
}

// TestZombieRollupReadScopedToReportingCluster_1170 is ENGINE-01's repro: one
// hosted cluster reported by two farms. cluster_uuid is in the rollup's
// primary key but was absent from the read, so both farms' points landed in
// one per-day slice and delta = last - first spanned two unrelated counter
// bases (a negative delta then clamped to `last`).
//
// The fixture's bases are chosen so the merged shape is unmistakable: farm A
// grows 1000 -> 1100 (delta 100), farm B grows 9000 -> 9500 (delta 500), and
// the merged slice would read 8500.
func TestZombieRollupReadScopedToReportingCluster_1170(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := testutil.TestOrgID + "-p1170-two-farms"

	const (
		farmA = "eeeeeeee-1170-0000-0000-00000000000a"
		farmB = "eeeeeeee-1170-0000-0000-00000000000b"
	)
	now := time.Now().UTC()
	start := now.AddDate(0, 0, -14)
	day := now.Truncate(24 * time.Hour).Add(-6 * time.Hour)
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, now))
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, day))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id = $1`, org)
	})

	seedZombieBucketSpan(t, ctx, pool, org, farmA, "kubernetes", "read", 1000, 1100, day)
	seedZombieBucketSpan(t, ctx, pool, org, farmB, "kubernetes", "read", 9000, 9500, day)

	a := zombieAPIMaxDaily(ctx, pool, org, farmA, zHC1, start, now, 30*time.Minute)
	require.True(t, a.known)
	assert.InDelta(t, 100, a.maxDaily, 0.5,
		"farm A's evidence must be farm A's own delta, not a series merged with farm B's base")

	b := zombieAPIMaxDaily(ctx, pool, org, farmB, zHC1, start, now, 30*time.Minute)
	require.True(t, b.known)
	assert.InDelta(t, 500, b.maxDaily, 0.5,
		"farm B's evidence must be farm B's own delta")

	assert.NotEqual(t, 8500.0, a.maxDaily,
		"8500 is the pre-fix merged delta (farm B's last minus farm A's first)")
}

// TestZombieRollupReadUsesIndex_1170 pins S09-03's index leg structurally: on a
// populated partition the read's predicate must reach collected_at as an index
// condition. With 000201's primary key alone the three-column prefix is usable
// but collected_at is a per-tuple filter, which is the scan the index exists to
// remove.
func TestZombieRollupReadUsesIndex_1170(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const orgID = "org-p1170-rollup-index"
	otherOrg := orgID + "-other"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id IN ($1, $2)`, orgID, otherOrg)
	})

	monthStart := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, monthStart))

	// Shape the rows like production: each (hc, window, verb) carries a full
	// set of bucket boundaries, so `le` alone is not selective and the
	// projected columns must come from the index rather than the heap.
	const hcs, hours, les = 20, 24, 20
	insert := func(org, hc string, ws time.Time, le float64) {
		_, err := pool.Exec(ctx, `
			INSERT INTO hosted_api_bucket_rollups (
				window_start, window_end, org_id, cluster_uuid, hc_cluster_id,
				verb_group, le, bucket_count, collected_at, source
			) VALUES ($1,$2,$3,$4,$5,'read',$6,42,$2,'kubernetes')
			ON CONFLICT DO NOTHING`,
			ws.UTC(), ws.Add(time.Hour).UTC(), org, testutil.TestClusterUUID, hc, le)
		require.NoError(t, err)
	}
	for hc := 0; hc < hcs; hc++ {
		for h := 0; h < hours; h++ {
			for l := 0; l < les; l++ {
				le := 0.005 * float64(l)
				if l == les-1 {
					le = math.Inf(1)
				}
				insert(orgID, "hc-index-"+strconv.Itoa(hc), monthStart.Add(time.Duration(h)*time.Hour), le)
			}
		}
	}
	for hc := 0; hc < hcs*4; hc++ {
		insert(otherOrg, "hc-other-"+strconv.Itoa(hc), monthStart, 0.005)
	}
	var seeded int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hosted_api_bucket_rollups WHERE org_id = $1`, orgID).Scan(&seeded))
	require.Equal(t, hcs*hours*les, seeded, "fixture rows must land in the queried partitions")
	// VACUUM (not just ANALYZE): index-only scans read the visibility map, which
	// fresh inserts have not set. Without it every row would report a heap
	// fetch the index was built to avoid.
	_, err := pool.Exec(ctx, `VACUUM (ANALYZE) hosted_api_bucket_rollups`)
	require.NoError(t, err)

	plan := explainRollupQuery(t, pool, zombieDailyTotalsSQL,
		orgID, testutil.TestClusterUUID, "hc-index-7", monthStart, monthStart.AddDate(0, 0, 2))
	t.Logf("=== #1170 rollup read plan:\n%s", plan)

	served, heap := 0, 0
	for _, line := range strings.Split(plan, "\n") {
		switch {
		case strings.Contains(line, "Index Cond:"):
			if strings.Contains(line, "collected_at") && strings.Contains(line, "cluster_uuid") {
				served++
			}
		case strings.Contains(line, "Index Only Scan using hosted_api_bucket_rollups"):
			// The projected columns (le, source, verb_group, bucket_count) come
			// from the INCLUDE list: no heap visit.
			served++
		case strings.Contains(line, "Heap Fetches: 0"):
			heap++
		case strings.Contains(line, "Seq Scan on hosted_api_bucket_rollups"):
			if strings.Contains(line, "rows=0 ") {
				continue // empty partition: nothing to scan
			}
			assert.Fail(t, "a populated partition must not be sequentially scanned", line)
		}
	}
	assert.Positive(t, served,
		"at least one plan node must be served by (org, reporting cluster, hc, collected_at) index conditions:\n%s", plan)
	assert.Positive(t, heap,
		"the index must serve the read index-only (Heap Fetches: 0): without it every projected column costs a heap visit\n%s", plan)
}

// TestZombieCandidatesPlanHasNoCorrelatedSubquery_1170 pins S09-05: the
// incarnation bound is one grouped aggregate joined once, not a MIN()
// re-evaluated per candidate row. The structural tell is a SubPlan node.
func TestZombieCandidatesPlanHasNoCorrelatedSubquery_1170(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-p1170-incar-plan"
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM manifest_hcp_snapshots WHERE org_id = $1`, orgID)
	})

	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		seedZombieSnapshot(t, ctx, pool, orgID, zMgmt1, "hc-incar-"+strconv.Itoa(i), "clusters-"+strconv.Itoa(i),
			"m-incar-"+strconv.Itoa(i), now.Add(-time.Hour))
	}
	_, err := pool.Exec(ctx, `ANALYZE manifest_hcp_snapshots`)
	require.NoError(t, err)

	plan := explainRollupQuery(t, pool, zombieCandidatesSQL, now.Add(-6*time.Hour))
	t.Logf("=== #1170 candidate enumeration plan:\n%s", plan)

	assert.NotContains(t, plan, "SubPlan",
		"the incarnation bound must be one grouped aggregate (LEFT JOIN), not a per-candidate correlated subquery")
}
