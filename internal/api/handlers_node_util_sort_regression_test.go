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

// #1021 (S01-01): the cursor's savings boundary must be the requested term's
// row, the same one the page SQL orders on:
// MAX(CASE WHEN f.term = $t AND f.engine = $e THEN f.estimated_savings_cents END).
func TestNodeUtilSortValue_UsesRequestedTerm(t *testing.T) {
	rec := nodeUtilSortRec()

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
			got := nodeUtilSortValue(rec, "estimated_monthly_savings", tc.term, tc.engine)
			cents, ok := got.(int64)
			if !ok {
				t.Fatalf("term=%s engine=%s produced %T(%v): the cursor must carry the requested term's int64 cents", tc.term, tc.engine, got, got)
			}
			assert.Equal(t, tc.want, cents,
				"term=%s engine=%s read the wrong term's savings: the cursor no longer matches the SQL sort key", tc.term, tc.engine)
		})
	}
}

// #1021 (S01-01, acceptance a): under filter[engine]=performance the Cost block
// is absent for every node. Reading Cost left the sort value nil, which the
// cursor encoded as an absent sv (HasSort=false) so the seek became the
// NULL-block predicate and page 2 was empty. The engine requested by the request
// must be the one read.
func TestNodeUtilSortValue_UsesRequestedEngine(t *testing.T) {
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
	// The performance-filtered shape: the engine filter narrows the grouped rows,
	// so only the performance block exists.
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
	}

	assert.Equal(t, perfCents, nodeUtilSortValue(both, "estimated_monthly_savings", "medium", "performance"),
		"engine=performance must read the performance block, not cost")
	assert.Equal(t, costCents, nodeUtilSortValue(both, "estimated_monthly_savings", "medium", "cost"),
		"engine=cost must read the cost block")

	got := nodeUtilSortValue(perfOnly, "estimated_monthly_savings", "medium", "performance")
	require.NotNil(t, got,
		"a performance-filtered node must still produce a sort value: a nil boundary makes the cursor omit sv, so the seek takes the NULL arm and page 2 is empty")
	assert.Equal(t, perfCents, got)
}

// #1021 (S01-01, acceptance c): the value must not depend on Go map iteration
// order. Pre-fix the loop over RecommendationTerms returned whichever term the
// runtime happened to iterate first.
func TestNodeUtilSortValue_IsMapOrderIndependent(t *testing.T) {
	rec := nodeUtilSortRec()

	first := nodeUtilSortValue(rec, "estimated_monthly_savings", "medium", "cost")
	require.NotNil(t, first)
	for i := 0; i < 200; i++ {
		if got := nodeUtilSortValue(rec, "estimated_monthly_savings", "medium", "cost"); got != first {
			t.Fatalf("iteration %d produced %v after %v: the cursor value follows map iteration order instead of the requested term/engine (#1021)", i, got, first)
		}
	}
}

// A node without a row for the requested term sorts NULL in the SQL CASE, so the
// cursor must encode nil — not another term's value, and not zero.
func TestNodeUtilSortValue_MissingTermIsNil(t *testing.T) {
	rec := nodeUtilSortRec()
	assert.Nil(t, nodeUtilSortValue(rec, "estimated_monthly_savings", "absent", "cost"))
	assert.Nil(t, nodeUtilSortValue(rec, "fleet_reduction", "absent", "cost"))
}

// fleet_reduction has the same map-range shape and the same SQL pair binding:
// MAX(CASE WHEN f.term = $t AND f.engine = $e THEN COALESCE(...) END).
func TestNodeUtilSortValue_FleetReductionUsesRequestedTermAndEngine(t *testing.T) {
	rec := nodeUtilSortRec()
	rec.RecommendationTerms["medium_term"].RecommendationEngines.Performance = &model.NodeUtilizationEngineRec{NodeCountReduction: 3}

	assert.Equal(t, 1, nodeUtilSortValue(rec, "fleet_reduction", "short", "cost"))
	assert.Equal(t, 2, nodeUtilSortValue(rec, "fleet_reduction", "medium", "cost"))
	assert.Equal(t, 3, nodeUtilSortValue(rec, "fleet_reduction", "medium", "performance"))
	assert.Equal(t, 4, nodeUtilSortValue(rec, "fleet_reduction", "long", "cost"))
}
