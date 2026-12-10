package csv

import (
	"cmp"
	"slices"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
)

const nodeDayHours = 24

type nodeDayKey struct {
	node string
	day  time.Time
}

type nodeDayAccumulator struct {
	intervals            NodeIntervalSums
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
	NodeRole       string
	// PressureState is the worst node-pressure ordinal observed all day:
	// 0 none, 1 PIDPressure, 2 DiskPressure, 3 MemoryPressure.
	PressureState int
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

func (a *nodeDayAccumulator) addWeighted(r Row, weight float64) {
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
	if r.NodeCapacityCPUMC > a.MaxCPUCapacityMC {
		a.MaxCPUCapacityMC = r.NodeCapacityCPUMC
	}
	if r.NodeCapacityMemKiB > a.MaxMemCapacityKiB {
		a.MaxMemCapacityKiB = r.NodeCapacityMemKiB
	}
	if r.NodeAllocatableCPUMC > a.MaxCPUAllocatableMC {
		a.MaxCPUAllocatableMC = r.NodeAllocatableCPUMC
	}
	if r.NodeAllocatableMemKiB > a.MaxMemAllocatableKiB {
		a.MaxMemAllocatableKiB = r.NodeAllocatableMemKiB
	}
	if a.InstanceType == "" && r.InstanceType != "" {
		a.InstanceType = r.InstanceType
	}
	if r.NodePodCapacity > a.MaxPodCapacity {
		a.MaxPodCapacity = r.NodePodCapacity
	}
	if a.MachineSetName == "" && r.MachineSetName != "" {
		a.MachineSetName = r.MachineSetName
	}
	if a.NodeRole == "" && r.NodeRole != "" {
		a.NodeRole = r.NodeRole
	}
	if r.NodeAllocatableGPUCount > a.MaxGPUAllocatable {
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
	if s := PressureOrdinal(r.NodePressureMemory, r.NodePressureDisk, r.NodePressurePID); s > a.PressureState {
		a.PressureState = s
	}
}

// PressureOrdinal maps node-pressure flags to the worst-observed ordinal:
// MemoryPressure dominates (usage baselines untrustworthy), then Disk,
// then PID. Zero means no pressure observed. Shared by the librobne digest
// path and the ingestion accumulator so the two never disagree.
func PressureOrdinal(mem, disk, pid int64) int {
	switch {
	case mem > 0:
		return 3
	case disk > 0:
		return 2
	case pid > 0:
		return 1
	default:
		return 0
	}
}

func (a *nodeDayAccumulator) finalize() (cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, maxCPUReq, maxMemReq, maxPods, sampleCount int64) {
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

func nodeGPUCount(maxGPU int64) *int64 {
	if maxGPU > 0 {
		return &maxGPU
	}
	return nil
}

// nodeGPUCardCount returns the physical GPU-card count observed on the
// node-day: the distinct gpu_uuid values across the day's GPU container rows.
// nil when no row carried a UUID, or when the day carries a MIG slice whose
// UUID names a slice rather than a card — the rule lives in
// gpu.PhysicalNodeCards so the ingestion path cannot answer differently.
func nodeGPUCardCount(uuids map[string]struct{}, migObserved bool) *int64 {
	return gpu.PhysicalNodeCards(uuids, migObserved)
}

// DailyNodeDigests groups container ROS rows by (node, day). Rows with an empty
// Node are skipped. Missing allocatable falls back to capacity * allocatableFactor
// (processor default 0.93). Matches internal/ingestion node aggregation math.
func DailyNodeDigests(rows []Row, allocatableFactor float64) []node.DigestRow {
	return DailyNodeDigestsWeighted(rows, allocatableFactor, nil)
}

// DailyNodeDigestsWeighted is DailyNodeDigests with optional per-sample W_schedule.
// Weight <= 0 drops the row. Fractional weights scale usage/request adds only;
// capacity and allocatable maxes stay unscaled. weightFn nil matches DailyNodeDigests.
func DailyNodeDigestsWeighted(rows []Row, allocatableFactor float64, weightFn SampleWeightFunc) []node.DigestRow {
	accs := make(map[nodeDayKey]*nodeDayAccumulator)
	for _, r := range rows {
		if r.Node == "" {
			continue
		}
		w := 1.0
		if weightFn != nil {
			w = weightFn(r.IntervalStart)
		}
		if w <= 0 {
			continue
		}
		day := time.Date(r.IntervalStart.Year(), r.IntervalStart.Month(), r.IntervalStart.Day(), 0, 0, 0, 0, time.UTC)
		key := nodeDayKey{node: r.Node, day: day}
		acc, ok := accs[key]
		if !ok {
			acc = &nodeDayAccumulator{}
			accs[key] = acc
		}
		acc.addWeighted(r, w)
	}
	out := make([]node.DigestRow, 0, len(accs))
	for key, acc := range accs {
		cpuP50, cpuP95, cpuMax, memP50, memP95, memMax, maxCPUReq, maxMemReq, maxPods, sampleCount := acc.finalize()
		if sampleCount == 0 {
			continue
		}
		// One value, two fields: the marker says whether this row's count is
		// physical, so it is derived from the same call that produced the count
		// rather than from a second look at the UUID set (#1163).
		gpuCards := nodeGPUCardCount(acc.gpuUUIDs, acc.gpuMIG)
		out = append(out, node.DigestRow{
			BucketDate:           key.day,
			Node:                 key.node,
			CPUUsageP50MC:        cpuP50,
			CPUUsageP95MC:        cpuP95,
			CPUUsageMaxMC:        cpuMax,
			MemUsageP50KiB:       memP50,
			MemUsageP95KiB:       memP95,
			MemUsageMaxKiB:       memMax,
			MaxCPUAllocMC:        nodeDigestAllocatable(acc.MaxCPUAllocatableMC, acc.MaxCPUCapacityMC, allocatableFactor),
			MaxMemAllocKiB:       nodeDigestAllocatable(acc.MaxMemAllocatableKiB, acc.MaxMemCapacityKiB, allocatableFactor),
			MaxCPURequestsMC:     maxCPUReq,
			MaxMemRequestsKiB:    maxMemReq,
			MaxPodCount:          maxPods,
			PodCapacity:          acc.MaxPodCapacity,
			InstanceType:         acc.InstanceType,
			MachineSetName:       acc.MachineSetName,
			NodeRole:             acc.NodeRole,
			SampleCount:          sampleCount,
			NodeGPUCount:         nodeGPUCount(acc.MaxGPUAllocatable),
			NodeGPUCards:         gpuCards,
			NodeGPUCardsPhysical: gpuCards != nil,
			PressureState:        acc.PressureState,
		})
	}
	slices.SortFunc(out, func(a, b node.DigestRow) int {
		if c := cmp.Compare(a.Node, b.Node); c != 0 {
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
