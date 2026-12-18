package digest

import (
	"cmp"
	"math"
	"slices"
	"sync"
)

// Digest holds exact percentiles and aggregates for one in-memory sample series.
type Digest struct {
	P50   int64
	P60   int64
	P95   int64
	P98   int64
	P99   int64
	Max   int64
	Mean  int64
	Sum   int64
	Count int64
}

// ComputeDigest computes exact percentiles and aggregates from a sorted slice
// of int64 values. Uses slices.Sort() for O(n log n) exact computation.
// The input slice is sorted in place.
func ComputeDigest(values []int64) Digest {
	n := len(values)
	if n == 0 {
		return Digest{}
	}

	slices.Sort(values)

	var sum int64
	for _, v := range values {
		sum += v
	}

	return Digest{
		P50:   PercentileFromSorted(values, 0.50),
		P60:   PercentileFromSorted(values, 0.60),
		P95:   PercentileFromSorted(values, 0.95),
		P98:   PercentileFromSorted(values, 0.98),
		P99:   PercentileFromSorted(values, 0.99),
		Max:   values[n-1],
		Mean:  sum / int64(n),
		Sum:   sum,
		Count: int64(n),
	}
}

// percentileFromSorted returns the value at the given percentile from a
// pre-sorted slice using the nearest-lower-rank method: index = floor(pct * (n-1)).
func PercentileFromSorted(sorted []int64, pct float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	idx := int(pct * float64(n-1))
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

type weightedPair struct {
	v int64
	w int64 // weight scaled by weightScale (10000 = 1.0)
}

const weightScale int64 = 10000

const weightedCountingSortMaxSpan = 4096

const (
	maxWeightedPairsCap  = 512
	resetWeightedPairCap = 128
)

type weightedDigestScratch struct {
	pairs  []weightedPair
	counts []int
	sorted []weightedPair
}

var weightedDigestScratchPool = sync.Pool{
	New: func() any {
		return &weightedDigestScratch{
			pairs: make([]weightedPair, 0, 128),
		}
	},
}

func capWeightedPairs(pairs []weightedPair) []weightedPair {
	if cap(pairs) > maxWeightedPairsCap {
		return make([]weightedPair, 0, resetWeightedPairCap)
	}
	return pairs
}

// ComputeWeightedDigest computes percentiles using per-sample weights.
// Samples with weight <= 0 are excluded. Uniform retained weights of ANY
// scale produce exactly [ComputeDigest]'s result on the retained values:
// scaling every weight by a constant cannot move a percentile (#1017).
func ComputeWeightedDigest(values []int64, weights []float64) Digest {
	n := len(values)
	if n == 0 || len(weights) != n {
		return Digest{}
	}

	scratch := weightedDigestScratchPool.Get().(*weightedDigestScratch)
	pairs := scratch.pairs[:0]
	if cap(pairs) < n {
		pairs = make([]weightedPair, 0, n)
	}
	for i := range values {
		if weights[i] > 0 {
			scaledW := int64(math.Round(weights[i] * float64(weightScale)))
			if scaledW < 1 {
				// V21-LEG5-SVC-A-05-S26: a positive weight below half of
				// one fixed-point unit is still evidence. Dropping it made
				// an accepted off_hours_weight of 0.00001 yield an empty
				// digest while the all-hours stream reported the same
				// samples. Keeping one unit preserves #1017's uniform
				// parity at any scale and gives a sub-scale weight the
				// smallest representable influence instead of none.
				scaledW = 1
			}
			pairs = append(pairs, weightedPair{values[i], scaledW})
		}
	}
	pn := len(pairs)
	if pn == 0 {
		scratch.pairs = capWeightedPairs(pairs)
		weightedDigestScratchPool.Put(scratch)
		return Digest{}
	}

	sortWeightedPairs(scratch, pairs)

	var sum int64
	var weightedSum int64
	var totalWeight int64
	// Uniform retained weights are the unweighted digest, whatever their
	// absolute scale (#1017). Before this, only weights exactly equal to
	// 1.0 took the unweighted mean/percentile path; a uniformly off-hours
	// container-day (every weight = OffHoursWeight) routed to the weighted
	// nearest-rank and disagreed with the all-hours digest of the same
	// samples.
	uniform := true
	for _, p := range pairs {
		sum += p.v
		weightedSum += p.v * p.w
		totalWeight += p.w
		if p.w != pairs[0].w {
			uniform = false
		}
	}

	mean := int64(0)
	if totalWeight > 0 {
		if uniform {
			mean = sum / int64(pn)
		} else {
			mean = (weightedSum + totalWeight/2) / totalWeight
		}
	}

	var p50, p60, p95, p98, p99 int64
	if uniform {
		p50 = percentileFromWeightedPairs(pairs, 0.50)
		p60 = percentileFromWeightedPairs(pairs, 0.60)
		p95 = percentileFromWeightedPairs(pairs, 0.95)
		p98 = percentileFromWeightedPairs(pairs, 0.98)
		p99 = percentileFromWeightedPairs(pairs, 0.99)
	} else {
		p50, p60, p95, p98, p99 = weightedPercentilesFromPairs(pairs, totalWeight)
	}

	// #759 (V15-09): build the complete result BEFORE returning the scratch
	// buffer to the pool. The old code read pairs[pn-1].v for Max after the
	// Put — a concurrent owner of the pooled storage could refill it in
	// between, and the race detector flagged the append-vs-Max-read pair.
	// Constructing the Digest first makes a read-after-Put structurally
	// impossible for every field, present or future.
	digest := Digest{
		P50:   p50,
		P60:   p60,
		P95:   p95,
		P98:   p98,
		P99:   p99,
		Max:   pairs[pn-1].v,
		Mean:  mean,
		Sum:   sum,
		Count: int64(pn),
	}

	scratch.pairs = capWeightedPairs(pairs)
	weightedDigestScratchPool.Put(scratch)
	return digest
}

func sortWeightedPairs(scratch *weightedDigestScratch, pairs []weightedPair) {
	pn := len(pairs)
	if pn <= 1 {
		return
	}
	minV, maxV := pairs[0].v, pairs[0].v
	for _, p := range pairs[1:] {
		if p.v < minV {
			minV = p.v
		}
		if p.v > maxV {
			maxV = p.v
		}
	}
	span := int(maxV - minV + 1)
	if span > weightedCountingSortMaxSpan {
		slices.SortFunc(pairs, func(a, b weightedPair) int {
			return cmp.Compare(a.v, b.v)
		})
		return
	}

	counts := scratch.counts
	if cap(counts) < span {
		counts = make([]int, span)
	} else {
		counts = counts[:span]
		clear(counts)
	}
	for _, p := range pairs {
		counts[p.v-minV]++
	}
	pos := 0
	for i := range counts {
		c := counts[i]
		counts[i] = pos
		pos += c
	}

	sorted := scratch.sorted
	if cap(sorted) < pn {
		sorted = make([]weightedPair, pn)
	} else {
		sorted = sorted[:pn]
	}
	for _, p := range pairs {
		idx := counts[p.v-minV]
		sorted[idx] = p
		counts[p.v-minV]++
	}
	copy(pairs, sorted)

	scratch.counts = counts
	scratch.sorted = sorted
}

func percentileFromWeightedPairs(pairs []weightedPair, pct float64) int64 {
	n := len(pairs)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return pairs[0].v
	}
	rank := int(pct * float64(n-1))
	if rank >= n {
		rank = n - 1
	}
	return pairs[rank].v
}

