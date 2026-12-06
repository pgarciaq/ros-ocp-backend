package bhschedule

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestIsPendingMarkerStub(t *testing.T) {
	stub := Schedule{
		Namespace:      "",
		Timezone:       PendingMarkerTimezone,
		Days:           PendingMarkerDays,
		StartTime:      PendingMarkerStart,
		EndTime:        PendingMarkerEnd,
		OffHoursWeight: 0,
		Enabled:        false,
	}
	assert.True(t, IsPendingMarkerStub(stub, true))

	real := Schedule{
		Namespace: "",
		Timezone:  "America/New_York",
		Days:      []string{"monday"},
		StartTime: "08:00",
		EndTime:   "17:00",
		Enabled:   false,
	}
	assert.False(t, IsPendingMarkerStub(real, true))

	// #1068: the placeholder shape is valid tenant input. Without the pending
	// timestamp the row is a real (disabled) override, not a marker.
	assert.False(t, IsPendingMarkerStub(stub, false),
		"a disabled override of the placeholder shape must not be discarded")
}

// #1068: a cluster-level override with enabled:false blocks org inheritance
// even when its fields coincide with the reship-pending marker shape. Before
// the fix LoadSchedules dropped it as a "stub", so the cluster inherited an
// enabled org schedule the cluster admin had explicitly disabled.
func TestLoadSchedules_DisabledClusterOverrideBlocksOrgInheritance(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-disabled-cluster-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	require.NoError(t, UpsertSchedule(ctx, pool, Schedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID,
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", Enabled: true,
	}))
	require.NoError(t, UpsertSchedule(ctx, pool, Schedule{
		OrgID: orgID, ClusterUUID: cluster,
		Timezone: PendingMarkerTimezone, Days: PendingMarkerDays,
		StartTime: PendingMarkerStart, EndTime: PendingMarkerEnd,
		OffHoursWeight: 0, Enabled: false,
	}))

	cache, err := LoadSchedules(ctx, pool, orgID, cluster)
	require.NoError(t, err)

	sched, source := cache.ResolveWithSource("apps")
	assert.Equal(t, "cluster", source, "the disabled cluster row must win over the org default")
	assert.False(t, sched.Enabled)
	assert.False(t, cache.ProducesBusinessHoursDigests(),
		"a disabled cluster override must stop business-hours digests, not inherit the enabled org row")
	assert.False(t, cache.ProducesNodeBusinessHoursDigests())

	byCluster, err := LoadSchedulesForClusters(ctx, pool, orgID, []string{cluster})
	require.NoError(t, err)
	require.NotNil(t, byCluster[cluster])
	assert.False(t, byCluster[cluster].ProducesBusinessHoursDigests(),
		"the batch loader must agree with the single-cluster loader")
}

// The same shape *with* a reship-pending timestamp is a marker: masu reship has
// not completed, so the cluster must keep inheriting the org schedule and
// DELETE must still fall back to it.
func TestLoadSchedules_SkipsReshipPendingMarker(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-pending-marker-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	require.NoError(t, UpsertSchedule(ctx, pool, Schedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID,
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", Enabled: true,
	}))
	_, err := pool.Exec(ctx, `
		INSERT INTO business_hours_schedules (
			org_id, cluster_uuid, namespace, timezone, days, start_time, end_time,
			off_hours_weight, enabled, reship_pending_since, updated_at
		) VALUES ($1, $2::uuid, '', $3, $4, $5::time, $6::time, 0.0, false, NOW(), NOW())`,
		orgID, cluster, PendingMarkerTimezone, PendingMarkerDays, PendingMarkerStart, PendingMarkerEnd)
	require.NoError(t, err)

	cache, err := LoadSchedules(ctx, pool, orgID, cluster)
	require.NoError(t, err)

	sched, source := cache.ResolveWithSource("apps")
	assert.Equal(t, "org", source, "the marker row must not shadow the org default")
	assert.True(t, sched.Enabled)
	assert.True(t, cache.ProducesBusinessHoursDigests())
}
