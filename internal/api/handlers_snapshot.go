package api

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/notifications"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
)

// SnapshotRecommendationResponse is a single snapshot recommendation in the API response.
type SnapshotRecommendationResponse struct {
	ID                   string                                     `json:"id,omitempty"`
	ClusterUUID          string                                     `json:"cluster_uuid"`
	ClusterAlias         string                                     `json:"cluster_alias,omitempty"`
	Namespace            string                                     `json:"namespace"`
	SnapshotName         string                                     `json:"snapshot_name"`
	SourcePVCName        string                                     `json:"source_pvc_name"`
	VolumeSnapshotClass  string                                     `json:"volume_snapshot_class,omitempty"`
	StorageClass         string                                     `json:"storageclass,omitempty"`
	CreationTimestamp    string                                     `json:"creation_timestamp"`
	LastReported         string                                     `json:"last_reported,omitempty"`
	RestoreSizeBytes     int64                                      `json:"restore_size_bytes"`
	AgeDays              int                                        `json:"age_days"`
	SourcePVCExists      bool                                       `json:"source_pvc_exists"`
	RestoredPVCCount     int                                        `json:"restored_pvc_count"`
	ManagedBy            string                                     `json:"managed_by,omitempty"`
	RecommendationType   string                                     `json:"recommendation_type"`
	EstimatedMonthlyCost *money.MoneyAmount                         `json:"estimated_monthly_cost,omitempty"`
	Notifications        map[string]notifications.NotificationEntry `json:"notifications,omitempty"`
	Explanation          *model.SnapshotExplanationAPI              `json:"explanation,omitempty"`
	Count                int                                        `json:"count,omitempty"`
}

// SnapshotRecommendationListResponse wraps the list of snapshot recommendations.
type SnapshotRecommendationListResponse struct {
	Meta struct {
		Count      int    `json:"count"`
		Limit      int    `json:"limit"`
		Offset     int    `json:"offset"`
		HasNext    bool   `json:"has_next"`
		NextCursor string `json:"next_cursor,omitempty"`
		Currency   string `json:"currency"`
	} `json:"meta"`
	Links Links                            `json:"links"`
	Data  []SnapshotRecommendationResponse `json:"data"`
}

