package correlate

import (
	"context"
	"encoding/json"
	"testing"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1084: the zombie and sleep rules share one advisory key per window, so with
// overlapping floors (z_idle_cpu_floor_mc > sleep_bh_activity_floor_mc) one
// verdict must lose. The documented survivor is zombie — the stricter verdict
// ("below this, the cluster is unused") — and the collision is counted, so the
// outcome never depends on which cycle runs first.

// The floors below are what an env-var-only deployment can hold
// (ROS_HCP_* bypasses the PUT validator): z_idle 400 > sleep BH floor 10. The
// seeded HC's day peak (200) sits between them, so both predicates match.

func TestVerdictCollision_ZombieThenSleep_KeepsZombie(t *testing.T) {
	org := testutil.TestOrgID + "-s-collide-a"
	hc := sHC7
	pool := sleepFixture(t, org, hc, hcTierNonProd, bhSignatureHosted(300, 0), -1, true)
	ctx := context.Background()

	// Overlapping floors, as an env-var-only deployment can hold them: the
	// PUT validator rejects this pair, UpsertThresholdOverrides bypasses it.
	require.NoError(t, engine.UpsertThresholdOverrides(ctx, pool, org, "hcp-correlation", map[string]json.RawMessage{
		"z_idle_cpu_floor_mc":        json.RawMessage(`400`),
		"sleep_bh_activity_floor_mc": json.RawMessage(`10`),
	}))
	engine.InvalidateThresholdCache(org, "hcp-correlation")

	// Daily peak 200 < z_idle 400 (zombie idle) while the sleep evidence's BH
	// peak 300 >= 10 (sleep active), so both rules match the same window.
	zStart, _ := sleepWindow()
	for i := 0; i < 14; i++ {
		day := zStart.AddDate(0, 0, i).Format("2006-01-02")
		seedZombieDigestDay(t, ctx, pool, org, sMgmt1, day,
			map[nswl]zombieWorkloadDay{{"clusters-s9", "kube-apiserver"}: {usage: 50, req: 500}})
		seedZombieDigestDay(t, ctx, pool, org, hc, day,
			map[nswl]zombieWorkloadDay{{"demo-app", "web"}: {usage: 200, req: -1}})
	}

	collisions := metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(zombieVerdict, sleepVerdict)
	before := promtest.ToFloat64(collisions)

	zFired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, 1, zFired, "the idle predicate matches: peak 200 < floor 400")

	sFired, err := RunSleepCandidateCycle(ctx, pool)
	require.NoError(t, err)
	assert.Equal(t, 0, sFired, "the sleep write yields to the zombie verdict holding the window")

	var rows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM hcp_correlation_advisories WHERE org_id = $1`, org).Scan(&rows))
	require.Equal(t, 1, rows, "one advisory per window: the sleep row is not written")

	var verdict string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT verdict FROM hcp_correlation_advisories WHERE org_id = $1`, org).Scan(&verdict))
	assert.Equal(t, zombieVerdict, verdict, "the documented survivor is the stricter verdict")

	assert.Equal(t, before+1, promtest.ToFloat64(collisions),
		"the withheld sleep write is counted (kept=zombie, dropped=sleep)")
}

// TestVerdictCollision_SleepThenZombie_ZombieReplaces pins order independence:
// if the sleep verdict is already stored, the zombie write still wins and the
// replacement is counted. Cycle order must not decide the outcome.
func TestVerdictCollision_SleepThenZombie_ZombieReplaces(t *testing.T) {
	org := testutil.TestOrgID + "-s-collide-b"
	hc := sHC8
	pool := sleepFixture(t, org, hc, hcTierNonProd, bhSignatureHosted(300, 0), -1, true)
	ctx := context.Background()

	require.NoError(t, engine.UpsertThresholdOverrides(ctx, pool, org, "hcp-correlation", map[string]json.RawMessage{
		"z_idle_cpu_floor_mc":        json.RawMessage(`400`),
		"sleep_bh_activity_floor_mc": json.RawMessage(`10`),
	}))
	engine.InvalidateThresholdCache(org, "hcp-correlation")

	zStart, _ := sleepWindow()
	for i := 0; i < 14; i++ {
		day := zStart.AddDate(0, 0, i).Format("2006-01-02")
		seedZombieDigestDay(t, ctx, pool, org, sMgmt1, day,
			map[nswl]zombieWorkloadDay{{"clusters-s9", "kube-apiserver"}: {usage: 50, req: 500}})
		seedZombieDigestDay(t, ctx, pool, org, hc, day,
			map[nswl]zombieWorkloadDay{{"demo-app", "web"}: {usage: 200, req: -1}})
	}

	collisions := metrics.HCPAdvisoryVerdictCollisionsTotal.WithLabelValues(zombieVerdict, sleepVerdict)
	before := promtest.ToFloat64(collisions)

	sFired, err := RunSleepCandidateCycle(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, 1, sFired, "sleep matches first in this order")

	var verdict string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT verdict FROM hcp_correlation_advisories WHERE org_id = $1`, org).Scan(&verdict))
	require.Equal(t, sleepVerdict, verdict)

	zFired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, 1, zFired, "the zombie predicate matches the same window")

	require.NoError(t, pool.QueryRow(ctx,
		`SELECT verdict FROM hcp_correlation_advisories WHERE org_id = $1`, org).Scan(&verdict))
	assert.Equal(t, zombieVerdict, verdict, "the stricter verdict replaces the stored one, whatever the cycle order")

	var rows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM hcp_correlation_advisories WHERE org_id = $1`, org).Scan(&rows))
	assert.Equal(t, 1, rows, "still at most one advisory per window")

	assert.Equal(t, before+1, promtest.ToFloat64(collisions),
		"the replacement is counted (kept=zombie, dropped=sleep)")
}
