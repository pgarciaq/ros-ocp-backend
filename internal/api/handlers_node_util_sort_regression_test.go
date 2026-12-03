package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

// nodeUtilSortRec builds a grouped node record whose terms carry distinct
// savings, so a value read from the wrong term or engine is visible.
func nodeUtilSortRec() model.NodeUtilizationRec {
	amount := func(cents int64) *money.MoneyAmount {
		return money.FormatCentsToAmountPtr(&cents, "USD")
	}
	term := func(reduction int, cents int64) model.NodeUtilizationTermRec {
		return model.NodeUtilizationTermRec{
			RecommendationEngines: &model.NodeUtilizationEngines{
				Cost: &model.NodeUtilizationEngineRec{
					NodeCountReduction:      reduction,
					EstimatedMonthlySavings: amount(cents),
				},
			},
		}
	}
	return model.NodeUtilizationRec{
		ClusterUUID: "c1",
		Node:        "node-a",
		RecommendationTerms: map[string]model.NodeUtilizationTermRec{
			"short_term":  term(1, 1000),
			"medium_term": term(2, 3000),
			"long_term":   term(4, 5000),
		},
	}
}

// #1105: the cursor's boundary is the row the response displays, which
// groupNodeUtilizationRows names in PrimaryTerm/PrimaryEngine
// (nodeUtilPrimaryScore: term match +2, engine match +1). The page SQL computes
// its sort keys from that same row, so the cursor and the page order agree.
func TestNodeUtilSortValue_UsesDisplayedRow(t *testing.T) {
	cases := []struct {
		term   string
		engine string
		want   int64
	}{
		{"short", "cost", 1000},
		{"medium", "cost", 3000},
		{"long", "cost", 5000},
	}

	for _, tc := range cases {
		t.Run(tc.term+"/"+tc.engine, func(t *testing.T) {
			rec := nodeUtilSortRec()
			rec.PrimaryTerm, rec.PrimaryEngine = tc.term, tc.engine
			got := nodeUtilSortValue(rec, "estimated_monthly_savings")
			cents, ok := got.(int64)
			if !ok {
				t.Fatalf("displayed row=%s/%s produced %T(%v): the cursor must carry that row's int64 cents", tc.term, tc.engine, got, got)
			}
			assert.Equal(t, tc.want, cents,
				"displayed row=%s/%s read another row's savings: the cursor no longer matches the SQL sort key", tc.term, tc.engine)
		})
	}
}

// #1021 (S01-01, acceptance a): under filter[engine]=performance the Cost block
// is absent for every node. Reading Cost left the sort value nil, which the
// cursor encoded as an absent sv (HasSort=false) so the seek became the
// NULL-block predicate and page 2 was empty. The displayed engine must be the
// one read (#1105 keeps this guarantee on the displayed row).
func TestNodeUtilSortValue_UsesDisplayedEngine(t *testing.T) {
	perfCents := int64(4000)
	costCents := int64(3000)
	both := model.NodeUtilizationRec{
		ClusterUUID: "c1",
		Node:        "node-a",
		RecommendationTerms: map[string]model.NodeUtilizationTermRec{
			"medium_term": {
				RecommendationEngines: &model.NodeUtilizationEngines{
					Cost: &model.NodeUtilizationEngineRec{
						EstimatedMonthlySavings: money.FormatCentsToAmountPtr(&costCents, "USD"),
					},
					Performance: &model.NodeUtilizationEngineRec{
						EstimatedMonthlySavings: money.FormatCentsToAmountPtr(&perfCents, "USD"),
					},
				},
			},
		},
	}
	both.PrimaryTerm, both.PrimaryEngine = "medium", "performance"
	assert.Equal(t, perfCents, nodeUtilSortValue(both, "estimated_monthly_savings"),
		"a performance-displaying row must read the performance block, not cost")
	both.PrimaryEngine = "cost"
	assert.Equal(t, costCents, nodeUtilSortValue(both, "estimated_monthly_savings"),
		"a cost-displaying row must read the cost block")

	// The performance-filtered shape: the engine filter narrows the grouped rows,
	// so only the performance block exists and it is the displayed row.
	perfOnly := model.NodeUtilizationRec{
		ClusterUUID: "c1",
		Node:        "node-a",
		RecommendationTerms: map[string]model.NodeUtilizationTermRec{
			"medium_term": {
				RecommendationEngines: &model.NodeUtilizationEngines{
					Performance: &model.NodeUtilizationEngineRec{
						EstimatedMonthlySavings: money.FormatCentsToAmountPtr(&perfCents, "USD"),
					},
				},
			},
		},
		PrimaryTerm:   "medium",
		PrimaryEngine: "performance",
	}
	got := nodeUtilSortValue(perfOnly, "estimated_monthly_savings")
	require.NotNil(t, got,
		"a performance-filtered node must still produce a sort value: a nil boundary makes the cursor omit sv, so the seek takes the NULL arm and page 2 is empty")
	assert.Equal(t, perfCents, got)
}