// GetSnapshotRecommendations handles GET /recommendations/openshift/snapshots.
func GetSnapshotRecommendations(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)
	includeExplanation := RequestIncludesExplanation(c.QueryParam("include"))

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

	orderCol, orderDir, orderErr := queryparams.ParseOrderBy(c, snapshotAllowedOrderBy, snapshotDefaultOrderBy, snapshotDefaultOrderHow)
	if orderErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": orderErr.Error()})
	}

	cursor, hasCursor, cursorErr := applySnapshotCursor(c, orderCol)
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
	// already uses. Applied before the count/query so both the flat and the
	// grouped branch below export everything.
	if responseFormat == listoptions.ResponseFormatCSV {
		limit = config.GetConfig().RecordLimitCSV
		offset = 0
	}

	namespaceFilter := queryparams.FirstFilter(c, "project")
	typeFilter := queryparams.FirstFilter(c, "recommendation_type")
	// #915 Wave B: the UI's classification dropdown sends the snapshot
	// engine's type values (librobne/snapshot/classify.go) as
	// filter[classification] — validated, never silently dropped.
	classificationFilter, classErr := queryparams.ClassificationFilterValues(c, snapshotClassificationValues)
	if classErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": classErr.Error()})
	}
	userPerms := get_user_permissions(c)

	ctx := c.Request().Context()

	// #970: the three-mode cluster contract resolved once and applied as a
	// SQL predicate below (filter/exact/exclude, repeats unioned).
	clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
	if clusterScopeErr != nil {
		return respondClusterFilterScopeError(c, clusterScopeErr, "unable to resolve clusters for organization")
	}
	clusterFilter := clusterScope.Label()

	filterSQL := ""
	args := []interface{}{orgID}
	argIdx := 2

	rbacSQL, rbacArgs, rbacIdx, rbacDeny := snapshotRBACFilter(userPerms, argIdx)
	if rbacDeny {
		emptyDisplayCurrency, _ := resolveDisplayCurrency(ctx, orgID, clusterFilter)
		resp := emptySnapshotListResponse(limit, offset, emptyDisplayCurrency)
		resp.Links = buildLinks(c.Request(), 0, limit, offset)
		if responseFormat == listoptions.ResponseFormatCSV {
			return streamCSV(c, csvFilename("snapshot-recommendations"), func(ctx context.Context, w io.Writer) error {
				return generateSnapshotRecCSV(ctx, w, resp.Data)
			})
		}
		return c.JSON(http.StatusOK, resp)
	}
	filterSQL += rbacSQL
	args = append(args, rbacArgs...)
	argIdx = rbacIdx

	if predSQL, predArgs, next := clusterFilterScopeSQL(clusterScope, "cluster_uuid", argIdx); predSQL != "" {
		filterSQL += predSQL
		args = append(args, predArgs...)
		argIdx = next
	}
	if namespaceFilter != "" {
		filterSQL += ` AND namespace = $` + strconv.Itoa(argIdx)
		args = append(args, namespaceFilter)
		argIdx++
	}
	sourcePVCFilter := queryparams.FirstFilter(c, "pvc_name")
	if sourcePVCFilter == "" {
		sourcePVCFilter = strings.TrimSpace(c.QueryParam("source_pvc_name"))
	}
	if sourcePVCFilter != "" {
		filterSQL += ` AND source_pvc_name = $` + strconv.Itoa(argIdx)
		args = append(args, sourcePVCFilter)
		argIdx++
	}
	if typeFilter != "" {
		filterSQL += ` AND recommendation_type = $` + strconv.Itoa(argIdx)
		args = append(args, typeFilter)
		argIdx++
	}
	if len(classificationFilter) > 0 {
		filterSQL += ` AND recommendation_type = ANY($` + strconv.Itoa(argIdx) + `)`
		args = append(args, classificationFilter)
		argIdx++
	}

	groupByCluster, groupByProject, groupByErr := parseStorageListGroupBy(c)
	if groupByErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": groupByErr.Error()})
	}
	if groupByCluster || groupByProject {
		return getSnapshotRecommendationsGrouped(
			c, ctx, pool, hlog, orgID, filterSQL, args, argIdx, limit, offset,
			groupByCluster, clusterFilter, responseFormat, cursor, hasCursor,
		)
	}

	countQuery := `SELECT COUNT(*) FROM snapshot_recommendation_sets WHERE org_id = $1` + filterSQL
	var total int
	if err := pool.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		hlog.Errorf("snapshot recommendation count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to count snapshot recommendations",
		})
	}

	query := snapshotRecommendationSelectSQL + `
		FROM snapshot_recommendation_sets` + model.ClusterAliasJoin("snapshot_recommendation_sets.org_id", "snapshot_recommendation_sets.cluster_uuid", "ca") + `
		WHERE org_id = $1` + filterSQL

	if hasCursor {
		seekSQL, seekArgs, nextIdx, seekErr := snapshotSeekSQL(orderCol, orderDir, cursor, cursor.OrderBy != "", argIdx)
		if seekErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": seekErr.Error()})
		}
		query += ` AND ` + seekSQL
		args = append(args, seekArgs...)
		argIdx = nextIdx
	}

	query += ` ORDER BY ` + snapshotOrderNulls(orderCol, orderDir) +
		`, cluster_uuid ASC, namespace ASC, snapshot_name ASC`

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
		hlog.Errorf("snapshot recommendation query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch snapshot recommendations",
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

	var data []SnapshotRecommendationResponse
	for rows.Next() {
		r, scanErr := scanSnapshotRecommendationRow(rows, includeExplanation, storedCurrency)
		if scanErr != nil {
			hlog.Errorf("scanning snapshot recommendation row: %v", scanErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to read snapshot recommendation rows",
			})
		}
		data = append(data, r)
	}
	if err := rows.Err(); err != nil {
		hlog.Errorf("snapshot recommendation row iteration failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch snapshot recommendations",
		})
	}

	// #1024: the page boundary is built from the stored estimated_cost_cents,
	// before the display-currency conversion. Building it afterwards encoded
	// converted display money, so the boundary moved with the exchange rate and
	// following the cursor skipped or repeated rows.
	data, nextCursor, hasNext := snapshotFinalizePage(orderCol, data, limit, rate, displayCurrency)

	resp := SnapshotRecommendationListResponse{}
	resp.Meta.Count = total
	resp.Meta.Limit = limit
	resp.Meta.Offset = offset
	resp.Meta.HasNext = hasNext
	resp.Meta.NextCursor = nextCursor
	resp.Meta.Currency = displayCurrency
	resp.Links = buildLinks(c.Request(), total, limit, offset)
	applyKeysetNextLink(&resp.Links, c.Request(), limit, hasNext, nextCursor)
	resp.Data = data
	if resp.Data == nil {
		resp.Data = []SnapshotRecommendationResponse{}
	}

	if responseFormat == listoptions.ResponseFormatCSV {
		return streamCSV(c, csvFilename("snapshot-recommendations"), func(ctx context.Context, w io.Writer) error {
			return generateSnapshotRecCSV(ctx, w, resp.Data)
		})
	}
	return c.JSON(http.StatusOK, resp)
}

