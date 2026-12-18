package ingestion

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1171 (DATA-03): Flush's no-rows early return is a third exit path that must
// still surface a construction-time auxiliary failure. A header-only file (a
// legitimate empty report) reached that return, and pre-fix it returned nil —
// the prune degradation vanished because no primary write followed.
func TestContainerBatch_NoRowsFlushStillReportsDeferredPruneFailure(t *testing.T) {
	enableBusinessHoursForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-prune-norows"
	clusterUUID := testutil.TestClusterUUID

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_container_digests WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	// A disabled schedule means the cache exists but produces no BH digests —
	// the prune trigger.
	require.NoError(t, bhschedule.UpsertSchedule(ctx, pool, bhschedule.Schedule{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "",
		Timezone: "UTC", Days: []string{"monday"},
		StartTime: "08:00", EndTime: "17:00", OffHoursWeight: 0.0, Enabled: false,
	}))
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:    time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC),
		OrgID:         orgID,
		ClusterUUID:   clusterUUID,
		Namespace:     "stale-bh",
		Workload:      "wl-stale",
		WorkloadType:  "Deployment",
		ContainerName: "ctr-stale",
		ScheduleType:  "business_hours",
		SampleCount:   1,
	})
	testutil.RejectTableDeletesFor(t, ctx, pool, "daily_container_digests", clusterUUID)

	batch, err := NewContainerDigestBatch(ctx, pool, orgID, clusterUUID, "manifest-prune-norows", ParseDigestOptions{})
	require.NoError(t, err, "the prune failure is auxiliary at construction")

	// Header only: no data rows, so Flush takes its early return.
	_, err = batch.AddFile(ctx, strings.NewReader(csvHeader+"\n"))
	require.NoError(t, err)
	flushErr := batch.Flush(ctx)
	require.Error(t, flushErr, "a no-op flush must not report clean success while a prune failed")

	var aux *AuxiliaryError
	require.True(t, errors.As(flushErr, &aux),
		"the deferred prune failure must come back as an *AuxiliaryError so the caller treats it as non-fatal, got %v", flushErr)
	require.Len(t, aux.Failures, 1)
	assert.Equal(t, "business_hours_prune", aux.Failures[0].Domain)
	assert.Nil(t, aux.Fatal, "a prune failure is auxiliary only: it must not fail the file")

	deferred := batch.DeferredAuxiliaryFailures()
	require.NotNil(t, deferred, "the degradation stays visible to a caller that never writes")
	assert.Equal(t, "business_hours_prune", deferred.Failures[0].Domain)
}
