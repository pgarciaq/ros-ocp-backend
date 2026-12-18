package ingestion

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	libcsv "github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	"github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
)

// NodeDayKey uniquely identifies a node-day combination for aggregation.
type NodeDayKey struct {
	OrgID       string
	ClusterUUID string
	Node        string
	BucketDate  time.Time
}

const nodeDayHours = 24

// NodeDayAccumulator collects a node-day's interval samples, allowing
// computation of usage percentiles and request/capacity maximums. Rows are
// grouped by (hour, interval_start) so an hour's value is derived across the
// intervals it holds, never by summing them (#889).
type NodeDayAccumulator struct {
	intervals            libcsv.NodeIntervalSums
	intervalPodsDistinct [nodeDayHours]map[string]struct{}
	MaxCPUCapacityMC     int64
	MaxMemCapacityKiB    int64
	MaxCPUAllocatableMC  int64
	MaxMemAllocatableKiB int64
	MaxPodCapacity       int64
	MaxGPUAllocatable    int64
	// gpuUUIDs is the distinct set of physical GPU cards observed on this
	// node-day (a time-sliced replica shares its card's UUID). It is the
	// inventory the time-slicing bound and the Tier-B rate use (#1094);
	// MaxGPUAllocatable stays the operator's advertised slot count.
	gpuUUIDs map[string]struct{}
	// gpuMIG records that a GPU row on this node-day carried an accelerator
	// profile, i.e. a MIG slice. The UUID set on such a day names slices, not
	// cards, so the day has no physical card count (#1163, Q2).
	gpuMIG         bool
	InstanceType   string
	MachineSetName string
	// PressureState is the worst node-pressure ordinal observed all day:
	// 0 none, 1 PIDPressure, 2 DiskPressure, 3 MemoryPressure.
	PressureState int
}

func newNodeDayAccumulator() *NodeDayAccumulator {
	return &NodeDayAccumulator{}
}

func hourIndex(t time.Time) int {
	return t.UTC().Hour()
}

func scaleInt64(v int64, weight float64) int64 {
	if weight == 1 {
		return v
	}
	return int64(float64(v) * weight)
}

// AddRow accumulates a single container metric row into this node-day.
func (a *NodeDayAccumulator) AddRow(r MetricRow) {
	a.AddRowWeighted(r, 1)
}

// AddRowWeighted accumulates a row with W_schedule. Weight <= 0 drops the row.
// Usage and request adds are scaled; capacity/allocatable maxes are unscaled.
func (a *NodeDayAccumulator) AddRowWeighted(r MetricRow, weight float64) {
	if weight <= 0 {
		return
	}
	h := hourIndex(r.IntervalStart)
	a.intervals.Add(
		r.IntervalStart,
		scaleInt64(r.CPURequestMC, weight),
		scaleInt64(r.MemRequestKiB, weight),
		scaleInt64(r.CPUUsageMC, weight),
		scaleInt64(r.MemUsageKiB, weight),
	)
	if r.Pod != "" {
		if a.intervalPodsDistinct[h] == nil {
			a.intervalPodsDistinct[h] = make(map[string]struct{})
		}
		a.intervalPodsDistinct[h][r.Pod] = struct{}{}
	}
	if r.NodeCapacityCPUMC > 0 && r.NodeCapacityCPUMC > a.MaxCPUCapacityMC {
		a.MaxCPUCapacityMC = r.NodeCapacityCPUMC
	}
	if r.NodeCapacityMemKiB > 0 && r.NodeCapacityMemKiB > a.MaxMemCapacityKiB {
		a.MaxMemCapacityKiB = r.NodeCapacityMemKiB
	}
	if r.NodeAllocatableCPUMC > 0 && r.NodeAllocatableCPUMC > a.MaxCPUAllocatableMC {
		a.MaxCPUAllocatableMC = r.NodeAllocatableCPUMC
	}
	if r.NodeAllocatableMemKiB > 0 && r.NodeAllocatableMemKiB > a.MaxMemAllocatableKiB {
		a.MaxMemAllocatableKiB = r.NodeAllocatableMemKiB
	}
	if a.InstanceType == "" && r.InstanceType != "" {
		a.InstanceType = r.InstanceType
	}
	if r.NodePodCapacity > 0 && r.NodePodCapacity > a.MaxPodCapacity {
		a.MaxPodCapacity = r.NodePodCapacity
	}
	if a.MachineSetName == "" && r.MachineSetName != "" {
		a.MachineSetName = r.MachineSetName
	}
	if r.NodeAllocatableGPUCount > 0 && r.NodeAllocatableGPUCount > a.MaxGPUAllocatable {
		a.MaxGPUAllocatable = r.NodeAllocatableGPUCount
	}
	if r.GPUUUID != "" {
		if a.gpuUUIDs == nil {
			a.gpuUUIDs = make(map[string]struct{})
		}
		a.gpuUUIDs[r.GPUUUID] = struct{}{}
	}
	if r.GPUProfile != "" {
		a.gpuMIG = true
	}
	if s := libcsv.PressureOrdinal(r.NodePressureMemory, r.NodePressureDisk, r.NodePressurePID); s > a.PressureState {
		a.PressureState = s
	}
}

