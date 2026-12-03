package api

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// nodeUtilEngineRec picks the recommendation block for the requested engine.
// The list SQL binds the request's resolved term and engine in every sort
// expression, so the cursor must read that same block (#1021).
func nodeUtilEngineRec(rec model.NodeUtilizationRec, term, engine string) *model.NodeUtilizationEngineRec {
	termRec, ok := rec.RecommendationTerms[model.NodeUtilTermAPIKey(term)]
	if !ok || termRec.RecommendationEngines == nil {
		return nil
	}
	if engine == "performance" {
		return termRec.RecommendationEngines.Performance
	}
	return termRec.RecommendationEngines.Cost
}

// nodeUtilSortValue returns the order key of a boundary row, read from the row
// the response displays. groupNodeUtilizationRows records that row's
// term/engine (nodeUtilPrimaryScore: term match +2, engine match +1, ties by
// term then engine) in PrimaryTerm/PrimaryEngine, and the list SQL computes
// every sort key from the same row. Reading a fixed term/engine pair instead
// stored NULL for a node whose displayed row did not match it — the page order
// then disagreed with the cursor, so page 2 re-served or skipped keys (#1105;
// this replaces #1021's exact-pair rule for the same reason).
func nodeUtilSortValue(rec model.NodeUtilizationRec, orderByKey string) interface{} {
	switch orderByKey {
	case "node":
		return rec.Node
	case "cluster_uuid":
		return rec.ClusterUUID
	case "cpu_util_p95":
		return rec.Metrics.CPUUtilP95
	case "mem_util_p95":
		return rec.Metrics.MemUtilP95
	case "pod_count":
		return rec.PodCount
	case "category":
		// The keys CTE sorts on COALESCE(category,'optimized') of the displayed
		// row, which is also what the response's classification carries.
		return rec.Classification.Category
	}
	// fleet_reduction and estimated_monthly_savings exist only inside the
	// nested term/engine blocks, so read the block the response displays.
	eng := nodeUtilEngineRec(rec, rec.PrimaryTerm, rec.PrimaryEngine)
	if eng == nil {
		return nil
	}
	if orderByKey == "fleet_reduction" {
		return eng.NodeCountReduction
	}
	// The SQL sorts on estimated_savings_cents (bigint), so the cursor must
	// store cents. The cursor is built before the display-currency
	// conversion, so Cents still carries the stored column value.
	if eng.EstimatedMonthlySavings == nil {
		return nil
	}
	return eng.EstimatedMonthlySavings.Cents
}
