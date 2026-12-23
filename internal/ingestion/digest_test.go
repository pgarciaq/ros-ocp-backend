package ingestion

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	libcsv "github.com/redhatinsights/ros-ocp-backend/librobne/csv"
)

func TestComputeDigest(t *testing.T) {
	t.Run("single value", func(t *testing.T) {
		d := ComputeDigest([]int64{100})
		assert.Equal(t, int64(100), d.P50)
		assert.Equal(t, int64(100), d.P95)
		assert.Equal(t, int64(100), d.Max)
		assert.Equal(t, int64(100), d.Mean)
		assert.Equal(t, int64(1), d.Count)
	})

	t.Run("two values", func(t *testing.T) {
		d := ComputeDigest([]int64{100, 200})
		assert.Equal(t, int64(100), d.P50)
		assert.Equal(t, int64(100), d.P95)
		assert.Equal(t, int64(200), d.Max)
		assert.Equal(t, int64(150), d.Mean)
		assert.Equal(t, int64(2), d.Count)
	})

	t.Run("three values", func(t *testing.T) {
		d := ComputeDigest([]int64{100, 200, 300})
		assert.Equal(t, int64(200), d.P50)
		assert.Equal(t, int64(200), d.P95)
		assert.Equal(t, int64(200), d.P99)
		assert.Equal(t, int64(300), d.Max)
		assert.Equal(t, int64(200), d.Mean)
		assert.Equal(t, int64(3), d.Count)
	})

	t.Run("96 values (typical daily count)", func(t *testing.T) {
		values := make([]int64, 96)
		for i := range values {
			values[i] = int64(i + 1) // 1..96
		}
		d := ComputeDigest(values)
		assert.Equal(t, int64(48), d.P50) // rank 48
		assert.Equal(t, int64(91), d.P95) // rank 91.2 → 91
		assert.Equal(t, int64(94), d.P98) // rank 94.08 → 94
		assert.Equal(t, int64(95), d.P99) // rank 95.04 → 95
		assert.Equal(t, int64(96), d.Max)
		assert.Equal(t, int64(96), d.Count)
	})

	t.Run("empty input returns zero digest", func(t *testing.T) {
		d := ComputeDigest(nil)
		assert.Equal(t, int64(0), d.P50)
		assert.Equal(t, int64(0), d.Max)
		assert.Equal(t, int64(0), d.Count)
	})

	t.Run("all same values", func(t *testing.T) {
		values := make([]int64, 50)
		for i := range values {
			values[i] = 500
		}
		d := ComputeDigest(values)
		assert.Equal(t, int64(500), d.P50)
		assert.Equal(t, int64(500), d.P95)
		assert.Equal(t, int64(500), d.Max)
		assert.Equal(t, int64(500), d.Mean)
	})
}

func TestGroupCSVRows(t *testing.T) {
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	rows := []MetricRow{
		{IntervalStart: base, IntervalEnd: base.Add(15 * time.Minute), Namespace: "ns1", WorkloadName: "deploy1", WorkloadType: "deployment", ContainerName: "main", CPUUsageMC: 100, MemUsageKiB: 1024},
		{IntervalStart: base.Add(15 * time.Minute), IntervalEnd: base.Add(30 * time.Minute), Namespace: "ns1", WorkloadName: "deploy1", WorkloadType: "deployment", ContainerName: "main", CPUUsageMC: 200, MemUsageKiB: 2048},
		{IntervalStart: base, IntervalEnd: base.Add(15 * time.Minute), Namespace: "ns1", WorkloadName: "deploy1", WorkloadType: "deployment", ContainerName: "sidecar", CPUUsageMC: 50, MemUsageKiB: 512},
		{IntervalStart: base.Add(24 * time.Hour), IntervalEnd: base.Add(24*time.Hour + 15*time.Minute), Namespace: "ns1", WorkloadName: "deploy1", WorkloadType: "deployment", ContainerName: "main", CPUUsageMC: 300, MemUsageKiB: 3072},
	}

	groups := GroupCSVRows(rows, "org1", "cluster-uuid-1")

	t.Run("correct number of groups", func(t *testing.T) {
		assert.Len(t, groups, 3)
	})

	t.Run("main container day 1 has 2 rows", func(t *testing.T) {
		key := DigestKey{
			OrgID: "org1", ClusterUUID: "cluster-uuid-1",
			Namespace: "ns1", Workload: "deploy1", WorkloadType: "deployment",
			ContainerName: "main", BucketDate: base, ScheduleType: ScheduleTypeAllHours,
		}
		group, ok := groups[key]
		require.True(t, ok)
		assert.Len(t, group, 2)
	})

	t.Run("sidecar container has 1 row", func(t *testing.T) {
		key := DigestKey{
			OrgID: "org1", ClusterUUID: "cluster-uuid-1",
			Namespace: "ns1", Workload: "deploy1", WorkloadType: "deployment",
			ContainerName: "sidecar", BucketDate: base, ScheduleType: ScheduleTypeAllHours,
		}
		group, ok := groups[key]
		require.True(t, ok)
		assert.Len(t, group, 1)
	})

	t.Run("day 2 has 1 row", func(t *testing.T) {
		day2 := base.AddDate(0, 0, 1)
		key := DigestKey{
			OrgID: "org1", ClusterUUID: "cluster-uuid-1",
			Namespace: "ns1", Workload: "deploy1", WorkloadType: "deployment",
			ContainerName: "main", BucketDate: day2, ScheduleType: ScheduleTypeAllHours,
		}
		group, ok := groups[key]
		require.True(t, ok)
		assert.Len(t, group, 1)
	})
}

