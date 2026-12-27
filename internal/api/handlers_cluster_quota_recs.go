package api

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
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
	"github.com/sirupsen/logrus"
)

// ClusterQuotaResourceValues groups quota metrics for cluster-quota API responses.
type ClusterQuotaResourceValues struct {
	CPURequestMillicores *int64 `json:"cpu_request_millicores,omitempty"`
	CPULimitMillicores   *int64 `json:"cpu_limit_millicores,omitempty"`
	MemoryRequestBytes   *int64 `json:"memory_request_bytes,omitempty"`
	MemoryLimitBytes     *int64 `json:"memory_limit_bytes,omitempty"`
	StorageRequestBytes  *int64 `json:"storage_request_bytes,omitempty"`
	Pods                 *int64 `json:"pods,omitempty"`
}

// ClusterQuotaUtilizationPercents exposes utilization as human-readable percentages.
type ClusterQuotaUtilizationPercents struct {
	CPURequestPercent     *float64 `json:"cpu_request_percent,omitempty"`
	MemoryRequestPercent  *float64 `json:"memory_request_percent,omitempty"`
	StorageRequestPercent *float64 `json:"storage_request_percent,omitempty"`
	PodsPercent           *float64 `json:"pods_percent,omitempty"`
}

// ClusterQuotaRecommendationListResponse wraps cluster-quota list output.
type ClusterQuotaRecommendationListResponse struct {
	Meta struct {
		Count      int    `json:"count"`
		Limit      int    `json:"limit"`
		Offset     int    `json:"offset"`
		HasNext    bool   `json:"has_next"`
		NextCursor string `json:"next_cursor,omitempty"`
		Currency   string `json:"currency"`
	} `json:"meta"`
	Links Links                                `json:"links"`
	Data  []ClusterQuotaRecommendationListItem `json:"data"`
}

// ClusterQuotaRecommendationListItem is one CRQ recommendation row.
type ClusterQuotaRecommendationListItem struct {
	ID                 string                                     `json:"id,omitempty"`
	ClusterUUID        string                                     `json:"cluster_uuid"`
	ClusterQuotaName   string                                     `json:"cluster_quota_name"`
	RecommendationType string                                     `json:"recommendation_type"`
	RiskLevel          string                                     `json:"risk_level"`
	QuotaHard          *ClusterQuotaResourceValues                `json:"quota_hard,omitempty"`
	QuotaUsed          *QuotaUsed                                 `json:"quota_used,omitempty"`
	QuotaRecommended   *ClusterQuotaResourceValues                `json:"quota_recommended,omitempty"`
	Utilization        *ClusterQuotaUtilizationPercents           `json:"utilization,omitempty"`
	CapacityFreed      *QuotaCapacityFreedResponse                `json:"capacity_freed,omitempty"`
	EstimatedSavings   *money.MoneyAmount                         `json:"estimated_savings,omitempty"`
	Notifications      map[string]notifications.NotificationEntry `json:"notifications,omitempty"`
	Namespaces         []string                                   `json:"namespaces,omitempty"`
	Count              int                                        `json:"count,omitempty"`

	rawSavingsCents   *int64 // raw DB value for cursor pagination; not serialized
	rawSavingsSortKey *int64 // computed D8 savings key; nil means non-computable
	rawMaxUtilPercent *int64 // nullable GREATEST of public utilization columns; not serialized
	// Stored presence state is kept for reprojection: a missing authoritative
	// digest must be repaired from the current row, not from a zero snapshot.
	rawUsedSemantics    int16
	rawUsedInputMask    int16
	rawCapacityComplete bool
	// rawRiskLevel is the persisted risk_level: a projection can lower the
	// displayed RiskLevel, and the cursor must still carry the rank the SQL
	// ordered on (#1172).
	rawRiskLevel string
}

