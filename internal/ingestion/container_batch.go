package ingestion

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
)

// #758 (V15-08): a manifest's container files must contribute to ONE daily
// distribution per container/day. The per-file stream computed and REPLACED
// the digest per key at each file's EOF, so files carrying disjoint portions
// of the same container/day clobbered each other (count-based producer splits
// do not enforce container/day boundaries).
//
// ContainerDigestBatch is the approved option-B hybrid: the manifest's files
// stream into SHARED accumulators (lossless — raw samples union), with
// finite staging thresholds bounding memory. Past a threshold, samples go
// to the per-manifest UNLOGGED staging table instead of partial digest
// upserts; Flush computes digests per key, streaming staged rows in chunks
// and merging any in-memory remainder. The standalone per-file path
// (ParseAndDigestCSV and friends) keeps today's semantics for its callers.

const (
	// defaultContainerStageKeyThreshold bounds the in-memory digest GROUPS of
	// a manifest batch before samples stage to disk. ~8k container-day groups
	// at 96-384 samples each is on the order of today's single max-size file
	// (~100MB CSV ≈ 600k samples) — the status quo ceiling, now enforced per
	// manifest. ROS_INGEST_FLUSH_BATCH_SIZE overrides it (an explicitly set
	// knob keeps its contract; the config layer's MaxInt32 default does not
	// count as "set").
	defaultContainerStageKeyThreshold = 8192
	// defaultContainerStageSampleThreshold bounds in-memory SAMPLES — the
	// key threshold alone cannot bound a pathological single key (one
	// container/day with unbounded samples). ~1M samples ≈ 200MB.
	defaultContainerStageSampleThreshold = 1 << 20
)

// stagedChunkKeys bounds the digest-key chunk held while finalizing staged
// samples — the per-key compute is streaming, so finalize memory is one
// chunk of keys plus its samples.
const stagedChunkKeys = 1024

// ContainerDigestBatch accumulates one manifest's container digests.
type ContainerDigestBatch struct {
	pool        *pgxpool.Pool
	orgID       string
	clusterUUID string
	manifestID  string
	// runID scopes the staged samples to THIS batch instance (#1006): a
	// second run for the same manifest must neither delete nor read the
	// first run's rows.
	runID string

	// setupAux holds construction-time auxiliary failures (#1171). The BH
	// prune only garbage-collects schedule_type='business_hours' rows, so
	// its failure must not abort a batch whose primary digests would then
	// never be written at all. Carried to the caller through Flush (or
	// DeferredAuxiliaryFailures on the no-op replay path).
	setupAux []AuxFailure

	groupedAll map[DigestKey][]metricSample
	groupedBH  map[DigestKey][]metricSample

	scheduleCache    *bhschedule.Cache
	gpuAccum         *gpuStreamAccumulator
	gpuBHAccum       *gpuStreamAccumulator
	nodeAccum        map[NodeDayKey]*NodeDayAccumulator
	nodeBHAccum      map[NodeDayKey]*NodeDayAccumulator
	nodeClusterSched bhschedule.Schedule
	writeNodeBH      bool
	writeGPUBH       bool

	totalRows           int
	memSamples          int
	stagedSamples       int
	digestBatchesStaged int

	// coverage is the file-set's distinct (namespace, workload, type) set,
	// surfaced after Flush so per-file observers (the hcp tripwire, #1083)
	// see batched container files too. Bounded by the distinct group count,
	// never by the row count, and never cleared by staging.
	coverage map[IngestCoverage]struct{}
}