func TestComputePodCounts_WithWorkloadPodCount(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

	t.Run("single hour single row", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, WorkloadPodCount: 3},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(3), pcMin)
		assert.Equal(t, int64(3), pcMax)
		assert.Equal(t, int64(3), pcAvg)
	})

	t.Run("multiple rows same hour takes max", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, WorkloadPodCount: 2},
			{IntervalStart: base.Add(5 * time.Minute), WorkloadPodCount: 5},
			{IntervalStart: base.Add(10 * time.Minute), WorkloadPodCount: 3},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(5), pcMin)
		assert.Equal(t, int64(5), pcMax)
		assert.Equal(t, int64(5), pcAvg)
	})

	t.Run("two hours with different counts", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, WorkloadPodCount: 2},
			{IntervalStart: base.Add(time.Hour), WorkloadPodCount: 6},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(2), pcMin)
		assert.Equal(t, int64(6), pcMax)
		assert.Equal(t, int64(4), pcAvg)
	})

	t.Run("three hours", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, WorkloadPodCount: 1},
			{IntervalStart: base.Add(time.Hour), WorkloadPodCount: 2},
			{IntervalStart: base.Add(2 * time.Hour), WorkloadPodCount: 3},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(1), pcMin)
		assert.Equal(t, int64(3), pcMax)
		assert.Equal(t, int64(2), pcAvg)
	})

	t.Run("empty rows returns zeros", func(t *testing.T) {
		pcMin, pcMax, pcAvg := computePodCounts(nil)
		assert.Equal(t, int64(0), pcMin)
		assert.Equal(t, int64(0), pcMax)
		assert.Equal(t, int64(0), pcAvg)
	})
}

func TestComputePodCounts_FallbackDistinctPods(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

	t.Run("distinct pods in same hour", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, Pod: "pod-a"},
			{IntervalStart: base.Add(5 * time.Minute), Pod: "pod-b"},
			{IntervalStart: base.Add(10 * time.Minute), Pod: "pod-a"},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(2), pcMin)
		assert.Equal(t, int64(2), pcMax)
		assert.Equal(t, int64(2), pcAvg)
	})

	t.Run("distinct pods across two hours", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, Pod: "pod-a"},
			{IntervalStart: base, Pod: "pod-b"},
			{IntervalStart: base, Pod: "pod-c"},
			{IntervalStart: base.Add(time.Hour), Pod: "pod-a"},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(1), pcMin)
		assert.Equal(t, int64(3), pcMax)
		assert.Equal(t, int64(2), pcAvg)
	})

	t.Run("no pods and no workload_pod_count returns zeros", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base},
		}
		pcMin, pcMax, pcAvg := computePodCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(0), pcMin)
		assert.Equal(t, int64(0), pcMax)
		assert.Equal(t, int64(0), pcAvg)
	})
}

func TestComputeReplicaCounts(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

	t.Run("returns latest hour values", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, DesiredReplicas: 3, AvailableReplicas: 3},
			{IntervalStart: base.Add(time.Hour), DesiredReplicas: 5, AvailableReplicas: 4},
		}
		desired, available := computeReplicaCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(5), desired)
		assert.Equal(t, int64(4), available)
	})

	t.Run("takes max within same hour", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, DesiredReplicas: 2, AvailableReplicas: 1},
			{IntervalStart: base.Add(5 * time.Minute), DesiredReplicas: 4, AvailableReplicas: 3},
		}
		desired, available := computeReplicaCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(4), desired)
		assert.Equal(t, int64(3), available)
	})

	t.Run("empty rows returns zeros", func(t *testing.T) {
		desired, available := computeReplicaCounts(nil)
		assert.Equal(t, int64(0), desired)
		assert.Equal(t, int64(0), available)
	})

	t.Run("all zeros returns zeros", func(t *testing.T) {
		rows := []MetricRow{
			{IntervalStart: base, DesiredReplicas: 0, AvailableReplicas: 0},
		}
		desired, available := computeReplicaCounts(metricSamplesFromRows(rows))
		assert.Equal(t, int64(0), desired)
		assert.Equal(t, int64(0), available)
	})
}