// addNodeMetricRow adds a weighted CSV row into a node-day accumulator map.
func addNodeMetricRow(accums map[NodeDayKey]*NodeDayAccumulator, row MetricRow, weight float64) {
	if accums == nil || row.Node == "" || weight <= 0 {
		return
	}
	day := time.Date(row.IntervalStart.Year(), row.IntervalStart.Month(), row.IntervalStart.Day(), 0, 0, 0, 0, time.UTC)
	key := NodeDayKey{Node: row.Node, BucketDate: day}
	acc, ok := accums[key]
	if !ok {
		acc = newNodeDayAccumulator()
		accums[key] = acc
	}
	acc.AddRowWeighted(row, weight)
}

// Finalize computes the summary statistics from accumulated interval data.
func (a *NodeDayAccumulator) Finalize() (cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, maxCPUReq, maxMemReq int64, maxPods int64, sampleCount int64) {
	cpuUsageSamples := make([]int64, 0, nodeDayHours)
	memUsageSamples := make([]int64, 0, nodeDayHours)
	for h := 0; h < nodeDayHours; h++ {
		if !a.intervals.Seen(h) {
			continue
		}
		cpuUse, memUse := a.intervals.HourUsage(h)
		cpuUsageSamples = append(cpuUsageSamples, cpuUse)
		memUsageSamples = append(memUsageSamples, memUse)
		cpuReq, memReq := a.intervals.HourRequests(h)
		if cpuReq > maxCPUReq {
			maxCPUReq = cpuReq
		}
		if memReq > maxMemReq {
			maxMemReq = memReq
		}
		if n := int64(len(a.intervalPodsDistinct[h])); n > maxPods {
			maxPods = n
		}
	}

	sampleCount = int64(len(cpuUsageSamples))
	if sampleCount == 0 {
		return
	}

	slices.Sort(cpuUsageSamples)
	slices.Sort(memUsageSamples)

	cpuP50 = percentileInt64(cpuUsageSamples, 0.50)
	cpuP95 = percentileInt64(cpuUsageSamples, 0.95)
	cpuMax = cpuUsageSamples[len(cpuUsageSamples)-1]
	memP50 = percentileInt64(memUsageSamples, 0.50)
	memP95 = percentileInt64(memUsageSamples, 0.95)
	memMax = memUsageSamples[len(memUsageSamples)-1]
	return
}

