package ingestion

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAggregateNodeDigests_EmptyRows(t *testing.T) {
	result := AggregateNodeDigests(nil)
	assert.Empty(t, result)
}

func TestAggregateNodeDigests_SkipsRowsWithoutNode(t *testing.T) {
	rows := []MetricRow{
		{IntervalStart: time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC), Node: "", CPUUsageMC: 100, MemUsageKiB: 500},
	}
	result := AggregateNodeDigests(rows)
	assert.Empty(t, result, "rows without node should be skipped")
}

func TestAggregateNodeDigests_PressureStateWorstWins(t *testing.T) {
	day1_10am := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	day1_11am := time.Date(2026, 5, 1, 11, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: day1_10am, Node: "node-a", CPUUsageMC: 100, MemUsageKiB: 500, CPURequestMC: 200, MemRequestKiB: 1000, NodePressurePID: 1},
		{IntervalStart: day1_11am, Node: "node-a", CPUUsageMC: 150, MemUsageKiB: 600, CPURequestMC: 200, MemRequestKiB: 1000, NodePressureMemory: 1},
		{IntervalStart: day1_10am, Node: "node-b", CPUUsageMC: 300, MemUsageKiB: 2000, CPURequestMC: 500, MemRequestKiB: 4000},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 2)
	for key, acc := range result {
		switch key.Node {
		case "node-a":
			assert.Equal(t, 3, acc.PressureState)
		case "node-b":
			assert.Equal(t, 0, acc.PressureState)
		default:
			t.Fatalf("unexpected node %q", key.Node)
		}
	}
}

func TestAggregateNodeDigests_GroupsByNodeAndDay(t *testing.T) {
	day1_10am := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	day1_11am := time.Date(2026, 5, 1, 11, 0, 0, 0, time.UTC)
	day2_10am := time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: day1_10am, Node: "node-a", CPUUsageMC: 100, MemUsageKiB: 500, CPURequestMC: 200, MemRequestKiB: 1000},
		{IntervalStart: day1_11am, Node: "node-a", CPUUsageMC: 150, MemUsageKiB: 600, CPURequestMC: 200, MemRequestKiB: 1000},
		{IntervalStart: day1_10am, Node: "node-b", CPUUsageMC: 300, MemUsageKiB: 2000, CPURequestMC: 500, MemRequestKiB: 4000},
		{IntervalStart: day2_10am, Node: "node-a", CPUUsageMC: 120, MemUsageKiB: 550, CPURequestMC: 200, MemRequestKiB: 1000},
	}

	result := AggregateNodeDigests(rows)
	// 3 unique (node, day) combinations: (node-a, day1), (node-b, day1), (node-a, day2)
	require.Len(t, result, 3)
}

func TestAggregateNodeDigests_DistinctPodsPerHour(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	// Two containers in the same pod at the same interval count as one pod.
	rows := []MetricRow{
		{IntervalStart: interval, Node: "node-a", Pod: "app-1", CPUUsageMC: 100, MemUsageKiB: 500},
		{IntervalStart: interval, Node: "node-a", Pod: "app-1", CPUUsageMC: 50, MemUsageKiB: 200},
		{IntervalStart: interval, Node: "node-a", Pod: "app-2", CPUUsageMC: 80, MemUsageKiB: 400},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)

	for _, acc := range result {
		_, _, _, _, _, _, _, _, maxPods, _ := acc.Finalize()
		assert.Equal(t, int64(2), maxPods, "max_pod_count should count distinct pods, not containers")
	}
}

func TestAggregateNodeDigests_AccumulatesPerInterval(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	// Two containers on the same pod at the same interval
	rows := []MetricRow{
		{IntervalStart: interval, Node: "node-a", Pod: "pod-a", CPUUsageMC: 100, MemUsageKiB: 500, CPURequestMC: 200, MemRequestKiB: 1000},
		{IntervalStart: interval, Node: "node-a", Pod: "pod-a", CPUUsageMC: 150, MemUsageKiB: 600, CPURequestMC: 300, MemRequestKiB: 2000},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)

	for _, acc := range result {
		cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, maxCPUReq, maxMemReq, maxPods, sampleCount := acc.Finalize()

		// Both containers on same interval → single sample with sum = 250 CPU, 1100 mem
		assert.Equal(t, int64(250), cpuP50)
		assert.Equal(t, int64(250), cpuP95) // only 1 sample, so p50 == p95
		assert.Equal(t, int64(250), cpuMax)
		assert.Equal(t, int64(1100), memP50)
		assert.Equal(t, int64(1100), memP95)
		assert.Equal(t, int64(1100), memMax)
		assert.Equal(t, int64(500), maxCPUReq) // 200 + 300
		assert.Equal(t, int64(3000), maxMemReq)
		assert.Equal(t, int64(1), maxPods, "single pod with two containers")
		assert.Equal(t, int64(1), sampleCount) // 1 unique interval
	}
}