func TestMinMaxAvgOfMap(t *testing.T) {
	t.Run("single entry", func(t *testing.T) {
		m := map[hourKey]int64{{2026, 3, 1, 10}: 5}
		mn, mx, avg := minMaxAvgOfMap(m)
		assert.Equal(t, int64(5), mn)
		assert.Equal(t, int64(5), mx)
		assert.Equal(t, int64(5), avg)
	})

	t.Run("multiple entries", func(t *testing.T) {
		m := map[hourKey]int64{
			{2026, 3, 1, 10}: 2,
			{2026, 3, 1, 11}: 4,
			{2026, 3, 1, 12}: 6,
		}
		mn, mx, avg := minMaxAvgOfMap(m)
		assert.Equal(t, int64(2), mn)
		assert.Equal(t, int64(6), mx)
		assert.Equal(t, int64(4), avg)
	})

	t.Run("empty map", func(t *testing.T) {
		mn, mx, avg := minMaxAvgOfMap(nil)
		assert.Equal(t, int64(0), mn)
		assert.Equal(t, int64(0), mx)
		assert.Equal(t, int64(0), avg)
	})
}

func TestComputeWeightedDigest_KnownFixture(t *testing.T) {
	// Values 10..20 with weights 1.0 on 10..15 and 0.2 on 16..20.
	// #1017 index convention: the p95 position is 0.95*(11-1) = 9.5 on an
	// index scale where uniform weights put sample i at [i, i+1). The
	// low-weight tail compresses that scale (six full samples span index
	// 0..9.43), so the position 9.5 falls in the first tail sample, 16.
	// Before #1017 the inclusive nearest-rank target (0.95*7.0 = 6.65
	// weight units) landed on 19 and disagreed with the unweighted digest
	// of the same samples.
	values := []int64{10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
	weights := []float64{1, 1, 1, 1, 1, 1, 0.2, 0.2, 0.2, 0.2, 0.2}
	d := ComputeWeightedDigest(values, weights)
	assert.Equal(t, int64(16), d.P95)
}

func TestComputeWeightedDigest_MatchesUnweightedWhenAllOnes(t *testing.T) {
	values := make([]int64, 96)
	weights := make([]float64, 96)
	for i := range values {
		values[i] = int64(i + 1)
		weights[i] = 1.0
	}
	unweighted := ComputeDigest(append([]int64(nil), values...))
	weighted := ComputeWeightedDigest(values, weights)
	assert.Equal(t, unweighted, weighted)
}

func TestComputeWeightedDigest_BimodalOffHoursWeight(t *testing.T) {
	values := make([]int64, 96)
	for i := range values {
		values[i] = 100
	}
	values[95] = 10_000
	allWeights := make([]float64, len(values))
	for i := range allWeights {
		allWeights[i] = 1.0
	}
	allHours := ComputeWeightedDigest(values, allWeights)

	bhWeights := make([]float64, len(values))
	for i := range bhWeights {
		bhWeights[i] = 1.0
	}
	bhWeights[95] = 0.2
	businessHours := ComputeWeightedDigest(values, bhWeights)

	assert.Equal(t, int64(100), businessHours.P95)
	assert.Equal(t, int64(10_000), allHours.Max)
	assert.Greater(t, allHours.Max, businessHours.P95)
}

// Must match librobne/digest.weightScale (unexported implementation detail).
const weightScale int64 = 10000

// computeWeightedDigestBaseline is the pre-optimization reference implementation.
func computeWeightedDigestBaseline(values []int64, weights []float64) Digest {
	n := len(values)
	if n == 0 || len(weights) != n {
		return Digest{}
	}

	type indexed struct {
		v int64
		w float64
	}
	pairs := make([]indexed, 0, n)
	for i := range values {
		if weights[i] > 0 {
			pairs = append(pairs, indexed{values[i], weights[i]})
		}
	}
	if len(pairs) == 0 {
		return Digest{}
	}

	slices.SortFunc(pairs, func(a, b indexed) int {
		if a.v < b.v {
			return -1
		}
		if a.v > b.v {
			return 1
		}
		return 0
	})

	sortedVals := make([]int64, len(pairs))
	sortedWeights := make([]float64, len(pairs))
	for i, p := range pairs {
		sortedVals[i] = p.v
		sortedWeights[i] = p.w
	}

	var sum int64
	var weightedSum int64
	var totalWeight int64
	uniform := true
	for i, v := range sortedVals {
		sum += v
		scaledW := int64(math.Round(sortedWeights[i] * float64(weightScale)))
		if scaledW <= 0 {
			continue
		}
		weightedSum += v * scaledW
		totalWeight += scaledW
		if scaledW != int64(math.Round(sortedWeights[0]*float64(weightScale))) {
			uniform = false
		}
	}
	mean := int64(0)
	if totalWeight > 0 {
		if uniform {
			mean = sum / int64(len(sortedVals))
		} else {
			mean = (weightedSum + totalWeight/2) / totalWeight
		}
	}

	return Digest{
		P50:   weightedPercentileFromSorted(sortedVals, sortedWeights, 0.50),
		P60:   weightedPercentileFromSorted(sortedVals, sortedWeights, 0.60),
		P95:   weightedPercentileFromSorted(sortedVals, sortedWeights, 0.95),
		P98:   weightedPercentileFromSorted(sortedVals, sortedWeights, 0.98),
		P99:   weightedPercentileFromSorted(sortedVals, sortedWeights, 0.99),
		Max:   sortedVals[len(sortedVals)-1],
		Mean:  mean,
		Sum:   sum,
		Count: int64(len(sortedVals)),
	}
}

func TestComputeWeightedDigest_MatchesBaseline(t *testing.T) {
	fixtures := []struct {
		name    string
		values  []int64
		weights []float64
	}{
		{
			name:    "known_fixture",
			values:  []int64{10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20},
			weights: []float64{1, 1, 1, 1, 1, 1, 0.2, 0.2, 0.2, 0.2, 0.2},
		},
		{
			name: "all_ones_96",
			values: func() []int64 {
				v := make([]int64, 96)
				for i := range v {
					v[i] = int64(i + 1)
				}
				return v
			}(),
			weights: func() []float64 {
				w := make([]float64, 96)
				for i := range w {
					w[i] = 1.0
				}
				return w
			}(),
		},
		{
			name: "bimodal_bh",
			values: func() []int64 {
				v := make([]int64, 96)
				for i := range v {
					v[i] = 100
				}
				v[95] = 10_000
				return v
			}(),
			weights: func() []float64 {
				w := make([]float64, 96)
				for i := range w {
					w[i] = 1.0
				}
				w[95] = 0.2
				return w
			}(),
		},
		{
			name:    "single_sample",
			values:  []int64{42},
			weights: []float64{0.5},
		},
		{
			name:    "zero_weights_filtered",
			values:  []int64{1, 2, 3},
			weights: []float64{0, 1.0, 0},
		},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeWeightedDigest(tc.values, tc.weights)
			want := computeWeightedDigestBaseline(tc.values, tc.weights)
			assert.Equal(t, want, got)
		})
	}

	for seed := int64(0); seed < 20; seed++ {
		t.Run("random", func(t *testing.T) {
			rng := rand.New(rand.NewSource(seed)) //nolint:gosec // deterministic test workload
			n := 96
			values := make([]int64, n)
			weights := make([]float64, n)
			for i := range values {
				values[i] = int64(rng.Intn(1000))
				switch rng.Intn(4) {
				case 0:
					weights[i] = 0
				case 1:
					weights[i] = 1.0
				default:
					weights[i] = 0.1 + rng.Float64()*0.9
				}
			}
			got := ComputeWeightedDigest(values, weights)
			want := computeWeightedDigestBaseline(values, weights)
			assert.Equal(t, want, got)
		})
	}
}

