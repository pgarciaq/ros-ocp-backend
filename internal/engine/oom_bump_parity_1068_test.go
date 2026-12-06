package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1068: ROS_OOM_BASE_BUMP / ROS_OOM_MAX_BUMP must reach the business-hours
// stream. Before the fix recommendContainerStream built its memory config from
// OOMConfig{}, so the stream kept the compiled 0.15/1.60 defaults while the
// all-hours path applied the operator's values: the same container, with the
// same digests, got a smaller business-hours memory request.
//
// Both streams are fed identical digests on purpose — only the OOM parameters
// can make the two memory requests differ.
func TestEnrichBusinessHours_MemoryUsesResolvedOOMBump(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	enableBusinessHoursForTest(t)
	t.Setenv("ROS_OOM_BASE_BUMP", "0.50")
	t.Setenv("ROS_OOM_MAX_BUMP", "2.0")
	config.ResetForTest()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-oom-" + t.Name()
	seedWeekdayBHSchedule(t, pool, orgID)
	end := testutil.BaseDate.AddDate(0, 0, 6)

	// 3 OOM kills in the trailing day: the resolved parameters give
	// 1 + 0.50*log2(1+3) = 2.0 (capped at 2.0), the compiled defaults 1.3.
	for i := 0; i < 7; i++ {
		for _, scheduleType := range []string{"all_hours", "business_hours"} {
			row := testutil.ContainerDigestRow{
				BucketDate:       testutil.BaseDate.AddDate(0, 0, i),
				OrgID:            orgID,
				ClusterUUID:      testutil.TestClusterUUID,
				Namespace:        testutil.TestNamespace,
				Workload:         testutil.TestWorkload,
				WorkloadType:     testutil.TestWorkloadType,
				ContainerName:    testutil.TestContainer,
				CPUUsageP95MC:    100,
				MemRequestP95KiB: 524288,
				MemUsageP50KiB:   400000,
				MemUsageP95KiB:   500000,
				MemUsageMaxKiB:   520000,
				MemUsageMeanKiB:  420000,
				SampleCount:      96,
				ScheduleType:     scheduleType,
			}
			if i == 6 {
				row.OOMCountSum = 3
			}
			testutil.SeedContainerDigest(t, pool, row)
		}
	}

	allRecs, err := RecommendAllWorkloads(ctx, pool, orgID, testutil.TestClusterUUID, testutil.BaseDate, end,
		OOMConfig{BaseBump: 0.50, MaxBump: 2.0})
	require.NoError(t, err)

	native := buildNativeFromRecs(allRecs)
	require.NoError(t, EnrichNativeContainerResultsWithBusinessHours(ctx, pool, orgID, native))

	var allHoursMem int64
	for _, r := range allRecs {
		if r.Term == "short" && r.Engine == "cost" {
			allHoursMem = r.RecMemRequestKiB
		}
	}
	bhMem := shortTermBusinessHoursMem(native)
	require.NotZero(t, allHoursMem, "fixture must produce an all-hours short/cost memory request")
	require.NotZero(t, bhMem, "fixture must produce a business-hours short/cost memory request")
	assert.Equal(t, allHoursMem, bhMem,
		"business-hours and all-hours memory requests must agree when both honour ROS_OOM_BASE_BUMP=0.50")

	// With the pinned parameters cleared the resolver yields the compiled
	// defaults again (1 + 0.15*log2(4) = 1.3). The gap is what the old call
	// site produced for every tenant.
	t.Setenv("ROS_OOM_BASE_BUMP", "")
	t.Setenv("ROS_OOM_MAX_BUMP", "")
	config.ResetForTest()

	defaultNative := buildNativeFromRecs(allRecs)
	require.NoError(t, EnrichNativeContainerResultsWithBusinessHours(ctx, pool, orgID, defaultNative))
	defaultBHMem := shortTermBusinessHoursMem(defaultNative)
	require.NotZero(t, defaultBHMem, "fixture must produce a business-hours request with default OOM parameters")
	assert.Less(t, defaultBHMem, bhMem,
		"a 0.50 OOM base bump must upsize memory past the compiled 0.15 default")
	assert.InDelta(t, 2.0/1.3, float64(bhMem)/float64(defaultBHMem), 0.05,
		"the business-hours memory request must scale by the configured bump ratio")
}

func shortTermBusinessHoursMem(native []model.NativeContainerResult) int64 {
	var mem int64
	for i := range native {
		term := native[i].Recommendations["short_term"]
		if term.Cost == nil || term.Cost.BusinessHours == nil || term.Cost.BusinessHours.MemRequestKiB == nil {
			continue
		}
		mem = *term.Cost.BusinessHours.MemRequestKiB
	}
	return mem
}
