package ingestion

// #1231 (the digest shrink guard): a later, less-complete delivery must not
// replace a more complete digest day. The upsert's DO UPDATE carries
// daily_pvc_digests.sample_count <= EXCLUDED.sample_count, so a conflict row
// whose incoming sample_count is smaller than the stored day's is skipped
// (RowsAffected == 0) and counted in rosocp_digest_shrink_skips_total{grain}.
//
// The equal-count invariant is sacred: every existing delivery is
// month-to-date or full-day, so 24-then-24 (and any equal count) must still
// REPLACE — the #1166 battery depends on it, and a ` < ` or ` != ` mutation of
// the predicate must redden TestPVCDigestShrink_EqualCountReplaces.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const pvcShrinkDay2 = "2026-05-03" // same partition month as pvcBatch1166Day

// pvcShrinkHour is one fixture row: an (day, hour) interval.
type pvcShrinkHour struct {
	day  string
	hour int
}

// pvcShrinkHours expands hours [from, to) on one day.
func pvcShrinkHours(day string, from, to int) []pvcShrinkHour {
	out := make([]pvcShrinkHour, 0, to-from)
	for h := from; h < to; h++ {
		out = append(out, pvcShrinkHour{day: day, hour: h})
	}
	return out
}

// pvcShrinkCSV renders one storage CSV row per entry, in the given order.
// Entries may repeat (duplicate hours, so a day can carry more than 24
// samples) and interleave days and hours freely — the guard's outcome must
// not depend on row order. Interval ends are computed with time arithmetic
// (hour 23 ends at next-day 00:00 — Go's parser rejects a literal 24:00:00,
// which the #1166 fixture never rendered). Extends pvcFixtureCSV.
func pvcShrinkCSV(rows []pvcShrinkHour, usageBytesAt func(pvcShrinkHour) int64) string {
	var sb strings.Builder
	sb.WriteString(pvcCSVHeader)
	sb.WriteByte('\n')
	const capacity = int64(10 << 30)
	for _, r := range rows {
		dayStart, err := time.Parse("2006-01-02", r.day)
		if err != nil {
			panic(fmt.Sprintf("pvcShrinkCSV: bad day %q: %v", r.day, err))
		}
		start := dayStart.Add(time.Duration(r.hour) * time.Hour)
		end := start.Add(time.Hour)
		usage := usageBytesAt(r)
		_, _ = fmt.Fprintf(&sb,
			"%s,%s,%s,%s,ns-1166,pod-1,worker-1,pvc-1166,pv-1166,gp3,,,%d,%d,%d,%d,,\n",
			r.day+" 00:00:00+00:00", r.day+" 23:59:59+00:00",
			start.Format("2006-01-02 15:04:05-07:00"), end.Format("2006-01-02 15:04:05-07:00"),
			capacity, capacity*3600, usage*3600, usage*3600,
		)
	}
	return sb.String()
}

// pvcShrinkFlat renders every row at the same usage.
func pvcShrinkFlat(bytes int64) func(pvcShrinkHour) int64 {
	return func(pvcShrinkHour) int64 { return bytes }
}

// setupShrinkGuardTest provisions the testcontainer database and the monthly
// partition shared by both fixture days, with per-org cleanup.
func setupShrinkGuardTest(t *testing.T, orgID string) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", mustDay(t))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})
	return ctx, pool
}