func TestGroupCSVRows_AllHours(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	rows := []MetricRow{
		{IntervalStart: base, Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1", CPUUsageMC: 100},
		{IntervalStart: base.Add(15 * time.Minute), Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1", CPUUsageMC: 200},
	}
	groups := GroupCSVRows(rows, "org1", "cluster-1")
	require.Len(t, groups, 1)
	for k := range groups {
		assert.Equal(t, ScheduleTypeAllHours, k.ScheduleType)
		assert.Len(t, groups[k], 2)
	}
}

func TestGroupCSVRows_BusinessHours_ParallelGroups(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC) // Tuesday
	inBH := day.Add(15 * time.Hour)                    // Tue 15:00 UTC = 10:00 NY
	offHours := day.Add(23 * time.Hour)                // Tue 23:00 UTC = 18:00 NY, outside BH window
	rows := []MetricRow{
		{IntervalStart: inBH, Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1", CPUUsageMC: 100},
		{IntervalStart: offHours, Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1", CPUUsageMC: 900},
	}
	sched := weekdaySchedule()
	weightFn := BusinessHoursRowWeightFn(sched)
	bhGroups := GroupCSVRowsForStream(rows, "org1", "cluster-1", ScheduleTypeBusinessHours, weightFn)
	allGroups := GroupCSVRows(rows, "org1", "cluster-1")
	require.Len(t, allGroups, 1)
	require.Len(t, bhGroups, 1)
	for k := range bhGroups {
		assert.Equal(t, ScheduleTypeBusinessHours, k.ScheduleType)
		assert.Len(t, bhGroups[k], 1, "off-hours row skipped when off_hours_weight=0")
	}
}

func TestGroupCSVRowsForStream_NonFiniteWeightExcluded(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	rows := []MetricRow{
		{IntervalStart: day.Add(15 * time.Hour), Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1"},
	}
	groups := GroupCSVRowsForStream(
		rows, "org1", "cluster-1", ScheduleTypeBusinessHours,
		func(MetricRow) float64 { return math.NaN() },
	)
	assert.Empty(t, groups, "a NaN weight is not positive and must not retain the row")
}

func TestGroupNamespaceCSVRowsForStream_NonFiniteWeightExcluded(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	rows := []NamespaceMetricRow{
		{IntervalStart: day.Add(15 * time.Hour), Namespace: "ns1"},
	}
	groups := GroupNamespaceCSVRowsForStream(
		rows, "org1", "cluster-1", ScheduleTypeBusinessHours,
		func(NamespaceMetricRow) float64 { return math.NaN() },
	)
	assert.Empty(t, groups, "a NaN weight is not positive and must not retain the row")
}

// TestBusinessHoursOOM_ServerCLIParity pins the production contract that
// exposed the final-review divergence: server BH grouping drops weight<=0
// rows before digest construction, so a zero-weight off-hours OOM on a
// retained container/day must be absent from both the server digest and the
// CLI's persisted BH container digest.
func TestBusinessHoursOOM_ServerCLIParity(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC) // Tuesday
	inHours := day.Add(15 * time.Hour)                 // 10:00 America/New_York
	zeroWeightOOM := day.Add(23 * time.Hour)           // 18:00 America/New_York
	rows := []MetricRow{
		{
			IntervalStart: inHours, IntervalEnd: inHours.Add(time.Hour),
			Namespace: "ns1", WorkloadName: "api", WorkloadType: "deployment",
			ContainerName: "app", OOMCount: 0,
		},
		{
			IntervalStart: zeroWeightOOM, IntervalEnd: zeroWeightOOM.Add(time.Hour),
			Namespace: "ns1", WorkloadName: "api", WorkloadType: "deployment",
			ContainerName: "app", OOMCount: 5,
		},
	}
	sched := weekdaySchedule() // 08:00-17:00 America/New_York, off_hours_weight=0

	serverGroups := GroupCSVRowsForStream(
		rows, "org1", "cluster-1", ScheduleTypeBusinessHours,
		BusinessHoursRowWeightFn(sched),
	)
	require.Len(t, serverGroups, 1, "the in-hours sample retains the container/day")
	var serverOOM int64
	for key, samples := range serverGroups {
		require.Len(t, samples, 1, "the zero-weight off-hours row is dropped before digest construction")
		serverOOM = ComputeContainerDigestWeighted(
			key, samples, BusinessHoursSampleWeightFn(sched),
		).OOMCountSum
	}
	assert.Equal(t, int64(0), serverOOM,
		"server BH digest must exclude the zero-weight off-hours OOM")

	cliDigests, _, err := libcsv.DailyDigestsWeighted(rows, func(t time.Time) float64 {
		return bhschedule.ScheduleWeight(t, sched)
	})
	require.NoError(t, err)
	require.Len(t, cliDigests, 1, "the in-hours sample retains the CLI container/day")
	assert.Equal(t, int64(0), cliDigests[0].Row.OOMCountSum,
		"CLI persisted BH digest must exclude the zero-weight off-hours OOM")
	assert.Equal(t, serverOOM, cliDigests[0].Row.OOMCountSum,
		"server and CLI BH OOM evidence must match for the same rows and schedule")
}

// TestBusinessHoursOOM_ServerCLIParity_NonFiniteWeight pins the same
// positive-weight contract for a non-finite off-hours weight: NaN must not be
// retained by the server's grouping while the CLI's `w > 0` retention drops
// it. The direct expected values are one retained server sample and zero OOM
// on both paths; the old `w <= 0` server guard retained the NaN row and
// produced server OOM 5 versus CLI 0.
func TestBusinessHoursOOM_ServerCLIParity_NonFiniteWeight(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC) // Tuesday
	inHours := day.Add(15 * time.Hour)                 // 10:00 America/New_York
	nanWeightOOM := day.Add(23 * time.Hour)            // 18:00 America/New_York
	rows := []MetricRow{
		{
			IntervalStart: inHours, IntervalEnd: inHours.Add(time.Hour),
			Namespace: "ns1", WorkloadName: "api", WorkloadType: "deployment",
			ContainerName: "app", OOMCount: 0,
		},
		{
			IntervalStart: nanWeightOOM, IntervalEnd: nanWeightOOM.Add(time.Hour),
			Namespace: "ns1", WorkloadName: "api", WorkloadType: "deployment",
			ContainerName: "app", OOMCount: 5,
		},
	}
	sched := weekdaySchedule() // 08:00-17:00 America/New_York
	sched.OffHoursWeight = math.NaN()

	serverGroups := GroupCSVRowsForStream(
		rows, "org1", "cluster-1", ScheduleTypeBusinessHours,
		BusinessHoursRowWeightFn(sched),
	)
	require.Len(t, serverGroups, 1, "the in-hours sample retains the container/day")
	var serverOOM int64
	for key, samples := range serverGroups {
		require.Len(t, samples, 1, "the NaN-weight off-hours row is dropped before digest construction")
		serverOOM = ComputeContainerDigestWeighted(
			key, samples, BusinessHoursSampleWeightFn(sched),
		).OOMCountSum
	}
	assert.Equal(t, int64(0), serverOOM,
		"server BH digest must exclude the NaN-weight off-hours OOM")

	cliDigests, _, err := libcsv.DailyDigestsWeighted(rows, func(t time.Time) float64 {
		return bhschedule.ScheduleWeight(t, sched)
	})
	require.NoError(t, err)
	require.Len(t, cliDigests, 1, "the in-hours sample retains the CLI container/day")
	assert.Equal(t, int64(0), cliDigests[0].Row.OOMCountSum,
		"CLI persisted BH digest must exclude the NaN-weight off-hours OOM")
	assert.Equal(t, serverOOM, cliDigests[0].Row.OOMCountSum,
		"server and CLI BH OOM evidence must match for the same rows and schedule")
}

func TestGroupCSVRows_ScheduleDisabled_OnlyAllHours(t *testing.T) {
	rows := []MetricRow{
		{IntervalStart: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1"},
	}
	cache := &bhschedule.Cache{}
	bh := buildBusinessHoursGroups(rows, "org1", "cluster-1", cache)
	assert.Empty(t, bh)
}

func TestGroupCSVRows_EffectiveDisabled_NoBHGroups(t *testing.T) {
	sched := weekdaySchedule()
	sched.Enabled = false
	weightFn := BusinessHoursRowWeightFn(sched)
	assert.Nil(t, weightFn)
}

func TestGroupCSVRows_OffHoursWeight02_IncludesOffHours(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	inBH := day.Add(15 * time.Hour)
	offHours := day.Add(20 * time.Hour)
	rows := []MetricRow{
		{IntervalStart: inBH, Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1"},
		{IntervalStart: offHours, Namespace: "ns1", WorkloadName: "wl", WorkloadType: "deployment", ContainerName: "c1"},
	}
	sched := weekdaySchedule()
	sched.OffHoursWeight = 0.2
	weightFn := BusinessHoursRowWeightFn(sched)
	bhGroups := GroupCSVRowsForStream(rows, "org1", "cluster-1", ScheduleTypeBusinessHours, weightFn)
	require.Len(t, bhGroups, 1)
	for _, g := range bhGroups {
		assert.Len(t, g, 2)
	}
}

func TestAllHoursStream_IdenticalToPreFeature(t *testing.T) {
	rows := []MetricRow{
		{IntervalStart: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), CPUUsageMC: 80, CPURequestMC: 100, MemUsageKiB: 1000, MemRequestKiB: 2000},
		{IntervalStart: time.Date(2026, 4, 1, 0, 15, 0, 0, time.UTC), CPUUsageMC: 90, CPURequestMC: 100, MemUsageKiB: 1100, MemRequestKiB: 2000},
		{IntervalStart: time.Date(2026, 4, 1, 0, 30, 0, 0, time.UTC), CPUUsageMC: 100, CPURequestMC: 100, MemUsageKiB: 1200, MemRequestKiB: 2000},
	}
	key := DigestKey{
		OrgID: "org1", ClusterUUID: "cluster-1",
		Namespace: "ns", Workload: "wl", WorkloadType: "deployment",
		ContainerName: "main", BucketDate: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
		ScheduleType: ScheduleTypeAllHours,
	}
	legacy := ComputeContainerDigest(key, rows)
	current := ComputeContainerDigestWeighted(key, metricSamplesFromRows(rows), nil)
	assert.Equal(t, legacy, current)
}

func TestMetricSampleSmallerThanMetricRow(t *testing.T) {
	const maxMetricSampleBytes = 128
	assert.Less(t, unsafe.Sizeof(metricSample{}), unsafe.Sizeof(MetricRow{}))
	assert.LessOrEqual(t, unsafe.Sizeof(metricSample{}), uintptr(maxMetricSampleBytes))
}

func TestOffHoursWeight0_NoSortOverhead(t *testing.T) {
	sched := weekdaySchedule()
	sched.OffHoursWeight = 0.0
	weightFn := BusinessHoursRowWeightFn(sched)
	off := time.Date(2026, 1, 10, 15, 0, 0, 0, time.UTC)
	row := MetricRow{IntervalStart: off}
	assert.Equal(t, 0.0, weightFn(row))
}

// --- CPU Usage CV tests ---

func TestComputeCPUUsageCVBP_EvenLoad(t *testing.T) {
	// 3 pods with identical CPU usage per hour → CV ≈ 0
	h := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	samples := []metricSample{
		{IntervalStart: h, Pod: "pod-0", CPUUsageMC: 100},
		{IntervalStart: h, Pod: "pod-1", CPUUsageMC: 100},
		{IntervalStart: h, Pod: "pod-2", CPUUsageMC: 100},
	}

	result := computeCPUUsageCVBP(samples)
	assert.NotNil(t, result)
	assert.Equal(t, int64(0), *result)
}

func TestComputeCPUUsageCVBP_AsymmetricLoad(t *testing.T) {
	// 3 pods: one hotspot (300mc), two idle (50mc) → CV > 0.30
	h := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	samples := []metricSample{
		{IntervalStart: h, Pod: "pod-0", CPUUsageMC: 300},
		{IntervalStart: h, Pod: "pod-1", CPUUsageMC: 50},
		{IntervalStart: h, Pod: "pod-2", CPUUsageMC: 50},
	}

	result := computeCPUUsageCVBP(samples)
	assert.NotNil(t, result)
	// mean = (300+50+50)/3 ≈ 133.3; stddev ≈ 117.85; CV ≈ 0.884 → 8839 bp
	assert.Greater(t, *result, int64(3000))
}

func TestComputeCPUUsageCVBP_NoPodIdentity(t *testing.T) {
	// All samples have Pod="" → returns nil
	h := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	samples := []metricSample{
		{IntervalStart: h, Pod: "", CPUUsageMC: 100},
		{IntervalStart: h, Pod: "", CPUUsageMC: 200},
	}

	result := computeCPUUsageCVBP(samples)
	assert.Nil(t, result)
}

func TestComputeCPUUsageCVBP_SinglePod(t *testing.T) {
	// Only 1 pod per hour → returns nil (need >= 2 for CV)
	h := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	samples := []metricSample{
		{IntervalStart: h, Pod: "pod-0", CPUUsageMC: 100},
		{IntervalStart: h.Add(time.Minute), Pod: "pod-0", CPUUsageMC: 150},
	}

	result := computeCPUUsageCVBP(samples)
	assert.Nil(t, result)
}

func TestComputeCPUUsageCVBP_MultipleHoursAveraged(t *testing.T) {
	// Two hours: first hour even (CV=0), second hour asymmetric.
	// Final result is average of per-hour CVs.
	h1 := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)
	h2 := time.Date(2026, 1, 15, 11, 0, 0, 0, time.UTC)
	samples := []metricSample{
		// Hour 1: even load → CV = 0
		{IntervalStart: h1, Pod: "pod-0", CPUUsageMC: 100},
		{IntervalStart: h1, Pod: "pod-1", CPUUsageMC: 100},
		// Hour 2: asymmetric → CV > 0
		{IntervalStart: h2, Pod: "pod-0", CPUUsageMC: 200},
		{IntervalStart: h2, Pod: "pod-1", CPUUsageMC: 50},
	}

	result := computeCPUUsageCVBP(samples)
	assert.NotNil(t, result)
	// Average of 0 and some positive CV → between 0 and the single-hour CV
	assert.Greater(t, *result, int64(0))
}

// TestComputeCPUUsageCVBP_PoolReuse verifies that the sync.Pool recycling
// does not leak state between consecutive calls with different data.
func TestComputeCPUUsageCVBP_PoolReuse(t *testing.T) {
	h1 := time.Date(2026, 1, 15, 10, 0, 0, 0, time.UTC)

	// Call 1: asymmetric load → non-nil result
	samples1 := []metricSample{
		{IntervalStart: h1, Pod: "pod-a", CPUUsageMC: 100},
		{IntervalStart: h1, Pod: "pod-b", CPUUsageMC: 900},
	}
	r1 := computeCPUUsageCVBP(samples1)
	assert.NotNil(t, r1)
	val1 := *r1

	// Call 2: completely different data — single pod → nil result
	samples2 := []metricSample{
		{IntervalStart: h1, Pod: "pod-x", CPUUsageMC: 500},
	}
	r2 := computeCPUUsageCVBP(samples2)
	assert.Nil(t, r2, "single pod should return nil — stale hourPods leaked if not")

	// Call 3: same input as call 1 — must produce the same result
	r3 := computeCPUUsageCVBP(samples1)
	assert.NotNil(t, r3)
	assert.Equal(t, val1, *r3, "result must be deterministic across pool reuse")

	// Call 4: no-pod data → nil, verifying podHourUsage was fully cleared
	samples4 := []metricSample{
		{IntervalStart: h1, Pod: "", CPUUsageMC: 999},
	}
	r4 := computeCPUUsageCVBP(samples4)
	assert.Nil(t, r4, "empty pod names should return nil — stale podHourUsage leaked if not")
}

// TestCVScratch_SpareInnerCapped verifies that spareInner is capped at
// maxCVSpareInner after pool Put, even when processing many hours of data.
func TestCVScratch_SpareInnerCapped(t *testing.T) {
	base := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)

	// Generate samples spanning 48 hours (well above the 32-entry cap)
	var samples []metricSample
	for hour := 0; hour < 48; hour++ {
		ts := base.Add(time.Duration(hour) * time.Hour)
		samples = append(samples,
			metricSample{IntervalStart: ts, Pod: "pod-a", CPUUsageMC: 100},
			metricSample{IntervalStart: ts, Pod: "pod-b", CPUUsageMC: 200},
		)
	}

	// Run once to populate and return to pool
	computeCPUUsageCVBP(samples)

	// Retrieve from pool and inspect
	scratch := cvScratchPool.Get().(*cvScratch)
	defer cvScratchPool.Put(scratch)

	assert.LessOrEqual(t, len(scratch.spareInner), maxCVSpareInner,
		"spareInner should be capped at %d, got %d", maxCVSpareInner, len(scratch.spareInner))
}

func benchCVBPSamples() []metricSample {
	var samples []metricSample
	base := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	for hour := 0; hour < 24; hour++ {
		t := base.Add(time.Duration(hour) * time.Hour)
		for pod := 0; pod < 10; pod++ {
			samples = append(samples, metricSample{
				IntervalStart: t,
				Pod:           fmt.Sprintf("pod-%d", pod),
				CPUUsageMC:    int64(100 + pod*10 + hour),
			})
		}
	}
	return samples
}

func BenchmarkComputeCPUUsageCVBP(b *testing.B) {
	samples := benchCVBPSamples()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = computeCPUUsageCVBP(samples)
	}
}

