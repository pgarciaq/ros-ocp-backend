package api

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/sirupsen/logrus"
)

func getPVCRecommendationsGrouped(
	c echo.Context,
	ctx context.Context,
	pool *pgxpool.Pool,
	hlog *logrus.Entry,
	orgID, filterSQL string,
	args []any,
	argIdx, limit, offset int,
	groupByCluster bool,
	clusterFilter, termFilter string,
	responseFormat string,
	cursor PVCCursor,
	hasCursor bool,
) error {
	groupCol := "namespace"
	if groupByCluster {
		groupCol = "cluster_uuid::text"
	}

	countQuery := `SELECT COUNT(DISTINCT ` + groupCol + `) FROM pvc_recommendation_sets WHERE org_id = $1` + filterSQL
	var total int
	if err := pool.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		hlog.Errorf("PVC recommendation group count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to count PVC recommendation groups",
		})
	}

	innerQuery := `
		SELECT ` + groupCol + ` AS group_key,
			COUNT(*) AS row_count,
			COALESCE(SUM(estimated_savings_cents), 0) AS savings_cents,
			COALESCE(SUM(capacity_bytes), 0) AS capacity_bytes
		FROM pvc_recommendation_sets
		WHERE org_id = $1` + filterSQL + `
		GROUP BY ` + groupCol

	// #1090: the grouped-by-cluster view labels each group with the farm alias
	// and orders by it, so the grouping agrees with the flat list about what a
	// cluster is called. The group key stays the UUID — it is the drill-down and
	// filter value. Because two clusters may share an alias, the seek is
	// (label, key): the label is what the view orders by, the key breaks ties so
	// no group can be skipped or repeated across pages.
	groupedQuery := `SELECT group_key, group_key AS group_label, row_count, savings_cents, capacity_bytes
		FROM (` + innerQuery + `) g`
	if groupByCluster {
		groupedQuery = `SELECT g.group_key,
			` + model.ClusterAliasExpr("ca.cluster_alias", "g.group_key") + ` AS group_label,
			g.row_count, g.savings_cents, g.capacity_bytes
		FROM (` + innerQuery + `) g` + model.ClusterAliasJoin("$1", "g.group_key::uuid", "ca")
	}

	// The label is computed by the derived table above, so the seek filters on
	// it one level out — a SELECT-list alias is not addressable in WHERE.
	query := `SELECT group_key, group_label, row_count, savings_cents, capacity_bytes
		FROM (` + groupedQuery + `) pvc_groups`

	if hasCursor && cursor.GroupKey != "" {
		if groupByCluster {
			label := cursor.GroupLabel
			if label == "" {
				// Cursor issued before the label was carried: the UUID is the
				// label for a cluster without an alias, and the closest safe
				// position otherwise.
				label = cursor.GroupKey
			}
			clause, seekArgs := keysetSeekClause("group_label", listoptions.OrderAsc, "group_key", label, cursor.GroupKey)
			clause, seekArgs, argIdx = bindSeekClause(clause, seekArgs, argIdx)
			query += ` WHERE ` + clause
			args = append(args, seekArgs...)
		} else {
			query += ` WHERE group_key > $` + strconv.Itoa(argIdx)
			args = append(args, cursor.GroupKey)
			argIdx++
		}
	}

	if groupByCluster {
		query += ` ORDER BY group_label ASC, group_key ASC`
	} else {
		query += ` ORDER BY group_key ASC`
	}

	pageLimit := limit
	if pageLimit > 0 {
		pageLimit++
	}
	query += ` LIMIT $` + strconv.Itoa(argIdx)
	pageArgs := append(args, pageLimit)
	argIdx++

	if !hasCursor {
		query += ` OFFSET $` + strconv.Itoa(argIdx)
		pageArgs = append(pageArgs, offset)
	}

	rows, err := pool.Query(ctx, query, pageArgs...)
	if err != nil {
		hlog.Errorf("PVC recommendation group query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC recommendation groups",
		})
	}
	defer rows.Close()

	storedCurrency := fetchClusterCurrency(ctx, orgID, resolveClusterFilterUUID(ctx, pool, orgID, clusterFilter))
	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}

	var data []PVCRecommendationResponse
	for rows.Next() {
		var groupKey, groupLabel string
		var count int
		var savingsCents, capacityBytes int64
		if err := rows.Scan(&groupKey, &groupLabel, &count, &savingsCents, &capacityBytes); err != nil {
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to read PVC recommendation groups",
			})
		}
		item := PVCRecommendationResponse{
			Count:         count,
			CapacityBytes: capacityBytes,
		}
		if groupByCluster {
			item.ClusterUUID = groupKey
			item.ClusterAlias = groupLabel
		} else {
			item.Namespace = groupKey
		}
		if savingsCents > 0 {
			item.EstimatedMonthlySavings = money.FormatCentsToAmountPtr(&savingsCents, storedCurrency)
		}
		data = append(data, item)
	}

	for i := range data {
		convertAndPatchAmount(data[i].EstimatedMonthlySavings, rate, displayCurrency)
	}

	hasNext := false
	var nextCursor string
	if limit > 0 && len(data) > limit {
		hasNext = true
		last := data[limit-1]
		if groupByCluster {
			nextCursor = pvcGroupNextCursor(last.ClusterUUID, last.ClusterAlias)
		} else {
			nextCursor = pvcGroupNextCursor(last.Namespace, "")
		}
		data = data[:limit]
	}

	pvcTerms, pvcTermErr := engine.LoadTermConfigCached(ctx, pool, orgID, "pvc")
	if pvcTermErr != nil {
		pvcTerms = engine.DefaultTermsForPlugin("pvc")
	}

	resp := PVCRecommendationListResponse{}
	resp.Meta.Count = total
	resp.Meta.Limit = limit
	resp.Meta.Offset = offset
	resp.Meta.HasNext = hasNext
	resp.Meta.NextCursor = nextCursor
	resp.Meta.Currency = displayCurrency
	resp.Meta.MinDataDays = engine.MinDataDaysForTerm(pvcTerms, termFilter)
	resp.Links = buildLinks(c.Request(), total, limit, offset)
	applyKeysetNextLink(&resp.Links, c.Request(), limit, hasNext, nextCursor)
	resp.Data = data
	if resp.Data == nil {
		resp.Data = []PVCRecommendationResponse{}
	}

	if responseFormat == listoptions.ResponseFormatCSV {
		return streamCSV(c, csvFilename("pvc-recommendations"), func(ctx context.Context, w io.Writer) error {
			return generatePVCRecCSV(ctx, w, resp.Data)
		})
	}
	return c.JSON(http.StatusOK, resp)
}
