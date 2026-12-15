package api

import (
	"fmt"
	"strconv"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// persistedRiskLevel mirrors the /quota helper: the rank the cluster-quota SQL
// ordered on, before any projection rewrote RiskLevel (#1172).
func (item ClusterQuotaRecommendationListItem) persistedRiskLevel() string {
	if item.rawRiskLevel != "" {
		return item.rawRiskLevel
	}
	return item.RiskLevel
}

func clusterQuotaSortValue(item ClusterQuotaRecommendationListItem, orderCol string) interface{} {
	switch orderCol {
	case "estimated_savings_cents":
		if item.rawSavingsCents != nil {
			return *item.rawSavingsCents
		}
		return nil
	case `CASE risk_level WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END`:
		// Same rank mapping as /quota: the cursor must round-trip the integer
		// the seek SQL compares, not the risk_level label (#1023) — and, since
		// #1172, not a projected label either.
		return quotaRiskLevelRank(item.persistedRiskLevel())
	case `GREATEST(COALESCE(utilization_cpu_request_percent,0), COALESCE(utilization_memory_request_percent,0), COALESCE(utilization_storage_request_percent,0), COALESCE(utilization_pods_percent,0))`:
		return item.rawMaxUtilPercent
	default:
		return item.ClusterQuotaName
	}
}

func clusterQuotaSeekSQL(orderCol, orderHow string, cursor ClusterQuotaCursor, hasSort bool, argIdx int) (string, []interface{}, int, error) {
	tie := "(cluster_uuid, cluster_quota_name)"
	if hasSort {
		var sortVal interface{}
		if len(cursor.SortValue) > 0 {
			var err error
			sortVal, err = decodeCursorSortValue(cursor.SortValue)
			if err != nil {
				return "", nil, argIdx, fmt.Errorf("invalid after parameter: %w", err)
			}
		}
		clause, args := keysetSeekClause(orderCol, orderHow, tie, sortVal,
			cursor.ClusterUUID, cursor.ClusterQuotaName)
		clause, args, argIdx = bindSeekClause(clause, args, argIdx)
		return clause, args, argIdx, nil
	}
	clause := tie + " > ($" + strconv.Itoa(argIdx) + ", $" + strconv.Itoa(argIdx+1) + ")"
	args := []interface{}{cursor.ClusterUUID, cursor.ClusterQuotaName}
	return clause, args, argIdx + 2, nil
}

func clusterQuotaOrderNulls(orderCol, orderDir string) string {
	if orderDir == listoptions.OrderDesc {
		return orderCol + " DESC NULLS LAST"
	}
	return orderCol + " ASC NULLS LAST"
}

func clusterQuotaNextCursor(orderCol string, last ClusterQuotaRecommendationListItem, sortValue interface{}) string {
	return EncodeClusterQuotaCursor(ClusterQuotaCursor{
		ClusterUUID:      last.ClusterUUID,
		ClusterQuotaName: last.ClusterQuotaName,
		SortValue:        model.PaginationSortValueJSON(sortValue),
		OrderBy:          orderCol,
	})
}

func clusterQuotaGroupNextCursor(groupKey string) string {
	return EncodeClusterQuotaCursor(ClusterQuotaCursor{GroupKey: groupKey})
}
