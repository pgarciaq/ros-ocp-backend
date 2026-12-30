package ingestion

// #1231 shrink-guard tests for the librobne container writer API: the
// approved API change makes WriteContainerDigests / WriteContainerDigestsWithSchedule /
// WriteRows return (skipped, err). librobne has no prometheus dependency —
// it only counts and returns; the robne CLI logs the count, the rosocp
// processor path increments rosocp_digest_shrink_skips_total{grain="container"}
// (pinned in container_shrink_guard_test.go through upsertContainerDigests).
//
// These tests exercise the same statement the processor path uses
// (queueDigestInsert), through the real database.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// containerShrinkKeyedDigest builds one CLI-shaped container digest row.
func containerShrinkKeyedDigest(t *testing.T, sampleCount int64, usageMean int64) types.KeyedDigest {
	t.Helper()
	return types.KeyedDigest{
		Key: types.ContainerKey{
			Namespace:     "ns-shrink",
			Workload:      "api",
			WorkloadType:  "deployment",
			ContainerName: "api",
		},
		Row: types.DigestRow{
			BucketDate:     mustParseShrinkDay(t, containerShrinkDay),
			SampleCount:    sampleCount,
			CPUUsageMeanMC: usageMean,
		},
	}
}

// TestContainerDigestShrinkWriteRows_ReturnsSkipCount pins the librobne API:
// the writer returns exactly the number of refused rows — 1 on a shrink,
// 0 on an equal-count or larger replacement (an insert or an update is never
// a skip).
func TestContainerDigestShrinkWriteRows_ReturnsSkipCount(t *testing.T) {
	orgID := "org-ctr-api-skips"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	cluster := testutil.TestClusterUUID

	// Insert: no skip.
	skipped, err := pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster,
		[]types.KeyedDigest{containerShrinkKeyedDigest(t, 24, 1000)})
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "an insert is not a skip")

	// Shrink: 4 samples against a stored 24-sample day — refused.
	skipped, err = pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster,
		[]types.KeyedDigest{containerShrinkKeyedDigest(t, 4, 9000)})
	require.NoError(t, err)
	assert.Equal(t, 1, skipped, "a refused shrink must be returned as one skip")
	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "the refused delivery must not shrink the stored day")
	assert.Equal(t, int64(1000), row.usageMean)

	// Equal count: replaces, no skip.
	skipped, err = pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster,
		[]types.KeyedDigest{containerShrinkKeyedDigest(t, 24, 5000)})
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "an equal-count replacement is not a skip")
	row = mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, int64(5000), row.usageMean, "the equal-count re-delivery holds the day")

	// Larger: replaces, no skip.
	skipped, err = pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster,
		[]types.KeyedDigest{containerShrinkKeyedDigest(t, 26, 7000)})
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "a larger replacement is not a skip")
	row = mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 26, row.sampleCount)
	assert.Equal(t, int64(7000), row.usageMean)
}

// TestContainerDigestShrink_ZeroSampleRowRefused is the SQL-guard pin for the
// degenerate case: a hand-built 0-sample digest row — the shape a future
// writer bug might produce — is refused by the guard (sample_count 24 <= 0 is
// false) and can never clobber a real day.
func TestContainerDigestShrink_ZeroSampleRowRefused(t *testing.T) {
	orgID := "org-ctr-api-zero"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	cluster := testutil.TestClusterUUID

	_, err := pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster,
		[]types.KeyedDigest{containerShrinkKeyedDigest(t, 24, 1000)})
	require.NoError(t, err)

	skipped, err := pgdigest.WriteRows(ctx, pool, []pgdigest.Row{{
		OrgID:        orgID,
		ClusterUUID:  cluster,
		ScheduleType: "all_hours",
		Digest:       containerShrinkKeyedDigest(t, 0, 0),
	}})
	require.NoError(t, err)
	assert.Equal(t, 1, skipped, "the refused 0-sample write must report one skip")

	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "a 0-sample row must never clobber a real day (#1231)")
	assert.Equal(t, int64(1000), row.usageMean)
}