// snapshotFinalizePage cuts the page at limit, builds the keyset cursor for the
// boundary row and then applies the display-currency conversion to the rows that
// are returned.
//
// The cursor is built first, and therefore from the row as scanned — whose
// EstimatedMonthlyCost still carries the stored estimated_cost_cents in the
// stored currency. Converting first made the cursor encode display-currency
// cents, so the page boundary depended on the exchange rate: following the
// cursor compared display cents against the stored `estimated_cost_cents`
// column and skipped or repeated rows (#1024). PVC and quota avoid this by
// carrying raw cents; the scan's MoneyAmount.Cents is that same raw value, and
// FormatCentsToAmount emits an exact two-decimal amount, so the sort value
// round-trips the stored cents unchanged.
func snapshotFinalizePage(
	orderCol string,
	data []SnapshotRecommendationResponse,
	limit int,
	ratePPB int64,
	displayCurrency string,
) ([]SnapshotRecommendationResponse, string, bool) {
	hasNext := false
	nextCursor := ""
	if limit > 0 && len(data) > limit {
		hasNext = true
		page := data[:limit]
		last := page[len(page)-1]
		nextCursor = snapshotNextCursor(orderCol, last, snapshotSortValue(last, orderCol))
		data = page
	}
	for i := range data {
		convertAndPatchAmount(data[i].EstimatedMonthlyCost, ratePPB, displayCurrency)
	}
	return data, nextCursor, hasNext
}

func emptySnapshotListResponse(limit, offset int, currency string) SnapshotRecommendationListResponse {
	resp := SnapshotRecommendationListResponse{}
	resp.Meta.Limit = limit
	resp.Meta.Offset = offset
	resp.Meta.Currency = currency
	resp.Data = []SnapshotRecommendationResponse{}
	return resp
}

// snapshotRBACFilter returns the SQL AND args restricting snapshot rows to the
// caller's readable clusters and namespaces, and rbacDeny when the caller reads
// none at all.
//
// Snapshot rows are namespace-grain (#1162): snapshot_recommendation_sets
// carries a namespace, so it is the pair the lattice answers — Scope.Clusters
// for the cluster half and Scope.Namespaces for the namespace half — rather
// than the cluster-grain ClusterGrain used by snapshot *quality*, whose table
// (migration 000162) has no namespace column.
//
// The cluster half keeps the IN shape the pre-#1162 helper used: the values are
// text parameters against a uuid column, so PostgreSQL resolves them to uuid
// and the index still applies, and an uppercase grant still matches (#951).
func snapshotRBACFilter(userPerms map[string][]string, argIdx int) (sql string, args []interface{}, nextIdx int, deny bool) {
	scope := rbac.ResolveScope(userPerms)
	// The two grains are checked separately rather than relying on the
	// resolver to zero the whole scope together: an explicitly empty cluster
	// grant does zero it, but a future change there must not silently turn
	// this adapter into "no cluster clause" for a caller that holds no
	// cluster.
	if scope.Namespaces.Mode == rbac.ModeNone || scope.Clusters.Mode == rbac.ModeNone {
		return "", nil, argIdx, true
	}
	nextIdx = argIdx
	if scope.Clusters.Mode == rbac.ModeSome {
		placeholders := make([]string, len(scope.Clusters.Values))
		args = make([]interface{}, len(scope.Clusters.Values))
		for i, cu := range scope.Clusters.Values {
			placeholders[i] = "$" + strconv.Itoa(argIdx+i)
			args[i] = cu
		}
		nextIdx = argIdx + len(scope.Clusters.Values)
		sql = " AND cluster_uuid IN (" + strings.Join(placeholders, ",") + ")"
	}
	if scope.Namespaces.Mode == rbac.ModeSome {
		sql += " AND namespace = ANY($" + strconv.Itoa(nextIdx) + "::text[])"
		args = append(args, scope.Namespaces.Values)
		nextIdx++
	}
	if sql == "" {
		return "", nil, argIdx, false
	}
	return sql, args, nextIdx, false
}

// snapshotClassificationValues is the snapshot classification filter's
// vocabulary: the engine's classification values (librobne/snapshot/classify.go),
// which the UI's classification dropdown sends as filter[classification] values.
var snapshotClassificationValues = []string{"orphaned", "stale", "never_restored", "redundant", "managed", "active"}
