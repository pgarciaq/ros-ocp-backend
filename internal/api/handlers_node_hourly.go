package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
)

// NodeHourlyUtilizationRow represents a single hourly digest data point for a node.
type NodeHourlyUtilizationRow struct {
	ReportDate     string `json:"report_date"`
	Hour           int    `json:"hour"`
	CPUUsageP95MC  int    `json:"cpu_usage_p95_mc"`
	MemUsageP95KiB int    `json:"mem_usage_p95_kib"`
	SampleCount    int    `json:"sample_count"`
	MaxPodCount    int    `json:"max_pod_count"`
}

// NodeHourlyUtilizationResponse is the response for GET /node/{id}/hourly-utilization.
type NodeHourlyUtilizationResponse struct {
	Meta NodeHourlyUtilizationMeta  `json:"meta"`
	Data []NodeHourlyUtilizationRow `json:"data"`
}

// NodeHourlyUtilizationMeta contains response metadata.
type NodeHourlyUtilizationMeta struct {
	HourlyWindowMeta
}

// GetNodeHourlyUtilization handles GET /recommendations/openshift/node/{id}/hourly-utilization.
func GetNodeHourlyUtilization(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	nodeName := strings.TrimSpace(c.Param("id"))
	if nodeName == "" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "node name is required in path"})
	}

	// #977: one resolver for all four spellings and the three filter modes, so
	// filter[exact:cluster] and exclude[cluster] stop being accepted-and-ignored
	// on this route.
	clusterID := clusterIdentityValue(c)
	if !clusterNamed(c, clusterID) {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "cluster_uuid is required"})
	}

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()
	days, daysErr := resolveHourlyDays(c, ctx, pool, orgID, "node")
	if daysErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": daysErr.Error()})
	}

	// #964: the hourly series is per (cluster, node) and its rows carry no
	// cluster column, so the filter has to name exactly one readable cluster.
	// An alias resolving to several has no truthful answer here — merging
	// their hours would interleave two clusters under one series. #977: the
	// ambiguity is judged after exclude subtracts, so excluding one of two
	// aliased clusters is a deterministic answer.
	detailScope, scopeErr := detailScopeForNodeGrainRequest(ctx, pool, orgID, userPerms, c)
	if scopeErr != nil {
		hlog.Errorf("GetNodeHourlyUtilization: resolve cluster filter: %v", scopeErr)
		return respondClusterFilterScopeError(c, scopeErr, "unable to resolve clusters for organization")
	}
	if len(detailScope.Clusters) == 0 {
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, NodeHourlyUtilizationResponse{
			Meta: NodeHourlyUtilizationMeta{newHourlyWindowMeta(newHourlyWindow(days, time.Now()), "", 0)},
			Data: []NodeHourlyUtilizationRow{},
		})
	}
	if len(detailScope.Clusters) > 1 {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": clusterFilterAmbiguousMessage(detailScope.Label, len(detailScope.Clusters)),
		})
	}
	clusterID = detailScope.Clusters[0]

	series, queryErr := queryHourlyNodeDigests(ctx, pool, orgID, clusterID, nodeName, days)
	if queryErr != nil {
		hlog.Errorf("GetNodeHourlyUtilization: query: %v", queryErr)
		return c.JSON(http.StatusInternalServerError, echo.Map{"status": "error", "message": "unable to fetch records from database"})
	}

	data := series.Rows
	if data == nil {
		data = []NodeHourlyUtilizationRow{}
	}

	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, NodeHourlyUtilizationResponse{
		Meta: NodeHourlyUtilizationMeta{newHourlyWindowMeta(series.Window, series.Latest, len(data))},
		Data: data,
	})
}

// queryHourlyNodeDigests returns one node's hourly rows for a days-wide window,
// re-anchored to the node's newest report_date when the anchored window is
// empty (#1147).
func queryHourlyNodeDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, nodeName string, days int) (hourlySeries[NodeHourlyUtilizationRow], error) {
	return readHourlySeries(ctx, days,
		func(ctx context.Context, since, until string) ([]NodeHourlyUtilizationRow, error) {
			return queryHourlyNodeDigestRows(ctx, pool, orgID, clusterUUID, nodeName, since, until)
		},
		func(ctx context.Context) (string, error) {
			return queryLatestHourlyNodeReportDate(ctx, pool, orgID, clusterUUID, nodeName)
		},
		func(row NodeHourlyUtilizationRow) string { return row.ReportDate },
	)
}

func queryHourlyNodeDigestRows(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, nodeName, since, until string) ([]NodeHourlyUtilizationRow, error) {
	untilClause := ""
	args := []any{orgID, clusterUUID, nodeName, since}
	if until != "" {
		untilClause = "\n\t\t\t  AND report_date <= $5::date"
		args = append(args, until)
	}

	var result []NodeHourlyUtilizationRow
	err := db.WithHeavyStatementTimeout(ctx, pool, func(ctx context.Context, q db.QueryRower) error {
		pgRows, qErr := q.Query(ctx, `
			SELECT report_date, hour,
				   cpu_usage_p95_mc, mem_usage_p95_kib, sample_count,
				   max_pod_count
			FROM hourly_node_digests
			WHERE org_id = $1
			  AND cluster_uuid = $2::uuid
			  AND node_name = $3
			  AND report_date >= $4::date`+untilClause+`
			ORDER BY report_date, hour`,
			args...,
		)
		if qErr != nil {
			return qErr
		}
		defer pgRows.Close()

		for pgRows.Next() {
			var row NodeHourlyUtilizationRow
			var reportDate time.Time
			if scanErr := pgRows.Scan(
				&reportDate, &row.Hour,
				&row.CPUUsageP95MC, &row.MemUsageP95KiB, &row.SampleCount,
				&row.MaxPodCount,
			); scanErr != nil {
				return scanErr
			}
			row.ReportDate = reportDate.Format(dateLayout)
			result = append(result, row)
		}
		return pgRows.Err()
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// queryLatestHourlyNodeReportDate returns the node's newest hourly report_date,
// or "" when it has no hourly rows. The unique index on
// (org_id, cluster_uuid, node_name, report_date, hour) serves the max() as one
// backward index probe over the entity prefix.
func queryLatestHourlyNodeReportDate(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, nodeName string) (string, error) {
	var latest *time.Time
	err := db.WithHeavyStatementTimeout(ctx, pool, func(ctx context.Context, q db.QueryRower) error {
		return q.QueryRow(ctx, `
			SELECT max(report_date)
			FROM hourly_node_digests
			WHERE org_id = $1
			  AND cluster_uuid = $2::uuid
			  AND node_name = $3`,
			orgID, clusterUUID, nodeName,
		).Scan(&latest)
	})
	if err != nil {
		return "", err
	}
	if latest == nil {
		return "", nil
	}
	return latest.UTC().Format(dateLayout), nil
}
