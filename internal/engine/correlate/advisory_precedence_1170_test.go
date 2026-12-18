package correlate

// #1170: the uniqueness key carries no verdict, so exactly one rule holds a
// window. The precedence is stated once — review_unused_hosted_cluster (3) >
// schedule_nonprod_sleep (2) > do_not_add_workers_first (1) — and every ranked
// writer enforces it, so `RunCycle` order never decides which verdict the
// tenant sees.
//
// These tests drive the real cycles and place the competing row directly, so
// they are deterministic at any wall-clock time. The alternative — waiting for
// a 00:00-01:00 UTC run, where both truncations meet — makes the regression
// reproducible for one hour a day.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedAdvisoryVerdict writes the row a previous cycle left on the key. The
// writers under test must decide what happens to it, so the fixture never goes
// through a writer.
func seedAdvisoryVerdict(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, hcID, mgmtCluster, verdict string, windowStart, windowEnd time.Time) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO hcp_correlation_advisories (
			org_id, hc_cluster_id, management_cluster_uuid,
			window_start, window_end, verdict, confidence,
			h_p99_s, h_threshold_s, c_ratio, n_signals, expires_at
		) VALUES ($1,$2,$3,$4,$5,$6,'high',0,0,NULL,ARRAY['seeded_by_test'],$5::timestamptz + interval '24 hours')
		ON CONFLICT (org_id, hc_cluster_id, window_start, management_cluster_uuid)
		DO UPDATE SET verdict = EXCLUDED.verdict, n_signals = EXCLUDED.n_signals`,
		orgID, hcID, mgmtCluster, windowStart.UTC(), windowEnd.UTC(), verdict)
	require.NoError(t, err)
}

func advisoryVerdictAt(t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, hcID string, windowStart time.Time) string {
	t.Helper()
	var verdict string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT verdict FROM hcp_correlation_advisories
		WHERE org_id = $1 AND hc_cluster_id = $2 AND window_start = $3`,
		orgID, hcID, windowStart.UTC()).Scan(&verdict))
	return verdict
}

// TestSleepDisplacesHeadroomOnTheAlignedWindow_1170 is the issue's S09-01
// acceptance: a non-prod HC whose sleep window is exactly headroom's
// (window_h = 24 x sleep_window_days) must be served the sleep verdict, not
// the headroom verdict that an earlier pass left on the key.
//
// Pre-fix the sleep upsert carries `WHERE verdict = EXCLUDED.verdict`, so it
// never matches the headroom row, the write is withheld, and the surviving row
// expires 24h later — every day, forever.
func TestSleepDisplacesHeadroomOnTheAlignedWindow_1170(t *testing.T) {
	org := testutil.TestOrgID + "-p1170-aligned"
	hc := sHC1
	pool := sleepFixture(t, org, hc, hcTierNonProd, bhSignatureHosted(300, 0), -1, true)
	ctx := context.Background()

	// The alignment the finding names: 168h of headroom window, 7 whole days of
	// sleep window. Both truncate to midnight, so both key the same row.
	require.NoError(t, engine.UpsertThresholdOverrides(ctx, pool, org, "hcp-correlation", map[string]json.RawMessage{
		"window_h":          json.RawMessage(`168`),
		"sleep_window_days": json.RawMessage(`7`),
	}))
	engine.InvalidateThresholdCache(org, "hcp-correlation")

	windowEnd := time.Now().UTC().Truncate(24 * time.Hour)
	windowStart := windowEnd.AddDate(0, 0, -7)
	seedAdvisoryVerdict(t, ctx, pool, org, hc, sMgmt1, advisoryVerdict, windowStart, windowEnd)

	loss := metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(sleepVerdict, advisoryVerdict)
	lossBefore := promtest.ToFloat64(loss)

	fired, err := RunSleepCandidateCycle(ctx, pool)
	require.NoError(t, err)

	assert.Equal(t, 1, fired,
		"the sleep advisory must be written on the window it shares with headroom")
	assert.Equal(t, sleepVerdict, advisoryVerdictAt(t, ctx, pool, org, hc, windowStart),
		"schedule_nonprod_sleep was dropped for do_not_add_workers_first, a verdict it outranks")
	assert.Equal(t, lossBefore+1, promtest.ToFloat64(loss),
		"the displacement is counted once as kept=sleep, dropped=headroom")

	// The surviving row must carry the sleep rule's evidence, not the seeded
	// placeholder: a pass on the wrong row would be indistinguishable otherwise.
	advs := sleepAdvisories(t, ctx, pool, org)
	require.Len(t, advs, 1)
	assert.NotContains(t, advs[0]["signals"], "seeded_by_test",
		"the sleep write must refresh the row's evidence, not leave the headroom row's")
}

