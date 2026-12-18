package ingestion

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
)

func namespaceUsageDedupeKey(row NamespaceMetricRow) string {
	return row.Namespace + "|" + row.IntervalStart.UTC().Format(time.RFC3339Nano)
}

// appendNamespaceUsageDigestRow appends one row to its all-hours digest key.
// The caller dedupes per key at digest time (#1005): a row-keyed dedupe map
// held across a whole manifest would grow with the sample count and defeat
// the staging bound.
func appendNamespaceUsageDigestRow(
	groups map[NamespaceDigestKey][]NamespaceMetricRow,
	row NamespaceMetricRow,
	orgID, clusterUUID string,
) {
	bucketDate := time.Date(
		row.IntervalStart.Year(), row.IntervalStart.Month(), row.IntervalStart.Day(),
		0, 0, 0, 0, time.UTC,
	)
	digestKey := NamespaceDigestKey{
		OrgID:        orgID,
		ClusterUUID:  clusterUUID,
		Namespace:    row.Namespace,
		BucketDate:   bucketDate,
		ScheduleType: ScheduleTypeAllHours,
	}
	groups[digestKey] = append(groups[digestKey], row)
}

func appendNamespaceBusinessHoursRow(
	groups map[NamespaceDigestKey][]NamespaceMetricRow,
	row NamespaceMetricRow,
	orgID, clusterUUID string,
	cache *bhschedule.Cache,
) {
	if cache == nil {
		return
	}
	sched := cache.Resolve(row.Namespace)
	if !sched.Enabled {
		return
	}
	weightFn := namespaceBusinessHoursRowWeightFn(sched)
	if weightFn != nil {
		if w := weightFn(row); w <= 0 {
			return
		}
	}
	bucketDate := time.Date(
		row.IntervalStart.Year(), row.IntervalStart.Month(), row.IntervalStart.Day(),
		0, 0, 0, 0, time.UTC,
	)
	digestKey := NamespaceDigestKey{
		OrgID:        orgID,
		ClusterUUID:  clusterUUID,
		Namespace:    row.Namespace,
		BucketDate:   bucketDate,
		ScheduleType: ScheduleTypeBusinessHours,
	}
	groups[digestKey] = append(groups[digestKey], row)
}

