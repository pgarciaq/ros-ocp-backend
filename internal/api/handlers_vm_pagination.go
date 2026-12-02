package api

import (
	"encoding/json"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// vmSortValue returns the value the keyset cursor stores for orderBy. The
// second result is false when orderBy is not an allowlisted sort key, so a
// missing case surfaces instead of silently paginating by vm_name.
func vmSortValue(rec model.VMRecommendation, orderBy string) (interface{}, bool) {
	switch orderBy {
	case "namespace":
		return rec.Namespace, true
	case "current_vcpu":
		return rec.CurrentVCPU, true
	case "current_memory_gib":
		return rec.CurrentMemoryGiB, true
	case "guest_os":
		return rec.GuestOS, true
	case "recommended_vcpu":
		return rec.RecommendedVCPU, true
	case "recommended_memory_gib":
		return rec.RecommendedMemoryGiB, true
	case "category":
		return rec.Category, true
	case "confidence":
		return rec.Confidence, true
	case "last_recommended_at":
		return rec.LastRecommendedAt, true
	case "cluster_alias":
		return rec.ClusterAlias, true
	case "estimated_monthly_savings", "savings", "savings_amount":
		// The keyset column is estimated_savings_cents (BIGINT), so the cursor
		// must carry integer cents. Returning dollars here made pgx narrow a
		// float64 (20.0 for 2000 cents) into the bigint bind, which shrank the
		// page boundary by two orders of magnitude (#1022).
		if rec.EstimatedSavingsCents != nil {
			return *rec.EstimatedSavingsCents, true
		}
		return nil, true
	case "vm_name", "":
		return rec.VMName, true
	default:
		return nil, false
	}
}

func vmNextCursor(orderBy string, last model.VMRecommendation) (string, bool) {
	sortValue, ok := vmSortValue(last, orderBy)
	if !ok {
		return "", false
	}
	return EncodeVMCursor(VMCursor{
		ClusterUUID: last.ClusterUUID.String(),
		VMName:      last.VMName,
		Namespace:   last.Namespace,
		Term:        last.Term,
		Engine:      last.Engine,
		SortValue:   vmCursorSortValueJSON(sortValue),
		OrderBy:     orderBy,
	}), true
}

// vmCursorSortValueJSON encodes the cursor's sort value. A nil value is written
// as an explicit JSON null instead of being omitted: the cursor has to say "the
// boundary row's sort value IS NULL" so that the seek takes the NULL-block arm
// (the columns sort NULLS LAST). Omitting it left HasSort false, the seek fell
// back to the tie-breaker alone, and page 2 re-served every non-NULL row whose
// tie was greater than the boundary's (#1022).
func vmCursorSortValueJSON(sortValue interface{}) json.RawMessage {
	if sortValue == nil {
		return json.RawMessage("null")
	}
	return model.PaginationSortValueJSON(sortValue)
}
