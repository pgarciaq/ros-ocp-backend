package digest

import (
	"sync"
	"testing"
)

// #759 (V15-09): ComputeWeightedDigest must not read pooled storage after
// returning it to the sync.Pool. The baseline read pairs[pn-1].v for Max
// AFTER weightedDigestScratchPool.Put — a concurrent owner could refill that
// backing array in between. Two instruments, honestly labeled:
//   - Tier 1 (baseline RED): the race detector flags the write-vs-read pair
//     (append loop vs the Max read) under concurrent callers. This is the
//     audit's own proof instrument. Note make test-short omits -race, so the
//     detector only runs under make test / explicit -race invocations.
//   - Tier 2 (guard): each goroutine uses its OWN distinct constant, so a
//     value stolen from another group's pooled storage reads as that group's
//     constant and is caught (same-value collisions would mask theft —
//     distinct values are deliberate). Deterministic post-fix; NOT sufficient
//     alone as baseline RED (the audit observed no numeric mismatch in ten
//     non-race runs) — the detector is.
func TestComputeWeightedDigest_ConcurrentConstantInputsPreserveInvariants(t *testing.T) {
	const (
		goroutines = 16
		iterations = 250
	)

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			// Distinct per-goroutine constant: a cross-group steal is
			// observable as the wrong value. Small independently-owned
			// slices keep the pool cycling fast, maximizing Get/Put overlap.
			sampleVal := int64(100 + g*37)
			values := make([]int64, 8)
			weights := make([]float64, 8)
			// Odd goroutines use uniform non-1.0 weights to exercise the
			// weightedPercentilesFromPairs branch as well.
			w := 1.0
			if g%2 == 1 {
				w = 2.0
			}
			for i := range values {
				values[i] = sampleVal
				weights[i] = w
			}
			for it := 0; it < iterations; it++ {
				d := ComputeWeightedDigest(values, weights)
				if d.Max != sampleVal {
					t.Errorf("goroutine %d iter %d: Max=%d want %d — read another group's pooled storage after Put (#759)", g, it, d.Max, sampleVal)
				}
				if d.P95 != sampleVal {
					t.Errorf("goroutine %d iter %d: P95=%d want %d — percentile corrupted by pooled-storage reuse (#759)", g, it, d.P95, sampleVal)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestComputeDigest_KnownValues(t *testing.T) {
	d := ComputeDigest([]int64{100, 200, 300})
	if d.Count != 3 {
		t.Fatalf("Count=%d want 3", d.Count)
	}
	if d.Max != 300 {
		t.Fatalf("Max=%d want 300", d.Max)
	}
	if d.P50 != 200 {
		t.Fatalf("P50=%d want 200 (nearest-lower-rank)", d.P50)
	}
}

func TestComputeDigest_Empty(t *testing.T) {
	if d := ComputeDigest(nil); d != (Digest{}) {
		t.Fatalf("empty: %+v", d)
	}
}

func TestWeightedDigestScratch_PairsCapped(t *testing.T) {
	n := 1000
	values := make([]int64, n)
	weights := make([]float64, n)
	for i := range values {
		values[i] = int64(i + 1)
		weights[i] = 1.0
	}

	d := ComputeWeightedDigest(values, weights)
	if d.Count <= 0 {
		t.Fatalf("expected Count > 0, got %d", d.Count)
	}

	scratch := weightedDigestScratchPool.Get().(*weightedDigestScratch)
	defer weightedDigestScratchPool.Put(scratch)

	if cap(scratch.pairs) > maxWeightedPairsCap {
		t.Fatalf("pairs cap should be <= %d after reset, got %d", maxWeightedPairsCap, cap(scratch.pairs))
	}
}

func TestComputeWeightedDigest_AllOnesMatchesUnweighted(t *testing.T) {
	values := []int64{10, 20, 30, 40, 50}
	weights := []float64{1, 1, 1, 1, 1}
	got := ComputeWeightedDigest(append([]int64(nil), values...), weights)
	want := ComputeDigest(append([]int64(nil), values...))
	if got != want {
		t.Fatalf("weighted all-ones %+v != unweighted %+v", got, want)
	}
}

// TestComputeWeightedDigest_UniformScaleInvariance pins #1017: a uniform
// weight is a schedule scale, not evidence. Scaling every sample's weight
// by a constant must not move any percentile, so an all-off-hours
// container-day (every weight = OffHoursWeight) must produce the same
// digest as the all-hours stream on identical samples. Distinct values
// per index and several n keep an off-by-one index from hiding behind
// ties; n=1 and n=2 cover the rank edges.
func TestComputeWeightedDigest_UniformScaleInvariance(t *testing.T) {
	ns := []int{1, 2, 3, 5, 10, 11, 96}
	ws := []float64{0.1, 0.2, 0.5, 0.75, 1.0, 2.5}
	for _, n := range ns {
		values := make([]int64, n)
		for i := range values {
			values[i] = int64(i*37 + 3)
		}
		want := ComputeDigest(append([]int64(nil), values...))
		for _, w := range ws {
			weights := make([]float64, n)
			for i := range weights {
				weights[i] = w
			}
			got := ComputeWeightedDigest(append([]int64(nil), values...), weights)
			if got != want {
				t.Fatalf("n=%d uniform w=%v: weighted %+v != unweighted %+v", n, w, got, want)
			}
		}
	}
}

// TestComputeWeightedDigest_SubScaleUniformWeightKept pins
// V21-LEG5-SVC-A-05-S26: a positive weight small enough that
// weight*weightScale rounds to 0 is still evidence. Before the fix the
// scaled weight was dropped, so an accepted off_hours_weight of 0.00001
// over a fully observed day produced an empty digest (P95=0, Count=0)
// while the all-hours stream reported P95 and Count for the same samples.
// Uniformity is the fixture's point: every sample carries the same
// weight, so the digest must equal the unweighted one at any scale
// (#1017), including scales below one fixed-point unit.
func TestComputeWeightedDigest_SubScaleUniformWeightKept(t *testing.T) {
	ns := []int{1, 2, 21}
	// 0.00001 is the smallest weight the settings API accepts;
	// 0.00004 and 0.000049999 sit either side of the 0.5-unit rounding
	// boundary at weightScale=10000.
	ws := []float64{0.00001, 0.00004, 0.000049999, 0.00005}
	for _, n := range ns {
		values := make([]int64, n)
		for i := range values {
			values[i] = int64(i*17 + 5)
		}
		want := ComputeDigest(append([]int64(nil), values...))
		for _, w := range ws {
			weights := make([]float64, n)
			for i := range weights {
				weights[i] = w
			}
			got := ComputeWeightedDigest(append([]int64(nil), values...), weights)
			if got != want {
				t.Fatalf("n=%d uniform w=%v: weighted %+v != unweighted %+v (sub-scale weight dropped)",
					n, w, got, want)
			}
		}
	}
}

// TestComputeWeightedDigest_SubScaleWeightInMixedSetKept pins the mixed
// half of V21-LEG5-SVC-A-05-S26: a sub-scale weight keeps one unit of
// influence instead of vanishing, so its sample's value reaches the
// digest (Count and Max) rather than being silently deleted.
func TestComputeWeightedDigest_SubScaleWeightInMixedSetKept(t *testing.T) {
	values := []int64{10, 20, 30, 900}
	weights := []float64{1, 1, 1, 0.00001}
	got := ComputeWeightedDigest(append([]int64(nil), values...), weights)
	if got.Count != 4 {
		t.Fatalf("Count=%d, want 4: the sub-scale weight's sample was dropped", got.Count)
	}
	if got.Max != 900 {
		t.Fatalf("Max=%d, want 900: the sub-scale weight's sample never reached the digest", got.Max)
	}
}

// TestComputeWeightedDigest_ScaleInvariance pins the other half of #1017
// for non-uniform weights: multiplying every weight by a constant is the
// same evidence re-expressed, so the digest must not change.
func TestComputeWeightedDigest_ScaleInvariance(t *testing.T) {
	values := []int64{3, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610}
	weights := []float64{1, 1, 1, 0.2, 0.2, 0.2, 1, 0.5, 0.5, 1, 0.2}
	base := ComputeWeightedDigest(append([]int64(nil), values...), weights)
	for _, scale := range []float64{2, 0.5, 10} {
		scaled := make([]float64, len(weights))
		for i, w := range weights {
			scaled[i] = w * scale
		}
		got := ComputeWeightedDigest(append([]int64(nil), values...), scaled)
		if got != base {
			t.Fatalf("scale %v: %+v != base %+v", scale, got, base)
		}
	}
}

// TestWeightedPercentileFromSorted_UniformMatchesUnweighted pins the same
// index convention on the exported helper (the CSV activity path).
func TestWeightedPercentileFromSorted_UniformMatchesUnweighted(t *testing.T) {
	values := []int64{5, 11, 17, 23, 29, 31, 47, 53, 59, 67}
	for _, pct := range []float64{0, 0.5, 0.6, 0.9, 0.95, 0.98, 0.99, 1} {
		want := PercentileFromSorted(values, pct)
		for _, w := range []float64{0.1, 0.5, 1, 2.5} {
			weights := make([]float64, len(values))
			for i := range weights {
				weights[i] = w
			}
			if got := WeightedPercentileFromSorted(values, weights, pct); got != want {
				t.Fatalf("pct=%v uniform w=%v: got %d want %d", pct, w, got, want)
			}
		}
	}
}
