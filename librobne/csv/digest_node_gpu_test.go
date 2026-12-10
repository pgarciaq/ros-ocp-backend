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
	assert.True(t, got[0].NodeGPUCardsPhysical,
		"a count taken from distinct UUIDs is marked physical so readers may bound with it (#1163)")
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
	// the card count is unknown, so the row carries no count and no physical
	// marker, and readers treat the inventory as unknown (#1163, Q4). The
	// advertised allocatable count is a slot count on a time-sliced node and
	// must not be used as a card bound.
	rows := []Row{
		{IntervalStart: day, Node: "gpu-1", Pod: "a", NodeAllocatableGPUCount: 4, CPUUsageMC: 10, CPURequestMC: 10},
	}

	got := DailyNodeDigests(rows, 0.93)
	require.Len(t, got, 1)
	assert.Nil(t, got[0].NodeGPUCards, "no UUID evidence leaves the card count unknown")
	assert.False(t, got[0].NodeGPUCardsPhysical,
		"a row without a physical count must not claim one, or readers would trust the slot count")
	require.NotNil(t, got[0].NodeGPUCount)
	assert.Equal(t, int64(4), *got[0].NodeGPUCount)
}

func TestDailyNodeDigests_MIGSliceIsNotACardCount(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	// A MIG node: two slices of one card, each with its own UUID and the
	// accelerator profile the payload documents as "MIG profile name if
	// applicable". The distinct UUIDs are two, and neither is a card.
	rows := []Row{
		{IntervalStart: day, Node: "mig-1", Pod: "a", GPUUUID: "MIG-aaa", GPUProfile: "1g.5gb", NodeAllocatableGPUCount: 7, CPUUsageMC: 10},
		{IntervalStart: day.Add(time.Hour), Node: "mig-1", Pod: "b", GPUUUID: "MIG-bbb", GPUProfile: "1g.5gb", NodeAllocatableGPUCount: 7, CPUUsageMC: 10},
	}

	got := DailyNodeDigests(rows, 0.93)
	require.Len(t, got, 1)
	assert.Nil(t, got[0].NodeGPUCards,
		"slice UUIDs are not card identities; the physical count is unknown until the payload carries a parent card (#1163 Q2)")
	assert.False(t, got[0].NodeGPUCardsPhysical)
	require.NotNil(t, got[0].NodeGPUCount)
	assert.Equal(t, int64(7), *got[0].NodeGPUCount, "the advertised count is still reported, it just is not a card count")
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
