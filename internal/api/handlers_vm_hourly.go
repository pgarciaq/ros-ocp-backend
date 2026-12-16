package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
)

// VMHourlyActivityRow represents a single hourly digest data point.
type VMHourlyActivityRow struct {
	ReportDate       string `json:"report_date"`
	Hour             int    `json:"hour"`
	CPUUsageP95MC    int    `json:"cpu_usage_p95_mc"`
	MemUsageP95KiB   int    `json:"mem_usage_p95_kib"`
	SampleCount      int    `json:"sample_count"`
	DiskReadIOPSP95  int    `json:"disk_read_iops_p95"`
	DiskWriteIOPSP95 int    `json:"disk_write_iops_p95"`
}

// VMHourlyActivityResponse is the response for GET /vm/hourly-activity.
type VMHourlyActivityResponse struct {
	Meta VMHourlyActivityMeta  `json:"meta"`
	Data []VMHourlyActivityRow `json:"data"`
}

// VMHourlyActivityMeta contains response metadata.
type VMHourlyActivityMeta struct {
	HourlyWindowMeta
}

const (
	// defaultHourlyDays is the width when the caller names no term, and the
	// fallback when the term table cannot be resolved.
	defaultHourlyDays = 14
	// minHourlyDays floors a term's lookback at one full week: the heatmap is a
	// day-of-week x hour grid, so the container family's 1-day short term would
	// otherwise draw a single row (#1150).
	minHourlyDays = 7
	maxHourlyDays = 90
)

// GetVMHourlyActivity handles GET /recommendations/openshift/vm/hourly-activity.
func GetVMHourlyActivity(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	clusterID := clusterIdentityValue(c)
	if !clusterNamed(c, clusterID) {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "cluster_uuid is required"})
	}

	vmName := strings.TrimSpace(c.QueryParam("vm_name"))
	if vmName == "" {
		vmName = queryparams.FirstFilter(c, "vm_name")
	}
	namespace := strings.TrimSpace(c.QueryParam("namespace"))
	if namespace == "" {
		namespace = queryparams.FirstFilter(c, "project")
	}
	if vmName == "" || namespace == "" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "vm_name and namespace are required"})
	}

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()
	days, daysErr := resolveHourlyDays(c, ctx, pool, orgID, "vm")
	if daysErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": daysErr.Error()})
	}
	// #977 D2: a raw membership test made an alias — the value every sibling
	// route resolves — answer 200 with an empty series. Resolve the identity and
	// the three filter modes instead, and keep the one-cluster rule: the series
	// is per (cluster, vm) and its rows carry no cluster column.
	detailScope, scopeErr := detailScopeForRequest(ctx, pool, orgID, userPerms, c)
	if scopeErr != nil {
		hlog.Errorf("GetVMHourlyActivity: resolve clusters: %v", scopeErr)
		return respondClusterFilterScopeError(c, scopeErr, "unable to resolve clusters for organization")
	}
	if len(detailScope.Clusters) == 0 {
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, VMHourlyActivityResponse{
			Meta: VMHourlyActivityMeta{newHourlyWindowMeta(newHourlyWindow(days, time.Now()), "", 0)},
			Data: []VMHourlyActivityRow{},
		})
	}
	if len(detailScope.Clusters) > 1 {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": clusterFilterAmbiguousMessage(detailScope.Label, len(detailScope.Clusters)),
		})
	}
	clusterID = detailScope.Clusters[0]

	// #1188: hourly rows are namespace-grain. An out-of-scope namespace answers
	// the empty series (#953: a collection does not 404), before either read —
	// the window query and the stale re-anchor probe behind it.
	if !readerProjectAllowed(c, namespace) {
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, VMHourlyActivityResponse{
			Meta: VMHourlyActivityMeta{newHourlyWindowMeta(newHourlyWindow(days, time.Now()), "", 0)},
			Data: []VMHourlyActivityRow{},
		})
	}

	series, queryErr := queryHourlyVMDigests(ctx, pool, orgID, clusterID, namespace, vmName, days)
	if queryErr != nil {
		hlog.Errorf("GetVMHourlyActivity: query: %v", queryErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch records from database"})
	}

	data := series.Rows
	if data == nil {
		data = []VMHourlyActivityRow{}
	}

	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, VMHourlyActivityResponse{
		Meta: VMHourlyActivityMeta{newHourlyWindowMeta(series.Window, series.Latest, len(data))},
		Data: data,
	})
}

// queryHourlyVMDigests returns one VM's hourly rows for a days-wide window,
// re-anchored to the VM's newest report_date when the anchored window is empty
// (#1147).
func queryHourlyVMDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace, vmName string, days int) (hourlySeries[VMHourlyActivityRow], error) {
	return readHourlySeries(ctx, days,
		func(ctx context.Context, since, until string) ([]VMHourlyActivityRow, error) {
			return queryHourlyVMDigestRows(ctx, pool, orgID, clusterUUID, namespace, vmName, since, until)
		},
		func(ctx context.Context) (string, error) {
			return queryLatestHourlyVMReportDate(ctx, pool, orgID, clusterUUID, namespace, vmName)
		},
		func(row VMHourlyActivityRow) string { return row.ReportDate },
	)
}

func queryHourlyVMDigestRows(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace, vmName, since, until string) ([]VMHourlyActivityRow, error) {
	untilClause := ""
	args := []any{orgID, clusterUUID, namespace, vmName, since}
	if until != "" {
		untilClause = "\n\t\t\t  AND report_date <= $6::date"
		args = append(args, until)
	}

	var result []VMHourlyActivityRow
	err := db.WithHeavyStatementTimeout(ctx, pool, func(ctx context.Context, q db.QueryRower) error {
		pgRows, qErr := q.Query(ctx, `
			SELECT report_date, hour,
				   cpu_usage_p95_mc, mem_usage_p95_kib, sample_count,
				   disk_read_iops_p95, disk_write_iops_p95
			FROM hourly_vm_digests
			WHERE org_id = $1
			  AND cluster_uuid = $2::uuid
			  AND namespace = $3
			  AND vm_name = $4
			  AND report_date >= $5::date`+untilClause+`
			ORDER BY report_date, hour`,
			args...,
		)
		if qErr != nil {
			return qErr
		}
		defer pgRows.Close()

		for pgRows.Next() {
			var row VMHourlyActivityRow
			var reportDate time.Time
			if scanErr := pgRows.Scan(
				&reportDate, &row.Hour,
				&row.CPUUsageP95MC, &row.MemUsageP95KiB, &row.SampleCount,
				&row.DiskReadIOPSP95, &row.DiskWriteIOPSP95,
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

// queryLatestHourlyVMReportDate returns the VM's newest hourly report_date, or
// "" when it has no hourly rows. The unique index on
// (org_id, cluster_uuid, namespace, vm_name, report_date, hour) serves the
// max() as one backward index probe over the entity prefix.
func queryLatestHourlyVMReportDate(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace, vmName string) (string, error) {
	var latest *time.Time
	err := db.WithHeavyStatementTimeout(ctx, pool, func(ctx context.Context, q db.QueryRower) error {
		return q.QueryRow(ctx, `
			SELECT max(report_date)
			FROM hourly_vm_digests
			WHERE org_id = $1
			  AND cluster_uuid = $2::uuid
			  AND namespace = $3
			  AND vm_name = $4`,
			orgID, clusterUUID, namespace, vmName,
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