// GetClusterQuotaRecommendations handles GET /recommendations/openshift/cluster-quota/.
func GetClusterQuotaRecommendations(c echo.Context) error {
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

	orderCol, orderDir, orderErr := queryparams.ParseOrderBy(c, clusterQuotaAllowedOrderBy, clusterQuotaDefaultOrderBy, quotaDefaultOrderHow)
	if orderErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": orderErr.Error()})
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

	crqFilter := queryparams.FirstFilter(c, "cluster_quota_name")
	if crqFilter == "" {
		crqFilter = queryparams.FirstFilter(c, "cluster_resource_quota")
	}
	if crqFilter == "" {
		crqFilter = queryparams.FirstFilter(c, "crq")
	}
	typeFilter := queryparams.FirstFilter(c, "recommendation_type")
	riskFilter := queryparams.FirstFilter(c, "risk_level")
	namespaceFilter := queryparams.FirstFilter(c, "project")

	projection, projErr := resolveQuotaListProjection(c)
	if projErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": projErr.Error()})
	}

	ctx := c.Request().Context()
	clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
	if clusterScopeErr != nil {
		return respondClusterFilterScopeError(c, clusterScopeErr, "unable to resolve clusters for organization")
	}
	clusterFilter := clusterScope.Label()

	filterSQL := ""
	args := []any{orgID}
	argIdx := 2

	// #970: filter[cluster], filter[exact:cluster] and exclude[cluster] compose
	// here as a row predicate; before this only the first plain value was read.
	if predSQL, predArgs, next := clusterFilterScopeSQL(clusterScope, "cluster_uuid", argIdx); predSQL != "" {
		filterSQL += predSQL
		args = append(args, predArgs...)
		argIdx = next
	}
	// #752: server-owned cluster scope (composes with the client filter).
	{
		allowedClusters, scoped, scopeErr := dataClusterScope(ctx, orgID, get_user_permissions(c))
		if scopeErr != nil {
			hlog.Errorf("cluster-quota recommendations: cluster scope failed: %v", scopeErr)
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
	}
	// #998: cluster-grain rows aggregate every namespace on the cluster and
	// carry the cluster's whole namespace list, so a project grant does not
	// imply its parent cluster — a project-only identity gets no cluster-grain
	// data. Deny clause rather than an early return so the count, the grouped
	// branch and the CSV path all keep their correct empty shapes.
	if clusterGrainDenied(get_user_permissions(c)) {
		filterSQL += ` AND 1 = 0`
	}
	if crqFilter != "" {
		filterSQL += ` AND cluster_quota_name = $` + strconv.Itoa(argIdx)
		args = append(args, crqFilter)
		argIdx++
	}
	if typeFilter != "" {
		filterSQL += ` AND recommendation_type = $` + strconv.Itoa(argIdx)
		args = append(args, typeFilter)
		argIdx++
	}
	if riskFilter != "" {
		filterSQL += ` AND risk_level = $` + strconv.Itoa(argIdx)
		args = append(args, riskFilter)
		argIdx++
	}
	if namespaceFilter != "" {
		filterSQL += ` AND EXISTS (
			SELECT 1 FROM unnest(string_to_array(COALESCE(namespaces, ''), ',')) AS member(ns)
			WHERE trim(both ' ' from member.ns) = $` + strconv.Itoa(argIdx) + `
		)`
		args = append(args, namespaceFilter)
		argIdx++
	}

	if config.TagsFeatureEnabled() {
		tagFilters, tagErr := parseTagFiltersFromRequest(c)
		if tagErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": tagErr.Error()})
		}
		if len(tagFilters) > 0 {
			tagClause, tagArgs, nextIdx := model.TagFilterExistsClauseForCommaSeparatedNamespaces(
				orgID, "cluster_uuid", "namespaces", tagFilters, argIdx)
			if tagClause != "" {
				filterSQL += " AND " + tagClause
				args = append(args, tagArgs...)
				argIdx = nextIdx
			}
		}
	}

	groupByCluster := queryparams.GroupByField(c, "cluster")

	cursor, hasCursor, cursorErr := applyClusterQuotaCursor(c, orderCol, orderDir, groupByCluster)
	if cursorErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": cursorErr.Error()})
	}
	// Same restart rule as the namespace quota endpoint: a parseable cursor
	// rejected for this order/mode cannot retain an offset.
	if hasCursor || c.QueryParam("after") != "" {
		offset = 0
	}

	if groupByCluster {
		return getClusterQuotaRecommendationsGrouped(c, ctx, pool, hlog, orgID, filterSQL, args, argIdx, limit, offset, responseFormat, cursor, hasCursor)
	}

	countQuery := `SELECT COUNT(*) FROM cluster_quota_recommendation_sets WHERE org_id = $1` + filterSQL
	var total int
	if err := pool.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		hlog.Errorf("cluster-quota recommendation count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to count cluster-quota recommendations"})
	}

	query := `
		SELECT cluster_uuid, cluster_quota_name, recommendation_type, risk_level,
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			cpu_request_recommended, cpu_limit_recommended,
			memory_request_recommended, memory_limit_recommended,
			storage_request_hard, storage_request_used, storage_request_recommended,
			pods_hard, pods_used, pods_recommended,
			utilization_cpu_request_percent, utilization_memory_request_percent,
			utilization_storage_request_percent, utilization_pods_percent,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents, notification_codes, namespaces,
			used_semantics, used_input_mask, capacity_complete,
			` + quotaClusterSavingsSortKeySQL() + ` AS savings_sort_key
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1` + filterSQL

	if hasCursor {
		seekSQL, seekArgs, nextIdx, seekErr := clusterQuotaSeekSQL(orderCol, orderDir, cursor, cursor.OrderBy != "", argIdx)
		if seekErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": seekErr.Error()})
		}
		query += ` AND ` + seekSQL
		args = append(args, seekArgs...)
		argIdx = nextIdx
	}

	query += ` ORDER BY ` + clusterQuotaOrderNulls(orderCol, orderDir) +
		`, cluster_uuid ASC, cluster_quota_name ASC`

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
		hlog.Errorf("cluster-quota recommendation query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch cluster-quota recommendations"})
	}
	defer rows.Close()

	currencyCluster := resolveClusterFilterUUID(ctx, pool, orgID, clusterFilter)
	storedCurrency := costdata.DefaultCurrency
	currencyLoaded := false
	var loadCurrency quotaCurrencyLoader
	if projection.reproject {
		loadCurrency = func() string {
			if !currencyLoaded {
				storedCurrency = fetchClusterCurrency(ctx, orgID, currencyCluster)
				currencyLoaded = true
			}
			return storedCurrency
		}
	} else {
		storedCurrency = fetchClusterCurrency(ctx, orgID, currencyCluster)
		currencyLoaded = true
	}

	var data []ClusterQuotaRecommendationListItem
	for rows.Next() {
		item, scanErr := scanClusterQuotaListItem(rows, storedCurrency)
		if scanErr != nil {
			hlog.Errorf("scanning cluster-quota recommendation: %v", scanErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to read cluster-quota recommendations"})
		}
		data = append(data, item)
	}
	if err := rows.Err(); err != nil {
		hlog.Errorf("cluster-quota recommendation iteration failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch cluster-quota recommendations"})
	}

	if projection.reproject {
		cfg, cfgErr := engine.ResolveClusterQuotaRecConfig(ctx, pool, orgID)
		if cfgErr != nil {
			hlog.Errorf("resolve quota settings: %v", cfgErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to resolve quota settings"})
		}
		var reprojErr error
		data, reprojErr = applyClusterQuotaListReprojection(ctx, pool, orgID, cfg, projection, data, storedCurrency, loadCurrency)
		if reprojErr != nil {
			hlog.Errorf("cluster-quota list reprojection failed: %v", reprojErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to project cluster-quota recommendations"})
		}
	}

	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}
	for i := range data {
		convertAndPatchAmount(data[i].EstimatedSavings, rate, displayCurrency)
	}

	hasNext := false
	var nextCursor string
	if limit > 0 && len(data) > limit {
		hasNext = true
		last := data[limit-1]
		nextCursor = clusterQuotaNextCursor(orderCol, orderDir, last, clusterQuotaSortValue(last, orderCol))
		data = data[:limit]
	}

	resp := ClusterQuotaRecommendationListResponse{}
	resp.Meta.Count = total
	resp.Meta.Limit = limit
	resp.Meta.Offset = offset
	resp.Meta.HasNext = hasNext
	resp.Meta.NextCursor = nextCursor
	resp.Meta.Currency = displayCurrency
	resp.Links = buildLinks(c.Request(), total, limit, offset)
	finalizeListLinks(&resp.Links, c.Request(), limit, hasNext, nextCursor)
	resp.Data = data
	if resp.Data == nil {
		resp.Data = []ClusterQuotaRecommendationListItem{}
	}
	if responseFormat == listoptions.ResponseFormatCSV {
		return streamCSV(c, csvFilename("cluster-quota-recommendations"), func(ctx context.Context, w io.Writer) error {
			return generateClusterQuotaRecCSV(ctx, w, resp.Data)
		})
	}
	return c.JSON(http.StatusOK, resp)
}

