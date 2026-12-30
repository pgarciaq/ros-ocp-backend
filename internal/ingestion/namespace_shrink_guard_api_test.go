package ingestion

// #1231 shrink-guard tests for the robne-CLI namespace writer
// (librobne/pgdigest WriteNamespaceDigests / WriteNamespaceDigestsWithSchedule):
// the approved API change makes them return (skipped, err). The CLI statement
// is a separate string from the processor writer's
// (internal/ingestion upsertNamespaceDigests, pinned in
// namespace_shrink_guard_test.go) but carries the same predicate, keeping CLI
// and processor semantics identical. librobne has no prometheus dependency —
// the count is returned; the robne CLI logs it.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// namespaceShrinkCLIRows builds the CLI writer's grouped input: one namespace,
// one day, the given sample count.
func namespaceShrinkCLIRows(t *testing.T, sampleCount int64, usageMean int64) map[namespace.NamespaceKey][]types.DigestRow {
	t.Helper()
	return map[namespace.NamespaceKey][]types.DigestRow{
		{Namespace: "ns-shrink"}: {{
			BucketDate:     mustParseShrinkDay(t, namespaceShrinkDay),
			SampleCount:    sampleCount,
			CPUUsageMeanMC: usageMean,
		}},
	}
}

// TestNamespaceDigestShrinkCLI_ReturnsSkipCount pins the librobne namespace
// writer API and its guard: the writer returns exactly the number of refused
// rows — 1 on a shrink, 0 on an equal-count or larger replacement — and the
// stored day survives the refused delivery.
func TestNamespaceDigestShrinkCLI_ReturnsSkipCount(t *testing.T) {
	orgID := "org-ns-api-skips"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	cluster := testutil.TestClusterUUID

	// Insert: no skip.
	skipped, err := pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster,
		namespaceShrinkCLIRows(t, 24, 1000))
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "an insert is not a skip")

	// Shrink: 4 samples against a stored 24-sample day — refused.
	skipped, err = pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster,
		namespaceShrinkCLIRows(t, 4, 9000))
	require.NoError(t, err)
	assert.Equal(t, 1, skipped, "a refused shrink must be returned as one skip")
	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "the refused delivery must not shrink the stored day")
	assert.Equal(t, int64(1000), row.usageMean)

	// Equal count: replaces, no skip.
	skipped, err = pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster,
		namespaceShrinkCLIRows(t, 24, 5000))
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "an equal-count replacement is not a skip")
	row = mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, int64(5000), row.usageMean, "the equal-count re-delivery holds the day")

	// Larger: replaces, no skip.
	skipped, err = pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster,
		namespaceShrinkCLIRows(t, 26, 7000))
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "a larger replacement is not a skip")
	row = mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 26, row.sampleCount)
	assert.Equal(t, int64(7000), row.usageMean)
}

// TestNamespaceDigestShrinkCLI_ZeroSampleRowRefused is the SQL-guard pin for
// the CLI writer's statement: a hand-built 0-sample digest row is refused by
// the guard (sample_count 24 <= 0 is false) and can never clobber a real day.
func TestNamespaceDigestShrinkCLI_ZeroSampleRowRefused(t *testing.T) {
	orgID := "org-ns-api-zero"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	cluster := testutil.TestClusterUUID

	_, err := pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster,
		namespaceShrinkCLIRows(t, 24, 1000))
	require.NoError(t, err)

	skipped, err := pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster,
		namespaceShrinkCLIRows(t, 0, 0))
	require.NoError(t, err)
	assert.Equal(t, 1, skipped, "the refused 0-sample write must report one skip")

	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "a 0-sample row must never clobber a real day (#1231)")
	assert.Equal(t, int64(1000), row.usageMean)
}
