package api

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

func isQuotaRiskOrder(orderCol string) bool {
	return strings.HasPrefix(orderCol, "CASE risk_level")
}

func isQuotaUtilizationOrder(orderCol string) bool {
	return strings.HasPrefix(orderCol, "GREATEST(")
}

func isQuotaSavingsOrder(orderCol string) bool {
	// The savings expression is formatted SQL; match its semantics rather
	// than a single-line whitespace layout.
	normalized := strings.Join(strings.Fields(orderCol), " ")
	return strings.HasPrefix(normalized, "CASE WHEN")
}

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
	switch {
	case orderCol == "quota_name":
		return item.QuotaName
	case isQuotaSavingsOrder(orderCol):
		// The SQL selects this computed key with the same expression as the
		// ORDER BY. A stale/non-computable money value is not a known zero.
		if item.rawSavingsSortKey == nil {
			return nil
		}
		return *item.rawSavingsSortKey
	case orderCol == "estimated_savings_cents":
		if item.rawSavingsCents != nil {
			return *item.rawSavingsCents
		}
		return nil
	case isQuotaRiskOrder(orderCol):
		// The seek SQL binds this rank expression, so the cursor must carry the
		// integer rank. Explicit unknown is the only NULL rank; empty and
		// unexpected persisted values retain the historical rank 0.
		//
		// #1172: the rank must come from the *persisted* level. A projection
		// rewrites RiskLevel on the page, so reading it here bound a projected
		// rank against a persisted ORDER BY.
		return quotaRiskLevelSortValue(item.persistedRiskLevel())
	case isQuotaUtilizationOrder(orderCol):
		if item.rawMaxUtilBP == nil {
			return nil
		}
		return *item.rawMaxUtilBP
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

// quotaRiskLevelRank mirrors the known risk_level ranks in the ORDER BY CASE
// expression shared by /quota and /cluster-quota (high=3, medium=2, low=1,
// anything else=0). Explicit "unknown" is handled by
// quotaRiskLevelSortValue because it is a NULL rank, not rank zero.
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

func quotaRiskLevelSortValue(riskLevel string) interface{} {
	if riskLevel == "unknown" {
		return nil
	}
	return quotaRiskLevelRank(riskLevel)
}

func quotaCursorSortState(sortValue interface{}) string {
	if sortValue == nil {
		return "null"
	}
	return "known"
}

func quotaNextCursor(orderCol, orderHow string, last QuotaRecommendationListItem, sortValue interface{}) string {
	return EncodeQuotaCursor(QuotaCursor{
		ClusterUUID: last.ClusterUUID,
		Namespace:   last.Namespace,
		QuotaName:   last.QuotaName,
		SortValue:   model.PaginationSortValueJSON(sortValue),
		OrderBy:     orderCol,
		SortState:   quotaCursorSortState(sortValue),
		OrderHow:    orderHow,
		Mode:        "flat",
	})
}

func quotaGroupNextCursor(groupKey string) string {
	return EncodeQuotaCursor(QuotaCursor{
		GroupKey:  groupKey,
		SortState: "known",
		OrderHow:  "asc",
		Mode:      "grouped",
	})
}