// #1021 (S01-01, acceptance c): the value must not depend on Go map iteration
// order. Pre-fix the loop over RecommendationTerms returned whichever term the
// runtime happened to iterate first.
func TestNodeUtilSortValue_IsMapOrderIndependent(t *testing.T) {
	rec := nodeUtilSortRec()
	rec.PrimaryTerm, rec.PrimaryEngine = "medium", "cost"

	first := nodeUtilSortValue(rec, "estimated_monthly_savings")
	require.NotNil(t, first)
	for i := 0; i < 200; i++ {
		if got := nodeUtilSortValue(rec, "estimated_monthly_savings"); got != first {
			t.Fatalf("iteration %d produced %v after %v: the cursor value follows map iteration order instead of the displayed row (#1021)", i, got, first)
		}
	}
}

// #1105: a node with no row for the requested term/engine is served from a
// fallback row, so the cursor must carry THAT row's value. Returning nil here
// sent the seek down the NULL arm while the page ordered the node by the value
// it displays, which re-served or skipped it on the next page.
func TestNodeUtilSortValue_UsesDisplayedRowWhenRequestedPairIsAbsent(t *testing.T) {
	rec := model.NodeUtilizationRec{
		ClusterUUID: "c1",
		Node:        "node-a",
		Classification: model.NodeUtilizationClassification{
			Category: "idle",
		},
		RecommendationTerms: map[string]model.NodeUtilizationTermRec{
			"short_term": {
				RecommendationEngines: &model.NodeUtilizationEngines{
					Cost: &model.NodeUtilizationEngineRec{
						NodeCountReduction:      1,
						EstimatedMonthlySavings: money.FormatCentsToAmountPtr(ptrInt64(90000), "USD"),
					},
				},
			},
		},
		PrimaryTerm:   "short", // no medium/cost row exists; the response shows short/cost
		PrimaryEngine: "cost",
	}

	assert.Equal(t, int64(90000), nodeUtilSortValue(rec, "estimated_monthly_savings"),
		"the boundary must carry the savings of the row the response displays (#1105)")
	assert.Equal(t, 1, nodeUtilSortValue(rec, "fleet_reduction"),
		"the boundary must carry the fleet reduction of the row the response displays (#1105)")
	assert.Equal(t, "idle", nodeUtilSortValue(rec, "category"),
		"the boundary must carry the category the response displays (#1105)")
}

func ptrInt64(v int64) *int64 { return &v }

// fleet_reduction has the same shape as savings: it lives in the nested
// term/engine block of the row the response displays.
func TestNodeUtilSortValue_FleetReductionUsesDisplayedRow(t *testing.T) {
	cases := []struct {
		term   string
		engine string
		want   int
	}{
		{"short", "cost", 1},
		{"medium", "cost", 2},
		{"medium", "performance", 3},
		{"long", "cost", 4},
	}

	for _, tc := range cases {
		t.Run(tc.term+"/"+tc.engine, func(t *testing.T) {
			rec := nodeUtilSortRec()
			rec.RecommendationTerms["medium_term"].RecommendationEngines.Performance = &model.NodeUtilizationEngineRec{NodeCountReduction: 3}
			rec.PrimaryTerm, rec.PrimaryEngine = tc.term, tc.engine
			assert.Equal(t, tc.want, nodeUtilSortValue(rec, "fleet_reduction"))
		})
	}
}
