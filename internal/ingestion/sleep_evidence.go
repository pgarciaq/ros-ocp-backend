package ingestion

import (
	"context"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	libdigest "github.com/redhatinsights/ros-ocp-backend/librobne/digest"
)

// maxSleepEvidenceBatch mirrors pgdigest's batch cap.
const maxSleepEvidenceBatch = 2000

// sleepEvidenceRow is one container-day's in-window and off-window CPU p50
// (#760): the direct off-hours evidence for the W8 sleep predicate. A NULL
// leg means the container had no samples in that window that day — the
// #761 coverage shape, carried per container.
type sleepEvidenceRow struct {
	OrgID         string
	ClusterUUID   string
	Namespace     string
	Workload      string
	WorkloadType  string
	ContainerName string
	BucketDate    time.Time
	BHCPUP50MC    *int64
	OffCPUP50MC   *int64
	// OffCPUP95MC is the off-window p95 (#826): the veto statistic. A
	// median hides minority-of-window activity (6-of-16-hours nightly
	// work reads p50=0); the house convention for CPU-usage activity
	// evidence is p95 (#747's identical zombie-rule migration).
	OffCPUP95MC *int64
	// OffHourP75MaxMC is the hour-grain activity statistic (#835): the
	// maximum, over the day's off-window hours, of that hour's nearest-
	// lower-rank p75. The p95 leg above catches activity spread over more
	// than ~1/16 of the window's samples, so one busy hour per day reads
	// p95 = 0 at both cadences; an hour counts here when most of it is
	// active (2 of 4 samples at the 15-minute production cadence, the
	// recorded rule; a 1-sample hour's p75 is that observation, so hourly
	// CSVs stay meaningful). The STATISTIC is stored rather than a count of
	// active hours, so a floor change cannot silently invalidate rows; the
	// evaluator compares it to the same floor as the p95 leg.
	OffHourP75MaxMC *int64
	// Observed-hour coverage per leg (#827): the count of distinct UTC
	// hour buckets with at least one sample. Two observed hours per day
	// must not read as complete evidence over an unobserved window.
	BHObservedHours  *int16
	OffObservedHours *int16
	// ScheduleFingerprint (#831): the identity of the cluster-scope
	// schedule THIS split was produced under. The evaluator compares it
	// against the currently resolved schedule and reads unknown on
	// mismatch — evidence split under an old window can never support
	// new advice under a changed one.
	ScheduleFingerprint string
}

// buildSleepEvidenceRows computes per-container-day in-window and off-window
// p50s from the all-hours groups' complete samples (#760). Only the all-hours
// groups carry every sample (the business_hours groups are pre-filtered and
// fractionally weighted when off_hours_weight > 0); splitting them by the
// schedule window yields exact complement legs through the canonical digest
// machinery. Rows are written only when a schedule is enabled for the
// namespace — the same condition as the business_hours digest stream.
func buildSleepEvidenceRows(grouped map[DigestKey][]metricSample, cache *bhschedule.Cache) []sleepEvidenceRow {
	if cache == nil {
		return nil
	}
	var out []sleepEvidenceRow
	for key, group := range grouped {
		if key.ScheduleType != ScheduleTypeAllHours {
			continue
		}
		// #760: split at the CLUSTER-scope schedule — the sleep predicate
		// resolves the HC's cluster/org schedule (resolveSleepSchedule) and
		// its question is "is anything active outside THAT window?". A
		// wider namespace override would split the off leg at the wider
		// window and under-veto hours the advice would sleep away; the
		// cluster split is the safety-correct grain (a narrower namespace
		// override only makes the off leg MORE inclusive — conservative).
		sched := cache.ResolveCluster()
		if !sched.Enabled {
			continue
		}
		// #831: attest the split schedule on every row this group
		// produces.
		fingerprint := bhschedule.Fingerprint(sched)
		var inWindow, offWindow []metricSample
		for _, s := range group {
			if bhschedule.InBusinessHours(s.IntervalStart, sched) {
				inWindow = append(inWindow, s)
			} else {
				offWindow = append(offWindow, s)
			}
		}
		row := sleepEvidenceRow{
			OrgID:         key.OrgID,
			ClusterUUID:   key.ClusterUUID,
			Namespace:     key.Namespace,
			Workload:      key.Workload,
			WorkloadType:  key.WorkloadType,
			ContainerName: key.ContainerName,
			BucketDate:    key.BucketDate,
		}
		if len(inWindow) > 0 {
			v := cpuUsageP50MC(inWindow)
			row.BHCPUP50MC = &v
			bh := int16(distinctHours(inWindow)) //nolint:gosec // G115: distinct UTC hour buckets, ≤24 by construction
			row.BHObservedHours = &bh
		}
		if len(offWindow) > 0 {
			v := cpuUsageP50MC(offWindow)
			row.OffCPUP50MC = &v
			v95 := cpuUsageP95MC(offWindow)
			row.OffCPUP95MC = &v95
			hp := maxHourP75MC(offWindow)
			row.OffHourP75MaxMC = &hp
			oh := int16(distinctHours(offWindow)) //nolint:gosec // G115: distinct UTC hour buckets, ≤24 by construction
			row.OffObservedHours = &oh
		}
		if row.BHCPUP50MC == nil && row.OffCPUP50MC == nil {
			continue
		}
		row.ScheduleFingerprint = fingerprint
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.OrgID != b.OrgID {
			return a.OrgID < b.OrgID
		}
		if a.ClusterUUID != b.ClusterUUID {
			return a.ClusterUUID < b.ClusterUUID
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Workload != b.Workload {
			return a.Workload < b.Workload
		}
		if a.WorkloadType != b.WorkloadType {
			return a.WorkloadType < b.WorkloadType
		}
		if a.ContainerName != b.ContainerName {
			return a.ContainerName < b.ContainerName
		}
		return a.BucketDate.Before(b.BucketDate)
	})
	return out
}