func TestAggregateNodeDigests_PercentilesComputed(t *testing.T) {
	// 10 intervals on the same day, same node — ascending CPU usage
	rows := make([]MetricRow, 10)
	for i := 0; i < 10; i++ {
		rows[i] = MetricRow{
			IntervalStart: time.Date(2026, 5, 1, i, 0, 0, 0, time.UTC),
			Node:          "node-x",
			CPUUsageMC:    int64((i + 1) * 100),  // 100, 200, ..., 1000
			MemUsageKiB:   int64((i + 1) * 1000), // 1000, 2000, ..., 10000
			CPURequestMC:  500,
			MemRequestKiB: 5000,
		}
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)

	for _, acc := range result {
		cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, _, _, _, sampleCount := acc.Finalize()
		assert.Equal(t, int64(10), sampleCount)
		// Sorted: [100,200,300,400,500,600,700,800,900,1000]
		// P50 index: int(0.50 * 9) = 4 → 500
		assert.Equal(t, int64(500), cpuP50)
		// P95 index: int(0.95 * 9) = 8 → 900
		assert.Equal(t, int64(900), cpuP95)
		assert.Equal(t, int64(1000), cpuMax)
		assert.Equal(t, int64(5000), memP50)
		assert.Equal(t, int64(9000), memP95)
		assert.Equal(t, int64(10000), memMax)
	}
}

func TestAggregateNodeDigests_InstanceTypePreserved(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: interval, Node: "node-a", InstanceType: "m5.xlarge", CPUUsageMC: 100, MemUsageKiB: 500},
		{IntervalStart: interval, Node: "node-a", InstanceType: "m5.xlarge", CPUUsageMC: 50, MemUsageKiB: 200},
		{IntervalStart: interval, Node: "node-b", InstanceType: "", CPUUsageMC: 80, MemUsageKiB: 400},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 2)

	keyA := NodeDayKey{Node: "node-a", BucketDate: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}
	keyB := NodeDayKey{Node: "node-b", BucketDate: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}
	assert.Equal(t, "m5.xlarge", result[keyA].InstanceType)
	assert.Equal(t, "", result[keyB].InstanceType)
}

func TestAggregateNodeDigests_CapacityTracked(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: interval, Node: "node-cap", CPUUsageMC: 100, MemUsageKiB: 500, NodeCapacityCPUMC: 8000, NodeCapacityMemKiB: 32768},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)

	for _, acc := range result {
		assert.Equal(t, int64(8000), acc.MaxCPUCapacityMC)
		assert.Equal(t, int64(32768), acc.MaxMemCapacityKiB)
	}
}

func TestNodeDigestAllocatable_PrefersObserved(t *testing.T) {
	factor := 0.93
	v := nodeDigestAllocatable(3500, 4000, factor)
	require.NotNil(t, v)
	assert.Equal(t, int64(3500), *v)
}

func TestNodeDigestAllocatable_FallsBackToCapacityFactor(t *testing.T) {
	factor := 0.93
	v := nodeDigestAllocatable(0, 4000, factor)
	require.NotNil(t, v)
	assert.Equal(t, int64(3720), *v)
}

func TestNodeDigestAllocatable_NoData(t *testing.T) {
	assert.Nil(t, nodeDigestAllocatable(0, 0, 0.93))
}

