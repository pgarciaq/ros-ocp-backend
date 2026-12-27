package ingestion

import (
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// #1005 (V20-LEG1-S17-01): a manifest's namespace files must contribute to ONE
// daily distribution per namespace/day. The per-file stream computed and
// REPLACED the digest per key at each file's EOF, so when the operator split a
// namespace CSV at the packaging threshold every part but the last was lost —
// percentiles, sample_count AND the ResourceQuota snapshot. Containers (#758)
// and the VM family (#707) were batched per manifest; namespace was not.
//
// NamespaceDigestBatch mirrors the container batch: the manifest's files
// stream into SHARED accumulators, with finite staging thresholds bounding
// memory. Past a threshold, raw samples go to the per-run UNLOGGED staging
// table instead of partial digest upserts; Flush computes each key's digest
// from staged + in-memory samples. The standalone per-file path
// (ProcessNamespaceCSVToDigests) keeps its last-writer semantics for callers
// outside the manifest pipeline.

const (
	// defaultNamespaceStageKeyThreshold bounds the in-memory digest GROUPS of
	// a manifest batch. At 96 samples per namespace-day (15-minute data),
	// 8192 groups is ~786k samples — on the order of a max-size file
	// (~100MB), now enforced per manifest. ROS_INGEST_FLUSH_BATCH_SIZE
	// overrides it (the config layer's MaxInt32 default does not count as
	// "set").
	defaultNamespaceStageKeyThreshold = 8192
	// defaultNamespaceStageSampleThreshold bounds in-memory SAMPLES — the key
	// threshold alone cannot bound a pathological single key. ~1M samples is
	// well past a max-size file.
	defaultNamespaceStageSampleThreshold = 1 << 20
)

// NamespaceDigestBatch accumulates one manifest's namespace digests.
type NamespaceDigestBatch struct {
	pool        *pgxpool.Pool
	orgID       string
	clusterUUID string
	manifestID  string
	// runID scopes staged samples to THIS batch instance (the same ownership
	// contract containers adopted in #1006): a second run for the same
	// manifest must neither delete nor read this run's rows.
	runID string

	// setupAux holds construction-time auxiliary failures (#1171): a failed
	// BH prune garbage-collects only, so it must not abort a batch whose
	// primary digests would then never be written.
	setupAux []AuxFailure

	groupedAll map[NamespaceDigestKey][]NamespaceMetricRow
	groupedBH  map[NamespaceDigestKey][]NamespaceMetricRow
	// quotaAggs is a MAX aggregate per (namespace, quota, day). It is tiny
	// relative to the samples and associative, so it stays in memory across
	// staging flushes instead of being staged.
	quotaAggs map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg

	scheduleCache *bhschedule.Cache

	totalRows           int
	memSamples          int
	stagedSamples       int
	digestBatchesStaged int
}

// NewNamespaceDigestBatch builds the manifest's shared namespace stream state.
// Staged rows are owned by this RUN, so overlapping runs for one manifest
// cannot delete or read each other's samples; a killed run's residue is swept
// by age (UNLOGGED staging truncates on a Postgres restart anyway).
func NewNamespaceDigestBatch(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, manifestID string) (*NamespaceDigestBatch, error) {
	// Postgres normalizes UUID columns to lowercase; normalize the in-memory
	// keys the same way or a remainder merge would miss its staged key.
	clusterUUID = strings.ToLower(clusterUUID)
	b := &NamespaceDigestBatch{
		pool:        pool,
		orgID:       orgID,
		clusterUUID: clusterUUID,
		manifestID:  manifestID,
		runID:       uuid.NewString(),
		groupedAll:  make(map[NamespaceDigestKey][]NamespaceMetricRow, 256),
		groupedBH:   make(map[NamespaceDigestKey][]NamespaceMetricRow),
		quotaAggs:   make(map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg),
	}
	if BusinessHoursAggregationEnabled() {
		var err error
		b.scheduleCache, err = bhschedule.LoadSchedules(ctx, pool, orgID, clusterUUID)
		if err != nil {
			return nil, fmt.Errorf("load business hours schedules: %w", err)
		}
		if b.scheduleCache != nil && !b.scheduleCache.ProducesBusinessHoursDigests() {
			if err := pruneBusinessHoursDigests(ctx, pool, orgID, clusterUUID); err != nil {
				// #1171 (DATA-03): auxiliary GC, never a reason to lose the
				// whole file's namespace digests.
				b.setupAux = append(b.setupAux, AuxFailure{Domain: "business_hours_prune", Err: err})
			}
		}
	}
	if err := sweepStaleNamespaceSamples(ctx, pool); err != nil {
		return nil, fmt.Errorf("sweep stale staged namespace samples: %w", err)
	}
	return b, nil
}

// stageKeyThreshold returns the in-memory group bound: the flush knob when
// explicitly set, else the batch default. The config layer defaults an unset
// knob to math.MaxInt32 — that sentinel is NOT a user choice.
func (b *NamespaceDigestBatch) stageKeyThreshold() int {
	if size := config.GetConfig().IngestFlushBatchSize; size > 0 && size != math.MaxInt32 {
		return size
	}
	return defaultNamespaceStageKeyThreshold
}

// AddFile streams one namespace CSV into the shared accumulators. Past a
// staging threshold the in-memory groups stage to the per-run table (raw
// samples — lossless) and the maps clear, bounding memory. Returns the parsed
// rows for hook-dispatch contract parity (nil: the namespace plugin's
// IngestCSV returns no rows).
func (b *NamespaceDigestBatch) AddFile(ctx context.Context, r io.Reader) ([]MetricRow, error) {
	_, err := forEachNamespaceCSVRow(ctx, r, func(row NamespaceMetricRow) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.totalRows++
		b.memSamples++
		// Cross-file duplicates are removed per key at digest time
		// (dedupeNamespaceDigestRows), so the in-memory window needs no
		// row-keyed dedupe map — that map would itself grow with the
		// sample count and defeat the staging bound.
		appendNamespaceUsageDigestRow(b.groupedAll, row, b.orgID, b.clusterUUID)
		appendNamespaceBusinessHoursRow(b.groupedBH, row, b.orgID, b.clusterUUID, b.scheduleCache)
		accumulateNamespaceQuotaRow(b.quotaAggs, row, b.orgID, b.clusterUUID)
		if b.memSamples >= defaultNamespaceStageSampleThreshold ||
			len(b.groupedAll)+len(b.groupedBH) >= b.stageKeyThreshold() {
			if err := b.stageDigestGroups(ctx); err != nil {
				return fmt.Errorf("staging namespace digest groups: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// stageDigestGroups writes the in-memory sample groups to the staging table
// and clears the maps. Samples, not partial digests, so staged data merges
// losslessly at finalize. A failure mid-way deletes THIS run's partial rows so
// the in-memory maps stay the single copy (no double count at finalize).
func (b *NamespaceDigestBatch) stageDigestGroups(ctx context.Context) error {
	// The quota aggregate is associative under the unknown-absorbing merge, so
	// it flushes at every staging boundary instead of growing for the whole
	// run. Unknown stays unknown across the boundary; a later known value
	// cannot heal it. The persisted aggregate is the only copy of this snapshot.
	if len(b.quotaAggs) > 0 {
		if err := upsertNamespaceQuotaDigestsFromAggs(ctx, b.pool, b.quotaAggs); err != nil {
			return fmt.Errorf("flush namespace quota digests at staging boundary: %w", err)
		}
		clear(b.quotaAggs)
	}
	if len(b.groupedAll) == 0 && len(b.groupedBH) == 0 {
		return nil
	}
	grouped := mergeNamespaceDigestGroups(b.groupedAll, b.groupedBH)
	staged := 0
	stageErr := WithDeadlockRetry("flush_namespace_sample_staging", func() error {
		tx, err := beginQuotaUsedWriteTx(ctx, b.pool)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()

		batch := &pgx.Batch{}
		queued := 0
		attemptStaged := 0
		for key, rows := range grouped {
			for _, row := range rows {
				batch.Queue(`
				INSERT INTO namespace_metric_samples_staging (
					run_id, manifest_id, org_id, cluster_uuid, namespace, bucket_date,
					schedule_type, interval_start,
					cpu_request_mc, cpu_usage_mc, mem_request_kib, mem_usage_kib,
					quota_name,
					cpu_request_hard_mc, cpu_limit_hard_mc,
					memory_request_hard_bytes, memory_limit_hard_bytes,
					cpu_request_used_mc, cpu_limit_used_mc,
					memory_request_used_bytes, memory_limit_used_bytes,
					storage_request_hard_bytes, storage_request_used_bytes,
					pods_hard, pods_used, object_count_hard, object_count_used,
					used_input_mask
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28)`,
					b.runID, b.manifestID, key.OrgID, key.ClusterUUID, key.Namespace, key.BucketDate,
					string(key.ScheduleType), row.IntervalStart,
					row.CPURequestMC, row.CPUUsageMC, row.MemRequestKiB, row.MemUsageKiB,
					row.QuotaName,
					row.CPURequestHardMC, row.CPULimitHardMC,
					row.MemoryRequestHardBytes, row.MemoryLimitHardBytes,
					row.CPURequestUsedMC.Ptr(), row.CPULimitUsedMC.Ptr(),
					row.MemoryRequestUsedBytes.Ptr(), row.MemoryLimitUsedBytes.Ptr(),
					row.StorageRequestHardBytes, row.StorageRequestUsedBytes.Ptr(),
					row.PodsHard, row.PodsUsed.Ptr(), row.ObjectCountHard, row.ObjectCountUsed.Ptr(),
					row.UsedInput.Int16())
				queued++
				attemptStaged++
				if queued >= 1000 {
					if err := flushQueuedBatch(ctx, tx, batch, queued); err != nil {
						return err
					}
					batch = &pgx.Batch{}
					queued = 0
				}
			}
		}
		if err := flushQueuedBatch(ctx, tx, batch, queued); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit staged namespace samples: %w", err)
		}
		staged = attemptStaged
		return nil
	})
	if stageErr != nil {
		if delErr := deleteStagedNamespaceRun(ctx, b.pool, b.runID); delErr != nil {
			logging.ForOrg(b.orgID, b.clusterUUID).Errorf(
				"NamespaceDigestBatch: failed to clean partial staging after stage error: %v", delErr)
		}
		return stageErr
	}
	b.stagedSamples += staged
	b.memSamples = 0
	clear(b.groupedAll)
	clear(b.groupedBH)
	b.digestBatchesStaged++
	metrics.SetIngestGroupsInMemory(0)
	logging.ForOrg(b.orgID, b.clusterUUID).Infof(
		"NamespaceDigestBatch: staged %d samples across %d groups (batch %d)", staged, len(grouped), b.digestBatchesStaged)
	return nil
}

// Flush finalizes the manifest: digests are computed per key — staged rows
// stream in chunks with the in-memory remainder merged per key — and written
// with the same upsert paths the per-file stream uses, followed by the quota
// snapshots. Staged rows are deleted on success; a failed Flush leaves files
// un-done, so the manifest retry re-processes from scratch.
func (b *NamespaceDigestBatch) Flush(ctx context.Context) error {
	if b.totalRows == 0 && b.digestBatchesStaged == 0 {
		logging.ForOrg(b.orgID, b.clusterUUID).Info("NamespaceDigestBatch: no rows parsed")
		return b.deferredAuxError()
	}

	upsertStart := time.Now()
	writeOK := false
	defer func() {
		if writeOK {
			metrics.ObserveIngestFlush(upsertStart)
			metrics.IncIngestFlushTotal()
		}
	}()

	if b.digestBatchesStaged > 0 {
		if err := b.finalizeStagedGroups(ctx); err != nil {
			// Scratch this run's rows so a failed attempt does not linger
			// until the retention sweep; the retry takes a fresh run ID and
			// re-processes the un-done files from scratch.
			b.cleanupStagedRun(ctx)
			return b.withFatal(err)
		}
	} else {
		grouped := mergeNamespaceDigestGroups(b.groupedAll, b.groupedBH)
		metrics.SetIngestGroupsInMemory(len(grouped))
		if len(grouped) > 0 {
			ensureNamespaceDigestPartitionsForKeys(ctx, b.pool, grouped)
			if err := WithDeadlockRetry("flush_namespace_digest_groups", func() error {
				return upsertNamespaceDigests(ctx, b.pool, dedupeNamespaceDigestGroups(grouped), b.scheduleCache)
			}); err != nil {
				return b.withFatal(err)
			}
		}
	}

	if len(b.quotaAggs) > 0 {
		if err := upsertNamespaceQuotaDigestsFromAggs(ctx, b.pool, b.quotaAggs); err != nil {
			return b.withFatal(fmt.Errorf("upsert namespace quota digests: %w", err))
		}
	}

	// The staged-run delete is a cleanup, not a domain: it must not swallow
	// the construction-time auxiliary failures (#1171, S17-04), and it must
	// not become a recorded degradation itself. It rides Fatal.
	var deleteErr error
	if b.digestBatchesStaged > 0 {
		if err := deleteStagedNamespaceRun(ctx, b.pool, b.runID); err != nil {
			deleteErr = fmt.Errorf("delete staged namespace samples for run %s: %w", b.runID, err)
		}
	}
	if len(b.setupAux) > 0 {
		return &AuxiliaryError{Failures: b.setupAux, Fatal: deleteErr}
	}
	if deleteErr != nil {
		return deleteErr
	}
	writeOK = true
	logging.ForOrg(b.orgID, b.clusterUUID).Infof(
		"NamespaceDigestBatch: finalized %d rows (staged batches: %d)", b.totalRows, b.digestBatchesStaged)
	return nil
}

// deferredAuxError returns the construction-time auxiliary failures, or nil.
func (b *NamespaceDigestBatch) deferredAuxError() error {
	if len(b.setupAux) == 0 {
		return nil
	}
	return &AuxiliaryError{Failures: b.setupAux}
}

// withFatal attaches the construction-time auxiliary failures to a fatal
// flush error so one Flush reports both.
func (b *NamespaceDigestBatch) withFatal(cause error) error {
	if len(b.setupAux) == 0 {
		return cause
	}
	return &AuxiliaryError{Failures: b.setupAux, Fatal: cause}
}

// DeferredAuxiliaryFailures exposes the construction-time auxiliary failures
// to a caller that never reaches Flush — the all-files-done replay path
// (#1171).
func (b *NamespaceDigestBatch) DeferredAuxiliaryFailures() *AuxiliaryError {
	if len(b.setupAux) == 0 {
		return nil
	}
	return &AuxiliaryError{Failures: b.setupAux}
}

// cleanupStagedRun best-effort deletes this run's staged samples; a failure is
// logged because the retention sweep is the backstop.
func (b *NamespaceDigestBatch) cleanupStagedRun(ctx context.Context) {
	if err := deleteStagedNamespaceRun(ctx, b.pool, b.runID); err != nil {
		logging.ForOrg(b.orgID, b.clusterUUID).Errorf(
			"NamespaceDigestBatch: failed to clean staged samples for run %s: %v", b.runID, err)
	}
}

const stagedNamespaceSampleColumns = `org_id, cluster_uuid, namespace, bucket_date, schedule_type, interval_start,
			cpu_request_mc, cpu_usage_mc, mem_request_kib, mem_usage_kib,
			quota_name,
			cpu_request_hard_mc, cpu_limit_hard_mc,
			memory_request_hard_bytes, memory_limit_hard_bytes,
			cpu_request_used_mc, cpu_limit_used_mc,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_hard_bytes, storage_request_used_bytes,
			pods_hard, pods_used, object_count_hard, object_count_used,
			used_input_mask`

// scanStagedNamespaceSample scans one staged row. Used values go through
// *int64 plus presence-v1 semantics so SQL NULL stays unknown and non-NULL
// zero stays a known observation; the mask is independent of the values.
func scanStagedNamespaceSample(rows pgx.Rows) (NamespaceDigestKey, NamespaceMetricRow, error) {
	var key NamespaceDigestKey
	var scheduleType string
	var row NamespaceMetricRow
	var cpuRequestUsed, cpuLimitUsed *int64
	var memoryRequestUsed, memoryLimitUsed *int64
	var storageRequestUsed, podsUsed, objectCountUsed *int64
	var usedInput int16
	if err := rows.Scan(&key.OrgID, &key.ClusterUUID, &key.Namespace, &key.BucketDate, &scheduleType,
		&row.IntervalStart, &row.CPURequestMC, &row.CPUUsageMC, &row.MemRequestKiB, &row.MemUsageKiB,
		&row.QuotaName,
		&row.CPURequestHardMC, &row.CPULimitHardMC,
		&row.MemoryRequestHardBytes, &row.MemoryLimitHardBytes,
		&cpuRequestUsed, &cpuLimitUsed,
		&memoryRequestUsed, &memoryLimitUsed,
		&row.StorageRequestHardBytes, &storageRequestUsed,
		&row.PodsHard, &podsUsed, &row.ObjectCountHard, &objectCountUsed,
		&usedInput); err != nil {
		return key, row, fmt.Errorf("scan staged namespace sample: %w", err)
	}
	// Staging has no marker: every staged used value is already in
	// presence-v1 form. NULL stays unknown and non-NULL zero is known.
	row.CPURequestUsedMC = quota.UsedFromStored(cpuRequestUsed, quota.UsedSemanticsPresenceV1)
	row.CPULimitUsedMC = quota.UsedFromStored(cpuLimitUsed, quota.UsedSemanticsPresenceV1)
	row.MemoryRequestUsedBytes = quota.UsedFromStored(memoryRequestUsed, quota.UsedSemanticsPresenceV1)
	row.MemoryLimitUsedBytes = quota.UsedFromStored(memoryLimitUsed, quota.UsedSemanticsPresenceV1)
	row.StorageRequestUsedBytes = quota.UsedFromStored(storageRequestUsed, quota.UsedSemanticsPresenceV1)
	row.PodsUsed = quota.UsedFromStored(podsUsed, quota.UsedSemanticsPresenceV1)
	row.ObjectCountUsed = quota.UsedFromStored(objectCountUsed, quota.UsedSemanticsPresenceV1)
	row.UsedInput = quota.UsedInputMaskFromInt16(usedInput)
	key.ScheduleType = ScheduleType(scheduleType)
	row.Namespace = key.Namespace
	row.ClusterID = key.ClusterUUID
	return key, row, nil
}

// finalizeStagedGroups streams the staged samples per key (ORDER BY key),
// merging each key's in-memory remainder, and upserts digests in key chunks.
// Chunks flush only on KEY TRANSITIONS: a key's rows are contiguous under the
// ORDER BY, and flushing mid-key would split its samples across two
// replacement upserts.
func (b *NamespaceDigestBatch) finalizeStagedGroups(ctx context.Context) error {
	var preCount int
	if err := b.pool.QueryRow(ctx,
		`SELECT count(*) FROM namespace_metric_samples_staging WHERE manifest_id = $1 AND run_id = $2`,
		b.manifestID, b.runID).Scan(&preCount); err != nil {
		return fmt.Errorf("pre-count staged namespace samples: %w", err)
	}
	if preCount != b.stagedSamples {
		return fmt.Errorf("staged namespace sample count mismatch: wrote %d, staged %d (this run's staging lost — retrying)",
			b.stagedSamples, preCount)
	}

	rows, err := b.pool.Query(ctx, `
		SELECT `+stagedNamespaceSampleColumns+`
		FROM namespace_metric_samples_staging
		WHERE manifest_id = $1 AND run_id = $2
		ORDER BY namespace, bucket_date, schedule_type, interval_start`,
		b.manifestID, b.runID)
	if err != nil {
		return fmt.Errorf("read staged namespace samples: %w", err)
	}
	defer rows.Close()

	chunk := make(map[NamespaceDigestKey][]NamespaceMetricRow, stagedChunkKeys)
	var currentKey NamespaceDigestKey
	haveCurrent := false
	read := 0
	flushChunk := func() error {
		if len(chunk) == 0 {
			return nil
		}
		ensureNamespaceDigestPartitionsForKeys(ctx, b.pool, chunk)
		if err := WithDeadlockRetry("flush_namespace_digest_groups", func() error {
			return upsertNamespaceDigests(ctx, b.pool, dedupeNamespaceDigestGroups(chunk), b.scheduleCache)
		}); err != nil {
			return err
		}
		chunk = make(map[NamespaceDigestKey][]NamespaceMetricRow, stagedChunkKeys)
		return nil
	}

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		key, row, err := scanStagedNamespaceSample(rows)
		if err != nil {
			return err
		}
		read++
		if haveCurrent && key != currentKey && len(chunk) >= stagedChunkKeys {
			// Key transition: safe to flush without splitting a key's
			// samples across replacement upserts.
			if err := flushChunk(); err != nil {
				return err
			}
		}
		currentKey, haveCurrent = key, true
		chunk[key] = append(chunk[key], row)
		// Merge this key's in-memory remainder (samples after the last
		// staging flush) exactly once.
		if rem, ok := b.groupedAll[key]; ok {
			chunk[key] = append(chunk[key], rem...)
			delete(b.groupedAll, key)
		}
		if rem, ok := b.groupedBH[key]; ok {
			chunk[key] = append(chunk[key], rem...)
			delete(b.groupedBH, key)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate staged namespace samples: %w", err)
	}
	if err := flushChunk(); err != nil {
		return err
	}

	// UNLOGGED staging truncates on a Postgres restart while the worker may
	// survive — finalizing against silently-missing rows would mark files
	// done with incomplete data. Any mismatch is a hard error; the manifest
	// retry re-processes from scratch.
	if read != b.stagedSamples {
		return fmt.Errorf("staged namespace sample count mismatch: wrote %d, read back %d (this run's staging lost — retrying)",
			b.stagedSamples, read)
	}

	// Keys that never staged (memory-only remainder).
	grouped := mergeNamespaceDigestGroups(b.groupedAll, b.groupedBH)
	if len(grouped) > 0 {
		ensureNamespaceDigestPartitionsForKeys(ctx, b.pool, grouped)
		if err := WithDeadlockRetry("flush_namespace_digest_groups", func() error {
			return upsertNamespaceDigests(ctx, b.pool, dedupeNamespaceDigestGroups(grouped), b.scheduleCache)
		}); err != nil {
			return err
		}
	}
	return nil
}

// dedupeNamespaceDigestGroups removes duplicate samples within each key — the
// stream path dedupes by namespace|interval_start, and since both fields are
// fixed by the key the per-key form is equivalent. It applies to EVERY
// schedule type (#1171, S17-06): the earlier all-hours-only exemption assumed
// parts are disjoint by construction, which a re-upload or overlapping part
// falsifies — and the business-hours digest then double-counted a sample the
// all-hours digest collapsed, so the two schedules disagreed on the same data.
func dedupeNamespaceDigestGroups(grouped map[NamespaceDigestKey][]NamespaceMetricRow) map[NamespaceDigestKey][]NamespaceMetricRow {
	for key, rows := range grouped {
		if len(rows) < 2 {
			continue
		}
		seen := make(map[string]struct{}, len(rows))
		out := rows[:0]
		for _, row := range rows {
			k := namespaceUsageDedupeKey(row)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, row)
		}
		grouped[key] = out
	}
	return grouped
}

func deleteStagedNamespaceRun(ctx context.Context, pool *pgxpool.Pool, runID string) error {
	if runID == "" {
		return nil
	}
	return withFencedNamespaceStagingWrite(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`DELETE FROM namespace_metric_samples_staging WHERE run_id = $1`, runID)
		return err
	})
}

// namespaceStagingRetention bounds crash residue. A run deletes its own rows on
// every exit path, so only a killed process leaves rows behind; those are
// swept once older than this.
const namespaceStagingRetention = "24 hours"

func sweepStaleNamespaceSamples(ctx context.Context, pool *pgxpool.Pool) error {
	return withFencedNamespaceStagingWrite(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`DELETE FROM namespace_metric_samples_staging WHERE created_at < now() - interval '`+namespaceStagingRetention+`'`)
		return err
	})
}

// withFencedNamespaceStagingWrite runs one staging cleanup/sweep statement in
// a transaction that has proved the quota-used writer fence. The attestation
// is transaction-local; callers must not use the pool for fenced staging DML.
func withFencedNamespaceStagingWrite(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := beginQuotaUsedWriteTx(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit namespace staging cleanup: %w", err)
	}
	return nil
}
