package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

// nodeGPUNodeSavingsRec builds a persisted-shaped node GPU row whose savings
// estimate is either a real amount ("0.00" included) or absent (nil).
func nodeGPUNodeSavingsRec(node, savings string) model.NodeGPURecommendation {
	rec := model.NodeGPURecommendation{
		ClusterUUID: "c-savings",
		NodeName:    node,
		GPUModel:    "NVIDIA H100",
		Term:        "short_term",
	}
	if savings != "" {
		rec.EstimatedMonthlySavings = &money.MoneyAmount{Value: savings, Units: "USD"}
	}
	return rec
}

// TestNodeGPUSavingsCursorKeepsAbsenceDistinctFromZero pins #1172
// (V21-LEG1-S01-03). Both list paths order an absent savings estimate NULLS
// LAST, but the cursor used to encode absence as 0.00 — the value of a real
// zero-saving row. A page whose last row had no estimate then resumed inside
// the valued rows: the persisted seek admitted the whole NULLS LAST block
// again (`(savings) IS NULL` is true for rows already served when the cursor
// is not a NULL), so a walk over a block of value-less rows repeated them.
func TestNodeGPUSavingsCursorKeepsAbsenceDistinctFromZero(t *testing.T) {
	const savingsKey = "estimated_monthly_savings"
	const orderCol = "t.estimated_savings_cents"

	missing := nodeGPUNodeSavingsRec("node-missing", "")
	zero := nodeGPUNodeSavingsRec("node-zero", "0.00")
	five := nodeGPUNodeSavingsRec("node-five", "5.00")

	// The encoder must keep the two apart: absence carries no value, a real
	// zero carries 0.
	assert.Nil(t, nodeGPUSortValue(missing, savingsKey),
		"a row without a savings estimate must not encode a sort value")
	assert.Equal(t, float64(0), nodeGPUSortValue(zero, savingsKey),
		"a real $0.00 estimate must still encode 0")
	assert.Equal(t, float64(5), nodeGPUSortValue(five, savingsKey))

	// The persisted seek is where the conflation duplicated rows: with no sort
	// value it continues inside the NULLS LAST block by tie key; with a value it
	// must not re-admit that block wholesale.
	for _, orderHow := range []string{listoptions.OrderDesc, listoptions.OrderAsc} {
		t.Run("persisted seek "+orderHow, func(t *testing.T) {
			cursor, err := DecodeNodeGPUCursor(nodeGPUNextCursor(missing, nodeGPUSortValue(missing, savingsKey), savingsKey))
			require.NoError(t, err)
			require.Empty(t, cursor.SortValue, "absence must not travel as a numeric cursor value")

			clause, args, _, seekErr := nodeGPUTimeslicingSeekSQL(orderCol, orderHow, cursor, true, 1)
			require.NoError(t, seekErr)
			assert.Contains(t, clause, "IS NULL AND",
				"a value-less boundary resumes by tie key inside the NULLS LAST block; got %q", clause)
			assert.NotContains(t, clause, "IS NOT DISTINCT FROM",
				"a value-less boundary must not seek against a numeric value; got %q", clause)
			assert.Len(t, args, 4,
				"only the tie key is bound for a value-less boundary; got %v", args)

			zeroCursor, err := DecodeNodeGPUCursor(nodeGPUNextCursor(zero, nodeGPUSortValue(zero, savingsKey), savingsKey))
			require.NoError(t, err)
			zeroClause, zeroArgs, _, seekErr := nodeGPUTimeslicingSeekSQL(orderCol, orderHow, zeroCursor, true, 1)
			require.NoError(t, seekErr)
			assert.Contains(t, zeroClause, "IS NOT DISTINCT FROM",
				"a real $0.00 boundary seeks on its value; got %q", zeroClause)
			assert.Len(t, zeroArgs, 6, "a valued boundary binds the value twice plus the tie key; got %v", zeroArgs)
		})
	}

	// The compute-at-read fallback resolves the cursor in Go; the same
	// distinction decides the block boundary there.
	t.Run("compute-at-read walk", func(t *testing.T) {
		recs := []model.NodeGPURecommendation{five, zero, missing, nodeGPUNodeSavingsRec("node-missing-2", "")}
		sortNodeGPURecsByComputedKey(recs, savingsKey, listoptions.OrderDesc)
		require.Len(t, recs, 4)

		var walked []string
		cursor := NodeGPUCursor{}
		hasCursor := false
		for page := 0; page < 10; page++ {
			paged, hasNext, next := paginateNodeGPURecs(recs, listoptions.ListOptions{
				Limit: 1, OrderBy: savingsKey, OrderHow: listoptions.OrderDesc,
			}, cursor, hasCursor)
			for _, rec := range paged {
				walked = append(walked, rec.NodeName)
			}
			if !hasNext {
				break
			}
			decoded, err := DecodeNodeGPUCursor(next)
			require.NoError(t, err)
			cursor, hasCursor = decoded, true
		}

		assert.Equal(t, []string{"node-five", "node-zero", "node-missing", "node-missing-2"}, walked,
			"a descending walk must serve the valued rows then each value-less row exactly once")
	})
}