// weightedPercentilesFromPairs selects, for each percentile, the sample
// that owns the target position in the weighted cumulative distribution —
// on the same inclusive index scale as PercentileFromSorted (#1017).
//
// Sample i owns the index interval [before_i, after_i), where cumulative
// weight is normalized so the whole distribution spans n index units:
// uniform weights of any scale place sample i at [i, i+1). The percentile
// owns pct*(n-1), the position the unweighted path floors. The old target
// (pct*totalWeight, inclusive nearest-rank) landed one sample higher for
// uniform non-1.0 weights, so a business-hours digest disagreed with the
// all-hours digest of identical samples.
func weightedPercentilesFromPairs(pairs []weightedPair, totalWeight int64) (p50, p60, p95, p98, p99 int64) {
	if totalWeight <= 0 {
		return 0, 0, 0, 0, 0
	}
	n := len(pairs)
	if n == 1 {
		v := pairs[0].v
		return v, v, v, v, v
	}

	targets := [5]float64{
		weightedIndexTarget(totalWeight, n, 0.50),
		weightedIndexTarget(totalWeight, n, 0.60),
		weightedIndexTarget(totalWeight, n, 0.95),
		weightedIndexTarget(totalWeight, n, 0.98),
		weightedIndexTarget(totalWeight, n, 0.99),
	}
	results := [5]int64{}
	last := pairs[n-1].v
	next := 0
	cum := int64(0)
	for i := range pairs {
		cum += pairs[i].w
		for next < 5 && float64(cum) > targets[next] {
			results[next] = pairs[i].v
			next++
		}
	}
	for next < 5 {
		results[next] = last
		next++
	}
	return results[0], results[1], results[2], results[3], results[4]
}

// weightedIndexTarget converts the unweighted index position pct*(n-1)
// into cumulative-weight units: the distribution's weights are read as
// totalWeight/n per index unit, so adjacent uniform-weight samples sit one
// index unit apart.
func weightedIndexTarget(totalWeight int64, n int, pct float64) float64 {
	return pct * float64(n-1) * float64(totalWeight) / float64(n)
}

// WeightedPercentileFromSorted returns the weighted percentile of a
// pre-sorted slice using the same inclusive index convention as
// PercentileFromSorted: uniform weights of any scale reproduce it exactly,
// and scaling every weight by a constant cannot move the result (#1017).
func WeightedPercentileFromSorted(sorted []int64, weights []float64, pct float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	// PercentileFromSorted clamps these edges to the first/last value; do
	// the same so accumulated float weights cannot drift a pct=1 target
	// below the final sample's cumulative weight.
	if pct <= 0 {
		return sorted[0]
	}
	if pct >= 1 {
		return sorted[n-1]
	}
	var total float64
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return 0
	}
	target := pct * float64(n-1) * total / float64(n)
	cum := 0.0
	for i, w := range weights {
		cum += w
		if cum > target {
			return sorted[i]
		}
	}
	return sorted[n-1]
}
