package api

import (
	"fmt"
	"strconv"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// persistedRiskLevel is the risk level the list's SQL ordered on. An item read
// from the database carries it in rawRiskLevel, because a projection may have
// rewritten RiskLevel since; an item built in memory has no persisted row, so
// its RiskLevel is the value the ordering would have used.
func (item QuotaRecommendationListItem) persistedRiskLevel() string {
	if item.rawRiskLevel != "" {
		return item.rawRiskLevel
	}
	return item.RiskLevel
}

func quotaSortValue(item QuotaRecommendationListItem, orderCol string) interface{} {
	switch orderCol {
	case "quota_name":
		return item.QuotaName
	case "estimated_savings_cents":
		if item.rawSavingsCents != nil {
			return *item.rawSavingsCents
		}
		return nil
	case `CASE risk_level WHEN 'high' THEN 3 WHEN 'medium' THEN 2 WHEN 'low' THEN 1 ELSE 0 END`:
		// The seek SQL binds this rank expression, so the cursor must carry the
		// integer rank. Encoding item.RiskLevel put the label ("high") against
		// an integer CASE expression, which pgx could not bind: following
		// links.next answered 503 instead of serving page 2 (#1023). The
		// response keeps the string; only the cursor changes.
		//
		// #1172: the rank must come from the *persisted* level. A projection
		// rewrites RiskLevel on the page, so reading it here bound a projected
		// rank against a persisted ORDER BY — a boundary row lowered from high
		// to low emitted rank 1, and the descending seek then skipped the
		// persisted-medium row the client had not seen.
		return quotaRiskLevelRank(item.persistedRiskLevel())
	case `GREATEST(COALESCE(cpu_request_utilization_bp,0), COALESCE(cpu_limit_utilization_bp,0), COALESCE(memory_request_utilization_bp,0), COALESCE(memory_limit_utilization_bp,0), COALESCE(utilization_storage_request_bp,0), COALESCE(utilization_pods_bp,0))`:
		return item.rawMaxUtilBP
	default:
		return item.Namespace
	}
}

func quotaSeekSQL(orderCol, orderHow string, cursor QuotaCursor, hasSort bool, argIdx int) (string, []interface{}, int, error) {
	tie := "(cluster_uuid, namespace, quota_name)"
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
			cursor.ClusterUUID, cursor.Namespace, cursor.QuotaName)
		clause, args, argIdx = bindSeekClause(clause, args, argIdx)
		return clause, args, argIdx, nil
	}
	clause := tie + " > ($" + strconv.Itoa(argIdx) + ", $" + strconv.Itoa(argIdx+1) + ", $" + strconv.Itoa(argIdx+2) + ")"
	args := []interface{}{cursor.ClusterUUID, cursor.Namespace, cursor.QuotaName}
	return clause, args, argIdx + 3, nil
}

func quotaGroupSeekSQL(groupCol string, cursor QuotaCursor, argIdx int) (string, []interface{}, int) {
	if cursor.GroupKey != "" {
		clause := groupCol + " > $" + strconv.Itoa(argIdx)
		return clause, []interface{}{cursor.GroupKey}, argIdx + 1
	}
	return "", nil, argIdx
}

func quotaOrderNulls(orderCol, orderDir string) string {
	if orderDir == listoptions.OrderDesc {
		return orderCol + " DESC NULLS LAST"
	}
	return orderCol + " ASC NULLS LAST"
}

// quotaRiskLevelRank mirrors the risk_level rank in the ORDER BY CASE
// expression shared by /quota and /cluster-quota (high=3, medium=2, low=1,
// anything else=0). Cursors encode this integer, never the label, because the
// seek compares it against the integer rank (#1023).
func quotaRiskLevelRank(riskLevel string) int {
	switch riskLevel {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func quotaNextCursor(orderCol string, last QuotaRecommendationListItem, sortValue interface{}) string {
	return EncodeQuotaCursor(QuotaCursor{
		ClusterUUID: last.ClusterUUID,
		Namespace:   last.Namespace,
		QuotaName:   last.QuotaName,
		SortValue:   model.PaginationSortValueJSON(sortValue),
		OrderBy:     orderCol,
	})
}

func quotaGroupNextCursor(groupKey string) string {
	return EncodeQuotaCursor(QuotaCursor{GroupKey: groupKey})
}
