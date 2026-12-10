package reship

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1161 S28-01 (writer half): the marker is a system row, not an override.
// ClearReshipPending used to only null reship_pending_since, so the marker
// survived the reship that created it as a disabled cluster row and stopped
// business-hours digests for every cluster the org change touched.
func TestClearReshipPending_RemovesMarkerAndRestoresOrgInheritance(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-reship-1161-markers"
	clusterID := uuid.MustParse(testutil.TestClusterUUID)
	cleanupReshipSchedules(t, pool, orgID)
	t.Cleanup(func() { cleanupReshipSchedules(t, pool, orgID) })

	seedOrgDefaultRow(t, pool, orgID)
	require.NoError(t, MarkReshipPending(ctx, pool, orgID, clusterID))

	var marker bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT reship_marker FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, clusterID.String()).Scan(&marker))
	require.True(t, marker, "MarkReshipPending must insert a system marker row")

	require.NoError(t, ClearReshipPending(ctx, pool, orgID, clusterID))

	var rows int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterID.String()).Scan(&rows))
	assert.Equal(t, 0, rows,
		"the reship marker must be removed when the reship completes; a surviving row becomes a disabled cluster override")

	cache, err := bhschedule.LoadSchedules(ctx, pool, orgID, clusterID.String())
	require.NoError(t, err)
	sched, source := cache.ResolveWithSource("apps")
	assert.Equal(t, "org", source, "the cluster must fall back to the org default after reship")
	assert.True(t, sched.Enabled)
	assert.True(t, cache.ProducesBusinessHoursDigests(),
		"business-hours digests must resume for the cluster after reship")
}

// The same clear must leave a real override alone: it is the customer's row,
// not the machinery's, and a reship completing is not a reason to drop it.
func TestClearReshipPending_KeepsRealOverride(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-reship-1161-override"
	clusterID := uuid.MustParse(testutil.TestClusterUUID)
	cleanupReshipSchedules(t, pool, orgID)
	t.Cleanup(func() { cleanupReshipSchedules(t, pool, orgID) })

	seedOrgDefaultRow(t, pool, orgID)
	seedBHScheduleRow(t, pool, orgID, clusterID.String())
	require.NoError(t, MarkReshipPending(ctx, pool, orgID, clusterID))

	var marker bool
	var pending *string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT reship_marker, reship_pending_since::text FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, clusterID.String()).Scan(&marker, &pending))
	assert.False(t, marker, "re-arming a real override must not turn it into a system row")
	require.NotNil(t, pending, "re-arming must still mark the override pending")

	require.NoError(t, ClearReshipPending(ctx, pool, orgID, clusterID))

	var enabled, stillMarker bool
	var stillPending *string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT enabled, reship_marker, reship_pending_since::text
		FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, clusterID.String()).Scan(&enabled, &stillMarker, &stillPending))
	assert.True(t, enabled, "the customer's override must survive reship completion")
	assert.False(t, stillMarker)
	assert.Nil(t, stillPending, "reship completion clears the pending flag on the real row")

	cache, err := bhschedule.LoadSchedules(ctx, pool, orgID, clusterID.String())
	require.NoError(t, err)
	sched, source := cache.ResolveWithSource("apps")
	assert.Equal(t, "cluster", source)
	assert.True(t, sched.Enabled)
}

// seedOrgDefaultRow writes the org default the cluster inherits when its marker
// row is gone.
func seedOrgDefaultRow(t *testing.T, pool *pgxpool.Pool, orgID string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO business_hours_schedules (
			org_id, cluster_uuid, namespace, timezone, days, start_time, end_time,
			off_hours_weight, enabled
		) VALUES ($1, $2::uuid, '', 'UTC',
			ARRAY['monday','tuesday','wednesday','thursday','friday'], '08:00', '17:00', 0, true)
		ON CONFLICT (org_id, cluster_uuid, namespace) DO NOTHING`,
		orgID, bhschedule.OrgClusterSentinelUUID)
	require.NoError(t, err)
}