// distinctHours counts the distinct UTC hour buckets represented in the
// sample set (#827): the observation-coverage measure. Hour-of-day suffices
// — the group is one container-day.
func distinctHours(samples []metricSample) int {
	seen := make(map[int]struct{}, len(samples))
	for _, s := range samples {
		seen[s.IntervalStart.UTC().Hour()] = struct{}{}
	}
	return len(seen)
}

// cpuUsageP95MC is the CPU-usage p95 through the same percentile core —
// the #826 off-leg statistic (the veto gate; see sleepEvidenceRow).
func cpuUsageP95MC(samples []metricSample) int64 {
	values := make([]int64, len(samples))
	for i, s := range samples {
		values[i] = s.CPUUsageMC
	}
	return ComputeDigest(values).P95
}

// maxHourP75MC is the #835 hour-grain activity statistic: bucket the day's
// samples by UTC hour, take each hour's nearest-lower-rank p75 (the same
// percentile core as every other digest statistic), and keep the maximum.
// Hour-of-day suffices — the group is one container-day, like distinctHours.
// The map is bounded at 24 entries and each bucket sorts at most one hour of
// samples, so the cost rides the per-container-day loop the writer already
// runs.
func maxHourP75MC(samples []metricSample) int64 {
	byHour := make(map[int][]int64, len(samples)/4+1)
	for _, s := range samples {
		h := s.IntervalStart.UTC().Hour()
		byHour[h] = append(byHour[h], s.CPUUsageMC)
	}
	var max int64
	for _, values := range byHour {
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		if v := libdigest.PercentileFromSorted(values, 0.75); v > max {
			max = v
		}
	}
	return max
}

// cpuUsageP50MC is the CPU-usage p50 through the digest machinery's own
// percentile core (ComputeDigest) — the same math the full digest uses for
// that exact column, one field instead of six (the evidence needs no other
// column; the full compute would double scheduled-scope digest CPU).
func cpuUsageP50MC(samples []metricSample) int64 {
	values := make([]int64, len(samples))
	for i, s := range samples {
		values[i] = s.CPUUsageMC
	}
	return ComputeDigest(values).P50
}

// upsertSleepEvidenceOnSender writes the #760 evidence rows on the same
// batch sender as the digests — every ingest path funnels through the
// digest writer (pipeline, single-tx, staged-chunk), so this hook covers
// them all. Replacement upserts at container-day grain keep replayed
// manifests idempotent (a replay converges to the same row).
func upsertSleepEvidenceOnSender(ctx context.Context, sender pgxBatchSender, grouped map[DigestKey][]metricSample, cache *bhschedule.Cache) error {
	rows := buildSleepEvidenceRows(grouped, cache)
	if len(rows) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	queued := 0
	for _, r := range rows {
		batch.Queue(`
			INSERT INTO hcp_sleep_evidence (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, bucket_date, bh_cpu_p50_mc, off_cpu_p50_mc, off_cpu_p95_mc,
				off_hour_p75_max_mc, bh_observed_hours, off_observed_hours, schedule_fingerprint
			) VALUES ($1,$2::uuid,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)
			ON CONFLICT (org_id, cluster_uuid, namespace, workload, workload_type, container_name, bucket_date)
			DO UPDATE SET bh_cpu_p50_mc = EXCLUDED.bh_cpu_p50_mc,
				off_cpu_p50_mc = EXCLUDED.off_cpu_p50_mc,
				off_cpu_p95_mc = EXCLUDED.off_cpu_p95_mc,
				off_hour_p75_max_mc = EXCLUDED.off_hour_p75_max_mc,
				bh_observed_hours = EXCLUDED.bh_observed_hours,
				off_observed_hours = EXCLUDED.off_observed_hours,
				schedule_fingerprint = EXCLUDED.schedule_fingerprint`,
			r.OrgID, r.ClusterUUID, r.Namespace, r.Workload, r.WorkloadType,
			r.ContainerName, r.BucketDate, r.BHCPUP50MC, r.OffCPUP50MC, r.OffCPUP95MC,
			r.OffHourP75MaxMC, r.BHObservedHours, r.OffObservedHours, r.ScheduleFingerprint)
		queued++
		if queued >= maxSleepEvidenceBatch {
			if err := flushQueuedBatch(ctx, sender, batch, queued); err != nil {
				return err
			}
			batch = &pgx.Batch{}
			queued = 0
		}
	}
	return flushQueuedBatch(ctx, sender, batch, queued)
}
