package api

import (
	"context"
	"io"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/notifications"
)

// PVCRecommendationResponse is a single PVC recommendation in the API response.
type PVCRecommendationResponse struct {
	ID                      string                                     `json:"id,omitempty"`
	ClusterUUID             string                                     `json:"cluster_uuid"`
	ClusterAlias            string                                     `json:"cluster_alias,omitempty"`
	Namespace               string                                     `json:"namespace"`
	PersistentVolumeClaim   string                                     `json:"persistentvolumeclaim"`
	MountedBy               string                                     `json:"mounted_by,omitempty"`
	VMName                  string                                     `json:"vm_name,omitempty"`
	PersistentVolume        string                                     `json:"persistentvolume,omitempty"`
	StorageClass            string                                     `json:"storageclass,omitempty"`
	CapacityBytes           int64                                      `json:"capacity_bytes"`
	UsageBytesMax           int64                                      `json:"usage_bytes_max"`
	UsageRatio              float64                                    `json:"usage_ratio"`
	RecommendationType      string                                     `json:"recommendation_type"`
	Category                string                                     `json:"category,omitempty"`
	RecommendedBytes        *int64                                     `json:"recommended_bytes,omitempty"`
	DaysToFull              *int                                       `json:"days_to_full,omitempty"`
	GrowthBytesPerDay       *int64                                     `json:"growth_bytes_per_day,omitempty"`
	EstimatedMonthlySavings *money.MoneyAmount                         `json:"estimated_monthly_savings,omitempty"`
	Notifications           map[string]notifications.NotificationEntry `json:"notifications,omitempty"`
	ConfidenceLevel         float32                                    `json:"confidence_level"`
	DataDays                int                                        `json:"data_days"`
	Term                    string                                     `json:"term"`
	IdleSince               *string                                    `json:"idle_since,omitempty"`
	IdleDurationDays        *int                                       `json:"idle_duration_days,omitempty"`
	ResizeNote              string                                     `json:"resize_note,omitempty"`
	LastReported            string                                     `json:"last_reported,omitempty"`
	Explanation             *model.PVCExplanationAPI                   `json:"explanation,omitempty"`
	Count                   int                                        `json:"count,omitempty"`

	rawSavingsCents *int64 // raw DB value for cursor pagination; not serialized
}

const (
	pvcDefaultOrderBy  = "usage_ratio"
	pvcDefaultOrderHow = "desc"
)

var pvcAllowedOrderBy = map[string]string{
	"usage_ratio":                   "usage_ratio",
	"estimated_monthly_savings":     "estimated_savings_cents",
	"estimated_monthly_savings_usd": "estimated_savings_cents", // deprecated alias
	"pvc_name":                      "persistentvolumeclaim",
	"persistentvolumeclaim":         "persistentvolumeclaim",
	"capacity_bytes":                "capacity_bytes",
	"recommendation_type":           "recommendation_type",
	"namespace":                     "namespace",
}

// PVCRecommendationListResponse wraps the list of PVC recommendations.
type PVCRecommendationListResponse struct {
	Meta struct {
		Count       int      `json:"count"`
		Limit       int      `json:"limit"`
		Offset      int      `json:"offset"`
		HasNext     bool     `json:"has_next"`
		NextCursor  string   `json:"next_cursor,omitempty"`
		Currency    string   `json:"currency"`
		MinDataDays int      `json:"min_data_days"`
		Warnings    []string `json:"warnings,omitempty"`
	} `json:"meta"`
	Links Links                       `json:"links"`
	Data  []PVCRecommendationResponse `json:"data"`
}