func percentileInt64(sorted []int64, pct float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(pct * float64(len(sorted)-1))
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// AggregateNodeDigests groups MetricRows by (node, day) and returns the
// accumulated data ready for flushing to the database.
func AggregateNodeDigests(rows []MetricRow) map[NodeDayKey]*NodeDayAccumulator {
	accumulators := make(map[NodeDayKey]*NodeDayAccumulator)
	for _, r := range rows {
		if r.Node == "" {
			continue
		}
		day := time.Date(r.IntervalStart.Year(), r.IntervalStart.Month(), r.IntervalStart.Day(), 0, 0, 0, 0, time.UTC)
		key := NodeDayKey{Node: r.Node, BucketDate: day}
		acc, ok := accumulators[key]
		if !ok {
			acc = newNodeDayAccumulator()
			accumulators[key] = acc
		}
		acc.AddRow(r)
	}
	return accumulators
}

// EnsureNodeDigestPartitions creates monthly partitions of daily_node_digests.
func EnsureNodeDigestPartitions(ctx context.Context, pool *pgxpool.Pool, keys map[NodeDayKey]*NodeDayAccumulator) {
	months := map[time.Time]struct{}{}
	for k := range keys {
		monthStart := time.Date(k.BucketDate.Year(), k.BucketDate.Month(), 1, 0, 0, 0, 0, time.UTC)
		months[monthStart] = struct{}{}
	}
	ensureNodeDigestPartitionsForMonths(ctx, pool, months)
}

func ensureNodeDigestPartitionsForMonths(ctx context.Context, pool *pgxpool.Pool, months map[time.Time]struct{}) {
	for monthStart := range months {
		monthEnd := monthStart.AddDate(0, 1, 0)
		partName := fmt.Sprintf("daily_node_digests_%s", monthStart.Format("200601"))
		sql := fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s PARTITION OF daily_node_digests FOR VALUES FROM ('%s') TO ('%s')`,
			partName,
			monthStart.Format("2006-01-02"),
			monthEnd.Format("2006-01-02"),
		)
		if _, err := pool.Exec(ctx, sql); err != nil {
			logging.GetLogger().Warnf("EnsureNodeDigestPartitions: %s: %v (non-fatal)", partName, err)
		}
	}
}

type nodeDigestEntry struct {
	key NodeDayKey
	acc *NodeDayAccumulator
}

// FlushNodeDigests computes final statistics and upserts all_hours node digests.
func FlushNodeDigests(ctx context.Context, pool *pgxpool.Pool, accumulators map[NodeDayKey]*NodeDayAccumulator, orgID, clusterUUID string, allocatableFactor float64) error {
	return FlushNodeDigestsWithSchedule(ctx, pool, accumulators, orgID, clusterUUID, allocatableFactor, ScheduleTypeAllHours)
}

// FlushNodeDigestsWithSchedule upserts node digests for one digest_schedule_type.
func FlushNodeDigestsWithSchedule(ctx context.Context, pool *pgxpool.Pool, accumulators map[NodeDayKey]*NodeDayAccumulator, orgID, clusterUUID string, allocatableFactor float64, scheduleType ScheduleType) error {
	if len(accumulators) == 0 {
		return nil
	}
	if scheduleType == "" {
		scheduleType = ScheduleTypeAllHours
	}

	startTime := time.Now()

	EnsureNodeDigestPartitions(ctx, pool, accumulators)

	entries := make([]nodeDigestEntry, 0, len(accumulators))
	for k, acc := range accumulators {
		entries = append(entries, nodeDigestEntry{key: k, acc: acc})
	}
	slices.SortFunc(entries, func(a, b nodeDigestEntry) int {
		if c := cmpStr(a.key.OrgID, b.key.OrgID); c != 0 {
			return c
		}
		if c := cmpStr(a.key.ClusterUUID, b.key.ClusterUUID); c != 0 {
			return c
		}
		if c := cmpStr(a.key.Node, b.key.Node); c != 0 {
			return c
		}
		if a.key.BucketDate.Before(b.key.BucketDate) {
			return -1
		}
		if a.key.BucketDate.After(b.key.BucketDate) {
			return 1
		}
		return 0
	})

	err := WithDeadlockRetry("flush_node_digests", func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin tx for node digests: %w", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()

		if err := db.SetLocalIngestStatementTimeout(ctx, tx); err != nil {
			return fmt.Errorf("set ingest statement timeout: %w", err)
		}

		if err := flushNodeDigestsOnSender(ctx, tx, entries, orgID, clusterUUID, allocatableFactor, scheduleType); err != nil {
			return err
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit node digests tx: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	logging.ForOrg(orgID, clusterUUID).WithFields(map[string]interface{}{
		"elapsed":       time.Since(startTime).Round(time.Millisecond),
		"schedule_type": string(scheduleType),
	}).Infof("FlushNodeDigests: upserted %d node digests", len(accumulators))
	return nil
}

func flushNodeDigestsOnSender(
	ctx context.Context,
	sender pgxBatchSender,
	entries []nodeDigestEntry,
	orgID, clusterUUID string,
	allocatableFactor float64,
	scheduleType ScheduleType,
) error {
	if scheduleType == "" {
		scheduleType = ScheduleTypeAllHours
	}
	queued := 0
	for chunkStart := 0; chunkStart < len(entries); chunkStart += db.MaxPgxBatchQueue {
		chunkEnd := chunkStart + db.MaxPgxBatchQueue
		if chunkEnd > len(entries) {
			chunkEnd = len(entries)
		}
		batch := &pgx.Batch{}
		queued = 0
		for _, ent := range entries[chunkStart:chunkEnd] {
			key, acc := ent.key, ent.acc
			cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, maxCPUReq, maxMemReq, maxPods, sampleCount := acc.Finalize()
			if sampleCount == 0 && scheduleType == ScheduleTypeBusinessHours {
				continue
			}

			allocCPU := nodeDigestAllocatable(acc.MaxCPUAllocatableMC, acc.MaxCPUCapacityMC, allocatableFactor)
			allocMem := nodeDigestAllocatable(acc.MaxMemAllocatableKiB, acc.MaxMemCapacityKiB, allocatableFactor)

			var instanceType *string
			if acc.InstanceType != "" {
				instanceType = &acc.InstanceType
			}
			var machinesetName *string
			if acc.MachineSetName != "" {
				machinesetName = &acc.MachineSetName
			}
			var podCapacityVal *int64
			if acc.MaxPodCapacity > 0 {
				podCapacityVal = &acc.MaxPodCapacity
			}

			gpuCards := nodeGPUCards(acc.gpuUUIDs, acc.gpuMIG)
			batch.Queue(`
			INSERT INTO daily_node_digests (
				bucket_date, org_id, cluster_uuid, node, schedule_type,
				cpu_usage_p50_mc, cpu_usage_p95_mc, cpu_usage_max_mc,
				mem_usage_p50_kib, mem_usage_p95_kib, mem_usage_max_kib,
				max_cpu_allocatable_mc, max_mem_allocatable_kib,
				max_cpu_requests_mc, max_mem_requests_kib,
				max_pod_count, pod_capacity, instance_type, machineset_name, sample_count, node_gpu_count,
				node_gpu_cards, node_gpu_cards_physical, pressure_state
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24)
			ON CONFLICT (org_id, cluster_uuid, node, bucket_date, schedule_type)
			DO UPDATE SET
				cpu_usage_p50_mc = EXCLUDED.cpu_usage_p50_mc,
				cpu_usage_p95_mc = EXCLUDED.cpu_usage_p95_mc,
				cpu_usage_max_mc = EXCLUDED.cpu_usage_max_mc,
				mem_usage_p50_kib = EXCLUDED.mem_usage_p50_kib,
				mem_usage_p95_kib = EXCLUDED.mem_usage_p95_kib,
				mem_usage_max_kib = EXCLUDED.mem_usage_max_kib,
				max_cpu_allocatable_mc = EXCLUDED.max_cpu_allocatable_mc,
				max_mem_allocatable_kib = EXCLUDED.max_mem_allocatable_kib,
				max_cpu_requests_mc = EXCLUDED.max_cpu_requests_mc,
				max_mem_requests_kib = EXCLUDED.max_mem_requests_kib,
				max_pod_count = EXCLUDED.max_pod_count,
				pod_capacity = EXCLUDED.pod_capacity,
				instance_type = EXCLUDED.instance_type,
				machineset_name = EXCLUDED.machineset_name,
				sample_count = EXCLUDED.sample_count,
				node_gpu_count = EXCLUDED.node_gpu_count,
				-- #1171 (S17-03): a re-drive without GPU UUIDs must not
				-- erase evidence an earlier drive captured. COALESCE keeps
				-- the stored card count; the marker stays true unless the
				-- incoming row carries its own count.
				node_gpu_cards = COALESCE(EXCLUDED.node_gpu_cards, daily_node_digests.node_gpu_cards),
				node_gpu_cards_physical = EXCLUDED.node_gpu_cards IS NOT NULL OR daily_node_digests.node_gpu_cards_physical,
				pressure_state = EXCLUDED.pressure_state`,
				key.BucketDate.Format("2006-01-02"), orgID, clusterUUID, key.Node, string(scheduleType),
				cpuP50, cpuP95, cpuMax, memP50, memP95, memMax,
				allocCPU, allocMem,
				maxCPUReq, maxMemReq, maxPods, podCapacityVal, instanceType, machinesetName, sampleCount,
				nodeGPUCount(acc.MaxGPUAllocatable), gpuCards, gpuCards != nil, acc.PressureState,
			)
			queued++
		}
		if queued == 0 {
			continue
		}
		if err := flushQueuedBatch(ctx, sender, batch, queued); err != nil {
			return fmt.Errorf("upsert node digest: %w", err)
		}
	}
	return nil
}

// nodeDigestAllocatable returns the allocatable value to persist in daily_node_digests.
// Prefer operator-reported allocatable; fall back to capacity * ROS_NODE_ALLOCATABLE_FACTOR
// for older operators that only emit capacity columns.
func nodeDigestAllocatable(observedAlloc, maxCapacity int64, factor float64) *int64 {
	if observedAlloc > 0 {
		v := observedAlloc
		return &v
	}
	if maxCapacity > 0 {
		v := int64(float64(maxCapacity) * factor)
		return &v
	}
	return nil
}

// nodeGPUCount returns the GPU count as a nullable integer for the database.
// Returns nil when the node has no GPUs (preserves NULL semantics).
func nodeGPUCount(maxGPU int64) *int64 {
	if maxGPU > 0 {
		return &maxGPU
	}
	return nil
}

// nodeGPUCards returns the physical GPU-card count observed on the node-day:
// the distinct gpu_uuid values across the day's GPU container rows. nil when no
// row carried a UUID, or when the day carries a MIG slice — the rule lives in
// gpu.PhysicalNodeCards so the two digest writers cannot answer differently.
func nodeGPUCards(uuids map[string]struct{}, migObserved bool) *int64 {
	return gpu.PhysicalNodeCards(uuids, migObserved)
}