func getClusterQuotaRecommendationsGrouped(
	c echo.Context,
	ctx context.Context,
	pool *pgxpool.Pool,
	hlog *logrus.Entry,
	orgID string,
	filterSQL string,
	args []any,
	argIdx, limit, offset int,
	responseFormat string,
	cursor ClusterQuotaCursor,
	hasCursor bool,
) error {
	countQuery := `SELECT COUNT(DISTINCT cluster_uuid::text) FROM cluster_quota_recommendation_sets WHERE org_id = $1` + filterSQL
	var total int
	if err := pool.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		hlog.Errorf("cluster-quota recommendation group count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to count cluster-quota recommendation groups"})
	}

	innerQuery := quotaClusterGroupedInnerQuery(filterSQL)

	query := `SELECT group_key, row_count, cpu_freed, mem_freed, storage_freed, pods_freed, savings_cents
		FROM (` + innerQuery + `) crq_groups`

	if hasCursor && cursor.GroupKey != "" {
		query += ` WHERE group_key > $` + strconv.Itoa(argIdx)
		args = append(args, cursor.GroupKey)
		argIdx++
	}

	query += ` ORDER BY group_key ASC`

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
		hlog.Errorf("cluster-quota recommendation group query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch cluster-quota recommendation groups"})
	}
	defer rows.Close()

	storedCurrency := fetchClusterCurrency(ctx, orgID, "")
	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	groupRate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	groupDisplayCurrency := userCurrency
	if groupRate == costdata.PPBIdentity && storedCurrency != userCurrency {
		groupDisplayCurrency = storedCurrency
	}

	var data []ClusterQuotaRecommendationListItem
	for rows.Next() {
		var groupKey string
		var count int
		var cpuMillicoresFreed, memFreed, storageFreed, podsFreed, savingsCents sql.NullInt64
		if err := rows.Scan(&groupKey, &count, &cpuMillicoresFreed, &memFreed, &storageFreed, &podsFreed, &savingsCents); err != nil {
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to read cluster-quota recommendation groups"})
		}
		item := ClusterQuotaRecommendationListItem{
			ClusterUUID: groupKey,
			Count:       count,
		}
		// #1224: serve the stored unit — millicores — and let the consumer divide.
		item.CapacityFreed = quotaCapacityFreedFromGroupedTotals(cpuMillicoresFreed, memFreed, storageFreed, podsFreed)
		if savingsCents.Valid {
			cents := savingsCents.Int64
			rowStoredCurrency := fetchClusterCurrency(ctx, orgID, groupKey)
			rowRate := fetchExchangeRate(ctx, orgID, rowStoredCurrency, userCurrency)
			rowDisplayCurrency := userCurrency
			if rowRate == costdata.PPBIdentity && rowStoredCurrency != userCurrency {
				rowDisplayCurrency = rowStoredCurrency
			}
			item.EstimatedSavings = money.FormatCentsToAmountPtr(&cents, rowStoredCurrency)
			convertAndPatchAmount(item.EstimatedSavings, rowRate, rowDisplayCurrency)
		}
		data = append(data, item)
	}

	hasNext := false
	var nextCursor string
	if limit > 0 && len(data) > limit {
		hasNext = true
		last := data[limit-1]
		nextCursor = clusterQuotaGroupNextCursor(last.ClusterUUID)
		data = data[:limit]
	}

	resp := ClusterQuotaRecommendationListResponse{}
	resp.Meta.Count = total
	resp.Meta.Limit = limit
	resp.Meta.Offset = offset
	resp.Meta.HasNext = hasNext
	resp.Meta.NextCursor = nextCursor
	resp.Meta.Currency = groupDisplayCurrency
	resp.Links = buildLinks(c.Request(), total, limit, offset)
	finalizeListLinks(&resp.Links, c.Request(), limit, hasNext, nextCursor)
	resp.Data = data
	if resp.Data == nil {
		resp.Data = []ClusterQuotaRecommendationListItem{}
	}
	if responseFormat == listoptions.ResponseFormatCSV {
		return streamCSV(c, csvFilename("cluster-quota-recommendations"), func(ctx context.Context, w io.Writer) error {
			return generateClusterQuotaRecCSV(ctx, w, resp.Data)
		})
	}
	return c.JSON(http.StatusOK, resp)
}

