package bhschedule

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1173 (V21-LEG5-API-B-05): the PUT handler used to read the stored `enabled`
// and write it back. Two PUTs that both omit the key then race: the one whose
// read happened before the other's commit revives the value it read, undoing a
// disable (or an enable) the concurrent caller did commit.
//
// The fix moves "leave it alone" into the statement, so the write cannot carry
// a value the caller never sent. This test replays the interleaving with the
// stale value in hand, exactly as the old handler held it.
func TestUpsertScheduleRequested_OmittedEnabledKeepsAnotherWritersValue(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-lost-update-" + t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	base := Schedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID,
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", Enabled: true,
	}
	require.NoError(t, UpsertSchedule(ctx, pool, base))

	// What the pre-fix handler read before writing.
	stale, err := LoadScheduleAtScope(ctx, pool, orgID, OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	require.NotNil(t, stale)
	require.True(t, stale.Enabled, "fixture must start enabled")

	// A concurrent PUT with an explicit disable commits after that read.
	disabled := false
	_, err = UpsertScheduleRequested(ctx, pool, base, &disabled)
	require.NoError(t, err)

	// The first PUT omits `enabled`. Its struct still carries the stale read,
	// which is exactly what the old code wrote back.
	effective, err := UpsertScheduleRequested(ctx, pool, base, nil)
	require.NoError(t, err)

	assert.False(t, effective,
		"an omitted enabled must keep the value the concurrent writer committed, not the value read before it")
	stored, err := LoadScheduleAtScope(ctx, pool, orgID, OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.False(t, stored.Enabled, "the stored row must stay disabled")
}

// A scope with no stored row takes the caller's resolved default: an omitted
// `enabled` starts the schedule enabled, as the PUT contract documents.
func TestUpsertScheduleRequested_InsertUsesResolvedDefaultWhenOmitted(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-insert-default-" + t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	sched := Schedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID,
		Timezone: "UTC", Days: []string{"monday"},
		StartTime: "08:00", EndTime: "17:00", Enabled: true,
	}
	effective, err := UpsertScheduleRequested(ctx, pool, sched, nil)
	require.NoError(t, err)
	assert.True(t, effective, "a new scope with no explicit enabled takes the resolved default")

	stored, err := LoadScheduleAtScope(ctx, pool, orgID, OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.True(t, stored.Enabled)
}

// An explicit value always applies, and is reported back as the effective one.
func TestUpsertScheduleRequested_ExplicitValueWins(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-explicit-" + t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	sched := Schedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID,
		Timezone: "UTC", Days: []string{"monday"},
		StartTime: "08:00", EndTime: "17:00", Enabled: true,
	}
	require.NoError(t, UpsertSchedule(ctx, pool, sched))

	disabled := false
	effective, err := UpsertScheduleRequested(ctx, pool, sched, &disabled)
	require.NoError(t, err)
	assert.False(t, effective)

	stored, err := LoadScheduleAtScope(ctx, pool, orgID, OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.False(t, stored.Enabled)
}
