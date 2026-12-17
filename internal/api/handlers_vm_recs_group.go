package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

type vmGroupedRow struct {
	ClusterUUID string `json:"cluster_uuid,omitempty"`
	// ClusterAlias is the farm label for ClusterUUID in grouped-by-cluster
	// mode, so one page labels a cluster the same way the flat list does
	// (#1003). Empty when grouping by namespace.
	ClusterAlias            string             `json:"cluster_alias,omitempty"`
	Namespace               string             `json:"namespace,omitempty"`
	Count                   int                `json:"count"`
	EstimatedMonthlySavings *money.MoneyAmount `json:"estimated_monthly_savings,omitempty"`
}

type vmGroupedResponse struct {
	Meta  Metadata       `json:"meta"`
	Links Links          `json:"links"`
	Data  []vmGroupedRow `json:"data"`
}

func parseVMListGroupBy(c echo.Context) (field string, err error) {
	if err := queryparams.ValidateGroupBy(c, "cluster", "project", "namespace"); err != nil {
		return "", err
	}
	groupByCluster := queryparams.GroupByField(c, "cluster")
	groupByNamespace := queryparams.GroupByField(c, "project") || queryparams.GroupByField(c, "namespace")

	if groupByCluster && groupByNamespace {
		return "", fmt.Errorf("group_by[cluster] and group_by[project] cannot be used together")
	}
	if groupByCluster {
		return "cluster", nil
	}
	if groupByNamespace {
		return "namespace", nil
	}
	return "", nil
}

func getVMRecsGrouped(
	c echo.Context,
	ctx context.Context,
	pool *pgxpool.Pool,
	hlog *logrus.Entry,
	orgID string,
	allowedClusters []string,
	projectScope []string,
	limit, offset int,
	groupByField, format string,
) error {
	var groupCol string
	switch groupByField {
	case "cluster":
		groupCol = "v.cluster_uuid::text"
	case "namespace":
		groupCol = "v.namespace"
	default:
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "unsupported group_by field",
		})
	}

	// #1188: the grouped read is the same rows as the flat list, so it inherits
	// the same pair of predicates — the cluster set and, when the caller holds
	// one, the namespace grant. cluster_uuid is uuid, so the cast-free form keeps
	// the index available (see buildVMRecWhere for the measurement).
	baseWhere := " WHERE v.org_id = $1 AND v.cluster_uuid = ANY($2::uuid[])"
	baseArgs := []any{orgID, allowedClusters}
	argIdx := 3
	if len(projectScope) > 0 {
		baseWhere += fmt.Sprintf(" AND v.namespace = ANY($%d)", argIdx)
		baseArgs = append(baseArgs, projectScope)
		argIdx++
	}

	countQuery := `SELECT COUNT(DISTINCT ` + groupCol + `) FROM vm_recommendations v` + baseWhere
	var total int
	if err := pool.QueryRow(ctx, countQuery, baseArgs...).Scan(&total); err != nil {
		hlog.Errorf("VM group count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to count VM recommendation groups",
		})
	}

	innerQuery := `
		SELECT ` + groupCol + ` AS group_key,
			COUNT(*) AS row_count,
			COALESCE(SUM(v.estimated_savings_cents), 0) AS savings_cents
		FROM vm_recommendations v` + baseWhere + `
		GROUP BY ` + groupCol

	// Grouped-by-cluster mode resolves the same farm label as the flat list and
	// orders by it, so the two views agree on both the text and the order
	// (#1003). The namespace variant keeps group_key order and an empty label.
	query := `SELECT g.group_key, g.row_count, g.savings_cents, ''::text AS cluster_alias
		FROM (` + innerQuery + `) g
		ORDER BY g.group_key ASC`
	if groupByField == "cluster" {
		groupLabel := model.ClusterAliasExpr("ca.cluster_alias", "g.group_key")
		query = `SELECT g.group_key, g.row_count, g.savings_cents,
			` + groupLabel + ` AS cluster_alias
		FROM (` + innerQuery + `) g` + model.ClusterAliasJoin("$1", "g.group_key::uuid", "ca") + `
		ORDER BY ` + groupLabel + ` ASC`
	}

	pageLimit := limit + 1
	query += ` LIMIT $` + strconv.Itoa(argIdx)
	pageArgs := append(append([]any{}, baseArgs...), pageLimit)
	argIdx++

	query += ` OFFSET $` + strconv.Itoa(argIdx)
	pageArgs = append(pageArgs, offset)

	rows, err := pool.Query(ctx, query, pageArgs...)
	if err != nil {
		hlog.Errorf("VM group query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch VM recommendation groups",
		})
	}
	defer rows.Close()

	userCurrency := resolveUserCurrency(ctx, orgID, "")

	var data []vmGroupedRow
	for rows.Next() {
		var groupKey string
		var count int
		var savingsCents int64
		var clusterAlias string
		if err := rows.Scan(&groupKey, &count, &savingsCents, &clusterAlias); err != nil {
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to read VM recommendation groups",
			})
		}
		item := vmGroupedRow{Count: count, ClusterAlias: clusterAlias}
		switch groupByField {
		case "cluster":
			item.ClusterUUID = groupKey
		case "namespace":
			item.Namespace = groupKey
		}
		if savingsCents != 0 {
			var rowStoredCurrency string
			if groupByField == "cluster" {
				rowStoredCurrency = fetchClusterCurrency(ctx, orgID, groupKey)
			} else {
				rowStoredCurrency = fetchClusterCurrency(ctx, orgID, "")
			}
			rowRate := fetchExchangeRate(ctx, orgID, rowStoredCurrency, userCurrency)
			rowDisplayCurrency := userCurrency
			if rowRate == costdata.PPBIdentity && rowStoredCurrency != userCurrency {
				rowDisplayCurrency = rowStoredCurrency
			}
			item.EstimatedMonthlySavings = money.FormatCentsToAmountPtr(&savingsCents, rowStoredCurrency)
			convertAndPatchAmount(item.EstimatedMonthlySavings, rowRate, rowDisplayCurrency)
		}
		data = append(data, item)
	}

	displayCurrency := userCurrency

	hasNext := false
	if limit > 0 && len(data) > limit {
		hasNext = true
		data = data[:limit]
	}

	if data == nil {
		data = []vmGroupedRow{}
	}

	setRecommendationNoStore(c)
	if format == listoptions.ResponseFormatCSV {
		return streamGroupedCSV(c, "vm-groups", data, generateVMGroupedCSV)
	}
	return c.JSON(http.StatusOK, vmGroupedResponse{
		Meta: Metadata{
			Count:    total,
			Limit:    limit,
			Offset:   offset,
			HasNext:  hasNext,
			Currency: displayCurrency,
		},
		Links: buildLinks(c.Request(), total, limit, offset),
		Data:  data,
	})
}