type clusterQuotaRowScanner interface {
	Scan(dest ...any) error
}

func scanClusterQuotaListItem(rows clusterQuotaRowScanner, currency string) (ClusterQuotaRecommendationListItem, error) {
	var item ClusterQuotaRecommendationListItem
	var cpuReqHard, cpuLimHard, memReqHard, memLimHard sql.NullInt64
	var cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed sql.NullInt64
	var cpuReqRec, cpuLimRec, memReqRec, memLimRec sql.NullInt64
	var storageHard, storageUsed, storageRec sql.NullInt64
	var podsHard, podsUsed, podsRec sql.NullInt64
	var cpuReqUtil, memReqUtil, storageUtil, podsUtil sql.NullInt64
	var cpuMillicoresFreed, memFreed, storageFreed, podsFreed sql.NullInt64
	var savings sql.NullInt64
	var savingsSortKey sql.NullInt64
	var notifCodes []int16
	var namespacesRaw sql.NullString
	var usedSemantics, usedInputMask int16
	var capacityComplete bool

	err := rows.Scan(
		&item.ClusterUUID, &item.ClusterQuotaName, &item.RecommendationType, &item.RiskLevel,
		&cpuReqHard, &cpuLimHard, &memReqHard, &memLimHard,
		&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
		&cpuReqRec, &cpuLimRec, &memReqRec, &memLimRec,
		&storageHard, &storageUsed, &storageRec,
		&podsHard, &podsUsed, &podsRec,
		&cpuReqUtil, &memReqUtil, &storageUtil, &podsUtil,
		&cpuMillicoresFreed, &memFreed, &storageFreed, &podsFreed, &savings, &notifCodes, &namespacesRaw,
		&usedSemantics, &usedInputMask, &capacityComplete, &savingsSortKey,
	)
	if err != nil {
		return item, err
	}

	// #1172: same rule as /quota — the cursor encodes the persisted rank.
	item.rawRiskLevel = item.RiskLevel
	item.rawUsedSemantics = usedSemantics
	item.rawUsedInputMask = usedInputMask
	item.rawCapacityComplete = capacityComplete
	item.QuotaHard = clusterQuotaValuesFromNull(cpuReqHard, cpuLimHard, memReqHard, memLimHard, storageHard, podsHard)
	item.QuotaUsed = quotaUsedFromStored(usedSemantics, usedInputMask,
		[6]sql.NullInt64{cpuReqHard, cpuLimHard, memReqHard, memLimHard, storageHard, podsHard},
		[6]sql.NullInt64{cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed, storageUsed, podsUsed},
	)
	item.QuotaRecommended = clusterQuotaValuesFromNull(cpuReqRec, cpuLimRec, memReqRec, memLimRec, storageRec, podsRec)
	item.Utilization = clusterQuotaUtilFromNull(cpuReqUtil, memReqUtil, storageUtil, podsUtil)
	item.rawMaxUtilPercent = maxNullInt64(cpuReqUtil, memReqUtil, storageUtil, podsUtil)
	// #1224: one presence rule for both quota families — an all-zero tuple is
	// not a capacity claim. #1233 D7: a complete optional zero is still present.
	publicComplete := quotaPublicCompleteFromStored(usedSemantics, capacityComplete, item.QuotaUsed)
	item.CapacityFreed = quotaCapacityFreedFromStored(
		usedSemantics, cpuMillicoresFreed, memFreed, storageFreed, podsFreed, capacityComplete, item.QuotaUsed,
	)
	item.rawSavingsSortKey = nullInt64Ptr(savingsSortKey)
	if savings.Valid {
		v := savings.Int64
		item.rawSavingsCents = &v
		// Incomplete public inputs suppress even a stale positive value.
		// Complete public inputs expose the stored value, including a priced
		// zero; SQL NULL never reaches this branch.
		if publicComplete {
			item.EstimatedSavings = money.FormatCentsToAmountPtr(&v, currency)
		}
	}
	item.Notifications = notifications.MapToKruizeFormat(notifCodes)
	item.Namespaces = clusterQuotaNamespacesFromDB(namespacesRaw)
	if item.Count == 0 && item.ClusterUUID != "" && item.ClusterQuotaName != "" {
		item.ID = model.NativeClusterQuotaID(item.ClusterUUID, item.ClusterQuotaName)
	}
	return item, nil
}

