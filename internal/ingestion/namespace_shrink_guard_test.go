package ingestion

// #1231 (the digest shrink guard), namespace grain — processor writer: a
// later, less-complete delivery must not replace a more complete namespace
// digest day. The processor's own upsert (upsertNamespaceDigests) carries
// daily_namespace_digests.sample_count <= EXCLUDED.sample_count on its DO
// UPDATE, so a conflict row whose incoming sample_count is smaller than the
// stored day's is skipped (RowsAffected == 0) and counted in
// rosocp_digest_shrink_skips_total{grain="namespace"} after the commit.
//
// The robne-CLI namespace writer (librobne/pgdigest
// WriteNamespaceDigestsWithSchedule) writes the same table through its own
// statement with the same predicate — pinned in
// namespace_shrink_guard_api_test.go — so CLI and processor semantics stay
// identical.
//
// The equal-count invariant is sacred: every existing delivery is
// month-to-date or full-day, so 24-then-24 (and any equal count) must still
// REPLACE — and a ` < ` or ` != ` mutation of the predicate must redden
// TestNamespaceDigestShrink_EqualCountReplaces.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const (
	namespaceShrinkDay  = "2026-05-03" // same partition month for both fixture days
	namespaceShrinkDay2 = "2026-05-04"
)

// namespaceShrinkGroup builds one digest group: a sample row per hour at a
// flat CPU usage. Hours may repeat or be out of order — the guard's outcome
// must not depend on row order.
func namespaceShrinkGroup(t *testing.T, orgID, day string, hours []int, usageMC int64) map[NamespaceDigestKey][]NamespaceMetricRow {
	t.Helper()
	dayStart := mustParseShrinkDay(t, day)
	key := NamespaceDigestKey{
		OrgID:        orgID,
		ClusterUUID:  testutil.TestClusterUUID,
		Namespace:    "ns-shrink",
		BucketDate:   dayStart,
		ScheduleType: ScheduleTypeAllHours,
	}
	rows := make([]NamespaceMetricRow, 0, len(hours))
	for _, h := range hours {
		rows = append(rows, NamespaceMetricRow{
			IntervalStart: dayStart.Add(time.Duration(h) * time.Hour),
			Namespace:     "ns-shrink",
			CPURequestMC:  usageMC,
			CPUUsageMC:    usageMC,
			MemRequestKiB: 1024,
			MemUsageKiB:   1024,
		})
	}
	return map[NamespaceDigestKey][]NamespaceMetricRow{key: rows}
}

// setupNamespaceShrinkTest provisions the testcontainer database and the
// monthly partition shared by both fixture days, with per-org cleanup.
func setupNamespaceShrinkTest(t *testing.T, orgID string) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	testutil.EnsureMonthlyPartition(t, pool, "daily_namespace_digests", mustParseShrinkDay(t, namespaceShrinkDay))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_namespace_digests WHERE org_id = $1`, orgID)
	})
	return ctx, pool
}

// namespaceShrinkRow reads the stored namespace digest day.
type namespaceShrinkRow struct {
	sampleCount int
	usageMean   int64
}

func mustReadNamespaceShrinkDay(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, day string) namespaceShrinkRow {
	t.Helper()
	var row namespaceShrinkRow
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_mean_mc
		FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3
			AND bucket_date = $4::date AND schedule_type = 'all_hours'`,
		orgID, testutil.TestClusterUUID, "ns-shrink", day,
	).Scan(&row.sampleCount, &row.usageMean))
	return row
}

// TestNamespaceDigestShrink_RefusesLessCompleteDelivery is the #1231 headline
// case: a complete day (24 samples) must survive a later 4-sample delivery of
// the same day, and the refused replacement must count exactly one skip.
func TestNamespaceDigestShrink_RefusesLessCompleteDelivery(t *testing.T) {
	orgID := "org-ns-shrink-refuse"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")

	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 1000), nil))

	// A later, less complete delivery of the same day: 4 of 24 hours. The
	// stored day is more complete, so the guard must refuse the replacement.
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(4), 9000), nil))

	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "a less-complete delivery must not shrink a complete day (#1231)")
	assert.Equal(t, int64(1000), row.usageMean, "the stored day's values must survive the refused delivery")
	assert.Equal(t, before+1, digestShrinkSkips(t, "namespace"), "the refused replacement must count exactly one skip")
}

// TestNamespaceDigestShrink_EqualCountReplaces pins the sacred equal-count
// invariant: a re-delivery of the same day with the same sample count REPLACES.
// A ` < ` or ` != ` mutation of the guard predicate must redden this test.
func TestNamespaceDigestShrink_EqualCountReplaces(t *testing.T) {
	orgID := "org-ns-shrink-equal"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")

	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 1000), nil))
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 5000), nil))

	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "an equal-count delivery must still replace (#1166, #1231)")
	assert.Equal(t, int64(5000), row.usageMean, "the equal-count re-delivery holds the day, not a blend")
	assert.Equal(t, before, digestShrinkSkips(t, "namespace"), "an equal-count replacement is a skip of nothing")
}

// TestNamespaceDigestShrink_MoreSamplesReplace covers the far side of the
// predicate: an incoming delivery with MORE samples than the stored day
// replaces it. The second delivery repeats two hours, so the day carries 26
// samples over the stored 24.
func TestNamespaceDigestShrink_MoreSamplesReplace(t *testing.T) {
	orgID := "org-ns-shrink-more"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")

	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 1000), nil))

	more := append(containerShrinkHours(24), 5, 10)
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, more, 5000), nil))

	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 26, row.sampleCount, "a more complete delivery must replace the smaller day")
	assert.Equal(t, int64(5000), row.usageMean)
	assert.Equal(t, before, digestShrinkSkips(t, "namespace"), "a guard-passing replacement is not a skip")
}

