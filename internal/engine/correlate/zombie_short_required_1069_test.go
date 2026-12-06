package correlate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1069: a requirement the window cannot satisfy used to be clamped DOWN to
// the window length, so the short lane fired on fewer covered pool-evidence
// days than configured — the lenient direction. The tenant API rejects the
// pair (validateHCPCorrelationSettingsUpdate cross-checks it), so this path is
// reachable only through a ROS_HCP_* env override; it must evaluate nothing
// rather than silently loosen the operator's floor.
//
// The fixture fires with required = 3 (three covered all-zero pool days), and
// must go silent with required = 10 on the same evidence.
func TestZombieShort_UnsatisfiableRequiredDaysIsSilent(t *testing.T) {
	org := testutil.TestOrgID + "-z-short-unsat"
	pool := shortFixture(t, org, zShortMg, zShortHC, 3)
	ctx := context.Background()
	start := shortWindow()
	end := start.AddDate(0, 0, 3)
	c := zombieCandidate{orgID: org, clusterUUID: zShortMg, hcID: zShortHC}

	// Control: the fixture is capable of firing.
	fired, err := evaluateZombieShortForHC(ctx, pool, c, start, end, Policy{
		ZombieShortWindowDays:   3,
		ZombieShortRequiredDays: 3,
		ZombieIdleCPUFloorMC:    10,
	})
	require.NoError(t, err)
	require.True(t, fired, "fixture: 3 covered all-zero pool days fire at required=3")
	require.Len(t, shortAdvisories(t, ctx, pool, org), 1)

	_, err = pool.Exec(ctx, `DELETE FROM hcp_correlation_advisories WHERE org_id = $1`, org)
	require.NoError(t, err)

	fired, err = evaluateZombieShortForHC(ctx, pool, c, start, end, Policy{
		ZombieShortWindowDays:   3,
		ZombieShortRequiredDays: 10,
		ZombieIdleCPUFloorMC:    10,
	})
	require.NoError(t, err)
	assert.False(t, fired,
		"required=10 in a 3-day window can never be satisfied — the lane must not fire on 3 covered days")
	assert.Empty(t, shortAdvisories(t, ctx, pool, org))
}