// NewContainerDigestBatch builds the manifest's shared stream state. Staged
// rows are owned by this RUN (#1006): every statement is scoped to runID, so
// overlapping runs for one manifest — duplicate messages on other partitions,
// retries on a second replica — cannot delete or read each other's samples.
// Rows left by a killed run are scratch and are swept after the retention
// window; UNLOGGED staging truncates on a Postgres restart anyway.
func NewContainerDigestBatch(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, manifestID string, opts ParseDigestOptions) (*ContainerDigestBatch, error) {
	// #758 review finding: Postgres normalizes UUID columns to lowercase,
	// so staged keys come back lowercase — normalize the in-memory keys the
	// same way or a remainder merge would miss its staged key (the later
	// memory-only upsert would then REPLACE the staged digest).
	clusterUUID = strings.ToLower(clusterUUID)
	b := &ContainerDigestBatch{
		pool:        pool,
		orgID:       orgID,
		clusterUUID: clusterUUID,
		manifestID:  manifestID,
		runID:       uuid.NewString(),
		groupedAll:  make(map[DigestKey][]metricSample, defaultGroupedAllCapacity),
		groupedBH:   make(map[DigestKey][]metricSample, defaultGroupedBHCapacity),
		coverage:    make(map[IngestCoverage]struct{}, defaultGroupedAllCapacity),
	}
	if opts.EnableGPU {
		b.gpuAccum = newGPUStreamAccumulator()
	}
	if opts.EnableNode {
		b.nodeAccum = make(map[NodeDayKey]*NodeDayAccumulator, defaultNodeAccumCapacity)
	}
	if BusinessHoursAggregationEnabled() {
		var err error
		b.scheduleCache, err = bhschedule.LoadSchedules(ctx, pool, orgID, clusterUUID)
		if err != nil {
			return nil, fmt.Errorf("load business hours schedules: %w", err)
		}
		if b.scheduleCache != nil && !b.scheduleCache.ProducesBusinessHoursDigests() {
			if err := pruneBusinessHoursDigests(ctx, pool, orgID, clusterUUID); err != nil {
				// #1171 (DATA-03): a failed prune is auxiliary. Aborting
				// construction would fail the file before a single primary
				// digest was written, turning a best-effort GC into data loss.
				b.setupAux = append(b.setupAux, AuxFailure{Domain: "business_hours_prune", Err: err})
			}
		}
		if b.scheduleCache != nil && !b.scheduleCache.ProducesNodeBusinessHoursDigests() {
			if err := bhschedule.PruneClusterNodeBusinessHoursDigests(ctx, pool, orgID, clusterUUID); err != nil {
				b.setupAux = append(b.setupAux, AuxFailure{Domain: "node_business_hours_prune", Err: err})
			}
		}
		if opts.EnableNode && b.scheduleCache != nil && b.scheduleCache.ProducesNodeBusinessHoursDigests() {
			b.nodeBHAccum = make(map[NodeDayKey]*NodeDayAccumulator, defaultNodeAccumCapacity)
			b.nodeClusterSched = b.scheduleCache.ResolveCluster()
			b.writeNodeBH = true
		}
		if opts.EnableGPU && b.scheduleCache != nil && b.scheduleCache.ProducesBusinessHoursDigests() {
			b.gpuBHAccum = newGPUStreamAccumulator()
			b.writeGPUBH = true
		}
	}
	if err := sweepStaleContainerSamples(ctx, pool); err != nil {
		return nil, fmt.Errorf("sweep stale staged samples: %w", err)
	}
	return b, nil
}

// stageKeyThreshold returns the in-memory group bound: the flush knob when
// explicitly set (preserving its memory contract), else the batch default.
// The config layer defaults an unset knob to math.MaxInt32 — that sentinel
// is NOT a user choice and must not defeat the bound.
func (b *ContainerDigestBatch) stageKeyThreshold() int {
	if size := config.GetConfig().IngestFlushBatchSize; size > 0 && size != math.MaxInt32 {
		return size
	}
	return defaultContainerStageKeyThreshold
}

