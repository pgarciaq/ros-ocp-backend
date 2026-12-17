package ingestion

// #1166 (V21-LEG5-DATA-05, V21-LEG1-S18-04): storage digests used to be written
// per file with an ADDITIVE upsert, so the same file applied twice doubled
// sample_count and re-weighted usage_bytes_avg. The manifest path now batches a
// manifest's storage CSVs and REPLACES each (namespace, pvc, day) row; the
// split-part sum happens in the accumulator before the write.
//
// These tests pin the write semantics at the ingestion layer. The additive
// mutation (restoring the old ON CONFLICT clause) makes the redrive and
// new-manifest cases fail with 8 / 3000 while the split-part case still passes
// 12 — that split is the point of the design: summing must survive, adding must
// not.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const pvcBatch1166Day = "2026-05-02"

const pvcCSVHeader = `report_period_start,report_period_end,interval_start,interval_end,` +
	`namespace,pod,node,persistentvolumeclaim,persistentvolume,storageclass,` +
	`csi_driver,csi_volume_handle,persistentvolumeclaim_capacity_bytes,` +
	`persistentvolumeclaim_capacity_byte_seconds,volume_request_storage_byte_seconds,` +
	`persistentvolumeclaim_usage_byte_seconds,persistentvolume_labels,` +
	`persistentvolumeclaim_labels`

// pvcFixtureCSV renders hourly storage rows for one (namespace, pvc, day),
// hours [from, to), each with the given average usage in bytes. usage
// byte-seconds are the hourly rate times 3600, which the parser divides back to
// bytes.
func pvcFixtureCSV(from, to int, usageBytesAt func(hour int) int64) string {
	var sb strings.Builder
	sb.WriteString(pvcCSVHeader)
	sb.WriteByte('\n')
	const capacity = int64(10 << 30)
	for hour := from; hour < to; hour++ {
		start := fmt.Sprintf("%s %02d:00:00+00:00", pvcBatch1166Day, hour)
		end := fmt.Sprintf("%s %02d:00:00+00:00", pvcBatch1166Day, hour+1)
		usage := usageBytesAt(hour)
		_, _ = fmt.Fprintf(&sb,
			"%s,%s,%s,%s,ns-1166,pod-1,worker-1,pvc-1166,pv-1166,gp3,,,%d,%d,%d,%d,,\n",
			pvcBatch1166Day+" 00:00:00+00:00", pvcBatch1166Day+" 23:59:59+00:00",
			start, end,
			capacity, capacity*3600, usage*3600, usage*3600,
		)
	}
	return sb.String()
}

// pvcFlat renders every hour at the same usage.
func pvcFlat(bytes int64) func(int) int64 {
	return func(int) int64 { return bytes }
}

// pvcDigestRow is the stored digest for the fixture key.
type pvcDigestRow struct {
	sampleCount int
	avg         int64
	max         int64
	min         int64
}

