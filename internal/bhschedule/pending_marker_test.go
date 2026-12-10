package bhschedule

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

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

// A marker row still in flight (reship running) must not shadow the org
// schedule: DELETE has to keep falling back to org defaults.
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

	seedEnabledOrgDefault(t, pool, orgID)
	insertMarkerRow(t, pool, orgID, cluster, true)

	assertMarkerInvisible(t, pool, orgID, cluster)
}

// #1161 S28-01 (reader half): the marker's pending flag was the only thing that
// distinguished it from an override, and ClearReshipPending removed that flag
// without removing the row. A completed reship therefore left a disabled
// cluster override that stopped business-hours digests for the cluster.
// The marker bit is durable, so the row stays invisible after the reship ends.
func TestLoadSchedules_SkipsCompletedReshipMarker(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-completed-marker-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	seedEnabledOrgDefault(t, pool, orgID)
	insertMarkerRow(t, pool, orgID, cluster, false)

	assertMarkerInvisible(t, pool, orgID, cluster)
}

// #1161 (SVC-B-05): a real disabled override keeps winning while its own
// reship is pending. The pending flag must not downgrade a customer row — the
// pre-fix loader dropped any marker-shaped row that carried it, so a cluster
// admin's disabled override silently became the enabled org schedule.
func TestLoadSchedules_DisabledClusterOverrideSurvivesPendingReship(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-pending-override-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	seedEnabledOrgDefault(t, pool, orgID)
	require.NoError(t, UpsertSchedule(ctx, pool, Schedule{
		OrgID: orgID, ClusterUUID: cluster,
		Timezone: PendingMarkerTimezone, Days: PendingMarkerDays,
		StartTime: PendingMarkerStart, EndTime: PendingMarkerEnd,
		OffHoursWeight: 0, Enabled: false,
	}))
	// The reship that a cluster PUT triggers re-arms the row it found.
	_, err := pool.Exec(ctx, `
		UPDATE business_hours_schedules
		SET reship_pending_since = NOW()
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, cluster)
	require.NoError(t, err)

	cache, err := LoadSchedules(ctx, pool, orgID, cluster)
	require.NoError(t, err)

	sched, source := cache.ResolveWithSource("apps")
	assert.Equal(t, "cluster", source, "a pending reship must not turn a real override into a marker")
	assert.False(t, sched.Enabled)
	assert.False(t, cache.ProducesBusinessHoursDigests())
}

// #1161 S28-02 (write path): LoadScheduleAtScope answers "what is stored at
// this scope". A marker row is system state, so a scope that only carries one
// must read as having no stored settings — otherwise an omitted `enabled` on
// the next PUT inherits the marker's false.
func TestLoadScheduleAtScope_IgnoresReshipMarker(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-scope-marker-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	insertMarkerRow(t, pool, orgID, cluster, false)

	stored, err := LoadScheduleAtScope(ctx, pool, orgID, cluster, "")
	require.NoError(t, err)
	assert.Nil(t, stored, "a reship marker is not a stored schedule override")

	// Deleting the scope must not report a successful delete of a customer row
	// that never existed.
	err = DeleteSchedule(ctx, pool, orgID, cluster, "")
	assert.ErrorIs(t, err, pgx.ErrNoRows, "deleting a marker-only scope must be not-found")

	var markerStillThere bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT reship_marker FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, cluster).Scan(&markerStillThere))
	assert.True(t, markerStillThere, "DELETE must not remove a system row it does not own")

	// A real row at the same scope is still readable, including when it carries
	// the marker shape — shape is not identity (#1068).
	require.NoError(t, UpsertSchedule(ctx, pool, Schedule{
		OrgID: orgID, ClusterUUID: cluster,
		Timezone: PendingMarkerTimezone, Days: PendingMarkerDays,
		StartTime: PendingMarkerStart, EndTime: PendingMarkerEnd,
		OffHoursWeight: 0, Enabled: false,
	}))
	stored, err = LoadScheduleAtScope(ctx, pool, orgID, cluster, "")
	require.NoError(t, err)
	require.NotNil(t, stored, "a customer row of the marker shape is a stored override")
	assert.False(t, stored.Enabled)
}

// seedEnabledOrgDefault writes an enabled org default, so "the marker was
// ignored" is observable as inheritance of an enabled schedule.
func seedEnabledOrgDefault(t *testing.T, pool *pgxpool.Pool, orgID string) {
	t.Helper()
	require.NoError(t, UpsertSchedule(context.Background(), pool, Schedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID,
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "08:00", EndTime: "17:00", Enabled: true,
	}))
}

// insertMarkerRow writes the row MarkReshipPending inserts, including its
// reship_marker bit, with the pending flag either still set (reship in flight)
// or already cleared (reship completed — the pre-fix leftover).
func insertMarkerRow(t *testing.T, pool *pgxpool.Pool, orgID, cluster string, pending bool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO business_hours_schedules (
			org_id, cluster_uuid, namespace, timezone, days, start_time, end_time,
			off_hours_weight, enabled, reship_pending_since, reship_marker, updated_at
		) VALUES (
			$1, $2::uuid, '', $3, $4, $5::time, $6::time,
			0.0, false, CASE WHEN $7 THEN NOW() ELSE NULL END, true, NOW()
		)`,
		orgID, cluster, PendingMarkerTimezone, PendingMarkerDays,
		PendingMarkerStart, PendingMarkerEnd, pending)
	require.NoError(t, err)
}

// assertMarkerInvisible asserts the cluster resolves to the enabled org default
// through both loaders and produces business-hours digests.
func assertMarkerInvisible(t *testing.T, pool *pgxpool.Pool, orgID, cluster string) {
	t.Helper()
	ctx := context.Background()

	cache, err := LoadSchedules(ctx, pool, orgID, cluster)
	require.NoError(t, err)
	sched, source := cache.ResolveWithSource("apps")
	assert.Equal(t, "org", source, "a reship marker must not shadow the org default")
	assert.True(t, sched.Enabled, "the cluster must inherit the enabled org schedule")
	assert.True(t, cache.ProducesBusinessHoursDigests(),
		"the cluster must keep producing business-hours digests")
	assert.True(t, cache.ProducesNodeBusinessHoursDigests())

	byCluster, err := LoadSchedulesForClusters(ctx, pool, orgID, []string{cluster})
	require.NoError(t, err)
	require.NotNil(t, byCluster[cluster])
	_, batchSource := byCluster[cluster].ResolveWithSource("apps")
	assert.Equal(t, "org", batchSource, "the batch loader must agree with the single-cluster loader")
	assert.True(t, byCluster[cluster].ProducesBusinessHoursDigests())
}