// AddFile streams one container CSV into the shared accumulators. Past a
// staging threshold, the in-memory groups stage to the per-manifest table
// (raw samples — lossless) and the maps clear, bounding memory. Returns the
// parsed rows for hook-dispatch contract parity (nil today: the container
// plugin's IngestCSV returns no rows); call [ContainerDigestBatch.Coverage]
// after Flush for the per-file-set observation hooks consume (#1083).
func (b *ContainerDigestBatch) AddFile(ctx context.Context, r io.Reader) ([]MetricRow, error) {
	_, err := forEachCSVRow(ctx, r, func(row MetricRow) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.totalRows++
		b.memSamples++
		b.coverage[IngestCoverage{Namespace: row.Namespace, Workload: row.WorkloadName, WorkloadType: row.WorkloadType}] = struct{}{}
		appendGroupedRow(b.groupedAll, row, b.orgID, b.clusterUUID, ScheduleTypeAllHours, nil)
		appendBusinessHoursRow(b.groupedBH, row, b.orgID, b.clusterUUID, b.scheduleCache)
		if b.gpuAccum != nil {
			b.gpuAccum.add(row)
		}
		if b.writeGPUBH {
			sched := b.scheduleCache.Resolve(row.Namespace)
			b.gpuBHAccum.addIfWeight(row, bhschedule.ScheduleWeight(row.IntervalStart, sched))
		}
		addNodeMetricRow(b.nodeAccum, row, 1)
		if b.writeNodeBH {
			addNodeMetricRow(b.nodeBHAccum, row, bhschedule.ScheduleWeight(row.IntervalStart, b.nodeClusterSched))
		}
		if b.memSamples >= defaultContainerStageSampleThreshold ||
			digestGroupCount(b.groupedAll, b.groupedBH) >= b.stageKeyThreshold() {
			if err := b.stageDigestGroups(ctx); err != nil {
				return fmt.Errorf("staging digest groups: %w", err)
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
// and clears the maps — the memory bound. Samples, not partial digests:
// staged data merges losslessly at finalize. A failure mid-way deletes the
// manifest's partial staged rows so the in-memory maps stay the single copy
// (no double count at finalize).
func (b *ContainerDigestBatch) stageDigestGroups(ctx context.Context) error {
	if len(b.groupedAll) == 0 && len(b.groupedBH) == 0 {
		return nil
	}
	start := time.Now()
	grouped := mergeDigestGroups(b.groupedAll, b.groupedBH)
	batch := &pgx.Batch{}
	queued := 0
	// #858 review P1: `queued` RESETS after each 1000-row chunk flush —
	// the accounting must accumulate separately, or only the final
	// partial chunk is counted (a 1,001-row stage would account 1).
	staged := 0
	stageErr := func() error {
		for key, samples := range grouped {
			for _, s := range samples {
				batch.Queue(`
				INSERT INTO container_metric_samples_staging (
					run_id, manifest_id, org_id, cluster_uuid, namespace, workload, workload_type,
					container_name, bucket_date, schedule_type,
					interval_start, pod,
					cpu_request_mc, cpu_usage_mc, cpu_throttle_mc,
					mem_request_kib, mem_usage_kib, mem_rss_kib,
					oom_count, restart_count,
					workload_pod_count, desired_replicas, available_replicas
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)`,
					b.runID, b.manifestID, key.OrgID, key.ClusterUUID, key.Namespace, key.Workload, key.WorkloadType,
					key.ContainerName, key.BucketDate, string(key.ScheduleType),
					s.IntervalStart, s.Pod,
					s.CPURequestMC, s.CPUUsageMC, s.CPUThrottleMC,
					s.MemRequestKiB, s.MemUsageKiB, s.MemRSSKiB,
					s.OOMCount, s.RestartCount,
					s.WorkloadPodCount, s.DesiredReplicas, s.AvailableReplicas)
				queued++
				staged++
				if queued >= 1000 {
					if err := flushQueuedBatch(ctx, b.pool, batch, queued); err != nil {
						return err
					}
					batch = &pgx.Batch{}
					queued = 0
				}
			}
		}
		return flushQueuedBatch(ctx, b.pool, batch, queued)
	}()
	if stageErr != nil {
		// Partial staging cleanup (#758 review finding): committed chunks
		// plus intact maps would double-count at finalize. Scoped to this
		// run (#1006) — another run's staged rows are not ours to delete.
		if delErr := deleteStagedContainerRun(ctx, b.pool, b.runID); delErr != nil {
			logging.ForOrg(b.orgID, b.clusterUUID).Errorf(
				"ContainerDigestBatch: failed to clean partial staging after stage error: %v", delErr)
		}
		return stageErr
	}
	// #858: count the ACTUAL staged rows (`staged`, cumulative across
	// chunk flushes) — every input row
	// stages as all-hours, and rows inside an enabled business-hours
	// schedule stage a SECOND business-hours sample. The previous
	// input-row accounting (memSamples) undercounted BH-enabled staging,
	// so the finalize integrity check read back more than was accounted
	// and hard-failed a perfectly intact staging table (deterministically,
	// after digest chunks had committed). memSamples keeps its separate
	// role: the input-sample staging threshold.
	b.stagedSamples += staged
	b.memSamples = 0
	clear(b.groupedAll)
	clear(b.groupedBH)
	// #1171 (S17-05): coverage is part of the memory bound too — it is
	// bounded by the distinct group count, not the row count, but keeping
	// it across a staging boundary would let the bound grow with the file
	// set. finalizeStagedGroups rebuilds it from the staged keys it already
	// streams (zero extra query), so Coverage() after Flush is unchanged.
	clear(b.coverage)
	b.digestBatchesStaged++
	metrics.SetIngestGroupsInMemory(0)
	logging.ForOrg(b.orgID, b.clusterUUID).Infof(
		"ContainerDigestBatch: staged %d samples across %d groups (batch %d)", staged, len(grouped), b.digestBatchesStaged)
	_ = start
	return nil
}

// Coverage returns the distinct (namespace, workload, workload type) entries
// the batch ingested, sorted for determinism. Valid after Flush; it is what
// per-file hook consumers receive for batched container files (#1083).
func (b *ContainerDigestBatch) Coverage() []IngestCoverage {
	out := make([]IngestCoverage, 0, len(b.coverage))
	for entry := range b.coverage {
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, c IngestCoverage) int {
		if cmp := cmpStr(a.Namespace, c.Namespace); cmp != 0 {
			return cmp
		}
		if cmp := cmpStr(a.Workload, c.Workload); cmp != 0 {
			return cmp
		}
		return cmpStr(a.WorkloadType, c.WorkloadType)
	})
	return out
}

// Flush finalizes the manifest: digests are computed per key — staged rows
// stream in chunks with the in-memory remainder merged per key — and written
// with the same upsert paths the per-file stream uses. GPU/node accumulators
// (aggregated shapes, never staged) write here too, including hourly node
// digests. Staged rows are deleted on success; a failed Flush leaves files
// un-done, so the manifest retry re-processes from scratch.
func (b *ContainerDigestBatch) Flush(ctx context.Context) error {
	if b.totalRows == 0 && b.digestBatchesStaged == 0 {
		logging.ForOrg(b.orgID, b.clusterUUID).Info("ContainerDigestBatch: no rows parsed")
		return b.deferredAuxError()
	}

	if b.digestBatchesStaged > 0 {
		if err := b.finalizeStagedGroups(ctx); err != nil {
			// Scratching this run's staged rows keeps a failed attempt from
			// lingering until the retention sweep; the retry takes a fresh
			// run ID and re-processes the un-done files from scratch (#1006).
			b.cleanupStagedRun(ctx)
			return b.withFatal(err)
		}
	} else {
		grouped := mergeDigestGroups(b.groupedAll, b.groupedBH)
		metrics.SetIngestGroupsInMemory(len(grouped))
		if err := ensureDigestPartitionsForKeys(ctx, b.pool, grouped); err != nil {
			return b.withFatal(fmt.Errorf("digest partitions: %w", err))
		}
		if singleIngestTxEligible(b.totalRows, len(grouped), 0) {
			if err := commitContainerDigestsInSingleTx(ctx, b.pool, grouped, b.scheduleCache, b.orgID, b.clusterUUID); err != nil {
				return b.withFatal(err)
			}
		} else if err := upsertContainerDigests(ctx, b.pool, grouped, b.scheduleCache); err != nil {
			return b.withFatal(err)
		}
	}

	// Auxiliary domains (#1009): the container digests are committed (single
	// tx, chunked upsert, or the staged finalize), so GPU/node failures are
	// collected and returned as *AuxiliaryError for the ADR-0102 non-fatal
	// treatment. Every domain is attempted even after a failure, and a failed
	// GPU flush no longer keeps a successfully ingested file un-done.
	var auxFailures []AuxFailure
	if b.gpuAccum != nil {
		if err := b.gpuAccum.flush(ctx, b.pool, b.orgID, b.clusterUUID); err != nil {
			auxFailures = append(auxFailures, AuxFailure{Domain: "gpu", Err: err})
		}
	}
	if b.gpuBHAccum != nil {
		if err := b.gpuBHAccum.flushWithSchedule(ctx, b.pool, b.orgID, b.clusterUUID, ScheduleTypeBusinessHours); err != nil {
			auxFailures = append(auxFailures, AuxFailure{Domain: "gpu_business_hours", Err: err})
		}
	}
	if len(b.nodeAccum) > 0 {
		cfg := config.GetConfig()
		if err := FlushNodeDigests(ctx, b.pool, b.nodeAccum, b.orgID, b.clusterUUID, cfg.NodeAllocatableFactor); err != nil {
			auxFailures = append(auxFailures, AuxFailure{Domain: "node", Err: err})
		}
	}
	if len(b.nodeBHAccum) > 0 {
		cfg := config.GetConfig()
		if err := FlushNodeDigestsWithSchedule(ctx, b.pool, b.nodeBHAccum, b.orgID, b.clusterUUID, cfg.NodeAllocatableFactor, ScheduleTypeBusinessHours); err != nil {
			auxFailures = append(auxFailures, AuxFailure{Domain: "node_business_hours", Err: err})
		}
	}

	// Hourly node digests (#758 review finding — the per-file path writes
	// them at EOF; the batch must too or the node hourly-utilization API
	// loses data ingested via container files).
	if len(b.nodeAccum) > 0 && config.HourlyNodeDigestsEnabled() {
		hourlyMap := BuildHourlyNodeDigests(b.nodeAccum)
		if err := UpsertHourlyNodeDigests(ctx, b.pool, b.orgID, b.clusterUUID, hourlyMap); err != nil {
			auxFailures = append(auxFailures, AuxFailure{Domain: "node_hourly", Err: err})
		}
	}

	// The staged-run delete is a cleanup, not a domain: it must not swallow
	// the auxiliary failures above (#1171, S17-04), and it must not turn a
	// retryable cleanup failure into a recorded degradation either. It rides
	// Fatal, so the caller reports the domains AND fails the file.
	var deleteErr error
	if b.digestBatchesStaged > 0 {
		if err := deleteStagedContainerRun(ctx, b.pool, b.runID); err != nil {
			deleteErr = fmt.Errorf("delete staged samples for run %s: %w", b.runID, err)
		}
	}
	if len(b.setupAux) > 0 || len(auxFailures) > 0 {
		failures := make([]AuxFailure, 0, len(b.setupAux)+len(auxFailures))
		failures = append(failures, b.setupAux...)
		failures = append(failures, auxFailures...)
		return &AuxiliaryError{Failures: failures, Fatal: deleteErr}
	}
	if deleteErr != nil {
		return deleteErr
	}
	logging.ForOrg(b.orgID, b.clusterUUID).Infof(
		"ContainerDigestBatch: finalized %d rows (staged batches: %d)", b.totalRows, b.digestBatchesStaged)
	return nil
}

// deferredAuxError returns the construction-time auxiliary failures, or nil.
func (b *ContainerDigestBatch) deferredAuxError() error {
	if len(b.setupAux) == 0 {
		return nil
	}
	return &AuxiliaryError{Failures: b.setupAux}
}

// withFatal attaches the construction-time auxiliary failures to a fatal
// flush error so one Flush reports both: the caller records the degradation
// and still fails the file.
func (b *ContainerDigestBatch) withFatal(cause error) error {
	if len(b.setupAux) == 0 {
		return cause
	}
	return &AuxiliaryError{Failures: b.setupAux, Fatal: cause}
}

// DeferredAuxiliaryFailures exposes the construction-time auxiliary failures
// (BH prune) to a caller that never reaches Flush — the all-files-done replay
// path, where a no-op run must not hide the degradation (#1171).
func (b *ContainerDigestBatch) DeferredAuxiliaryFailures() *AuxiliaryError {
	if len(b.setupAux) == 0 {
		return nil
	}
	return &AuxiliaryError{Failures: b.setupAux}
}

// cleanupStagedRun best-effort deletes this run's staged samples; a failure is
// logged because the retention sweep is the backstop.
func (b *ContainerDigestBatch) cleanupStagedRun(ctx context.Context) {
	if err := deleteStagedContainerRun(ctx, b.pool, b.runID); err != nil {
		logging.ForOrg(b.orgID, b.clusterUUID).Errorf(
			"ContainerDigestBatch: failed to clean staged samples for run %s: %v", b.runID, err)
	}
}

// finalizeStagedGroups streams the staged samples per key (ORDER BY key),
// merging each key's in-memory remainder, and upserts digests in key chunks
// — memory stays bounded by one chunk plus its samples. Chunks flush only on
// KEY TRANSITIONS: a key's rows are contiguous under the ORDER BY, and
// flushing mid-key would split its samples across two replacement upserts
// (#758 review finding).
func (b *ContainerDigestBatch) finalizeStagedGroups(ctx context.Context) error {
	// #858: the pre-count — the same integrity check as the streaming
	// count below, run BEFORE the finalize commits any digest chunk, so
	// a mismatch leaves no partial digests behind a failed flush.
	var preCount int
	if err := b.pool.QueryRow(ctx,
		`SELECT count(*) FROM container_metric_samples_staging WHERE manifest_id = $1 AND run_id = $2`,
		b.manifestID, b.runID).Scan(&preCount); err != nil {
		return fmt.Errorf("pre-count staged samples: %w", err)
	}
	if preCount != b.stagedSamples {
		return fmt.Errorf("staged sample count mismatch: wrote %d, staged %d (this run's staging lost — retrying)",
			b.stagedSamples, preCount)
	}

	rows, err := b.pool.Query(ctx, `
		SELECT org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			bucket_date, schedule_type, interval_start, pod,
			cpu_request_mc, cpu_usage_mc, cpu_throttle_mc,
			mem_request_kib, mem_usage_kib, mem_rss_kib,
			oom_count, restart_count, workload_pod_count, desired_replicas, available_replicas
		FROM container_metric_samples_staging
		WHERE manifest_id = $1 AND run_id = $2
		ORDER BY namespace, workload, workload_type, container_name, bucket_date, schedule_type`,
		b.manifestID, b.runID)
	if err != nil {
		return fmt.Errorf("read staged samples: %w", err)
	}
	defer rows.Close()

	chunk := make(map[DigestKey][]metricSample, stagedChunkKeys)
	var currentKey DigestKey
	haveCurrent := false
	read := 0
	flushChunk := func() error {
		if len(chunk) == 0 {
			return nil
		}
		if err := ensureDigestPartitionsForKeys(ctx, b.pool, chunk); err != nil {
			return fmt.Errorf("digest partitions: %w", err)
		}
		if err := upsertContainerDigests(ctx, b.pool, chunk, b.scheduleCache); err != nil {
			return err
		}
		chunk = make(map[DigestKey][]metricSample, stagedChunkKeys)
		return nil
	}

	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var key DigestKey
		var scheduleType string
		var s metricSample
		if err := rows.Scan(&key.OrgID, &key.ClusterUUID, &key.Namespace, &key.Workload, &key.WorkloadType,
			&key.ContainerName, &key.BucketDate, &scheduleType, &s.IntervalStart, &s.Pod,
			&s.CPURequestMC, &s.CPUUsageMC, &s.CPUThrottleMC,
			&s.MemRequestKiB, &s.MemUsageKiB, &s.MemRSSKiB,
			&s.OOMCount, &s.RestartCount, &s.WorkloadPodCount, &s.DesiredReplicas, &s.AvailableReplicas); err != nil {
			return fmt.Errorf("scan staged sample: %w", err)
		}
		key.ScheduleType = ScheduleType(scheduleType)
		// #1171 (S17-05): coverage was cleared at the last staging
		// boundary; rebuild it here from the rows already being scanned, so
		// no extra query and Coverage() still returns the full file-set.
		b.coverage[IngestCoverage{
			Namespace:    key.Namespace,
			Workload:     key.Workload,
			WorkloadType: key.WorkloadType,
		}] = struct{}{}
		read++
		if haveCurrent && key != currentKey {
			// Key transition: safe to flush the chunk without splitting a
			// key's samples across replacement upserts.
			if len(chunk) >= stagedChunkKeys {
				if err := flushChunk(); err != nil {
					return err
				}
			}
		}
		currentKey, haveCurrent = key, true
		chunk[key] = append(chunk[key], s)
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
		return fmt.Errorf("iterate staged samples: %w", err)
	}
	if err := flushChunk(); err != nil {
		return err
	}

	// Staged-row count verification (#758 review finding): an UNLOGGED
	// table truncates on a Postgres restart while the worker may survive —
	// finalizing against silently-missing staged rows would mark files done
	// with incomplete data. Catches loss occurring DURING the finalize
	// (which the #858 pre-count above cannot). Any mismatch is a hard
	// error (transient → the manifest retry re-processes from scratch).
	if read != b.stagedSamples {
		return fmt.Errorf("staged sample count mismatch: wrote %d, read back %d (this run's staging lost — retrying)",
			b.stagedSamples, read)
	}

	// Keys that never staged (memory-only remainder).
	grouped := mergeDigestGroups(b.groupedAll, b.groupedBH)
	if len(grouped) > 0 {
		if err := ensureDigestPartitionsForKeys(ctx, b.pool, grouped); err != nil {
			return fmt.Errorf("digest partitions: %w", err)
		}
		if err := upsertContainerDigests(ctx, b.pool, grouped, b.scheduleCache); err != nil {
			return err
		}
	}
	return nil
}

func deleteStagedContainerRun(ctx context.Context, pool *pgxpool.Pool, runID string) error {
	if runID == "" {
		return nil
	}
	_, err := pool.Exec(ctx,
		`DELETE FROM container_metric_samples_staging WHERE run_id = $1`, runID)
	return err
}

// containerStagingRetention bounds crash residue. A run deletes its own rows
// on every exit path (stage error, finalize error, success), so only a killed
// process leaves rows behind; those are swept once they are older than this.
// The sweep never touches an active run's rows (#1006): an ingest that runs
// longer than the window fails its own count check and is retried, which is
// visible rather than silent.
const containerStagingRetention = "24 hours"

func sweepStaleContainerSamples(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx,
		`DELETE FROM container_metric_samples_staging WHERE created_at < now() - interval '`+containerStagingRetention+`'`)
	return err
}
