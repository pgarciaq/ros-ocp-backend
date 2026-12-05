package ingestion

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1006 (V20-LEG1-S20-02) regression suite. The staging table was keyed by
// manifest_id alone and the constructor cleared it unconditionally, so a
// second run for the same manifest (a duplicate message on another partition,
// a retry landing on a second processor replica, or two replicas) wiped the
// first run's staged samples. The read side had the same key, so the overlap
// degraded into either a count-mismatch abort or — when the counts happened to
// line up — a digest computed over BOTH runs' samples.
//
// These tests force the staged path (threshold 1) so the assertions exercise
// staging, not the in-memory maps.

// forceStagingForTest sets the staging threshold to one row (the same
// env-knob pattern the rest of the suite uses), so the assertions exercise
// staging rather than the in-memory maps.
func forceStagingForTest(t *testing.T) {
	t.Helper()
	t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "1")
	config.ResetForTest()
	_ = config.GetConfig()
}

// A second run's construction must not remove the first run's staged samples.
// Pre-fix this fails with the staging-integrity error (the constructor deleted
// the rows A staged, so A's finalize pre-count sees fewer samples than it
// wrote) — the mechanism named in #1006, not an incidental failure.
func TestContainerBatch_SecondRunDoesNotDeleteFirstRunsStagedSamples(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	manifestID := "manifest-run-scope-delete"

	forceStagingForTest(t)

	first, err := NewContainerDigestBatch(ctx, pool, orgID, cluster, manifestID, ParseDigestOptions{})
	require.NoError(t, err)
	_, err = first.AddFile(ctx, strings.NewReader(containerHourCSV("08", "0.1")))
	require.NoError(t, err)
	require.Equal(t, 1, first.digestBatchesStaged, "the forced threshold must have staged the first run's sample")

	// The concurrent run for the same manifest: its constructor runs while
	// the first run is still open, and it stages its own sample.
	second, err := NewContainerDigestBatch(ctx, pool, orgID, cluster, manifestID, ParseDigestOptions{})
	require.NoError(t, err)
	_, err = second.AddFile(ctx, strings.NewReader(containerHourCSV("09", "2.0")))
	require.NoError(t, err)
	require.Equal(t, 1, second.digestBatchesStaged, "the concurrent run must stage too, or this is an in-memory test")

	require.NoError(t, first.Flush(ctx),
		"a concurrent run for the same manifest must not remove this run's staged samples (#1006)")
	count, cpuMax := containerDigestRow(t, ctx, pool)
	assert.Equal(t, 1, count, "the first run finalizes exactly its own sample (#1006)")
	assert.Equal(t, int64(100), cpuMax,
		"the concurrent run's staged sample must not enter this run's digest — reads are run-scoped too (#1006)")

	// The second run still finalizes its own complete distribution; replacement
	// across runs keeps the last complete writer, which is the documented
	// standalone contract.
	require.NoError(t, second.Flush(ctx))
	count, cpuMax = containerDigestRow(t, ctx, pool)
	assert.Equal(t, 1, count, "the second run's digest is its own sample set (#1006)")
	assert.Equal(t, int64(2000), cpuMax, "the second run's value wins as the last complete writer")
}

// The staged path and the in-memory path must produce the same digest for the
// same file set: staged samples merge with the in-memory remainder at finalize,
// and chunking must never split a key across replacement upserts. Pre-fix this
// path had no coverage at all.
func TestContainerBatch_StagedPathEqualsInMemoryPath(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := testutil.TestClusterUUID
	stagedOrg, memoryOrg := "1234567", "7654321"

	forceStagingForTest(t)
	staged, err := NewContainerDigestBatch(ctx, pool, stagedOrg, cluster, "manifest-staged-eq", ParseDigestOptions{})
	require.NoError(t, err)
	for _, row := range []struct{ hour, cpu string }{{"08", "0.1"}, {"09", "2.0"}, {"10", "1.5"}} {
		_, err = staged.AddFile(ctx, strings.NewReader(containerHourCSV(row.hour, row.cpu)))
		require.NoError(t, err)
	}
	require.Equal(t, 3, staged.digestBatchesStaged, "the forced threshold must have staged every sample")
	require.NoError(t, staged.Flush(ctx))

	// Unset the knob so the reference batch takes the in-memory path.
	t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "")
	config.ResetForTest()
	_ = config.GetConfig()
	memory, err := NewContainerDigestBatch(ctx, pool, memoryOrg, cluster, "manifest-memory-eq", ParseDigestOptions{})
	require.NoError(t, err)
	for _, row := range []struct{ hour, cpu string }{{"08", "0.1"}, {"09", "2.0"}, {"10", "1.5"}} {
		_, err = memory.AddFile(ctx, strings.NewReader(containerHourCSV(row.hour, row.cpu)))
		require.NoError(t, err)
	}
	require.Equal(t, 0, memory.digestBatchesStaged, "the reference batch must take the in-memory path")
	require.NoError(t, memory.Flush(ctx))

	stagedCount, stagedMax := containerDigestRowForOrg(t, ctx, pool, stagedOrg)
	memoryCount, memoryMax := containerDigestRowForOrg(t, ctx, pool, memoryOrg)
	assert.Equal(t, memoryCount, stagedCount, "the staged path keeps every sample the in-memory path keeps")
	assert.Equal(t, memoryMax, stagedMax, "the staged path's aggregate equals the in-memory path's")
	assert.Equal(t, 3, stagedCount, "all three same-day samples survive staging + remainder merge")
	assert.Equal(t, int64(2000), stagedMax, "the fixture's peak survives staging")
}

func containerDigestRowForOrg(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID string) (count int, cpuMax int64) {
	t.Helper()
	err := pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_max_mc FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-1' AND workload = 'wl-1'
			AND container_name = 'ctr-1' AND bucket_date = $3 AND schedule_type = 'all_hours'`,
		orgID, testutil.TestClusterUUID, containerTestDay).Scan(&count, &cpuMax)
	require.NoError(t, err, "the fixture container's digest row must exist for org %s", orgID)
	return count, cpuMax
}
