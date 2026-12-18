package correlate

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedZombieBucketSpan writes the two +Inf cumulative snapshots of one
// (source, verb) that zombieDailyTotals turns into one daily delta. The two
// samples are 50 minutes apart and both land on the same UTC day, so the
// 30-minute minimum-span gate and the per-day grouping are both satisfied.
func seedZombieBucketSpan(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, source, verb string, first, last float64, day time.Time) {
	t.Helper()
	for i, count := range []float64{first, last} {
		collected := day.Add(time.Duration(i) * 50 * time.Minute)
		_, err := pool.Exec(ctx, `
			INSERT INTO hosted_api_bucket_rollups (
				window_start, window_end, org_id, cluster_uuid, hc_cluster_id,
				verb_group, le, bucket_count, collected_at, source
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (org_id, cluster_uuid, hc_cluster_id, window_start, window_end, verb_group, le, source)
			DO UPDATE SET bucket_count = EXCLUDED.bucket_count, collected_at = EXCLUDED.collected_at`,
			collected, collected.Add(time.Hour), orgID, cluster, zHC1, verb, math.Inf(1), int64(count),
			collected, source)
		require.NoError(t, err)
	}
}

// #1069: kubernetes and metrics-server report +Inf buckets for the same HC
// with unrelated counter bases. Before the fix the day's total summed every
// source, so api_max_daily in the advisory's n_signals was the combined base
// (or, with a reset in one source, an arbitrary pick) instead of one job's
// daily request count.
//
// Source selection is the documented precedence (kubernetes first) and is
// recorded in the evidence, so the same rows always report the same number.
func TestZombieAPIMaxDaily_SingleSourcePrecedence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := testutil.TestOrgID + "-z-api-source"
	now := time.Now().UTC()
	start := now.AddDate(0, 0, -14)
	// Yesterday 18:00 UTC: inside the trailing window for any run time, and
	// both samples of a span stay on the same day.
	day := now.Truncate(24 * time.Hour).Add(-6 * time.Hour)
	// #1170 (S09-02): yesterday 18:00 is in the PREVIOUS month when the run
	// happens on the 1st before 18:00 UTC. Only the current month was ensured,
	// so a single-test run then had no partition to insert into and read
	// nothing. Ensure both boundaries this fixture uses.
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, now))
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, day))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id = $1`, org)
	})

	// Same day, two jobs: kubernetes reads count 100 requests, metrics-server
	// reads 5000 and mutating calls 500 (different bucket schema, different base).
	// The daily total sums VERB GROUPS within a source — never across sources.
	seedZombieBucketSpan(t, ctx, pool, org, zMgmt1, "kubernetes", "read", 1000, 1100, day)
	seedZombieBucketSpan(t, ctx, pool, org, zMgmt1, "metrics-server", "read", 1000, 6000, day)
	seedZombieBucketSpan(t, ctx, pool, org, zMgmt1, "metrics-server", "mutating", 2000, 2500, day)

	ev := zombieAPIMaxDaily(ctx, pool, org, zMgmt1, zHC1, start, now, 30*time.Minute)
	require.True(t, ev.known)
	assert.Equal(t, "kubernetes", ev.source, "the gating source leads the documented precedence")
	assert.InDelta(t, 100, ev.maxDaily, 0.5,
		"api_max_daily must be one job's daily count, not the sum of both counter bases")

	again := zombieAPIMaxDaily(ctx, pool, org, zMgmt1, zHC1, start, now, 30*time.Minute)
	assert.Equal(t, ev, again, "the pick must be stable across runs")

	// Without kubernetes the documented second choice carries the number.
	_, err := pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id = $1 AND source = 'kubernetes'`, org)
	require.NoError(t, err)
	ev = zombieAPIMaxDaily(ctx, pool, org, zMgmt1, zHC1, start, now, 30*time.Minute)
	require.True(t, ev.known)
	assert.Equal(t, "metrics-server", ev.source)
	assert.InDelta(t, 5500, ev.maxDaily, 0.5, "verb groups within the chosen source add up")

	// Legacy rows (source '', the migration default) still corroborate when
	// they are all there is — they are just ranked last.
	_, err = pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id = $1`, org)
	require.NoError(t, err)
	seedZombieBucketSpan(t, ctx, pool, org, zMgmt1, "", "read", 200, 320, day)
	ev = zombieAPIMaxDaily(ctx, pool, org, zMgmt1, zHC1, start, now, 30*time.Minute)
	require.True(t, ev.known)
	assert.Equal(t, "", ev.source)
	assert.InDelta(t, 120, ev.maxDaily, 0.5)
}

// The evidence a consumer reads is the advisory's n_signals: the source the
// count came from must be visible there, not just inside the query.
func TestZombieAdvisory_EvidenceNamesAPISource(t *testing.T) {
	org := testutil.TestOrgID + "-z-api-signal"
	pool := zombieFixture(t, org, zMgmt1, zHC1, idleHosted(0, nil), mgmtOn())
	ctx := context.Background()
	now := time.Now().UTC()
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, now))
	day := now.Truncate(24*time.Hour).AddDate(0, 0, -1).Add(10 * time.Hour)
	require.NoError(t, ingestion.EnsureSLOPartitionsForMonth(ctx, pool, day))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_bucket_rollups WHERE org_id = $1`, org)
	})
	seedZombieBucketSpan(t, ctx, pool, org, zMgmt1, "kubernetes", "read", 1000, 1100, day)

	fired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, 1, fired, "fixture: the idle cluster fires")
	advs := zombieAdvisories(t, ctx, pool, org)
	require.Len(t, advs, 1)
	signals := advs[0]["signals"].([]string)
	assert.Contains(t, signals, "api_max_daily:100 (context, no gate)",
		"the corroborating count is kubernetes' delta")
	assert.Contains(t, signals, "api_source:kubernetes",
		"the evidence names the template the number came from")
}
