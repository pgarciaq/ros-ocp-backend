package ingestion

// #1231 (the digest shrink guard), container grain: a later, less-complete
// delivery must not replace a more complete container digest day. The
// upsert's DO UPDATE (librobne/pgdigest queueDigestInsert, shared by the
// rosocp processor path upsertContainerDigests -> WriteRowsOnSender and the
// robne CLI path WriteContainerDigests -> WriteRows) carries
// daily_container_digests.sample_count <= EXCLUDED.sample_count, so a
// conflict row whose incoming sample_count is smaller than the stored day's
// is skipped (RowsAffected == 0), returned by the librobne writer, and
// counted in rosocp_digest_shrink_skips_total{grain="container"} after the
// commit.
//
// The equal-count invariant is sacred: every existing delivery is
// month-to-date or full-day, so 24-then-24 (and any equal count) must still
// REPLACE — the #1166/#758 replay semantics depend on it, and a ` < ` or
// ` != ` mutation of the predicate must redden
// TestContainerDigestShrink_EqualCountReplaces.

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const (
	containerShrinkDay  = "2026-05-03" // same partition month for both fixture days
	containerShrinkDay2 = "2026-05-04"
)

// digestShrinkSkips reads the current value of
// rosocp_digest_shrink_skips_total{grain=<grain>} from the default registry
// (0 when the series has not been created yet).
func digestShrinkSkips(t *testing.T, grain string) float64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != "rosocp_digest_shrink_skips_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			var grainMatch bool
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "grain" && lp.GetValue() == grain {
					grainMatch = true
				}
			}
			if grainMatch {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func mustParseShrinkDay(t *testing.T, day string) time.Time {
	t.Helper()
	parsed, err := time.Parse("2006-01-02", day)
	require.NoError(t, err)
	return parsed
}

// containerShrinkGroup builds one digest group: a sample per hour at a flat
// CPU usage. Hours may repeat or be out of order — the guard's outcome must
// not depend on sample order.
func containerShrinkGroup(t *testing.T, orgID, day string, hours []int, usageMC int64) map[DigestKey][]metricSample {
	t.Helper()
	dayStart := mustParseShrinkDay(t, day)
	key := DigestKey{
		OrgID:         orgID,
		ClusterUUID:   testutil.TestClusterUUID,
		Namespace:     "ns-shrink",
		Workload:      "api",
		WorkloadType:  "deployment",
		ContainerName: "api",
		BucketDate:    dayStart,
		ScheduleType:  ScheduleTypeAllHours,
	}
	samples := make([]metricSample, 0, len(hours))
	for _, h := range hours {
		samples = append(samples, metricSample{
			IntervalStart: dayStart.Add(time.Duration(h) * time.Hour),
			CPURequestMC:  usageMC,
			CPUUsageMC:    usageMC,
			MemRequestKiB: 1024,
			MemUsageKiB:   1024,
		})
	}
	return map[DigestKey][]metricSample{key: samples}
}

// containerShrinkHours expands hours [0, to) on one day.
func containerShrinkHours(to int) []int {
	hours := make([]int, 0, to)
	for h := 0; h < to; h++ {
		hours = append(hours, h)
	}
	return hours
}

// setupContainerShrinkTest provisions the testcontainer database and the
// monthly partition shared by both fixture days, with per-org cleanup.
func setupContainerShrinkTest(t *testing.T, orgID string) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	testutil.EnsureMonthlyPartition(t, pool, "daily_container_digests", mustParseShrinkDay(t, containerShrinkDay))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_container_digests WHERE org_id = $1`, orgID)
	})
	return ctx, pool
}

// containerShrinkRow reads the stored container digest day.
type containerShrinkRow struct {
	sampleCount int
	usageMean   int64
}

func mustReadContainerShrinkDay(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, day string) containerShrinkRow {
	t.Helper()
	var row containerShrinkRow
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, cpu_usage_mean_mc
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-shrink'
			AND workload = 'api' AND workload_type = 'deployment' AND container_name = 'api'
			AND bucket_date = $3::date AND schedule_type = 'all_hours'`,
		orgID, testutil.TestClusterUUID, day,
	).Scan(&row.sampleCount, &row.usageMean))
	return row
}

