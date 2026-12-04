package api

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

func gpuRec(node string, savings *float64, term string) model.NodeGPURecommendation {
	rec := model.NodeGPURecommendation{NodeName: node, ClusterUUID: "cluster-a", GPUModel: "NVIDIA T4", Term: term}
	if savings != nil {
		rec.EstimatedMonthlySavings = &money.MoneyAmount{Value: money.FormatUSDToAmount(*savings, "USD").Value, Units: "USD"}
	}
	return rec
}

func gpuRecNames(recs []model.NodeGPURecommendation) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.NodeName+"/"+r.Term)
	}
	return out
}

// The computed fallback sort mirrors the persisted table's SQL: numeric order on
// the served value, NULLS LAST in both directions, and the ascending
// (cluster, node, gpu_model, term) tiebreak the GPU cursor expects.
func TestSortNodeGPURecsByComputedKey_SavingsOrderMatchesPersistedSQL(t *testing.T) {
	low, high := 12.5, 900.0
	recs := []model.NodeGPURecommendation{
		gpuRec("alpha", &low, "short"),
		gpuRec("zulu", &high, "short"),
		gpuRec("nosavings", nil, "short"),
		gpuRec("bravo", &low, "medium"),
	}

	desc := append([]model.NodeGPURecommendation(nil), recs...)
	sortNodeGPURecsByComputedKey(desc, "estimated_monthly_savings", listoptions.OrderDesc)
	assert.Equal(t, []string{"zulu/short", "alpha/short", "bravo/medium", "nosavings/short"},
		gpuRecNames(desc),
		"savings desc: highest first, ties by node, and a row without savings last (NULLS LAST)")

	asc := append([]model.NodeGPURecommendation(nil), recs...)
	sortNodeGPURecsByComputedKey(asc, "estimated_monthly_savings", listoptions.OrderAsc)
	assert.Equal(t, []string{"alpha/short", "bravo/medium", "zulu/short", "nosavings/short"},
		gpuRecNames(asc),
		"savings asc: lowest first, ties by node, and a row without savings last (NULLS LAST)")

	byReplicas := []model.NodeGPURecommendation{
		{NodeName: "one", ClusterUUID: "c", GPUModel: "m", Term: "short", RecommendedReplicas: 1},
		{NodeName: "two", ClusterUUID: "c", GPUModel: "m", Term: "short", RecommendedReplicas: 8},
	}
	sortNodeGPURecsByComputedKey(byReplicas, "recommended_replicas", listoptions.OrderDesc)
	assert.Equal(t, "two", byReplicas[0].NodeName, "recommended_replicas desc orders on the replica count")
}

// A cursor's sort value must survive the round trip as a number. The GPU savings
// sort encodes a float64 and the replica count an integer; treating those as
// uncomparable collapsed the seek to its tie-break (#1111).
func TestCompareSortValues_NumericKinds(t *testing.T) {
	assert.Equal(t, 1, compareSortValues(900.0, 12.5))
	assert.Equal(t, -1, compareSortValues(float64(12.5), float64(900)))
	assert.Equal(t, 0, compareSortValues(float64(7), float32(7)))
	assert.Equal(t, 1, compareSortValues(int32(8), int64(1)))
	assert.Equal(t, -1, compareSortValues(1, 2.5))
	assert.Equal(t, 0, compareSortValues(900.0, "not a number"),
		"a non-numeric counterpart stays incomparable rather than ordering an empty list")
}