func clusterQuotaNamespacesFromDB(raw sql.NullString) []string {
	if !raw.Valid {
		return nil
	}
	parts := strings.Split(raw.String, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func clusterQuotaValuesFromNull(cpuReq, cpuLim, memReq, memLim, storage, pods sql.NullInt64) *ClusterQuotaResourceValues {
	if !cpuReq.Valid && !cpuLim.Valid && !memReq.Valid && !memLim.Valid && !storage.Valid && !pods.Valid {
		return nil
	}
	return &ClusterQuotaResourceValues{
		CPURequestMillicores: nullInt64Ptr(cpuReq),
		CPULimitMillicores:   nullInt64Ptr(cpuLim),
		MemoryRequestBytes:   nullInt64Ptr(memReq),
		MemoryLimitBytes:     nullInt64Ptr(memLim),
		StorageRequestBytes:  nullInt64Ptr(storage),
		Pods:                 nullInt64Ptr(pods),
	}
}

func clusterQuotaUtilFromNull(cpuReq, memReq, storage, pods sql.NullInt64) *ClusterQuotaUtilizationPercents {
	if !cpuReq.Valid && !memReq.Valid && !storage.Valid && !pods.Valid {
		return nil
	}
	return &ClusterQuotaUtilizationPercents{
		CPURequestPercent:     intPercentToFloat64Ptr(cpuReq),
		MemoryRequestPercent:  intPercentToFloat64Ptr(memReq),
		StorageRequestPercent: intPercentToFloat64Ptr(storage),
		PodsPercent:           intPercentToFloat64Ptr(pods),
	}
}

func intPercentToFloat64Ptr(v sql.NullInt64) *float64 {
	if !v.Valid {
		return nil
	}
	pct := float64(v.Int64)
	return &pct
}