// TestContainerDigestShrink_RefusesLessCompleteDelivery is the #1231 headline
// case: a complete day (24 samples) must survive a later 4-sample delivery of
// the same day, and the refused replacement must count exactly one skip.
func TestContainerDigestShrink_RefusesLessCompleteDelivery(t *testing.T) {
	orgID := "org-ctr-shrink-refuse"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "container")

	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 1000), nil))

	// A later, less complete delivery of the same day: 4 of 24 hours. The
	// stored day is more complete, so the guard must refuse the replacement.
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(4), 9000), nil))

	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "a less-complete delivery must not shrink a complete day (#1231)")
	assert.Equal(t, int64(1000), row.usageMean, "the stored day's values must survive the refused delivery")
	assert.Equal(t, before+1, digestShrinkSkips(t, "container"), "the refused replacement must count exactly one skip")
}

// TestContainerDigestShrink_EqualCountReplaces pins the sacred equal-count
// invariant: a re-delivery of the same day with the same sample count REPLACES
// (#758/#1166 replay semantics). A ` < ` or ` != ` mutation of the guard
// predicate must redden this test.
func TestContainerDigestShrink_EqualCountReplaces(t *testing.T) {
	orgID := "org-ctr-shrink-equal"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "container")

	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 1000), nil))
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 5000), nil))

	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "an equal-count delivery must still replace (#1166, #1231)")
	assert.Equal(t, int64(5000), row.usageMean, "the equal-count re-delivery holds the day, not a blend")
	assert.Equal(t, before, digestShrinkSkips(t, "container"), "an equal-count replacement is a skip of nothing")
}

// TestContainerDigestShrink_MoreSamplesReplace covers the far side of the
// predicate: an incoming delivery with MORE samples than the stored day
// replaces it. The second delivery repeats two hours, so the day carries 26
// samples over the stored 24 (the accumulator does not dedupe samples).
func TestContainerDigestShrink_MoreSamplesReplace(t *testing.T) {
	orgID := "org-ctr-shrink-more"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "container")

	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 1000), nil))

	more := append(containerShrinkHours(24), 5, 10)
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, more, 5000), nil))

	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 26, row.sampleCount, "a more complete delivery must replace the smaller day")
	assert.Equal(t, int64(5000), row.usageMean)
	assert.Equal(t, before, digestShrinkSkips(t, "container"), "a guard-passing replacement is not a skip")
}

// TestContainerDigestShrink_PerDayIndependence is koku #6549's shape: one
// delivery covering two days where one day shrinks and the other grows. The
// guard applies per (day) row independently — the shrinking day keeps its
// complete stored values, the growing day is replaced — and only the shrunk
// day skips.
func TestContainerDigestShrink_PerDayIndependence(t *testing.T) {
	orgID := "org-ctr-shrink-perday"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "container")

	// Delivery 1 (one upsert, two days): day 1 complete, day 2 partial.
	first := mergeDigestGroups(
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 1000),
		containerShrinkGroup(t, orgID, containerShrinkDay2, containerShrinkHours(4), 1000))
	require.NoError(t, upsertContainerDigests(ctx, pool, first, nil))

	// Delivery 2 (one upsert, two days): day 1 shrinks to 4, day 2 grows to 24.
	second := mergeDigestGroups(
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(4), 5000),
		containerShrinkGroup(t, orgID, containerShrinkDay2, containerShrinkHours(24), 5000))
	require.NoError(t, upsertContainerDigests(ctx, pool, second, nil))

	day1 := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, day1.sampleCount, "the shrinking day must keep its complete stored row (#1231)")
	assert.Equal(t, int64(1000), day1.usageMean, "the shrinking day's values must be the first delivery's")

	day2 := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay2)
	assert.Equal(t, 24, day2.sampleCount, "the growing day must take the newer, larger delivery")
	assert.Equal(t, int64(5000), day2.usageMean, "the growing day's values must be the second delivery's")

	assert.Equal(t, before+1, digestShrinkSkips(t, "container"),
		"exactly one skip: the shrunk day refused, the grown day replaced")
}

