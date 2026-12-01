package api

import (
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
		if rec.EstimatedSavingsCents != nil {
			return float64(*rec.EstimatedSavingsCents) / 100.0, true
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
		SortValue:   model.PaginationSortValueJSON(sortValue),
		OrderBy:     orderBy,
	}), true
}