func mustReadPVCDigest(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID string) pvcDigestRow {
	t.Helper()
	var row pvcDigestRow
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, usage_bytes_avg, usage_bytes_max, usage_bytes_min
		FROM daily_pvc_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = 'ns-1166'
			AND persistentvolumeclaim = 'pvc-1166'
			AND bucket_date = $3::date`,
		orgID, testutil.TestClusterUUID, pvcBatch1166Day,
	).Scan(&row.sampleCount, &row.avg, &row.max, &row.min))
	return row
}

// TestProcessStorageCSV_CommittedRedriveReplaces is the crash-window case
// (V21-LEG5-DATA-05): a file that COMMITTED but was not marked done is
// re-driven and must leave the day exactly as it was.
func TestProcessStorageCSV_CommittedRedriveReplaces(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-1166-redrive"
	cluster := testutil.TestClusterUUID
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", mustDay(t))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})

	csv := pvcFixtureCSV(0, 4, pvcFlat(1000))

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(csv), orgID, cluster))
	first := mustReadPVCDigest(t, ctx, pool, orgID)
	require.Equal(t, 4, first.sampleCount)
	require.Equal(t, int64(1000), first.avg)

	// The re-drive: same file, same observations. Additive accumulation made
	// this 8 samples; replacement keeps 4.
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(csv), orgID, cluster))
	after := mustReadPVCDigest(t, ctx, pool, orgID)

	assert.Equal(t, 4, after.sampleCount, "a re-driven file must not double sample_count (#1166)")
	assert.Equal(t, int64(1000), after.avg, "a re-driven file must not move the mean (#1166)")
	assert.Equal(t, int64(1000), after.max)
	assert.Equal(t, int64(1000), after.min)
}

// TestProcessStorageCSV_RedriveDifferentContentReplaces distinguishes
// replacement from "keep the stored row": the re-drive's values ARE the day, so
// the mean moves to the new delivery rather than being a weighted blend of the
// two.
func TestProcessStorageCSV_RedriveDifferentContentReplaces(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-1166-content"
	cluster := testutil.TestClusterUUID
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", mustDay(t))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})

	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcFixtureCSV(0, 4, pvcFlat(1000))), orgID, cluster))

	// Same (pvc, day) — a new manifest, or a corrected export. Additive made
	// this 8 samples at an averaged 3000 bytes; replacement holds the delivery.
	require.NoError(t, ProcessStorageCSV(ctx, pool, strings.NewReader(
		pvcFixtureCSV(0, 4, pvcFlat(5000))), orgID, cluster))

	row := mustReadPVCDigest(t, ctx, pool, orgID)
	assert.Equal(t, 4, row.sampleCount, "the later delivery holds the day, not both (#1166)")
	assert.Equal(t, int64(5000), row.avg, "the mean is the delivery's, not a weighted blend (#1166)")
	assert.Equal(t, int64(5000), row.max)
}

// TestPVCDigestBatch_SplitPartsSumBeforeWrite is the constraint the batch
// exists for: two files of ONE manifest that split a day's hours must sum in
// the accumulator, so replacement writes 12 samples, not part two's 7.
func TestPVCDigestBatch_SplitPartsSumBeforeWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-1166-split"
	cluster := testutil.TestClusterUUID
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", mustDay(t))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})

	batch := NewPVCDigestBatch(pool, orgID, cluster, "manifest-split")
	n, err := batch.AddFile(ctx, strings.NewReader(pvcFixtureCSV(0, 5, pvcFlat(1000))))
	require.NoError(t, err)
	require.Equal(t, 5, n)
	n, err = batch.AddFile(ctx, strings.NewReader(pvcFixtureCSV(5, 12, pvcFlat(2000))))
	require.NoError(t, err)
	require.Equal(t, 7, n)
	require.NoError(t, batch.Flush(ctx))

	row := mustReadPVCDigest(t, ctx, pool, orgID)
	assert.Equal(t, 12, row.sampleCount, "both parts of one manifest must survive the replacement write")
	assert.Equal(t, int64((5*1000+7*2000)/12), row.avg, "the mean must cover both parts")
	assert.Equal(t, int64(2000), row.max)
	assert.Equal(t, int64(1000), row.min)
}

// TestProcessStorageCSV_ConcurrentDuplicateLandsOnce is the "two handlers past
// the Done check" window: the same file applied by two goroutines at once. The
// invariant is structural — the DO UPDATE SET list references only EXCLUDED for
// every measurement column, never daily_pvc_digests — so no interleaving can
// accumulate. Under the additive clause the second writer read the first's
// committed row and produced 8 samples.
func TestProcessStorageCSV_ConcurrentDuplicateLandsOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-1166-concurrent"
	cluster := testutil.TestClusterUUID
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", mustDay(t))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})

	csv := pvcFixtureCSV(0, 4, pvcFlat(1000))
	const deliveries = 4
	errs := make([]error, deliveries)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range deliveries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = ProcessStorageCSV(ctx, pool, strings.NewReader(csv), orgID, cluster)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "delivery %d", i)
	}

	row := mustReadPVCDigest(t, ctx, pool, orgID)
	assert.Equal(t, 4, row.sampleCount, "concurrent duplicate deliveries must land one application (#1166)")
	assert.Equal(t, int64(1000), row.avg)
}

// TestPVCDigestBatch_NewManifestReplacesDay is the KMO uninstall/reinstall case:
// the same month re-sent under a NEW manifest id. The manifest differs, the day
// does not — the newer delivery replaces it.
func TestPVCDigestBatch_NewManifestReplacesDay(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-1166-newmanifest"
	cluster := testutil.TestClusterUUID
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", mustDay(t))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_pvc_digests WHERE org_id = $1`, orgID)
	})

	first := NewPVCDigestBatch(pool, orgID, cluster, "manifest-1")
	_, err := first.AddFile(ctx, strings.NewReader(pvcFixtureCSV(0, 4, pvcFlat(1000))))
	require.NoError(t, err)
	require.NoError(t, first.Flush(ctx))

	second := NewPVCDigestBatch(pool, orgID, cluster, "manifest-2")
	_, err = second.AddFile(ctx, strings.NewReader(pvcFixtureCSV(0, 4, pvcFlat(5000))))
	require.NoError(t, err)
	require.NoError(t, second.Flush(ctx))

	row := mustReadPVCDigest(t, ctx, pool, orgID)
	assert.Equal(t, 4, row.sampleCount, "a re-upload under a new manifest must not double-count (#1166)")
	assert.Equal(t, int64(5000), row.avg)
}

func mustDay(t *testing.T) time.Time {
	t.Helper()
	day, err := time.Parse("2006-01-02", pvcBatch1166Day)
	require.NoError(t, err)
	return day
}