func TestAggregateNodeDigests_AllocatableTracked(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{
			IntervalStart:         interval,
			Node:                  "node-a",
			NodeAllocatableCPUMC:  3500,
			NodeAllocatableMemKiB: 15000000,
		},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)

	for _, acc := range result {
		assert.Equal(t, int64(3500), acc.MaxCPUAllocatableMC)
		assert.Equal(t, int64(15000000), acc.MaxMemAllocatableKiB)
	}
}

func TestAggregateNodeDigests_PodCapacityAndMachineSet(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	rows := []MetricRow{
		{
			IntervalStart:   interval,
			Node:            "node-ms",
			NodePodCapacity: 250,
			MachineSetName:  "worker-us-east-1",
			CPUUsageMC:      100,
			MemUsageKiB:     500,
		},
	}
	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)
	for _, acc := range result {
		assert.Equal(t, int64(250), acc.MaxPodCapacity)
		assert.Equal(t, "worker-us-east-1", acc.MachineSetName)
	}
}

func TestPercentileInt64(t *testing.T) {
	assert.Equal(t, int64(0), percentileInt64(nil, 0.5))
	assert.Equal(t, int64(0), percentileInt64([]int64{}, 0.5))
	assert.Equal(t, int64(42), percentileInt64([]int64{42}, 0.5))

	sorted := []int64{10, 20, 30, 40, 50}
	assert.Equal(t, int64(30), percentileInt64(sorted, 0.50))
	assert.Equal(t, int64(40), percentileInt64(sorted, 0.75))
	assert.Equal(t, int64(40), percentileInt64(sorted, 0.95))
}

func TestFinalize_MaxIsLastSortedElement(t *testing.T) {
	// 3 intervals with known CPU/memory values — max should be the highest hourly aggregate.
	rows := []MetricRow{
		{IntervalStart: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), Node: "node-max", CPUUsageMC: 100, MemUsageKiB: 500},
		{IntervalStart: time.Date(2026, 5, 1, 1, 0, 0, 0, time.UTC), Node: "node-max", CPUUsageMC: 300, MemUsageKiB: 1500},
		{IntervalStart: time.Date(2026, 5, 1, 2, 0, 0, 0, time.UTC), Node: "node-max", CPUUsageMC: 200, MemUsageKiB: 1000},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 1)

	for _, acc := range result {
		_, _, cpuMax, _, _, memMax, _, _, _, _ := acc.Finalize()
		assert.Equal(t, int64(300), cpuMax, "cpu max should be highest hourly value")
		assert.Equal(t, int64(1500), memMax, "mem max should be highest hourly value")
	}
}

func TestAddRowWeighted_DropsZeroAndScalesUsageNotCapacity(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	row := MetricRow{
		IntervalStart: interval, Node: "node-a", Pod: "pod-a",
		CPUUsageMC: 100, MemUsageKiB: 200, CPURequestMC: 400, MemRequestKiB: 800,
		NodeCapacityCPUMC: 8000, NodeAllocatableCPUMC: 7000,
	}

	dropped := newNodeDayAccumulator()
	dropped.AddRowWeighted(row, 0)
	_, _, _, _, _, _, _, _, _, sampleCount := dropped.Finalize()
	assert.Equal(t, int64(0), sampleCount)

	half := newNodeDayAccumulator()
	half.AddRowWeighted(row, 0.5)
	cpuP50, _, _, memP50, _, _, maxCPUReq, maxMemReq, _, n := half.Finalize()
	assert.Equal(t, int64(1), n)
	assert.Equal(t, int64(50), cpuP50)
	assert.Equal(t, int64(100), memP50)
	assert.Equal(t, int64(200), maxCPUReq)
	assert.Equal(t, int64(400), maxMemReq)
	assert.Equal(t, int64(7000), half.MaxCPUAllocatableMC)
	assert.Equal(t, int64(8000), half.MaxCPUCapacityMC)
}