// TestContainerDigestShrink_OutOfOrderHoursHarmless pins order-independence:
// sample order within a group never changes the guard's outcome. A shuffled
// partial delivery is still refused; a shuffled full-day delivery still
// replaces.
func TestContainerDigestShrink_OutOfOrderHoursHarmless(t *testing.T) {
	orgID := "org-ctr-shrink-order"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "container")

	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 1000), nil))

	// Shuffled partial delivery: 5 hours out of order — still a shrink, so
	// still refused.
	shuffledPartial := []int{12, 3, 19, 0, 7}
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, shuffledPartial, 9000), nil))
	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, row.sampleCount, "sample order must not let a partial delivery shrink the day")
	assert.Equal(t, before+1, digestShrinkSkips(t, "container"))

	// Shuffled full-day delivery: every hour present (permuted, one
	// duplicated) — still at least as complete, so it replaces.
	shuffledFull := []int{23, 1, 17, 4, 9, 22, 0, 13, 6, 18, 11, 2,
		20, 5, 15, 8, 21, 3, 10, 16, 7, 12, 19, 14, 2}
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, shuffledFull, 5000), nil))
	row = mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 25, row.sampleCount, "a shuffled, at-least-as-complete delivery must replace")
	assert.Equal(t, int64(5000), row.usageMean)
	assert.Equal(t, before+1, digestShrinkSkips(t, "container"), "the replacement must not add a skip")
}

// TestContainerDigestShrink_ZeroSampleNeverClobbers pins the degenerate case:
// the accumulator cannot emit a 0-sample digest (a group exists only after its
// first sample), and even a hand-built 0-sample digest row — the shape a
// future writer bug might produce — is refused by the SQL guard and can never
// clobber a real day.
func TestContainerDigestShrink_ZeroSampleNeverClobbers(t *testing.T) {
	// Accumulator pin (pure functions, no database): every computed digest
	// counts at least one sample, and an empty group map computes nothing.
	group := containerShrinkGroup(t, "org-ctr-shrink-zero", containerShrinkDay, []int{0, 1, 2}, 1000)
	for key, samples := range group {
		d := ComputeContainerDigestWeighted(key, samples, nil)
		require.GreaterOrEqual(t, d.SampleCount, int64(1),
			"the accumulator must never emit a 0-sample digest")
	}

}

// The SQL-guard pin (a synthetic 0-sample digest row refused by the guard)
// lives in container_shrink_guard_api_test.go: it calls the post-#1231
// librobne API (WriteRows returning the skip count), which does not exist
// before the implementation lands.

// TestContainerDigestShrink_CounterIgnoresInsertsAndUpdates pins the counter's
// fidelity: it moves ONLY on conflict-path skips — never on inserts, never on
// equal-count or larger replacements.
func TestContainerDigestShrink_CounterIgnoresInsertsAndUpdates(t *testing.T) {
	orgID := "org-ctr-shrink-fidelity"
	ctx, pool := setupContainerShrinkTest(t, orgID)
	before := digestShrinkSkips(t, "container")

	// Insert: a fresh day.
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(4), 1000), nil))
	assert.Equal(t, before, digestShrinkSkips(t, "container"), "an insert is not a skip")
	row := mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 4, row.sampleCount)

	// Update, equal count: replaces.
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(4), 5000), nil))
	assert.Equal(t, before, digestShrinkSkips(t, "container"), "an equal-count replacement is not a skip")
	row = mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 4, row.sampleCount)
	assert.Equal(t, int64(5000), row.usageMean)

	// Update, larger: replaces.
	require.NoError(t, upsertContainerDigests(ctx, pool,
		containerShrinkGroup(t, orgID, containerShrinkDay, containerShrinkHours(24), 7000), nil))
	assert.Equal(t, before, digestShrinkSkips(t, "container"), "a larger replacement is not a skip")
	row = mustReadContainerShrinkDay(t, ctx, pool, orgID, containerShrinkDay)
	assert.Equal(t, 24, row.sampleCount)
	assert.Equal(t, int64(7000), row.usageMean)
}