// TestHeadroomCannotDisplaceSleep_1170 is ENGINE-05's mechanism under a stated
// precedence: headroom evaluates the same key as a stored sleep verdict and
// must leave it alone, counting the withheld write.
//
// Pre-fix the headroom write is an unconditional upsert, so it replaces the
// sleep verdict with no collision event — the sleep recommendation disappears
// silently.
func TestHeadroomCannotDisplaceSleep_1170(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-p1170-mirror"
	hc := "eeeeeeee-1170-0000-0000-000000000001"

	windowStart := corrFireWindow()
	seedWindowPair(t, ctx, pool, orgID, hc, windowStart, 0.8, 2000)
	seedBaselineWeek(t, ctx, pool, orgID, hc, windowStart)
	seedHCManagement(t, ctx, pool, orgID, hc)
	seedNodeRecs(t, ctx, pool, orgID, hc, "{}")
	seedAdvisoryVerdict(t, ctx, pool, orgID, hc, corrMgmt, sleepVerdict, windowStart, windowStart.Add(time.Hour))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hcp_correlation_advisories WHERE org_id = $1`, orgID)
	})

	loss := metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(sleepVerdict, advisoryVerdict)
	lossBefore := promtest.ToFloat64(loss)

	res, err := RunCycle(ctx, pool)
	require.NoError(t, err)

	assert.Equal(t, sleepVerdict, advisoryVerdictAt(t, ctx, pool, orgID, hc, windowStart),
		"the headroom write replaced a sleep verdict it does not outrank")
	assert.Equal(t, lossBefore+1, promtest.ToFloat64(loss),
		"the withheld headroom write is counted as kept=sleep, dropped=headroom")
	assert.Equal(t, 0, res.Fired, "a withheld write is not a fired advisory")
}

// TestZombieDisplacesHeadroom_1170 pins the top of the order: the strongest
// verdict replaces a headroom row on the same key and the replacement is
// counted. (zombie-over-sleep is pinned by TestVerdictCollision_*.)
func TestZombieDisplacesHeadroom_1170(t *testing.T) {
	org := testutil.TestOrgID + "-p1170-zombie"
	pool := zombieFixture(t, org, zMgmt1, zHC1, idleHosted(0, nil), mgmtOn())
	ctx := context.Background()

	windowEnd := time.Now().UTC().Truncate(24 * time.Hour)
	windowStart := windowEnd.AddDate(0, 0, -14)
	seedAdvisoryVerdict(t, ctx, pool, org, zHC1, zMgmt1, advisoryVerdict, windowStart, windowEnd)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hcp_correlation_advisories WHERE org_id = $1`, org)
	})

	won := metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(zombieVerdict, advisoryVerdict)
	before := promtest.ToFloat64(won)

	fired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, 1, fired)

	assert.Equal(t, zombieVerdict, advisoryVerdictAt(t, ctx, pool, org, zHC1, windowStart),
		"the strongest verdict must hold the window")
	assert.GreaterOrEqual(t, promtest.ToFloat64(won), before+1,
		"the replacement is counted as kept=zombie, dropped=headroom")
}