// GetPVCRecommendations handles GET /recommendations/openshift/pvcs.
func GetPVCRecommendations(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	// The shared parser, not a hand-rolled Atoi: an offset beyond
	// ROS_API_MAX_OFFSET is a 400 everywhere instead of an unbounded OFFSET
	// scan, and an invalid limit follows the same contract (#1065).
	limit, offset, pageErr := listoptions.ParsePagination(c, 20)
	if pageErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": pageErr.Error()})
	}

	orderCol, orderDir, orderErr := queryparams.ParseOrderBy(c, pvcAllowedOrderBy, pvcDefaultOrderBy, pvcDefaultOrderHow)
	if orderErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": orderErr.Error()})
	}

	cursor, hasCursor, cursorErr := applyPVCCursor(c, orderCol)
	if cursorErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": cursorErr.Error()})
	}
	if hasCursor {
		offset = 0
	}

	responseFormat, formatErr := listoptions.ResolveResponseFormat(c.Request().Header.Get("Accept"), c.QueryParam("format"))
	if formatErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": formatErr.Error()})
	}
	// #1028: a CSV export streams the whole set, not one JSON page: the
	// RECORD_LIMIT_CSV batch with no offset, the shape handlers_history.go
	// already uses. Applied before the query so the export is not truncated
	// to the JSON page size.
	if responseFormat == listoptions.ResponseFormatCSV {
		limit = config.GetConfig().RecordLimitCSV
		offset = 0
	}

	listFilters, filterErr := parsePVCListFilters(c)
	if filterErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": filterErr.Error()})
	}

	ctx := c.Request().Context()

	clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
	if clusterScopeErr != nil {
		return respondClusterFilterScopeError(c, clusterScopeErr, "unable to resolve clusters for organization")
	}
	clusterFilterLabel := clusterScope.Label()

	filterSQL, args, argIdx, tagErr := buildPVCRecommendationFilterSQL(c, orgID, listFilters, clusterScope)
	if tagErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": tagErr.Error()})
	}

	// #752: server-owned cluster scope — composes with (intersects) the
	// client filter, never replaces it. An empty allowed set denies via
	// ANY('{}') matching nothing.
	allowedClusters, scoped, scopeErr := dataClusterScope(ctx, orgID, get_user_permissions(c))
	if scopeErr != nil {
		hlog.Errorf("PVC recommendations: cluster scope failed: %v", scopeErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to resolve clusters for organization",
		})
	}
	if scoped {
		filterSQL += ` AND cluster_uuid::text = ANY($` + strconv.Itoa(argIdx) + `)`
		args = append(args, allowedClusters)
		argIdx++
	}

	// #873: server-owned project scope — PVCs are namespace-scoped
	// resources, the same grain as containers (whose list applies
	// openshift.project grants). Same composition rule as the cluster
	// scope: intersects with the client filter, never replaces it; an
	// empty allowed set denies via ANY('{}') matching nothing. Applied
	// before the grouped branch so the flat, grouped, and CSV paths all
	// carry it.
	if allowedProjects, projectScoped := dataProjectScope(get_user_permissions(c)); projectScoped {
		filterSQL += ` AND namespace = ANY($` + strconv.Itoa(argIdx) + `)`
		args = append(args, allowedProjects)
		argIdx++
	}

	groupByCluster, groupByProject, groupByErr := parseStorageListGroupBy(c)
	if groupByErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": groupByErr.Error()})
	}
	if groupByCluster || groupByProject {
		return getPVCRecommendationsGrouped(
			c, ctx, pool, hlog, orgID, filterSQL, args, argIdx, limit, offset,
			groupByCluster, clusterFilterLabel, listFilters.termFilter, responseFormat, cursor, hasCursor,
		)
	}

	terms, termErr := engine.LoadTermConfigCached(ctx, pool, orgID, "pvc")
	if termErr != nil {
		hlog.Warnf("PVC recommendations: load term config failed: %v", termErr)
		terms = engine.DefaultTermsForPlugin("pvc")
	}

	countQuery := `SELECT COUNT(*) FROM pvc_recommendation_sets WHERE org_id = $1` + filterSQL
	var total int
	if err := pool.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		hlog.Errorf("PVC recommendation count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to count PVC recommendations",
		})
	}

	query := pvcRecommendationSelectSQL + `
		FROM pvc_recommendation_sets` + model.ClusterAliasJoin("pvc_recommendation_sets.org_id", "pvc_recommendation_sets.cluster_uuid", "ca") + `
		WHERE org_id = $1` + filterSQL

	if hasCursor {
		seekSQL, seekArgs, nextIdx, seekErr := pvcSeekSQL(orderCol, orderDir, cursor, cursor.OrderBy != "", argIdx)
		if seekErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": seekErr.Error()})
		}
		query += ` AND ` + seekSQL
		args = append(args, seekArgs...)
		argIdx = nextIdx
	}

	query += ` ORDER BY ` + pvcOrderNulls(orderCol, orderDir) +
		`, cluster_uuid ASC, namespace ASC, persistentvolumeclaim ASC`

	pageLimit := limit
	if pageLimit > 0 {
		pageLimit++
	}
	query += ` LIMIT $` + strconv.Itoa(argIdx)
	args = append(args, pageLimit)
	argIdx++

	if !hasCursor {
		query += ` OFFSET $` + strconv.Itoa(argIdx)
		args = append(args, offset)
	}

	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		hlog.Errorf("PVC recommendation query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC recommendations",
		})
	}
	defer rows.Close()

	storedCurrency := fetchClusterCurrency(ctx, orgID, resolveClusterFilterUUID(ctx, pool, orgID, clusterFilterLabel))
	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}

	var data []PVCRecommendationResponse
	for rows.Next() {
		r, scanErr := scanPVCRecommendationRow(rows, false, storedCurrency)
		if scanErr != nil {
			hlog.Errorf("scanning PVC recommendation row: %v", scanErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to read PVC recommendation rows",
			})
		}
		r.ConfidenceLevel = pvcConfidenceForRow(r.DataDays, r.Term, terms)
		data = append(data, r)
	}
	if err := rows.Err(); err != nil {
		hlog.Errorf("PVC recommendation row iteration failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC recommendations",
		})
	}

	for i := range data {
		convertAndPatchAmount(data[i].EstimatedMonthlySavings, rate, displayCurrency)
	}

	hasNext := false
	var nextCursor string
	if limit > 0 && len(data) > limit {
		hasNext = true
		last := data[limit-1]
		nextCursor = pvcNextCursor(orderCol, last, pvcSortValue(last, orderCol))
		data = data[:limit]
	}

	pvcTerms, pvcTermErr := engine.LoadTermConfigCached(ctx, db.GetPool(), orgID, "pvc")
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
	resp.Meta.MinDataDays = engine.MinDataDaysForTerm(pvcTerms, listFilters.termFilter)
	resp.Links = buildLinks(c.Request(), total, limit, offset)
	applyKeysetNextLink(&resp.Links, c.Request(), limit, hasNext, nextCursor)
	resp.Data = data
	if resp.Data == nil {
		resp.Data = []PVCRecommendationResponse{}
	}

	attachTagWarningsToPVC(&resp, c, orgID, len(resp.Data), staticTagWarningScope(get_user_permissions(c), scoped, allowedClusters))
	if responseFormat == listoptions.ResponseFormatCSV {
		if resp.Data == nil {
			resp.Data = []PVCRecommendationResponse{}
		}
		return streamCSV(c, csvFilename("pvc-recommendations"), func(ctx context.Context, w io.Writer) error {
			return generatePVCRecCSV(ctx, w, resp.Data)
		})
	}
	return c.JSON(http.StatusOK, resp)
}