// fourIntervalHourRows builds two containers across the four 15-minute
// intervals of one hour. Interval i carries a node total of i*1000 mC of usage
// and i*1000 mC of requests, split evenly across the two containers.
//
// The three candidate reductions are all distinct by construction:
//
//	mean of interval totals = 2500   (correct: the hour's average load)
//	sum of every row        = 10000  (the #889 defect, 4x)
//	row count division      = 1250   (wrong: averages containers away)
func fourIntervalHourRows() []MetricRow {
	var rows []MetricRow
	for i := 1; i <= 4; i++ {
		start := time.Date(2026, 5, 1, 10, (i-1)*15, 1, 0, time.UTC)
		for c := 0; c < 2; c++ {
			rows = append(rows, MetricRow{
				IntervalStart: start,
				Node:          "node-a",
				Pod:           fmt.Sprintf("pod-%d", c),
				ContainerName: fmt.Sprintf("container-%d", c),
				CPUUsageMC:    int64(i * 500),
				MemUsageKiB:   int64(i * 5000),
				CPURequestMC:  int64(i * 500),
				MemRequestKiB: int64(i * 10000),
			})
		}
	}
	return rows
}

func TestAggregateNodeDigests_HourIsMeanOfIntervalTotals(t *testing.T) {
	result := AggregateNodeDigests(fourIntervalHourRows())
	require.Len(t, result, 1)

	for _, acc := range result {
		cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, maxCPUReq, maxMemReq, maxPods, sampleCount := acc.Finalize()

		// One hour of samples, so the daily percentiles collapse onto that hour.
		assert.Equal(t, int64(2500), cpuP50, "hour must be the mean of the interval totals")
		assert.Equal(t, int64(2500), cpuP95)
		assert.Equal(t, int64(2500), cpuMax)
		assert.Equal(t, int64(25000), memP50)
		assert.Equal(t, int64(25000), memP95)
		assert.Equal(t, int64(25000), memMax)

		// Requests are the peak interval, not the sum: 4 intervals of 500 per
		// container peak at 4000 for the node.
		assert.Equal(t, int64(4000), maxCPUReq)
		assert.Equal(t, int64(80000), maxMemReq)

		assert.Equal(t, int64(2), maxPods, "two distinct pods across the hour")
		assert.Equal(t, int64(1), sampleCount, "one hour of samples")
	}
}

func TestBuildHourlyNodeDigests_HourIsMeanOfIntervalTotals(t *testing.T) {
	digests := BuildHourlyNodeDigests(AggregateNodeDigests(fourIntervalHourRows()))
	require.Len(t, digests, 1)

	for key, d := range digests {
		assert.Equal(t, "node-a", key.NodeName)
		assert.Equal(t, 10, key.Hour)
		assert.Equal(t, int64(2500), d.CPUUsageP95MC, "hourly row must not sum its four intervals")
		assert.Equal(t, int64(25000), d.MemUsageP95KiB)
		assert.Equal(t, int32(2), d.MaxPodCount)
	}
}

// #1094: the node digest carries the physical GPU-card count (distinct
// gpu_uuid on the node-day) beside the operator's advertised allocatable
// count. The two numbers stay apart here (2 cards, 8 slots) so a regression to
// slots cannot pass by coincidence.
func TestAggregateNodeDigests_GPUCardsFromDistinctUUIDs(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: interval, Node: "gpu-a", GPUUUID: "GPU-111", NodeAllocatableGPUCount: 8, CPUUsageMC: 100, MemUsageKiB: 500},
		{IntervalStart: interval.Add(time.Hour), Node: "gpu-a", GPUUUID: "GPU-111", NodeAllocatableGPUCount: 8, CPUUsageMC: 90, MemUsageKiB: 500},
		{IntervalStart: interval.Add(2 * time.Hour), Node: "gpu-a", GPUUUID: "GPU-222", NodeAllocatableGPUCount: 8, CPUUsageMC: 80, MemUsageKiB: 500},
	}

	result := AggregateNodeDigests(rows)
	key := NodeDayKey{Node: "gpu-a", BucketDate: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}
	acc, ok := result[key]
	require.True(t, ok)

	cards := nodeGPUCards(acc.gpuUUIDs, acc.gpuMIG)
	require.NotNil(t, cards, "distinct UUIDs must produce a physical card count")
	assert.Equal(t, int64(2), *cards,
		"two distinct UUIDs are two physical cards, however many containers share them")

	slots := nodeGPUCount(acc.MaxGPUAllocatable)
	require.NotNil(t, slots)
	assert.Equal(t, int64(8), *slots,
		"the advertised allocatable count stays 8 — the fields must not collapse")
}