// TestAdvisoryPrecedenceTable_1170 pins the table itself: every verdict the
// serving API maps (hcpAdvisoryDetails in internal/api) is ranked exactly once,
// ranks are distinct so "equal ranks" cannot exist as an unstated tie, the
// order is the one the issue's acceptance requires, and the api-tax verdict is
// outside the set because its key (hc_cluster_id = ”) is disjoint.
func TestAdvisoryPrecedenceTable_1170(t *testing.T) {
	served := []string{zombieVerdict, sleepVerdict, advisoryVerdict}

	seen := map[int]string{}
	for _, v := range served {
		rank, known := advisoryRankOf(v)
		require.True(t, known, "served verdict %q has no precedence: a window it shares with another rule is undecided", v)
		require.Greater(t, rank, 0)
		other, dup := seen[rank]
		require.False(t, dup, "%q and %q share rank %d: a collision between them has no stated winner", other, v, rank)
		seen[rank] = v
	}

	zRank, _ := advisoryRankOf(zombieVerdict)
	sRank, _ := advisoryRankOf(sleepVerdict)
	hRank, _ := advisoryRankOf(advisoryVerdict)
	assert.Greater(t, zRank, sRank, "sleep must yield to zombie (acceptance case 3)")
	assert.Greater(t, sRank, hRank,
		"sleep keys once a day and headroom once an hour: yielding costs headroom 1 of 24 keys, the reverse starves sleep")

	assert.False(t, func() bool { _, ok := advisoryRankOf(apiTaxVerdict); return ok }(),
		"tune_noisy_webhook writes hc_cluster_id = '' — ranking it would pretend two disjoint keys collide")

	// The SQL guard is rendered from the same table, so a verdict added to the
	// Go table but missing from the CASE (or vice versa) is caught here.
	for _, v := range served {
		rank, _ := advisoryRankOf(v)
		assert.Contains(t, advisoryRankCase, fmt.Sprintf("WHEN '%s' THEN %d", v, rank),
			"the SQL guard lost the rank for %q", v)
	}
	assert.Contains(t, advisoryRankCase, "ELSE 2147483647 END",
		"an unranked stored verdict must never be displaced")
}

// TestUnknownStoredVerdictIsNeverDisplaced_1170 pins the rollback guard: a row
// written by a newer binary carries a verdict this binary cannot rank. Ranking
// it bottom would let a rollback clobber it, unbounded until the newer binary
// writes again; the guard withholds instead and counts the withheld write.
func TestUnknownStoredVerdictIsNeverDisplaced_1170(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID + "-p1170-unknown"
	hc := "eeeeeeee-1170-0000-0000-000000000002"
	const future = "verdict_from_a_newer_binary"

	windowStart := corrFireWindow()
	windowEnd := windowStart.Add(time.Hour)
	seedAdvisoryVerdict(t, ctx, pool, orgID, hc, corrMgmt, future, windowStart, windowEnd)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hcp_correlation_advisories WHERE org_id = $1`, orgID)
	})

	collisions := metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(future, zombieVerdict)
	before := promtest.ToFloat64(collisions)

	wrote, err := writeAdvisoryRow(ctx, pool, advisoryRow{
		orgID: orgID, hcID: hc, mgmtCluster: corrMgmt,
		verdict: zombieVerdict, confidence: "high",
		windowStart: windowStart, windowEnd: windowEnd,
		nSignals:  []string{"seeded_by_test"},
		expiresAt: windowEnd.Add(24 * time.Hour),
	})
	require.NoError(t, err)
	assert.False(t, wrote, "the top-ranked verdict must still yield to a verdict this binary cannot rank")

	assert.Equal(t, future, advisoryVerdictAt(t, ctx, pool, orgID, hc, windowStart),
		"an unranked stored verdict was displaced — a rollback would clobber newer-binary output")
	assert.Equal(t, before+1, promtest.ToFloat64(collisions),
		"the withheld write is counted as kept=<unknown>, dropped=zombie")
}