func ensureNamespaceDigestPartitionsForKeys(ctx context.Context, pool *pgxpool.Pool, grouped map[NamespaceDigestKey][]NamespaceMetricRow) {
	keys := make([]NamespaceDigestKey, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	EnsureNamespaceDigestPartitions(ctx, pool, keys)
}

func accumulateNamespaceQuotaRow(
	aggs map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg,
	row NamespaceMetricRow,
	orgID, clusterUUID string,
) {
	if !namespaceRowHasQuotaHardOrUsed(row) {
		return
	}
	reportDate := time.Date(
		row.IntervalEnd.Year(), row.IntervalEnd.Month(), row.IntervalEnd.Day(),
		0, 0, 0, 0, time.UTC,
	)
	key := namespaceQuotaDigestKey{
		orgID:       orgID,
		clusterUUID: clusterUUID,
		namespace:   row.Namespace,
		quotaName:   row.QuotaName,
		reportDate:  reportDate,
	}
	agg, ok := aggs[key]
	if !ok {
		agg = &namespaceQuotaDigestAgg{key: key}
		aggs[key] = agg
	}
	agg.cpuRequestHard = maxInt64NS(agg.cpuRequestHard, row.CPURequestHardMC)
	agg.cpuRequestUsed = maxInt64NS(agg.cpuRequestUsed, row.CPURequestUsedMC)
	agg.cpuLimitHard = maxInt64NS(agg.cpuLimitHard, row.CPULimitHardMC)
	agg.cpuLimitUsed = maxInt64NS(agg.cpuLimitUsed, row.CPULimitUsedMC)
	agg.memoryRequestHard = maxInt64NS(agg.memoryRequestHard, row.MemoryRequestHardBytes)
	agg.memoryRequestUsed = maxInt64NS(agg.memoryRequestUsed, row.MemoryRequestUsedBytes)
	agg.memoryLimitHard = maxInt64NS(agg.memoryLimitHard, row.MemoryLimitHardBytes)
	agg.memoryLimitUsed = maxInt64NS(agg.memoryLimitUsed, row.MemoryLimitUsedBytes)
	agg.storageRequestHard = maxInt64NS(agg.storageRequestHard, row.StorageRequestHardBytes)
	agg.storageRequestUsed = maxInt64NS(agg.storageRequestUsed, row.StorageRequestUsedBytes)
	agg.podsHard = maxInt64NS(agg.podsHard, row.PodsHard)
	agg.podsUsed = maxInt64NS(agg.podsUsed, row.PodsUsed)
	agg.objectCountHard = maxInt64NS(agg.objectCountHard, row.ObjectCountHard)
	agg.objectCountUsed = maxInt64NS(agg.objectCountUsed, row.ObjectCountUsed)
}

// upsertNamespaceQuotaDigestsFromAggs is the single quota writer: entries are
// ordered by the table's unique index and the whole loop is retried on a
// PostgreSQL deadlock (#1171, S17-02). Autocommit per row is intentional —
// the upsert is GREATEST(existing, excluded), so a partial run is exact and
// idempotent under a retry.
func upsertNamespaceQuotaDigestsFromAggs(ctx context.Context, pool *pgxpool.Pool, aggs map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg) error {
	if len(aggs) == 0 {
		return nil
	}
	entries := make([]*namespaceQuotaDigestAgg, 0, len(aggs))
	for _, agg := range aggs {
		entries = append(entries, agg)
	}
	sortNamespaceQuotaAggs(entries)
	return WithDeadlockRetry("flush_namespace_quota_digests", func() error {
		for _, agg := range entries {
			if err := upsertNamespaceQuotaDigest(ctx, pool, agg); err != nil {
				return err
			}
		}
		return nil
	})
}

func parseAndDigestNamespaceCSVStream(
	ctx context.Context,
	pool *pgxpool.Pool,
	r io.Reader,
	orgID, clusterUUID string,
) error {
	groupedAll := make(map[NamespaceDigestKey][]NamespaceMetricRow, 256)
	groupedBH := make(map[NamespaceDigestKey][]NamespaceMetricRow)
	quotaAggs := make(map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg)
	dedupeSeen := make(map[string]struct{})

	var scheduleCache *bhschedule.Cache
	if BusinessHoursAggregationEnabled() {
		var loadErr error
		scheduleCache, loadErr = bhschedule.LoadSchedules(ctx, pool, orgID, clusterUUID)
		if loadErr != nil {
			return fmt.Errorf("load business hours schedules: %w", loadErr)
		}
		if scheduleCache != nil && !scheduleCache.ProducesBusinessHoursDigests() {
			if err := pruneBusinessHoursDigests(ctx, pool, orgID, clusterUUID); err != nil {
				return err
			}
		}
	}

	startTime := time.Now()

	rowCount, err := forEachNamespaceCSVRow(ctx, r, func(row NamespaceMetricRow) error {
		// #1171 (S17-06): dedupe AHEAD of both schedule appends, not just
		// the all-hours one. The batch path dedupes per key, so a duplicate
		// interval used to reach only the business-hours set — the two
		// schedules then disagreed (BH sample_count 2x all-hours) on the
		// same input. Quota still sees every row: its aggregate is a MAX, so
		// a duplicate carrying a larger hard limit must not be dropped.
		dedupeKey := namespaceUsageDedupeKey(row)
		_, duplicate := dedupeSeen[dedupeKey]
		if !duplicate {
			dedupeSeen[dedupeKey] = struct{}{}
		}
		accumulateNamespaceQuotaRow(quotaAggs, row, orgID, clusterUUID)
		if duplicate {
			return nil
		}
		appendNamespaceUsageDigestRow(groupedAll, row, orgID, clusterUUID)
		appendNamespaceBusinessHoursRow(groupedBH, row, orgID, clusterUUID, scheduleCache)

		// #822 (owner decision 2026-11-14, option a): no mid-stream
		// flush — the stream paths do NOT honor
		// ROS_INGEST_FLUSH_BATCH_SIZE (staged-path-only); the mid-stream
		// flush replaced complete namespace-day digests with fragments.
		return nil
	})
	if err != nil {
		return err
	}
	if rowCount == 0 {
		logging.ForOrg(orgID, clusterUUID).Info("ProcessNamespaceCSVToDigests: no rows parsed")
		return nil
	}

	grouped := mergeNamespaceDigestGroups(groupedAll, groupedBH)
	streamElapsed := time.Since(startTime).Round(time.Millisecond)
	logging.ForOrg(orgID, clusterUUID).WithFields(map[string]interface{}{
		"stream_elapsed": streamElapsed,
	}).Infof(
		"ProcessNamespaceCSVToDigests: %d rows -> %d digest groups at EOF", rowCount, len(grouped))

	upsertStart := time.Now()
	// #822: the ingest-flush metrics ride the single EOF batch write
	// (success-gated; the section includes the quota writes on this
	// path — a deliberate sub-phase overlapping the parse timer).
	eofWriteOK := false
	defer func() {
		if eofWriteOK {
			metrics.ObserveIngestFlush(upsertStart)
			metrics.IncIngestFlushTotal()
		}
	}()

	if len(grouped) > 0 {
		ensureNamespaceDigestPartitionsForKeys(ctx, pool, grouped)
		if err := WithDeadlockRetry("flush_namespace_digest_groups", func() error {
			return upsertNamespaceDigests(ctx, pool, grouped, scheduleCache)
		}); err != nil {
			return err
		}
	}

	if len(quotaAggs) > 0 {
		if err := upsertNamespaceQuotaDigestsFromAggs(ctx, pool, quotaAggs); err != nil {
			return fmt.Errorf("upsert namespace quota digests: %w", err)
		}
	}

	logging.ForOrg(orgID, clusterUUID).WithFields(map[string]interface{}{
		"upsert_elapsed": time.Since(upsertStart).Round(time.Millisecond),
		"total_elapsed":  time.Since(startTime).Round(time.Millisecond),
	}).Infof("ProcessNamespaceCSVToDigests: upserted %d digests", len(grouped))
	eofWriteOK = true
	return nil
}