// TestComputeContainerDigest_RestartCountSum pins container restart accumulation
// on the production ingestion path (crash-loop quality gate): RestartCount must
// survive metricSampleFromRow and SUM across samples in ComputeContainerDigest.
func TestComputeContainerDigest_RestartCountSum(t *testing.T) {
	day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	rows := []MetricRow{
		{IntervalStart: day.Add(time.Hour), RestartCount: 2, OOMCount: 10},
		{IntervalStart: day.Add(2 * time.Hour), RestartCount: 3, OOMCount: 20},
	}
	// metricSampleFromRow must thread RestartCount: pre-fix it drops the field,
	// so the digest sum below would stay 0 for the wrong reason to be invisible.
	sample := metricSampleFromRow(rows[0])
	assert.Equal(t, int64(2), sample.RestartCount)
	key := DigestKey{
		OrgID: "org1", ClusterUUID: "cluster-1",
		Namespace: "ns", Workload: "wl", WorkloadType: "deployment",
		ContainerName: "main", BucketDate: day,
		ScheduleType: ScheduleTypeAllHours,
	}
	d := ComputeContainerDigest(key, rows)
	// SUM is 5: a MAX confusion would yield 3, a dropped-field sum would be 0.
	assert.Equal(t, int64(5), d.RestartCountSum)
	// OOM must keep its own lane: a restart/oom cross-wire would yield 5 here.
	assert.Equal(t, int64(30), d.OOMCountSum)
}