func TestAggregateNodeDigests_GPUCardsPerNodeDay(t *testing.T) {
	day1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)

	rows := []MetricRow{
		{IntervalStart: day1, Node: "gpu-a", GPUUUID: "GPU-111"},
		{IntervalStart: day1, Node: "gpu-b", GPUUUID: "GPU-333"},
		{IntervalStart: day2, Node: "gpu-a", GPUUUID: "GPU-111"},
		{IntervalStart: day2, Node: "gpu-a", GPUUUID: "GPU-222"},
	}

	result := AggregateNodeDigests(rows)
	require.Len(t, result, 3)

	key := func(day time.Time) NodeDayKey {
		return NodeDayKey{Node: "gpu-a", BucketDate: time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)}
	}
	require.NotNil(t, result[key(day1)].gpuUUIDs)
	assert.Equal(t, int64(1), *nodeGPUCards(result[key(day1)].gpuUUIDs, result[key(day1)].gpuMIG),
		"one card on day 1; the other node's UUID must not leak in")
	require.NotNil(t, result[key(day2)].gpuUUIDs)
	assert.Equal(t, int64(2), *nodeGPUCards(result[key(day2)].gpuUUIDs, result[key(day2)].gpuMIG),
		"two cards on day 2 — the count is per node-day")

	// #1171 (S17-06): keyB used day1 verbatim — 10:00 — but aggregation
	// truncates BucketDate to midnight, so the lookup NEVER matched and the
	// whole assertion was dead: `if ok` silently skipped it. It now uses the
	// same truncated key and asserts unconditionally.
	keyB := NodeDayKey{Node: "gpu-b", BucketDate: time.Date(day1.Year(), day1.Month(), day1.Day(), 0, 0, 0, 0, time.UTC)}
	accB, ok := result[keyB]
	require.True(t, ok, "the fixture's second node must have a digest row (pre-fix: the lookup silently missed)")
	require.NotNil(t, accB.gpuUUIDs, "gpu-b carried one UUID on day 1")
	assert.Equal(t, int64(1), *nodeGPUCards(accB.gpuUUIDs, accB.gpuMIG),
		"gpu-b has one card on day 1")
}

func TestAggregateNodeDigests_GPUCardsNilWithoutUUIDs(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: interval, Node: "gpu-a", NodeAllocatableGPUCount: 4},
	}

	result := AggregateNodeDigests(rows)
	key := NodeDayKey{Node: "gpu-a", BucketDate: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}
	acc := result[key]
	require.NotNil(t, acc)
	assert.Nil(t, nodeGPUCards(acc.gpuUUIDs, acc.gpuMIG),
		"no UUID evidence leaves the card count unknown; readers treat the inventory as unknown (#1163), not as the slot count")
}

// Q2 of #1163: a MIG slice's UUID names a slice, not a card. Counting slices
// raises the time-slicing bound and divides the Tier-B rate by slices, so a
// node-day carrying an accelerator profile has no physical card count at all —
// its UUIDs are observable, and still not cards.
func TestAggregateNodeDigests_MIGSliceIsNotACardCount(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: interval, Node: "mig-a", GPUUUID: "MIG-111", GPUProfile: "1g.5gb", NodeAllocatableGPUCount: 7},
		{IntervalStart: interval.Add(time.Hour), Node: "mig-a", GPUUUID: "MIG-222", GPUProfile: "1g.5gb", NodeAllocatableGPUCount: 7},
	}

	result := AggregateNodeDigests(rows)
	acc := result[NodeDayKey{Node: "mig-a", BucketDate: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}]
	require.NotNil(t, acc)
	require.Len(t, acc.gpuUUIDs, 2, "the UUIDs are observed; the question is what they name")
	assert.True(t, acc.gpuMIG, "an accelerator profile marks the day as MIG")
	assert.Nil(t, nodeGPUCards(acc.gpuUUIDs, acc.gpuMIG),
		"two slice UUIDs must not become two cards — the count is unknown until a parent-card identity exists")
}