// TestNamespaceDigestShrink_PerDayIndependence is koku #6549's shape: one
// delivery covering two days where one day shrinks and the other grows. The
// guard applies per (day) row independently, and only the shrunk day skips.
func TestNamespaceDigestShrink_PerDayIndependence(t *testing.T) {
	orgID := "org-ns-shrink-perday"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")

	// Delivery 1 (one upsert, two days): day 1 complete, day 2 partial.
	first := mergeNamespaceDigestGroups(
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 1000),
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay2, containerShrinkHours(4), 1000))
	require.NoError(t, upsertNamespaceDigests(ctx, pool, first, nil))

	// Delivery 2 (one upsert, two days): day 1 shrinks to 4, day 2 grows to 24.
	second := mergeNamespaceDigestGroups(
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(4), 5000),
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay2, containerShrinkHours(24), 5000))
	require.NoError(t, upsertNamespaceDigests(ctx, pool, second, nil))

	day1 := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, day1.sampleCount, "the shrinking day must keep its complete stored row (#1231)")
	assert.Equal(t, int64(1000), day1.usageMean, "the shrinking day's values must be the first delivery's")

	day2 := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay2)
	assert.Equal(t, 24, day2.sampleCount, "the growing day must take the newer, larger delivery")
	assert.Equal(t, int64(5000), day2.usageMean, "the growing day's values must be the second delivery's")

	assert.Equal(t, before+1, digestShrinkSkips(t, "namespace"),
		"exactly one skip: the shrunk day refused, the grown day replaced")
}

// TestNamespaceDigestShrink_OutOfOrderHoursHarmless pins order-independence:
// row order within a delivery never changes the guard's outcome. A shuffled
// partial delivery is still refused; a shuffled full-day delivery still
// replaces.
func TestNamespaceDigestShrink_OutOfOrderHoursHarmless(t *testing.T) {
	orgID := "org-ns-shrink-order"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")

	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 1000), nil))

	// Shuffled partial delivery: 5 hours out of order — still a shrink, so
	// still refused.
	shuffledPartial := []int{12, 3, 19, 0, 7}
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, shuffledPartial, 9000), nil))
	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "row order must not let a partial delivery shrink the day")
	assert.Equal(t, before+1, digestShrinkSkips(t, "namespace"))

	// Shuffled full-day delivery: every hour present (permuted, one
	// duplicated) — still at least as complete, so it replaces.
	shuffledFull := []int{23, 1, 17, 4, 9, 22, 0, 13, 6, 18, 11, 2,
		20, 5, 15, 8, 21, 3, 10, 16, 7, 12, 19, 14, 2}
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, shuffledFull, 5000), nil))
	row = mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 25, row.sampleCount, "a shuffled, at-least-as-complete delivery must replace")
	assert.Equal(t, int64(5000), row.usageMean)
	assert.Equal(t, before+1, digestShrinkSkips(t, "namespace"), "the replacement must not add a skip")
}

// TestNamespaceDigestShrink_ZeroSampleNeverClobbers pins the degenerate case:
// the accumulator cannot emit a 0-sample digest (a group exists only after its
// first row), so a real delivery can never clobber a stored day with an empty
// one. The SQL-guard pin (a synthetic 0-sample row refused by the guard) lives
// in namespace_shrink_guard_api_test.go with the post-#1231 librobne API.
func TestNamespaceDigestShrink_ZeroSampleNeverClobbers(t *testing.T) {
	group := namespaceShrinkGroup(t, "org-ns-shrink-zero", namespaceShrinkDay, []int{0, 1, 2}, 1000)
	for key, rows := range group {
		d := ComputeNamespaceDigest(key, rows)
		require.GreaterOrEqual(t, d.SampleCount, int64(1),
			"the accumulator must never emit a 0-sample digest")
	}

	// An empty group map must be a no-op write, not a 0-sample delivery.
	orgID := "org-ns-shrink-zero"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")
	require.NoError(t, upsertNamespaceDigests(ctx, pool, map[NamespaceDigestKey][]NamespaceMetricRow{}, nil))
	assert.Equal(t, before, digestShrinkSkips(t, "namespace"))
}

// TestNamespaceDigestShrink_CounterIgnoresInsertsAndUpdates pins the counter's
// fidelity: it moves ONLY on conflict-path skips — never on inserts, never on
// equal-count or larger replacements.
func TestNamespaceDigestShrink_CounterIgnoresInsertsAndUpdates(t *testing.T) {
	orgID := "org-ns-shrink-fidelity"
	ctx, pool := setupNamespaceShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "namespace")

	// Insert: a fresh day.
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(4), 1000), nil))
	assert.Equal(t, before, digestShrinkSkips(t, "namespace"), "an insert is not a skip")
	row := mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 4, row.sampleCount)

	// Update, equal count: replaces.
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(4), 5000), nil))
	assert.Equal(t, before, digestShrinkSkips(t, "namespace"), "an equal-count replacement is not a skip")
	row = mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 4, row.sampleCount)
	assert.Equal(t, int64(5000), row.usageMean)

	// Update, larger: replaces.
	require.NoError(t, upsertNamespaceDigests(ctx, pool,
		namespaceShrinkGroup(t, orgID, namespaceShrinkDay, containerShrinkHours(24), 7000), nil))
	assert.Equal(t, before, digestShrinkSkips(t, "namespace"), "a larger replacement is not a skip")
	row = mustReadNamespaceShrinkDay(t, ctx, pool, orgID, namespaceShrinkDay)
	assert.Equal(t, 24, row.sampleCount)
	assert.Equal(t, int64(7000), row.usageMean)
}