// TestGroupCSVRows_NightOnlyContainer_NoBHGroup (#761): a container whose
// every row falls outside the business-hours window produces NO BH group at
// all — the off_hours_weight=0 fast path drops weight-≤0 rows at grouping
// time. This is the normal producer shape behind a missing BH digest row:
// the sleep predicate must read it as unknown coverage, never zero-activity.
func TestGroupCSVRows_NightOnlyContainer_NoBHGroup(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC) // Tuesday
	night1 := day.Add(2 * time.Hour)                   // Tue 02:00 UTC = 21:00 NY (prev day), outside BH
	night2 := day.Add(23 * time.Hour)                  // Tue 23:00 UTC = 18:00 NY, outside BH
	rows := []MetricRow{
		{IntervalStart: night1, Namespace: "batch-jobs", WorkloadName: "night-cron", WorkloadType: "cronjob", ContainerName: "c1", CPUUsageMC: 1000},
		{IntervalStart: night2, Namespace: "batch-jobs", WorkloadName: "night-cron", WorkloadType: "cronjob", ContainerName: "c1", CPUUsageMC: 1000},
	}
	sched := weekdaySchedule()
	weightFn := BusinessHoursRowWeightFn(sched)
	bhGroups := GroupCSVRowsForStream(rows, "org1", "cluster-1", ScheduleTypeBusinessHours, weightFn)
	allGroups := GroupCSVRows(rows, "org1", "cluster-1")
	require.Len(t, allGroups, 1, "the all-hours stream always groups rows")
	assert.Empty(t, bhGroups,
		"a night-only container produces no BH group — the normal missing-BH-row shape (#761)")
}
