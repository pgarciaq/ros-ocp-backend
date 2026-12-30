package ingestion

// #1231 shrink-guard tests for the robne-CLI PVC writer
// (librobne/pgdigest WritePVCDigests — the fifth guarded upsert, added in the
// fast-follow to keep the CLI's three writers symmetric). The CLI statement
// is a separate string from the processor writer's (internal/ingestion
// UpsertPVCDigests, pinned in pvc_shrink_guard_test.go) but carries the same
// predicate, so a later, less-complete CLI re-delivery can no longer shrink a
// stored day. librobne has no prometheus dependency — the refused count is
// returned for the CLI to log (grain "pvc").
//
// The equal-count invariant is sacred: 24-then-24 (and any equal count) must
// still REPLACE, and a ` < ` or ` != ` mutation of the predicate must redden
// TestPVCDigestShrinkCLI_EqualCountReplaces.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pvc"
)

const pvcCLIShrinkDay = "2026-05-03"

// setupPVCShrinkCLITest provisions the testcontainer database with per-org
// cleanup. The CLI writer ensures its own partitions (ensureRangePartitions).
func setupPVCShrinkCLITest(t *testing.T, orgID string) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})
	return ctx, pool
}

// pvcShrinkCLIRows builds the CLI writer's grouped input: one PVC, one day,
// the given sample count at a flat usage.
func pvcShrinkCLIRows(t *testing.T, sampleCount int, usageBytes int64) map[pvc.PVCKey][]pvc.PVCDigestRow {
	t.Helper()
	return map[pvc.PVCKey][]pvc.PVCDigestRow{
		{Namespace: "ns-cli-shrink", PVC: "pvc-cli-shrink"}: {{
			BucketDate:    mustParseShrinkDay(t, pvcCLIShrinkDay),
			Namespace:     "ns-cli-shrink",
			PVC:           "pvc-cli-shrink",
			PV:            "pv-cli-shrink",
			StorageClass:  "gp3",
			CapacityBytes: 10 << 30,
			RequestBytes:  10 << 30,
			UsageBytesMin: usageBytes,
			UsageBytesMax: usageBytes,
			UsageBytesAvg: usageBytes,
			SampleCount:   sampleCount,
		}},
	}
}

func mustReadPVCDigestCLI(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID string) (sampleCount int, usageAvg int64) {
	t.Helper()
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, usage_bytes_avg
		FROM daily_pvc_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-cli-shrink'
			AND persistentvolumeclaim = 'pvc-cli-shrink'
			AND bucket_date = $3::date`,
		orgID, testutil.TestClusterUUID, pvcCLIShrinkDay,
	).Scan(&sampleCount, &usageAvg))
	return sampleCount, usageAvg
}

// TestPVCDigestShrinkCLI_RefusesLessCompleteDelivery is the #1231 headline
// case at the CLI writer: a complete day (24 samples) must survive a later
// 4-sample re-delivery of the same day.
func TestPVCDigestShrinkCLI_RefusesLessCompleteDelivery(t *testing.T) {
	orgID := "org-pvc-cli-shrink-refuse"
	ctx, pool := setupPVCShrinkCLITest(t, orgID)
	cluster := testutil.TestClusterUUID

	_, wErr := pgdigest.WritePVCDigests(ctx, pool, orgID, cluster, pvcShrinkCLIRows(t, 24, 1000))
	require.NoError(t, wErr)

	// A later, less complete delivery of the same day: 4 of 24 samples. The
	// stored day is more complete, so the guard must refuse the replacement.
	skipped, wErr := pgdigest.WritePVCDigests(ctx, pool, orgID, cluster, pvcShrinkCLIRows(t, 4, 9000))
	require.NoError(t, wErr)
	assert.Equal(t, 1, skipped, "a refused shrink must be returned as one skip")

	count, avg := mustReadPVCDigestCLI(t, ctx, pool, orgID)
	assert.Equal(t, 24, count, "a less-complete CLI delivery must not shrink a complete day (#1231)")
	assert.Equal(t, int64(1000), avg, "the stored day's values must survive the refused delivery")
}

// TestPVCDigestShrinkCLI_EqualCountReplaces pins the sacred equal-count
// invariant at the CLI writer: a re-delivery of the same day with the same
// sample count REPLACES. A ` < ` or ` != ` mutation of the guard predicate
// must redden this test.
func TestPVCDigestShrinkCLI_EqualCountReplaces(t *testing.T) {
	orgID := "org-pvc-cli-shrink-equal"
	ctx, pool := setupPVCShrinkCLITest(t, orgID)
	cluster := testutil.TestClusterUUID

	_, wErr := pgdigest.WritePVCDigests(ctx, pool, orgID, cluster, pvcShrinkCLIRows(t, 24, 1000))
	require.NoError(t, wErr)
	skipped, wErr := pgdigest.WritePVCDigests(ctx, pool, orgID, cluster, pvcShrinkCLIRows(t, 24, 5000))
	require.NoError(t, wErr)
	assert.Equal(t, 0, skipped, "an equal-count replacement is not a skip")

	count, avg := mustReadPVCDigestCLI(t, ctx, pool, orgID)
	assert.Equal(t, 24, count, "an equal-count CLI delivery must still replace (#1166, #1231)")
	assert.Equal(t, int64(5000), avg, "the equal-count re-delivery holds the day, not a blend")
}

// TestPVCDigestShrinkCLI_MoreSamplesReplace covers the far side of the
// predicate: an incoming CLI delivery with MORE samples than the stored day
// replaces it.
func TestPVCDigestShrinkCLI_MoreSamplesReplace(t *testing.T) {
	orgID := "org-pvc-cli-shrink-more"
	ctx, pool := setupPVCShrinkCLITest(t, orgID)
	cluster := testutil.TestClusterUUID

	_, wErr := pgdigest.WritePVCDigests(ctx, pool, orgID, cluster, pvcShrinkCLIRows(t, 24, 1000))
	require.NoError(t, wErr)
	skipped, wErr := pgdigest.WritePVCDigests(ctx, pool, orgID, cluster, pvcShrinkCLIRows(t, 26, 5000))
	require.NoError(t, wErr)
	assert.Equal(t, 0, skipped, "a larger replacement is not a skip")

	count, avg := mustReadPVCDigestCLI(t, ctx, pool, orgID)
	assert.Equal(t, 26, count, "a more complete CLI delivery must replace the smaller day")
	assert.Equal(t, int64(5000), avg)
}
