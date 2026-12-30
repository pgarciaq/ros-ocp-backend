package ingestion

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	libcsv "github.com/redhatinsights/ros-ocp-backend/librobne/csv"
)

const hourlyIntervalSeconds int64 = 3600

// PVCRow is a parsed storage CSV row (librobne/csv.PVCRow).
type PVCRow = libcsv.PVCRow

// forEachPVCRow parses storage CSV rows one at a time without retaining a full-slice copy.
func forEachPVCRow(ctx context.Context, r io.Reader, fn func(PVCRow) error) (int, error) {
	count := 0
	skipped, err := libcsv.ForEachPVC(ctx, r, func(row libcsv.PVCRow) error {
		if err := fn(row); err != nil {
			return err
		}
		count++
		return nil
	})
	if skipped > 0 {
		metrics.IncCSVRowsSkipped("pvc", skipped)
		logging.GetLogger().Warnf("ParsePVCRows: skipped %d malformed or invalid rows", skipped)
	}
	return count, err
}

// ParsePVCRows parses the storage CSV into PVCRow structs.
// Processor ingest uses forEachPVCRow; this collector is for tests and callers
// that still want a slice. Empty PVC names are dropped. Bad timestamps are skipped.
func ParsePVCRows(r io.Reader) ([]PVCRow, error) {
	var rows []PVCRow
	_, err := forEachPVCRow(context.Background(), r, func(row PVCRow) error {
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

// pvcDigestKey groups PVC rows by day + PVC identity.
type pvcDigestKey struct {
	Date      time.Time
	Namespace string
	PVC       string
}

type pvcDigestAcc struct {
	pv             string
	storageClass   string
	capacity       int64
	request        int64
	usageSum       int64
	usageMin       int64
	usageMax       int64
	count          int
	lastSeenPod    string
	vmName         string
	latestInterval time.Time
}

// PVCDigestResult is a daily aggregated PVC digest.
type PVCDigestResult struct {
	BucketDate    time.Time
	Namespace     string
	PVC           string
	LastSeenPod   string
	VMName        string
	PV            string
	StorageClass  string
	CapacityBytes int64
	RequestBytes  int64
	UsageBytesMin int64
	UsageBytesMax int64
	UsageBytesAvg int64
	SampleCount   int
}

func addPVCRowToDigests(groups map[pvcDigestKey]*pvcDigestAcc, r PVCRow) {
	date := r.IntervalStart.UTC().Truncate(24 * time.Hour)
	key := pvcDigestKey{Date: date, Namespace: r.Namespace, PVC: r.PersistentVolumeClaim}

	intervalSeconds := int64(r.IntervalEnd.Sub(r.IntervalStart).Seconds())
	if intervalSeconds <= 0 {
		intervalSeconds = hourlyIntervalSeconds
	}

	// Convert byte-seconds to bytes for capacity and usage (integer division with rounding).
	capacityBytes := r.CapacityBytes
	if r.UsageByteSeconds > 0 && capacityBytes > 1e12 {
		capacityBytes = (capacityBytes + intervalSeconds/2) / intervalSeconds
	}
	usageBytes := (r.UsageByteSeconds + hourlyIntervalSeconds/2) / hourlyIntervalSeconds
	requestBytes := (r.RequestByteSeconds + hourlyIntervalSeconds/2) / hourlyIntervalSeconds

	acc, ok := groups[key]
	if !ok {
		acc = &pvcDigestAcc{
			pv:           r.PersistentVolume,
			storageClass: r.StorageClass,
			capacity:     capacityBytes,
			request:      requestBytes,
			usageMin:     usageBytes,
			usageMax:     usageBytes,
		}
		groups[key] = acc
	}

	if capacityBytes > acc.capacity {
		acc.capacity = capacityBytes
	}
	if requestBytes > acc.request {
		acc.request = requestBytes
	}
	if usageBytes < acc.usageMin {
		acc.usageMin = usageBytes
	}
	if usageBytes > acc.usageMax {
		acc.usageMax = usageBytes
	}
	acc.usageSum += usageBytes
	acc.count++
	if r.PersistentVolume != "" {
		acc.pv = r.PersistentVolume
	}
	if r.StorageClass != "" {
		acc.storageClass = r.StorageClass
	}
	if r.Pod != "" && (acc.latestInterval.IsZero() || !r.IntervalEnd.Before(acc.latestInterval)) {
		acc.latestInterval = r.IntervalEnd
		acc.lastSeenPod = r.Pod
		if r.VMName != "" {
			acc.vmName = r.VMName
		}
	}
	if r.VMName != "" && acc.vmName == "" {
		acc.vmName = r.VMName
	}
}

func pvcDigestResults(groups map[pvcDigestKey]*pvcDigestAcc) []PVCDigestResult {
	results := make([]PVCDigestResult, 0, len(groups))
	for key, acc := range groups {
		avg := acc.usageSum
		if acc.count > 0 {
			avg = acc.usageSum / int64(acc.count)
		}
		results = append(results, PVCDigestResult{
			BucketDate:    key.Date,
			Namespace:     key.Namespace,
			PVC:           key.PVC,
			LastSeenPod:   acc.lastSeenPod,
			VMName:        acc.vmName,
			PV:            acc.pv,
			StorageClass:  acc.storageClass,
			CapacityBytes: acc.capacity,
			RequestBytes:  acc.request,
			UsageBytesMin: acc.usageMin,
			UsageBytesMax: acc.usageMax,
			UsageBytesAvg: avg,
			SampleCount:   acc.count,
		})
	}
	return results
}

// ComputePVCDigests aggregates PVC rows into daily digests.
// The storage CSV uses byte-seconds; we convert to bytes by dividing
// by the interval duration (3600 seconds for hourly intervals).
func ComputePVCDigests(rows []PVCRow) []PVCDigestResult {
	groups := make(map[pvcDigestKey]*pvcDigestAcc)
	for _, r := range rows {
		addPVCRowToDigests(groups, r)
	}
	return pvcDigestResults(groups)
}

// EnsurePVCDigestPartitions creates monthly partitions of daily_pvc_digests
// for all months present in the digests slice (non-fatal on error).
func EnsurePVCDigestPartitions(ctx context.Context, pool *pgxpool.Pool, digests []PVCDigestResult) {
	months := map[time.Time]struct{}{}
	for _, d := range digests {
		monthStart := time.Date(d.BucketDate.Year(), d.BucketDate.Month(), 1, 0, 0, 0, 0, time.UTC)
		months[monthStart] = struct{}{}
	}
	for monthStart := range months {
		monthEnd := monthStart.AddDate(0, 1, 0)
		partName := fmt.Sprintf("daily_pvc_digests_%s", monthStart.Format("200601"))
		sql := fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s PARTITION OF daily_pvc_digests FOR VALUES FROM ('%s') TO ('%s')`,
			partName,
			monthStart.Format("2006-01-02"),
			monthEnd.Format("2006-01-02"),
		)
		if _, err := pool.Exec(ctx, sql); err != nil {
			logging.GetLogger().Warnf("EnsurePVCDigestPartitions: %s: %v (non-fatal)", partName, err)
		}
	}
}

// sortedPVCDigests returns the digests in a deterministic order matching the
// daily_pvc_digests unique index (cluster_uuid, namespace,
// persistentvolumeclaim, bucket_date), so concurrent files for one cluster
// lock rows in the same sequence (#1074).
func sortedPVCDigests(digests []PVCDigestResult) []PVCDigestResult {
	out := slices.Clone(digests)
	slices.SortFunc(out, func(a, b PVCDigestResult) int {
		if c := cmpStr(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		if c := cmpStr(a.PVC, b.PVC); c != 0 {
			return c
		}
		if a.BucketDate.Before(b.BucketDate) {
			return -1
		}
		if a.BucketDate.After(b.BucketDate) {
			return 1
		}
		return 0
	})
	return out
}

// upsertPVCDigestSQL is a guarded replacement (#1166 + #1231). The write
// replaces each (cluster, namespace, pvc, day) row with the manifest's
// complete contribution, but only when the incoming delivery is at least as
// complete as the stored day: the DO UPDATE fires only when
// daily_pvc_digests.sample_count <= EXCLUDED.sample_count. A conflict row
// failing that predicate reports RowsAffected == 0 — the skip signal
// UpsertPVCDigests counts — so a later, less-complete delivery cannot shrink
// a more complete day (koku's reportnumhours rule).
const upsertPVCDigestSQL = `
	INSERT INTO daily_pvc_digests (
		bucket_date, org_id, cluster_uuid, namespace,
		persistentvolumeclaim, persistentvolume, storageclass,
		capacity_bytes, request_bytes,
		usage_bytes_min, usage_bytes_max, usage_bytes_avg,
		sample_count, last_seen_pod, vm_name
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
	ON CONFLICT (cluster_uuid, namespace, persistentvolumeclaim, bucket_date)
	DO UPDATE SET
		persistentvolume = EXCLUDED.persistentvolume,
		storageclass = EXCLUDED.storageclass,
		last_seen_pod = CASE
			WHEN EXCLUDED.last_seen_pod != '' THEN EXCLUDED.last_seen_pod
			ELSE daily_pvc_digests.last_seen_pod
		END,
		vm_name = CASE
			WHEN EXCLUDED.vm_name != '' THEN EXCLUDED.vm_name
			ELSE daily_pvc_digests.vm_name
		END,
		capacity_bytes = EXCLUDED.capacity_bytes,
		request_bytes = EXCLUDED.request_bytes,
		usage_bytes_min = EXCLUDED.usage_bytes_min,
		usage_bytes_max = EXCLUDED.usage_bytes_max,
		usage_bytes_avg = EXCLUDED.usage_bytes_avg,
		sample_count = EXCLUDED.sample_count
	WHERE daily_pvc_digests.sample_count <= EXCLUDED.sample_count`

// UpsertPVCDigests writes daily PVC digests to the database, REPLACING each
// (cluster_uuid, namespace, persistentvolumeclaim, bucket_date) row whose
// delivery is at least as complete as the stored day, and REFUSING a
// less-complete one (#1231).
//
// The write is a guarded replacement, not an accumulation (#1166). Cross-file
// merging happens in PVCDigestBatch's accumulator before this statement runs,
// so the stored row is always the complete contribution of the manifest being
// digested — split parts of one day sum in memory, and a re-delivery of the
// same file (or a re-upload under a new manifest) replaces instead of doubling
// sample_count and re-weighting the mean. The additive clause this replaces
// only existed because PVC was written one file at a time. The #1231 guard
// adds the one predicate: a delivery holding FEWER samples than the stored
// day leaves the stored row untouched and counts one skip in
// rosocp_digest_shrink_skips_total{grain="pvc"}; equal or larger counts still
// replace, so month-to-date and full-day re-deliveries keep their semantics.
//
// The whole batch commits in ONE transaction (#1074): a per-row commit meant a
// transient error part-way through left earlier rows written, and the manifest
// retry ladder then applied them a second time. With replacement, a partial
// write would additionally leave a day holding only part of its files.
func UpsertPVCDigests(ctx context.Context, pool *pgxpool.Pool, digests []PVCDigestResult, orgID, clusterUUID string) error {
	if len(digests) == 0 {
		return nil
	}

	ordered := sortedPVCDigests(digests)

	return WithDeadlockRetry("upsert PVC digests", func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin PVC digest upsert: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		skips := 0
		for _, d := range ordered {
			tag, err := tx.Exec(ctx, upsertPVCDigestSQL,
				d.BucketDate, orgID, clusterUUID, d.Namespace,
				d.PVC, d.PV, d.StorageClass,
				d.CapacityBytes, d.RequestBytes,
				d.UsageBytesMin, d.UsageBytesMax, d.UsageBytesAvg,
				d.SampleCount, d.LastSeenPod, d.VMName,
			)
			if err != nil {
				return fmt.Errorf("upserting PVC digest %s/%s: %w", d.Namespace, d.PVC, err)
			}
			// A conflict row whose guard predicate is false reports zero
			// rows affected: the stored day stays the more complete version
			// (#1231). Inserts and guard-passing replacements report one.
			if tag.RowsAffected() == 0 {
				skips++
			}
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit PVC digests: %w", err)
		}
		if skips > 0 {
			// Counted after the commit so a deadlock-retried attempt cannot
			// double-count its own skips.
			metrics.IncDigestShrinkSkips("pvc", skips)
			logging.GetLogger().WithField("cluster_uuid", clusterUUID).
				Warnf("UpsertPVCDigests: refused %d less-complete digest delivery day(s) (sample_count shrink, #1231)", skips)
		}
		return nil
	})
}

// PVCDigestBatch accumulates a manifest's storage CSVs into one per-key digest
// map and writes them in a single guarded-replacement upsert (#1166, #1231).
//
// Storage CSVs of one manifest may carry disjoint portions of the same
// (namespace, pvc, day) — a count-based producer split puts hour 0-11 in one
// file and 12-23 in another, and a re-upload carries the same day again. The
// batch merges every file into the same accumulator before the write, so
// sample_count and usage_bytes_avg are the complete contribution even though
// the stored row is replaced rather than accumulated. A delivery carrying
// fewer samples than the stored day is refused by the #1231 shrink guard
// (see UpsertPVCDigests); month-to-date and full-day re-deliveries carry at
// least equal counts and keep replacing.
//
// Memory is bounded by the digest keys, not the file count: a day's parts share
// (namespace, pvc, day), so N files hold the union of keys, and one month of a
// cluster's PVCs is the practical ceiling.
type PVCDigestBatch struct {
	pool        *pgxpool.Pool
	orgID       string
	clusterUUID string
	manifestID  string
	groups      map[pvcDigestKey]*pvcDigestAcc
	files       int
}

// NewPVCDigestBatch returns an empty batch. manifestID is for logging only.
func NewPVCDigestBatch(pool *pgxpool.Pool, orgID, clusterUUID, manifestID string) *PVCDigestBatch {
	return &PVCDigestBatch{
		pool:        pool,
		orgID:       orgID,
		clusterUUID: clusterUUID,
		manifestID:  manifestID,
		groups:      make(map[pvcDigestKey]*pvcDigestAcc),
	}
}

// AddFile streams one storage CSV into the batch's accumulator and returns the
// number of rows parsed. Nothing is written until Flush.
func (b *PVCDigestBatch) AddFile(ctx context.Context, r io.Reader) (int, error) {
	n, err := forEachPVCRow(ctx, r, func(row PVCRow) error {
		addPVCRowToDigests(b.groups, row)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("parsing storage CSV: %w", err)
	}
	b.files++
	return n, nil
}

// Flush writes the accumulated digests in one transaction. An empty batch is a
// no-op (a manifest may legitimately carry no storage rows).
func (b *PVCDigestBatch) Flush(ctx context.Context) error {
	if len(b.groups) == 0 {
		logging.GetLogger().WithField("cluster_uuid", b.clusterUUID).
			Infof("PVCDigestBatch: no PVC rows found (manifest %s, %d files)", b.manifestID, b.files)
		return nil
	}

	digests := pvcDigestResults(b.groups)
	EnsurePVCDigestPartitions(ctx, b.pool, digests)
	if err := UpsertPVCDigests(ctx, b.pool, digests, b.orgID, b.clusterUUID); err != nil {
		return fmt.Errorf("upserting PVC digests: %w", err)
	}

	logging.GetLogger().WithField("cluster_uuid", b.clusterUUID).
		Infof("PVCDigestBatch: upserted %d PVC digests (manifest %s, %d files)", len(digests), b.manifestID, b.files)
	return nil
}

// ProcessStorageCSV ingests a single storage CSV.
//
// It is a one-file batch, so its semantics match the manifest batch: a second
// call for the same (namespace, pvc, day) REPLACES the stored row instead of
// adding to it, unless the second call carries fewer samples than the stored
// day — the #1231 shrink guard refuses that (see UpsertPVCDigests). No
// production caller splits one day across calls — the manifest path batches
// its storage files (see processStorageFileBatch) — so this entry point
// remains for the plugin contract and direct callers.
func ProcessStorageCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
	batch := NewPVCDigestBatch(pool, orgID, clusterUUID, "")
	n, err := batch.AddFile(ctx, r)
	if err != nil {
		return err
	}
	if n == 0 {
		logging.GetLogger().WithField("cluster_uuid", clusterUUID).Info("ProcessStorageCSV: no PVC rows found")
		return nil
	}
	return batch.Flush(ctx)
}
