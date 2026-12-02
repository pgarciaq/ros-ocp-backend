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

// nodeUtilSortValue returns the order key of a boundary row. term and engine
// are the pair the list SQL binds (`MAX(CASE WHEN f.term = $t AND f.engine = $e
// THEN ... END)`), never an arbitrary term: ranging RecommendationTerms (a Go
// map, random order) stored one term's or engine's value while the page was
// ordered by another, so page 2 skipped rows and, under filter[engine], was
// empty because the Cost block was nil (#1021).
func nodeUtilSortValue(rec model.NodeUtilizationRec, orderByKey, term, engine string) interface{} {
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
	case "fleet_reduction":
		eng := nodeUtilEngineRec(rec, term, engine)
		if eng == nil {
			// The SQL's COALESCE sits inside the CASE, so a node with no row
			// for this term/engine sorts as NULL, not zero.
			return nil
		}
		return eng.NodeCountReduction
	case "category":
		// The keys CTE sorts on COALESCE(category,'optimized') of the row the
		// request's term/engine binds; the top-level value is taken from that
		// same primary row (nodeUtilPrimaryScore), so it is the sort value.
		// Without a primary row the SQL value is NULL, not the fallback row's.
		if nodeUtilEngineRec(rec, term, engine) == nil {
			return nil
		}
		return rec.Classification.Category
	default:
		// SQL sorts on estimated_savings_cents (bigint), so the cursor must
		// store cents. The cursor is built before the display-currency
		// conversion, so Cents still carries the stored column value.
		eng := nodeUtilEngineRec(rec, term, engine)
		if eng == nil || eng.EstimatedMonthlySavings == nil {
			return nil
		}
		return eng.EstimatedMonthlySavings.Cents
	}
}