// The other half: the same two UUIDs on a day with no accelerator profile are
// two cards, so the test above fails because of the profile and not because of
// the UUID count.
func TestAggregateNodeDigests_SameUUIDsWithoutProfileAreCards(t *testing.T) {
	interval := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: interval, Node: "gpu-a", GPUUUID: "MIG-111", NodeAllocatableGPUCount: 7},
		{IntervalStart: interval.Add(time.Hour), Node: "gpu-a", GPUUUID: "MIG-222", NodeAllocatableGPUCount: 7},
	}

	result := AggregateNodeDigests(rows)
	acc := result[NodeDayKey{Node: "gpu-a", BucketDate: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)}]
	require.NotNil(t, acc)
	assert.False(t, acc.gpuMIG)
	require.NotNil(t, nodeGPUCards(acc.gpuUUIDs, acc.gpuMIG))
	assert.Equal(t, int64(2), *nodeGPUCards(acc.gpuUUIDs, acc.gpuMIG))
}

// TestFlushNodeDigests_PersistsGPUCards proves the flush path writes the
// physical card count beside the advertised slot count (#1094): the INSERT's
// column list and parameter list have to agree, which compiles either way and
// only a round trip can catch.
func TestFlushNodeDigests_PersistsGPUCards(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-node-digest-gpu-cards"
	clusterUUID := testutil.TestClusterUUID
	start := testutil.RecentStart()
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: day, Node: "gpu-flush-1", GPUUUID: "GPU-aaa", NodeAllocatableGPUCount: 8, CPUUsageMC: 100, MemUsageKiB: 500},
		{IntervalStart: day.Add(time.Hour), Node: "gpu-flush-1", GPUUUID: "GPU-aaa", NodeAllocatableGPUCount: 8, CPUUsageMC: 90, MemUsageKiB: 500},
		{IntervalStart: day.Add(2 * time.Hour), Node: "gpu-flush-1", GPUUUID: "GPU-bbb", NodeAllocatableGPUCount: 8, CPUUsageMC: 80, MemUsageKiB: 500},
	}
	acc := AggregateNodeDigests(rows)
	require.Len(t, acc, 1)

	require.NoError(t, FlushNodeDigests(ctx, pool, acc, orgID, clusterUUID, 0.93))

	var cards, slots *int64
	var physical *bool
	err := pool.QueryRow(ctx, `
		SELECT node_gpu_cards, node_gpu_count, node_gpu_cards_physical
		FROM daily_node_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND node = 'gpu-flush-1'
		  AND bucket_date = $3 AND schedule_type = 'all_hours'`,
		orgID, clusterUUID, day.Format("2006-01-02")).Scan(&cards, &slots, &physical)
	require.NoError(t, err)

	require.NotNil(t, cards, "the flush must persist the physical card count")
	assert.Equal(t, int64(2), *cards, "two distinct UUIDs are two physical cards")
	require.NotNil(t, slots)
	assert.Equal(t, int64(8), *slots, "the advertised allocatable count is persisted unchanged")
	require.NotNil(t, physical, "the flush must persist whether the count is physical")
	assert.True(t, *physical,
		"a count taken from distinct UUIDs must be marked physical, or readers refuse to bound with it (#1163)")
}

// The other half of the marker: a node-day with no UUID must persist false, so
// the reader's unknown-inventory path is the one that runs.
func TestFlushNodeDigests_AllocatableOnlyIsNotMarkedPhysical(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	orgID := "org-node-digest-gpu-slots"
	clusterUUID := testutil.TestClusterUUID
	start := testutil.RecentStart()
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: day, Node: "gpu-flush-slots", NodeAllocatableGPUCount: 8, CPUUsageMC: 100, MemUsageKiB: 500},
	}
	acc := AggregateNodeDigests(rows)
	require.Len(t, acc, 1)

	require.NoError(t, FlushNodeDigests(ctx, pool, acc, orgID, clusterUUID, 0.93))

	var cards *int64
	var physical bool
	err := pool.QueryRow(ctx, `
		SELECT node_gpu_cards, node_gpu_cards_physical
		FROM daily_node_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND node = 'gpu-flush-slots'
		  AND bucket_date = $3 AND schedule_type = 'all_hours'`,
		orgID, clusterUUID, day.Format("2006-01-02")).Scan(&cards, &physical)
	require.NoError(t, err)

	assert.Nil(t, cards, "an advertised slot count is not a card count")
	assert.False(t, physical,
		"a row without UUID evidence must not claim a physical count, or the slot count becomes a bound")
}