// mustReadPVCDigestDay is mustReadPVCDigest with the day parameterized, so the
// two-day cases can read either fixture day.
func mustReadPVCDigestDay(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, day string) pvcDigestRow {
	t.Helper()
	var row pvcDigestRow
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, usage_bytes_avg, usage_bytes_max, usage_bytes_min
		FROM daily_pvc_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-1166'
			AND persistentvolumeclaim = 'pvc-1166'
			AND bucket_date = $3::date`,
		orgID, testutil.TestClusterUUID, day,
	).Scan(&row.sampleCount, &row.avg, &row.max, &row.min))
	return row
}

// pvcShrinkSkips reads the current value of
// rosocp_digest_shrink_skips_total{grain="pvc"} from the default registry
// (0 when the series has not been created yet).
func pvcShrinkSkips(t *testing.T) float64 {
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
				if lp.GetName() == "grain" && lp.GetValue() == "pvc" {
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

// TestPVCDigestShrink_RefusesLessCompleteDelivery is the #1231 headline case:
// a complete day (24 samples) must survive a later 4-sample delivery of the
// same day, and the refused replacement must count exactly one skip.
func TestPVCDigestShrink_RefusesLessCompleteDelivery(t *testing.T) {
	orgID := "org-pvc-shrink-refuse"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(1000))), orgID, cluster))

	// A later, less complete delivery of the same day: 4 of 24 hours. The
	// stored day is more complete, so the guard must refuse the replacement.
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 4), pvcShrinkFlat(9000))), orgID, cluster))

	row := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 24, row.sampleCount, "a less-complete delivery must not shrink a complete day (#1231)")
	assert.Equal(t, int64(1000), row.avg, "the stored day's values must survive the refused delivery")
	assert.Equal(t, int64(1000), row.max)
	assert.Equal(t, before+1, pvcShrinkSkips(t), "the refused replacement must count exactly one skip")
}

// TestPVCDigestShrink_EqualCountReplaces pins the sacred equal-count
// invariant: a re-delivery of the same day with the same sample count REPLACES
// (#1166 replay semantics). A ` < ` or ` != ` mutation of the guard predicate
// must redden this test.
func TestPVCDigestShrink_EqualCountReplaces(t *testing.T) {
	orgID := "org-pvc-shrink-equal"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(1000))), orgID, cluster))
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(5000))), orgID, cluster))

	row := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 24, row.sampleCount, "an equal-count delivery must still replace (#1166, #1231)")
	assert.Equal(t, int64(5000), row.avg, "the equal-count re-delivery holds the day, not a blend")
	assert.Equal(t, before, pvcShrinkSkips(t), "an equal-count replacement is a skip of nothing")
}

// TestPVCDigestShrink_MoreSamplesReplace covers the far side of the predicate:
// an incoming delivery with MORE samples than the stored day replaces it. The
// second delivery repeats two hours, so the day carries 26 samples over the
// stored 24 (the parser and accumulator do not dedupe rows).
func TestPVCDigestShrink_MoreSamplesReplace(t *testing.T) {
	orgID := "org-pvc-shrink-more"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(1000))), orgID, cluster))

	rows := append(pvcShrinkHours(pvcBatch1166Day, 0, 24),
		pvcShrinkHour{day: pvcBatch1166Day, hour: 5},
		pvcShrinkHour{day: pvcBatch1166Day, hour: 10})
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(rows, pvcShrinkFlat(5000))), orgID, cluster))

	row := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 26, row.sampleCount, "a more complete delivery must replace the smaller day")
	assert.Equal(t, int64(5000), row.avg)
	assert.Equal(t, before, pvcShrinkSkips(t), "a guard-passing replacement is not a skip")
}

// TestPVCDigestShrink_PerDayIndependence is koku #6549's shape: one delivery
// covering two days where one day shrinks and the other grows. The guard
// applies per (day) row independently — the shrinking day keeps its complete
// stored values, the growing day is replaced — and only the shrunk day skips.
func TestPVCDigestShrink_PerDayIndependence(t *testing.T) {
	orgID := "org-pvc-shrink-perday"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	// Delivery 1 (one file, two days): day 1 complete, day 2 partial.
	first := append(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkHours(pvcShrinkDay2, 0, 4)...)
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(first, pvcShrinkFlat(1000))), orgID, cluster))

	// Delivery 2 (one file, two days): day 1 shrinks to 4, day 2 grows to 24.
	second := append(pvcShrinkHours(pvcBatch1166Day, 0, 4), pvcShrinkHours(pvcShrinkDay2, 0, 24)...)
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(second, pvcShrinkFlat(5000))), orgID, cluster))

	day1 := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 24, day1.sampleCount, "the shrinking day must keep its complete stored row (#1231)")
	assert.Equal(t, int64(1000), day1.avg, "the shrinking day's values must be the first delivery's")

	day2 := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcShrinkDay2)
	assert.Equal(t, 24, day2.sampleCount, "the growing day must take the newer, larger delivery")
	assert.Equal(t, int64(5000), day2.avg, "the growing day's values must be the second delivery's")

	assert.Equal(t, before+1, pvcShrinkSkips(t),
		"exactly one skip: the shrunk day refused, the grown day replaced")
}

// TestPVCDigestShrink_OutOfOrderHoursHarmless pins order-independence: row
// order within a file never changes the guard's outcome. A shuffled partial
// delivery is still refused; a shuffled full-day delivery still replaces.
func TestPVCDigestShrink_OutOfOrderHoursHarmless(t *testing.T) {
	orgID := "org-pvc-shrink-order"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(1000))), orgID, cluster))

	// Shuffled partial delivery: 5 hours out of order — still a shrink, so
	// still refused.
	shuffledPartial := []pvcShrinkHour{
		{day: pvcBatch1166Day, hour: 12},
		{day: pvcBatch1166Day, hour: 3},
		{day: pvcBatch1166Day, hour: 19},
		{day: pvcBatch1166Day, hour: 0},
		{day: pvcBatch1166Day, hour: 7},
	}
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(shuffledPartial, pvcShrinkFlat(9000))), orgID, cluster))
	row := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 24, row.sampleCount, "row order must not let a partial delivery shrink the day")
	assert.Equal(t, before+1, pvcShrinkSkips(t))

	// Shuffled full-day delivery: every hour present (permuted, one
	// duplicated) — still at least as complete, so it replaces.
	shuffledFull := []pvcShrinkHour{
		{day: pvcBatch1166Day, hour: 23}, {day: pvcBatch1166Day, hour: 1},
		{day: pvcBatch1166Day, hour: 17}, {day: pvcBatch1166Day, hour: 4},
		{day: pvcBatch1166Day, hour: 9}, {day: pvcBatch1166Day, hour: 22},
		{day: pvcBatch1166Day, hour: 0}, {day: pvcBatch1166Day, hour: 13},
		{day: pvcBatch1166Day, hour: 6}, {day: pvcBatch1166Day, hour: 18},
		{day: pvcBatch1166Day, hour: 11}, {day: pvcBatch1166Day, hour: 2},
		{day: pvcBatch1166Day, hour: 20}, {day: pvcBatch1166Day, hour: 5},
		{day: pvcBatch1166Day, hour: 15}, {day: pvcBatch1166Day, hour: 8},
		{day: pvcBatch1166Day, hour: 21}, {day: pvcBatch1166Day, hour: 3},
		{day: pvcBatch1166Day, hour: 10}, {day: pvcBatch1166Day, hour: 16},
		{day: pvcBatch1166Day, hour: 7}, {day: pvcBatch1166Day, hour: 12},
		{day: pvcBatch1166Day, hour: 19}, {day: pvcBatch1166Day, hour: 14},
		{day: pvcBatch1166Day, hour: 2},
	}
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(shuffledFull, pvcShrinkFlat(5000))), orgID, cluster))
	row = mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 25, row.sampleCount, "a shuffled, at-least-as-complete delivery must replace")
	assert.Equal(t, int64(5000), row.avg)
	assert.Equal(t, before+1, pvcShrinkSkips(t), "the replacement must not add a skip")
}

// TestPVCDigestShrink_ZeroSampleNeverClobbers pins the degenerate case twice:
// the accumulator cannot emit a 0-sample digest (a group exists only after its
// first row), and even a hand-built 0-sample digest row — the shape a future
// writer bug might produce — is refused by the SQL guard and can never
// clobber a real day.
func TestPVCDigestShrink_ZeroSampleNeverClobbers(t *testing.T) {
	// Accumulator pin (pure functions, no database): every emitted digest
	// counts at least one row, and empty input emits nothing.
	rows, err := ParsePVCRows(strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 3), pvcShrinkFlat(1000))))
	require.NoError(t, err)
	require.Len(t, rows, 3)
	digests := ComputePVCDigests(rows)
	require.Len(t, digests, 1)
	for _, d := range digests {
		require.GreaterOrEqual(t, d.SampleCount, 1,
			"the accumulator must never emit a 0-sample digest")
	}
	assert.Empty(t, ComputePVCDigests(nil), "empty input must emit no digest rows at all")

	// SQL-guard pin: a synthetic 0-sample digest row aimed at a complete
	// stored day is refused (sample_count 24 <= 0 is false).
	orgID := "org-pvc-shrink-zero"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(1000))), orgID, cluster))

	zero := PVCDigestResult{
		BucketDate:    mustDay(t),
		Namespace:     "ns-1166",
		PVC:           "pvc-1166",
		PV:            "pv-1166",
		StorageClass:  "gp3",
		CapacityBytes: 10 << 30,
		RequestBytes:  10 << 30,
		UsageBytesMin: 0, UsageBytesMax: 0, UsageBytesAvg: 0,
		SampleCount: 0,
	}
	require.NoError(t, UpsertPVCDigests(ctx, pool, []PVCDigestResult{zero}, orgID, cluster))

	row := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 24, row.sampleCount, "a 0-sample row must never clobber a real day (#1231)")
	assert.Equal(t, int64(1000), row.avg)
	assert.Equal(t, before+1, pvcShrinkSkips(t), "the refused 0-sample write counts one skip")
}

// TestPVCDigestShrink_CounterIgnoresInsertsAndUpdates pins the counter's
// fidelity: it moves ONLY on conflict-path skips — never on inserts, never on
// equal-count or larger replacements.
func TestPVCDigestShrink_CounterIgnoresInsertsAndUpdates(t *testing.T) {
	orgID := "org-pvc-shrink-fidelity"
	ctx, pool := setupShrinkGuardTest(t, orgID)
	cluster := testutil.TestClusterUUID
	before := pvcShrinkSkips(t)

	// Insert: a fresh day.
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 4), pvcShrinkFlat(1000))), orgID, cluster))
	assert.Equal(t, before, pvcShrinkSkips(t), "an insert is not a skip")
	row := mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 4, row.sampleCount)

	// Update, equal count: replaces.
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 4), pvcShrinkFlat(5000))), orgID, cluster))
	assert.Equal(t, before, pvcShrinkSkips(t), "an equal-count replacement is not a skip")
	row = mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 4, row.sampleCount)
	assert.Equal(t, int64(5000), row.avg)

	// Update, larger: replaces.
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcShrinkCSV(pvcShrinkHours(pvcBatch1166Day, 0, 24), pvcShrinkFlat(7000))), orgID, cluster))
	assert.Equal(t, before, pvcShrinkSkips(t), "a larger replacement is not a skip")
	row = mustReadPVCDigestDay(t, ctx, pool, orgID, pvcBatch1166Day)
	assert.Equal(t, 24, row.sampleCount)
	assert.Equal(t, int64(7000), row.avg)
}
