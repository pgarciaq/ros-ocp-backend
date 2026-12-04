package csv

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1094: the time-slicing bound and the Tier-B rate denominator need physical
// GPU cards, not the device plugin's advertised slots. A time-sliced replica
// shares its card's gpu_uuid, so the distinct UUID set on the node-day is the
// physical inventory. The fixture keeps the two numbers apart (2 cards, 8
// slots) so a regression to the allocatable count cannot pass by coincidence.

func TestDailyNodeDigests_GPUCardsFromDistinctUUIDs(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	rows := []Row{
		// Two containers sharing one card, and a third on another card, on a
		// node advertising 8 slots (2 cards × replicas 4).
		{IntervalStart: day, Node: "gpu-1", Pod: "train-a", GPUUUID: "GPU-aaa", NodeAllocatableGPUCount: 8, CPUUsageMC: 100, CPURequestMC: 200},
		{IntervalStart: day.Add(time.Hour), Node: "gpu-1", Pod: "train-b", GPUUUID: "GPU-aaa", NodeAllocatableGPUCount: 8, CPUUsageMC: 80, CPURequestMC: 200},
		{IntervalStart: day.Add(2 * time.Hour), Node: "gpu-1", Pod: "train-c", GPUUUID: "GPU-bbb", NodeAllocatableGPUCount: 8, CPUUsageMC: 60, CPURequestMC: 200},
	}

	got := DailyNodeDigests(rows, 0.93)
	require.Len(t, got, 1)
	require.NotNil(t, got[0].NodeGPUCards, "distinct UUIDs must produce a physical card count")
	assert.Equal(t, int64(2), *got[0].NodeGPUCards,
		"two distinct UUIDs on the node-day are two physical cards, however many containers share them")
	require.NotNil(t, got[0].NodeGPUCount)
	assert.Equal(t, int64(8), *got[0].NodeGPUCount,
		"the reported allocatable slot count stays 8 — the two fields must not collapse")
}

func TestDailyNodeDigests_GPUCardsArePerNodeDay(t *testing.T) {
	t.Parallel()
	day1 := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)

	rows := []Row{
		{IntervalStart: day1, Node: "gpu-1", Pod: "a", GPUUUID: "GPU-aaa", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day1, Node: "gpu-2", Pod: "b", GPUUUID: "GPU-ccc", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day2, Node: "gpu-1", Pod: "a", GPUUUID: "GPU-aaa", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day2, Node: "gpu-1", Pod: "b", GPUUUID: "GPU-bbb", CPUUsageMC: 10, CPURequestMC: 10},
	}

	got := DailyNodeDigests(rows, 0.93)
	require.Len(t, got, 3)

	byKey := map[string]*int64{}
	for i := range got {
		byKey[got[i].Node+"/"+got[i].BucketDate.Format("2006-01-02")] = got[i].NodeGPUCards
	}
	require.NotNil(t, byKey["gpu-1/2026-08-01"])
	assert.Equal(t, int64(1), *byKey["gpu-1/2026-08-01"], "one card on day 1")
	require.NotNil(t, byKey["gpu-2/2026-08-01"])
	assert.Equal(t, int64(1), *byKey["gpu-2/2026-08-01"], "the other node's UUID must not leak into gpu-1")
	require.NotNil(t, byKey["gpu-1/2026-08-02"])
	assert.Equal(t, int64(2), *byKey["gpu-1/2026-08-02"], "two cards on day 2 — the count is per node-day")
}

func TestDailyNodeDigests_GPUCardsNilWithoutUUIDs(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	// A GPU node from an operator payload that predates the gpu_uuid column:
	// the card count is unknown, so consumers must fall back to the reported
	// allocatable count rather than invent a physical count.
	rows := []Row{
		{IntervalStart: day, Node: "gpu-1", Pod: "a", NodeAllocatableGPUCount: 4, CPUUsageMC: 10, CPURequestMC: 10},
	}

	got := DailyNodeDigests(rows, 0.93)
	require.Len(t, got, 1)
	assert.Nil(t, got[0].NodeGPUCards, "no UUID evidence leaves the card count unknown")
	require.NotNil(t, got[0].NodeGPUCount)
	assert.Equal(t, int64(4), *got[0].NodeGPUCount)
}

func TestDailyNodeDigests_GPUCardsDistinctAcrossSamples(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	// The same card sampled every hour must not inflate the count with
	// repeated samples; a second card appearing later in the day must.
	rows := []Row{
		{IntervalStart: day, Node: "gpu-1", Pod: "a", GPUUUID: "GPU-aaa", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day.Add(time.Hour), Node: "gpu-1", Pod: "a", GPUUUID: "GPU-aaa", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day.Add(2 * time.Hour), Node: "gpu-1", Pod: "a", GPUUUID: "GPU-aaa", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day.Add(3 * time.Hour), Node: "gpu-1", Pod: "a", GPUUUID: "GPU-aaa", CPUUsageMC: 10, CPURequestMC: 10},
		{IntervalStart: day.Add(4 * time.Hour), Node: "gpu-1", Pod: "b", GPUUUID: "GPU-bbb", CPUUsageMC: 10, CPURequestMC: 10},
	}

	got := DailyNodeDigests(rows, 0.93)
	require.Len(t, got, 1)
	require.NotNil(t, got[0].NodeGPUCards)
	assert.Equal(t, int64(2), *got[0].NodeGPUCards,
		"repeated samples of one card stay one card; only a new UUID adds a card")
}
