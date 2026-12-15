package api

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/notifications"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
)

const defaultNodeUtilLimit = 10

const nodeUtilizationDeprecationMsg = `This path is deprecated. Use GET /api/cost-management/v1/recommendations/openshift/nodes for node CPU/memory utilization recommendations.`

var nodeUtilAllowedOrderBy = map[string]string{
	"node":                          "f.node",
	"node_name":                     "f.node",
	"cluster_uuid":                  "f.cluster_uuid",
	"estimated_monthly_savings":     "sort_savings",
	"estimated_monthly_savings_usd": "sort_savings", // deprecated alias
	"cpu_util_p95":                  "sort_cpu_util_p95",
	"mem_util_p95":                  "sort_mem_util_p95",
	"pod_count":                     "sort_pod_count",
	"fleet_reduction":               "sort_fleet_reduction",
	"category":                      "sort_category",
}

const (
	nodeUtilDefaultOrderBy  = "estimated_monthly_savings"
	nodeUtilDefaultOrderHow = listoptions.OrderDesc
	nodeUtilPrimaryTerm     = "medium"
	nodeUtilPrimaryEngine   = "cost"
)

type nodeUtilRow struct {
	Node                        string
	ClusterUUID                 string
	InstanceType                sql.NullString
	MachineSetName              sql.NullString
	NodeRole                    sql.NullString
	Term                        string
	Engine                      string
	CPUUtilP50                  float32
	CPUUtilP95                  float32
	MemUtilP50                  float32
	MemUtilP95                  float32
	CPUOvercommitRatio          float32
	Category                    string
	IdleState                   string
	StrandedResource            *string
	PodCount                    int64
	PodCapacity                 sql.NullInt64
	TrendSlope                  float32
	RecommendedCPUCores         sql.NullFloat64
	RecommendedMemoryGiB        sql.NullFloat64
	NodeCountReduction          int
	EstimatedMonthlySavings     sql.NullInt64
	NotificationCodes           []int16
	SuggestedInstanceType       sql.NullString
	InstanceTypeReason          sql.NullString
	ConfidenceLevel             sql.NullFloat64
	DataDays                    sql.NullInt32
	UpdatedAt                   time.Time
	ExplDataDays                sql.NullInt32
	ExplTargetUtilizationBP     sql.NullInt32
	ExplCurrentCPUMC            sql.NullInt64
	ExplCurrentMemKiB           sql.NullInt64
	ExplMaxCPUUsageP95MC        sql.NullInt64
	ExplMaxMemUsageP95KiB       sql.NullInt64
	ExplPodSchedulingHeadroomBP sql.NullInt32
	ExplEMAImbalanceBP          sql.NullInt32
	ExplConsolidationApplied    sql.NullBool
	ExplSizingFormula           sql.NullString
}

const nodeUtilExplSelect = `,
			f.expl_data_days, f.expl_target_utilization_bp,
			f.expl_current_cpu_mc, f.expl_current_mem_kib,
			f.expl_max_cpu_usage_p95_mc, f.expl_max_mem_usage_p95_kib,
			f.expl_pod_scheduling_headroom_bp, f.expl_ema_imbalance_bp,
			f.expl_consolidation_applied, f.expl_sizing_formula`

type nodeUtilKey struct {
	ClusterUUID string
	Node        string
}

// order_by sorting (all DB-backed via SQL ORDER BY on node_utilization_recommendation_sets):
//
//	node, estimated_monthly_savings (alias estimated_monthly_savings_usd),
//	cpu_util_p95, mem_util_p95, pod_count.
//
// Supported filters: cluster, node, term, engine, category
// (idle|overcommitted|stranded_cpu|stranded_memory|underutilized|optimized),
// instance_type, machineset_name.
func GetNodeUtilizationRecs(c echo.Context) error {
	return respondNodeUtilizationRecs(c, false)
}

// GetNodeUtilizationRecsLegacyPath handles GET /recommendations/openshift/nodes/utilization (deprecated alias).
func GetNodeUtilizationRecsLegacyPath(c echo.Context) error {
	return respondNodeUtilizationRecs(c, true)
}

func respondNodeUtilizationRecs(c echo.Context, deprecated bool) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	if deprecated {
		c.Response().Header().Set("Deprecation", "true")
		c.Response().Header().Set("Link", `</api/cost-management/v1/recommendations/openshift/nodes>; rel="alternate"`)
	}

	// #922: reject out-of-vocabulary group_by values before any resolution
	// work — an unknown field must 400, not silently fall through to the
	// ungrouped list.
	if err := queryparams.ValidateGroupBy(c, "cluster"); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}

	responseFormat, formatErr := resolveNodeUtilResponseFormat(c)
	if formatErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": formatErr.Error()})
	}

	limit := defaultNodeUtilLimit
	if v := strings.TrimSpace(c.QueryParam("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "invalid limit"})
		}
		if n < 0 {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "limit cannot be negative"})
		}
		if n == 0 {
			limit = defaultNodeUtilLimit
		} else if n > listoptions.MaxLimit {
			limit = listoptions.MaxLimit
		} else {
			limit = n
		}
	}
	limit = capNodeListLimit(limit)

	offset := 0
	if v := strings.TrimSpace(c.QueryParam("offset")); v != "" {
		o, err := strconv.Atoi(v)
		if err != nil || o < 0 {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "invalid offset"})
		}
		offset = o
	}
	if capErr := listoptions.ValidateMaxOffset(offset); capErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": capErr.Error()})
	}
	// #1172: a CSV export streams the whole set up to RECORD_LIMIT_CSV and
	// ignores the request offset; before this the export was the JSON page the
	// caller happened to ask for. The node cap still bounds the window, as it
	// does on the GPU time-slicing persisted path.
	if responseFormat == listoptions.ResponseFormatCSV {
		limit = capNodeListLimit(config.GetConfig().RecordLimitCSV)
		offset = 0
	}

	orderByKey, orderHow, err := queryparams.ParseOrderByAPIKey(c, nodeUtilAllowedOrderBy, nodeUtilDefaultOrderBy, nodeUtilDefaultOrderHow)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": err.Error(),
		})
	}
	orderCol := nodeUtilAllowedOrderBy[orderByKey]

	utilCursor, hasUtilCursor, utilCursorErr := applyNodeUtilCursor(c, orderCol)
	if utilCursorErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": utilCursorErr.Error()})
	}
	if hasUtilCursor {
		offset = 0
	}

	pool := database.GetPool()
	if pool == nil {
		hlog.Warnf("GetNodeUtilizationRecs: database pool unavailable")
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()

	// #970: the three-mode cluster contract (filter/exact/exclude, repeats
	// unioned) is resolved once here and applied as a SQL predicate. Before
	// this, only the first plain filter[cluster] value was read: exact and
	// exclude answered 200 with the page unfiltered.
	clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
	if clusterScopeErr != nil {
		return respondClusterFilterScopeError(c, clusterScopeErr, "unable to resolve clusters for organization")
	}

	termFilterRaw := queryparams.FirstFilter(c, "term")
	termFilter, termNormErr := queryparams.NormalizeRecommendationTermFilter(termFilterRaw)
	if termNormErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": termNormErr.Error()})
	}

	terms, termLoadErr := engine.LoadTermConfigCached(ctx, pool, orgID, "node")
	if termLoadErr != nil {
		hlog.Warnf("respondNodeUtilizationRecs: load term config failed: %v", termLoadErr)
		terms = engine.DefaultTermsForPlugin("node")
	}
	minDataDays := engine.MinDataDaysForTerm(terms, termFilter)

	allClusters, err := getClustersForOrg(ctx, orgID)
	if err != nil {
		hlog.Warnf("GetNodeUtilizationRecs: failed to resolve clusters: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to resolve clusters for organization",
		})
	}
	allowedClusters := filterClustersByRBAC(allClusters, userPerms)
	dataDaysAvailable := countNodeDigestDays(c, orgID, allowedClusters)
	if len(allowedClusters) == 0 {
		setRecommendationNoStore(c)
		// #1172: an empty scope is an empty answer, not a different content
		// type. A CSV export of nothing is a header-only body, the same shape
		// the RBAC-empty branch below returns.
		if responseFormat == listoptions.ResponseFormatCSV {
			return streamNodeUtilizationCSV(c, nil)
		}
		return c.JSON(http.StatusOK, model.NodeUtilizationListResponse{
			Meta: model.NodeUtilizationMeta{Count: 0, Limit: limit, Offset: offset, Currency: resolveListCurrencyFromRequest(c, orgID), DataDaysAvailable: dataDaysAvailable, MinDataDays: minDataDays},
			Data: []model.NodeUtilizationRec{},
		})
	}

	clusterFilter := clusterScope.Label()
	nodeSel := resolveNodeSelection(c)
	engineFilter := queryparams.FirstFilter(c, "engine")
	categoryVals := queryparams.IncludeValues(c, "category")
	instanceTypeFilter := queryparams.FirstFilter(c, "instance_type")
	machinesetFilter := queryparams.FirstFilter(c, "machineset_name")

	if engineFilter != "" && engineFilter != "cost" && engineFilter != "performance" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "invalid engine"})
	}

	baseFrom := `
		FROM node_recommendations nr
		WHERE nr.org_id = $1 AND nr.cluster_uuid::text = ANY($2)`

	args := []interface{}{orgID, allowedClusters}
	argIdx := 3

	if predSQL, predArgs, next := clusterFilterScopeSQL(clusterScope, "nr.cluster_uuid", argIdx); predSQL != "" {
		baseFrom += predSQL
		args = append(args, predArgs...)
		argIdx = next
	}
	// #1172: include/exact name the same set (a repeat unions), and exclude
	// subtracts from it. Before this only the first include value was read, so
	// filter[exact:node] and exclude[node] passed the gate and were dropped.
	nodeSQL, nodeArgs, nextArg := nodePredicateSQL("nr.node", nodeSel, argIdx)
	baseFrom += nodeSQL
	args = append(args, nodeArgs...)
	argIdx = nextArg
	if termFilter != "" {
		baseFrom += " AND nr.term = $" + strconv.Itoa(argIdx)
		args = append(args, termFilter)
		argIdx++
	}
	if engineFilter != "" {
		baseFrom += " AND nr.engine = $" + strconv.Itoa(argIdx)
		args = append(args, engineFilter)
		argIdx++
	}
	if len(categoryVals) > 0 {
		cats, catErr := model.NodeCategoryFilterValues(categoryVals)
		if catErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": catErr.Error()})
		}
		if len(cats) > 0 {
			baseFrom += " AND nr.category = ANY($" + strconv.Itoa(argIdx) + ")"
			args = append(args, cats)
			argIdx++
		}
	}
	if instanceTypeFilter != "" {
		baseFrom += " AND nr.instance_type = $" + strconv.Itoa(argIdx)
		args = append(args, instanceTypeFilter)
		argIdx++
	}
	if machinesetFilter != "" {
		baseFrom += " AND nr.machineset_name = $" + strconv.Itoa(argIdx)
		args = append(args, machinesetFilter)
		argIdx++
	}

	if restrictNodes, allowedNodes := openshiftNodeRBACScope(userPerms); restrictNodes {
		if len(allowedNodes) == 0 {
			setRecommendationNoStore(c)
			if responseFormat == listoptions.ResponseFormatCSV {
				return streamNodeUtilizationCSV(c, nil)
			}
			return c.JSON(http.StatusOK, model.NodeUtilizationListResponse{
				Meta: model.NodeUtilizationMeta{Count: 0, Limit: limit, Offset: offset, Currency: resolveListCurrencyFromRequest(c, orgID), DataDaysAvailable: dataDaysAvailable, MinDataDays: minDataDays},
				Data: []model.NodeUtilizationRec{},
			})
		}
		baseFrom += " AND nr.node = ANY($" + strconv.Itoa(argIdx) + ")"
		args = append(args, allowedNodes)
		argIdx++
	}

	if config.TagsFeatureEnabled() {
		tagFilters, tagErr := parseTagFiltersFromRequest(c)
		if tagErr != nil {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": tagErr.Error()})
		}
		if len(tagFilters) > 0 {
			// Nodes are included when any workload namespace on the cluster matches the tag filter.
			tagClause, tagArgs, nextIdx := model.TagFilterExistsClause(orgID, "nr.cluster_uuid", "", tagFilters, argIdx)
			if tagClause != "" {
				baseFrom += " AND " + tagClause
				args = append(args, tagArgs...)
				argIdx = nextIdx
			}
		}
	}

	if queryparams.GroupByField(c, "cluster") {
		return getNodeUtilizationRecsGrouped(
			c, ctx, pool, hlog, orgID, baseFrom, args, argIdx, limit, offset,
			clusterFilter, dataDaysAvailable, minDataDays, termFilter, engineFilter,
		)
	}

	countSQL := `
		SELECT COUNT(*) FROM (
			SELECT DISTINCT nr.cluster_uuid, nr.node` + baseFrom + `
		) node_keys`
	var totalCount int
	if err := pool.QueryRow(ctx, countSQL, args...).Scan(&totalCount); err != nil {
		hlog.Warnf("GetNodeUtilizationRecs: count query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to load node utilization recommendations",
		})
	}

	sortEngine := nodeUtilPrimaryEngine
	if engineFilter != "" {
		sortEngine = engineFilter
	}
	sortTerm := nodeUtilPrimaryTerm
	if termFilter != "" {
		sortTerm = termFilter
	}

	orderFragment := listoptions.SQLOrderByFragment(orderCol, orderHow)
	finalOrderCol := strings.ReplaceAll(orderCol, "f.", "np.")
	if finalOrderCol == orderCol {
		finalOrderCol = "np." + orderCol
	}
	pageLimit := limit
	if pageLimit > 0 {
		pageLimit++
	}
	nodeKeysSeek := ""
	pageArgs := append(append([]interface{}{}, args...), sortTerm, sortEngine)
	seekIdx := argIdx + 2
	if hasUtilCursor {
		sortCol := strings.ReplaceAll(orderCol, "f.", "nk.")
		if sortCol == orderCol {
			sortCol = "nk." + orderCol
		}
		tie := "(nk.cluster_uuid, nk.node)"
		// The page ORDER BY must end with this same cluster-then-node tail:
		// a node-only tie-break let a key already served satisfy the seek
		// again (duplicate) and excluded an unserved key whose cluster sorts
		// lower (missing) whenever the sort value tied or a node name repeated
		// across clusters (#1099).
		if len(utilCursor.SortValue) > 0 {
			sortVal, decodeErr := decodeCursorSortValue(utilCursor.SortValue)
			if decodeErr != nil {
				return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": decodeErr.Error()})
			}
			if orderHow == listoptions.OrderDesc {
				nodeKeysSeek = fmt.Sprintf(` WHERE ((%s) < $%d OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM $%d AND %s > ($%d, $%d)))`,
					sortCol, seekIdx, sortCol, sortCol, seekIdx, tie, seekIdx+1, seekIdx+2)
			} else {
				nodeKeysSeek = fmt.Sprintf(` WHERE ((%s) > $%d OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM $%d AND %s > ($%d, $%d)))`,
					sortCol, seekIdx, sortCol, sortCol, seekIdx, tie, seekIdx+1, seekIdx+2)
			}
			pageArgs = append(pageArgs, sortVal, utilCursor.ClusterUUID, utilCursor.Node)
			seekIdx += 3
		} else if utilCursor.OrderBy != "" {
			nodeKeysSeek = fmt.Sprintf(` WHERE ((%s) IS NULL AND %s > ($%d, $%d))`,
				sortCol, tie, seekIdx, seekIdx+1)
			pageArgs = append(pageArgs, utilCursor.ClusterUUID, utilCursor.Node)
			seekIdx += 2
		} else {
			nodeKeysSeek = fmt.Sprintf(` WHERE %s > ($%d, $%d)`, tie, seekIdx, seekIdx+1)
			pageArgs = append(pageArgs, utilCursor.ClusterUUID, utilCursor.Node)
			seekIdx += 2
		}
	}
	limitClause := ""
	if pageLimit > 0 {
		limitClause = ` LIMIT $` + strconv.Itoa(seekIdx)
		pageArgs = append(pageArgs, pageLimit)
		seekIdx++
		if !hasUtilCursor {
			limitClause += ` OFFSET $` + strconv.Itoa(seekIdx)
			pageArgs = append(pageArgs, offset)
		}
	}
	// Each sort key is the value of the row the response displays, not of the
	// requested term/engine pair: a node with no row for that pair used to sort
	// as NULL for every key while showing a different row's values, and a node
	// with the requested term but not the engine disagreed the same way. The
	// pick mirrors nodeUtilPrimaryScore — term match +2, engine match +1, ties
	// by term then engine, which is the row groupNodeUtilizationRows keeps
	// first in the detail leg's order (#1105).
	primaryScore := `((CASE WHEN f.term = $` + strconv.Itoa(argIdx) + ` THEN 2 ELSE 0 END) + (CASE WHEN f.engine = $` + strconv.Itoa(argIdx+1) + ` THEN 1 ELSE 0 END))`
	primaryPick := func(col string) string {
		return `(array_agg(` + col + ` ORDER BY ` + primaryScore + ` DESC, f.term ASC, f.engine ASC))[1]`
	}
	pageSQL := `
		WITH filtered AS (
			SELECT nr.*` + baseFrom + `
		),
		node_keys AS (
			SELECT f.cluster_uuid, f.node,
				` + primaryPick("f.estimated_savings_cents") + ` AS sort_savings,
				` + primaryPick("f.cpu_util_p95") + ` AS sort_cpu_util_p95,
				` + primaryPick("f.mem_util_p95") + ` AS sort_mem_util_p95,
				` + primaryPick("f.pod_count") + ` AS sort_pod_count,
				` + primaryPick("COALESCE(f.node_count_reduction, 0)") + ` AS sort_fleet_reduction,
				` + primaryPick("COALESCE(f.category, 'optimized')") + ` AS sort_category
			FROM filtered f
			GROUP BY f.cluster_uuid, f.node
		),
		node_page AS (
			SELECT nk.cluster_uuid, nk.node, nk.sort_savings, nk.sort_cpu_util_p95, nk.sort_mem_util_p95, nk.sort_pod_count, nk.sort_fleet_reduction, nk.sort_category FROM node_keys nk` + nodeKeysSeek + `
			ORDER BY ` + strings.ReplaceAll(orderFragment, "f.", "nk.") + `, nk.cluster_uuid ASC, nk.node ASC` + limitClause + `
		)
		SELECT f.node, f.cluster_uuid, f.instance_type, f.machineset_name, f.node_role, COALESCE(f.term, 'medium'), COALESCE(f.engine, 'cost'),
			COALESCE(f.cpu_util_p50, 0), COALESCE(f.cpu_util_p95, 0),
			COALESCE(f.mem_util_p50, 0), COALESCE(f.mem_util_p95, 0),
			COALESCE(f.cpu_overcommit_ratio, 0),
			COALESCE(f.category, 'optimized'),
			COALESCE(f.idle_state, 'active'),
			f.stranded_resource, COALESCE(f.pod_count, 0), f.pod_capacity,
			COALESCE(f.trend_slope, 0), COALESCE(f.notification_codes, '{}'),
			f.recommended_cpu_cores, f.recommended_memory_gib, COALESCE(f.node_count_reduction, 0),
			f.estimated_savings_cents,
			f.suggested_instance_type, f.instance_type_reason,
			f.confidence_level, f.data_days,
			COALESCE(f.updated_at, 'epoch'::timestamptz)` + nodeUtilExplSelect + `
		FROM filtered f
		INNER JOIN node_page np ON f.cluster_uuid = np.cluster_uuid AND f.node = np.node
		ORDER BY ` + finalOrderCol + ` ` + orderHow + ` NULLS LAST, f.cluster_uuid, f.node, f.term, f.engine`

	rows, err := pool.Query(ctx, pageSQL, pageArgs...)
	if err != nil {
		hlog.Warnf("GetNodeUtilizationRecs: query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to load node utilization recommendations",
		})
	}
	defer rows.Close()

	var rawRows []nodeUtilRow
	var scanErrors int
	for rows.Next() {
		var row nodeUtilRow
		err := rows.Scan(
			&row.Node, &row.ClusterUUID, &row.InstanceType, &row.MachineSetName, &row.NodeRole, &row.Term, &row.Engine,
			&row.CPUUtilP50, &row.CPUUtilP95,
			&row.MemUtilP50, &row.MemUtilP95,
			&row.CPUOvercommitRatio,
			&row.Category,
			&row.IdleState,
			&row.StrandedResource, &row.PodCount, &row.PodCapacity,
			&row.TrendSlope, &row.NotificationCodes,
			&row.RecommendedCPUCores, &row.RecommendedMemoryGiB, &row.NodeCountReduction,
			&row.EstimatedMonthlySavings,
			&row.SuggestedInstanceType, &row.InstanceTypeReason,
			&row.ConfidenceLevel, &row.DataDays,
			&row.UpdatedAt,
			&row.ExplDataDays, &row.ExplTargetUtilizationBP,
			&row.ExplCurrentCPUMC, &row.ExplCurrentMemKiB,
			&row.ExplMaxCPUUsageP95MC, &row.ExplMaxMemUsageP95KiB,
			&row.ExplPodSchedulingHeadroomBP, &row.ExplEMAImbalanceBP,
			&row.ExplConsolidationApplied, &row.ExplSizingFormula,
		)
		if err != nil {
			scanErrors++
			hlog.Warnf("GetNodeUtilizationRecs: scan failed (skipping row): %v", err)
			continue
		}
		rawRows = append(rawRows, row)
	}
	if err := rows.Err(); err != nil {
		hlog.Warnf("GetNodeUtilizationRecs: rows iteration failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to load node utilization recommendations",
		})
	}

	storedCurrency := fetchClusterCurrency(ctx, orgID, resolveClusterFilterUUID(ctx, pool, orgID, clusterFilter))
	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}
	pagedRecs := groupNodeUtilizationRows(rawRows, engineFilter, termFilter, false, storedCurrency)
	if shouldFilterListByProjection(c) {
		pagedRecs = filterNodeListByProjection(pagedRecs)
	}
	enrichFleetConsolidationNotifications(pagedRecs, rawRows, termFilter, engineFilter)
	if pagedRecs == nil {
		pagedRecs = []model.NodeUtilizationRec{}
	}

	// The cursor is built before the display-currency conversion: the seek
	// compares the same key column the page ordered by, so the boundary must
	// carry the value of the row the response displays (#1105).
	hasNext := limit > 0 && len(pagedRecs) > limit
	var nextCursor string
	if hasNext {
		last := pagedRecs[limit-1]
		sortVal := nodeUtilSortValue(last, orderByKey)
		nextCursor = nodeUtilNextCursor(last, sortVal, orderCol)
		pagedRecs = pagedRecs[:limit]
	}
	convertNodeUtilRecsAmounts(pagedRecs, rate, displayCurrency)

	resp := model.NodeUtilizationListResponse{
		Meta: model.NodeUtilizationMeta{
			Count:             totalCount,
			Limit:             limit,
			Offset:            offset,
			HasNext:           hasNext,
			NextCursor:        nextCursor,
			Currency:          displayCurrency,
			DataDaysAvailable: dataDaysAvailable,
			MinDataDays:       minDataDays,
		},
		Data:  pagedRecs,
		Links: buildUtilLinks(c.Request(), totalCount, limit, offset),
	}
	if hasNext && nextCursor != "" {
		q := c.Request().URL.Query()
		q.Set("limit", strconv.Itoa(limit))
		q.Del("offset")
		q.Set("after", nextCursor)
		params, _ := url.PathUnescape(q.Encode())
		resp.Links.Next = fmt.Sprintf("%s?%s", c.Request().URL.Path, params)
	}
	if !hasNext {
		// The offset builder above derives next from offset+limit<count and
		// would re-serve rows when followed on a cursor walk (#1100).
		resp.Links.Next = ""
	}
	if scanErrors > 0 {
		rowWord := "rows"
		if scanErrors == 1 {
			rowWord = "row"
		}
		resp.Meta.Warnings = append(resp.Meta.Warnings, fmt.Sprintf("%d %s could not be read", scanErrors, rowWord))
	}
	if deprecated {
		resp.Meta.Warnings = append([]string{nodeUtilizationDeprecationMsg}, resp.Meta.Warnings...)
	}
	// #828 (V16-01): the data-derived tag-key catalog scopes to the caller's
	// server-owned cluster set — the list is already in hand from the data
	// query, so this adds no query.
	attachTagWarningsToNodeUtil(&resp, c, orgID, len(pagedRecs),
		staticTagWarningScope(userPerms, rbac.ResolveScope(userPerms).Clusters.Narrowed(), allowedClusters))
	resp.Warnings = resp.Meta.Warnings

	setRecommendationNoStore(c)
	if responseFormat == listoptions.ResponseFormatCSV {
		return streamNodeUtilizationCSV(c, flattenNodeUtilizationForCSV(pagedRecs))
	}
	return c.JSON(http.StatusOK, resp)
}

// countNodeDigestDays returns the number of distinct days present in daily_node_digests
// for the given org_id and (optionally) a set of allowed cluster UUIDs from RBAC filtering.
func countNodeDigestDays(ctx echo.Context, orgID string, clusterUUIDs []string) int {
	pool := database.GetPool()
	if pool == nil {
		return 0
	}
	if len(clusterUUIDs) == 0 {
		return 0
	}
	var count int
	err := pool.QueryRow(ctx.Request().Context(),
		`SELECT COUNT(DISTINCT bucket_date) FROM daily_node_digests WHERE org_id = $1 AND cluster_uuid::text = ANY($2) AND schedule_type = 'all_hours'`,
		orgID, clusterUUIDs,
	).Scan(&count)
	if err != nil {
		return 0
	}
	return count
}

func resolveNodeUtilResponseFormat(c echo.Context) (string, error) {
	return listoptions.ResolveResponseFormat(c.Request().Header.Get("Accept"), c.QueryParam("format"))
}

type nodeUtilCSVRow struct {
	Node                         string
	ClusterUUID                  string
	InstanceType                 string
	MachineSetName               string
	NodeRole                     string
	RecommendationType           string
	SuggestedInstanceType        string
	InstanceTypeReason           string
	Term                         string
	Engine                       string
	Category                     string
	CPUUtilP50                   float32
	CPUUtilP95                   float32
	MemUtilP50                   float32
	MemUtilP95                   float32
	CPUOvercommitRatio           float32
	TrendSlope                   float32
	PodCount                     int64
	PodCapacity                  string
	PodSchedulingHeadroom        string
	RecommendedCPUCores          float32
	RecommendedMemoryGiB         float32
	NodeCountReduction           int
	EstimatedMonthlySavings      string
	EstimatedMonthlySavingsUnits string
	UpdatedAt                    string
	NotificationCodes            string
}

func flattenNodeUtilizationForCSV(recs []model.NodeUtilizationRec) []nodeUtilCSVRow {
	var rows []nodeUtilCSVRow
	for _, rec := range recs {
		for termKey, termRec := range rec.RecommendationTerms {
			if termRec.RecommendationEngines == nil {
				continue
			}
			term := strings.TrimSuffix(termKey, "_term")
			for _, eng := range []struct {
				name string
				rec  *model.NodeUtilizationEngineRec
			}{
				{"cost", termRec.RecommendationEngines.Cost},
				{"performance", termRec.RecommendationEngines.Performance},
			} {
				if eng.rec == nil {
					continue
				}
				savings, savingsUnits := "", ""
				if eng.rec.EstimatedMonthlySavings != nil {
					savings = eng.rec.EstimatedMonthlySavings.Value
					savingsUnits = eng.rec.EstimatedMonthlySavings.Units
				}
				rows = append(rows, nodeUtilCSVRow{
					Node:                         rec.Node,
					ClusterUUID:                  rec.ClusterUUID,
					InstanceType:                 rec.InstanceType,
					MachineSetName:               rec.MachineSetName,
					NodeRole:                     rec.NodeRole,
					RecommendationType:           rec.RecommendationType,
					SuggestedInstanceType:        rec.SuggestedInstanceType,
					InstanceTypeReason:           rec.InstanceTypeReason,
					Term:                         term,
					Engine:                       eng.name,
					Category:                     rec.Classification.Category,
					CPUUtilP50:                   rec.Metrics.CPUUtilP50,
					CPUUtilP95:                   rec.Metrics.CPUUtilP95,
					MemUtilP50:                   rec.Metrics.MemUtilP50,
					MemUtilP95:                   rec.Metrics.MemUtilP95,
					CPUOvercommitRatio:           rec.CPUOvercommitRatio,
					TrendSlope:                   rec.TrendSlope,
					PodCount:                     rec.PodCount,
					PodCapacity:                  formatOptionalInt64(rec.PodCapacity),
					PodSchedulingHeadroom:        formatOptionalFloat32(rec.PodSchedulingHeadroom),
					RecommendedCPUCores:          eng.rec.RecommendedCPUCores,
					RecommendedMemoryGiB:         eng.rec.RecommendedMemoryGiB,
					NodeCountReduction:           eng.rec.NodeCountReduction,
					EstimatedMonthlySavings:      savings,
					EstimatedMonthlySavingsUnits: savingsUnits,
					UpdatedAt:                    eng.rec.UpdatedAt,
					NotificationCodes:            notificationMapCodesStr(eng.rec.Notifications),
				})
			}
		}
	}
	return rows
}

func streamNodeUtilizationCSV(c echo.Context, rows []nodeUtilCSVRow) error {
	filename := "node-utilization-" + time.Now().Format("20060102")
	c.Response().Header().Set(echo.HeaderContentType, "text/csv")
	c.Response().Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%s.csv", filename))
	pipeReader, pipeWriter := io.Pipe()
	go func() {
		var genErr error
		defer func() {
			if genErr != nil {
				_ = pipeWriter.CloseWithError(genErr)
			} else {
				_ = pipeWriter.Close()
			}
		}()
		w := csv.NewWriter(pipeWriter)
		genErr = w.Write([]string{
			"node", "cluster_uuid", "instance_type", "machineset_name", "node_role", "recommendation_type",
			"suggested_instance_type", "instance_type_reason", "term", "engine",
			"category",
			"cpu_util_p50", "cpu_util_p95", "mem_util_p50", "mem_util_p95",
			"cpu_overcommit_ratio", "trend_slope",
			"pod_count", "pod_capacity", "pod_scheduling_headroom",
			"recommended_cpu_cores", "recommended_memory_gib", "node_count_reduction",
			"estimated_monthly_savings_value", "estimated_monthly_savings_units",
			"updated_at", "notification_codes",
		})
		if genErr != nil {
			return
		}
		for _, row := range rows {
			genErr = w.Write(sanitizeCSVRow([]string{
				row.Node,
				row.ClusterUUID,
				row.InstanceType,
				row.MachineSetName,
				row.NodeRole,
				row.RecommendationType,
				row.SuggestedInstanceType,
				row.InstanceTypeReason,
				row.Term,
				row.Engine,
				row.Category,
				fmt.Sprintf("%g", row.CPUUtilP50),
				fmt.Sprintf("%g", row.CPUUtilP95),
				fmt.Sprintf("%g", row.MemUtilP50),
				fmt.Sprintf("%g", row.MemUtilP95),
				fmt.Sprintf("%g", row.CPUOvercommitRatio),
				fmt.Sprintf("%g", row.TrendSlope),
				strconv.FormatInt(row.PodCount, 10),
				row.PodCapacity,
				row.PodSchedulingHeadroom,
				fmt.Sprintf("%g", row.RecommendedCPUCores),
				fmt.Sprintf("%g", row.RecommendedMemoryGiB),
				strconv.Itoa(row.NodeCountReduction),
				row.EstimatedMonthlySavings,
				row.EstimatedMonthlySavingsUnits,
				row.UpdatedAt,
				row.NotificationCodes,
			}))
			if genErr != nil {
				return
			}
		}
		w.Flush()
		genErr = w.Error()
	}()
	return c.Stream(http.StatusOK, "text/csv", pipeReader)
}

func groupNodeUtilizationRows(rows []nodeUtilRow, engineFilter, termFilter string, includeExplanation bool, currency string) []model.NodeUtilizationRec {
	if len(rows) == 0 {
		return nil
	}

	type grouped struct {
		rec     model.NodeUtilizationRec
		primary *nodeUtilRow
		order   int
	}

	groups := make(map[nodeUtilKey]*grouped)
	order := make([]nodeUtilKey, 0)

	for i, row := range rows {
		if engineFilter != "" && row.Engine != engineFilter {
			continue
		}
		if termFilter != "" && row.Term != termFilter {
			continue
		}

		key := nodeUtilKey{ClusterUUID: row.ClusterUUID, Node: row.Node}
		g, exists := groups[key]
		if !exists {
			g = &grouped{order: i}
			groups[key] = g
			order = append(order, key)
		}

		if g.primary == nil || nodeUtilPrimaryScore(&rows[i], termFilter, engineFilter) > nodeUtilPrimaryScore(g.primary, termFilter, engineFilter) {
			g.primary = &rows[i]
		}

		termKey := model.NodeUtilTermAPIKey(row.Term)
		if g.rec.RecommendationTerms == nil {
			g.rec.RecommendationTerms = make(map[string]model.NodeUtilizationTermRec)
		}
		termRec := g.rec.RecommendationTerms[termKey]
		if termRec.RecommendationEngines == nil {
			termRec.RecommendationEngines = &model.NodeUtilizationEngines{}
		}

		engineRec := nodeUtilRowToEngineRec(row, includeExplanation, currency)
		switch row.Engine {
		case "cost":
			termRec.RecommendationEngines.Cost = engineRec
		case "performance":
			termRec.RecommendationEngines.Performance = engineRec
		}
		if row.ConfidenceLevel.Valid {
			termRec.ConfidenceLevel = float32(row.ConfidenceLevel.Float64)
		}
		if row.DataDays.Valid {
			termRec.DataDays = int(row.DataDays.Int32)
		}
		g.rec.RecommendationTerms[termKey] = termRec
	}

	out := make([]model.NodeUtilizationRec, 0, len(order))
	for _, key := range order {
		g := groups[key]
		if g.primary == nil {
			continue
		}
		p := g.primary
		g.rec.PrimaryTerm = p.Term
		g.rec.PrimaryEngine = p.Engine
		g.rec.Node = p.Node
		g.rec.ClusterUUID = p.ClusterUUID
		if p.InstanceType.Valid {
			g.rec.InstanceType = p.InstanceType.String
		}
		if p.MachineSetName.Valid {
			g.rec.MachineSetName = p.MachineSetName.String
		}
		if p.NodeRole.Valid {
			g.rec.NodeRole = p.NodeRole.String
		}
		if p.NodeRole.Valid {
			g.rec.NodeRole = p.NodeRole.String
		}
		if p.SuggestedInstanceType.Valid {
			g.rec.SuggestedInstanceType = p.SuggestedInstanceType.String
		}
		if p.InstanceTypeReason.Valid {
			g.rec.InstanceTypeReason = p.InstanceTypeReason.String
		}
		g.rec.RecommendationType = "cpu_memory_utilization"
		category := p.Category
		if category == "" {
			category = "optimized"
		}
		g.rec.Classification = model.NodeUtilizationClassification{
			Category: category,
		}
		g.rec.Metrics = model.NodeUtilizationMetrics{
			CPUUtilP50: p.CPUUtilP50,
			CPUUtilP95: p.CPUUtilP95,
			MemUtilP50: p.MemUtilP50,
			MemUtilP95: p.MemUtilP95,
		}
		g.rec.PodCount = p.PodCount
		g.rec.PodCapacity = nullInt64Ptr(p.PodCapacity)
		g.rec.PodSchedulingHeadroom = computePodSchedulingHeadroom(p.PodCount, p.PodCapacity)
		g.rec.CPUOvercommitRatio = p.CPUOvercommitRatio
		g.rec.TrendSlope = p.TrendSlope
		g.rec.ID = model.NativeNodeID(p.ClusterUUID, p.Node)
		out = append(out, g.rec)
	}
	return out
}

func nodeUtilPrimaryScore(row *nodeUtilRow, termFilter, engineFilter string) int {
	if row == nil {
		return -1
	}
	primaryTerm := nodeUtilPrimaryTerm
	if termFilter != "" {
		primaryTerm = termFilter
	}
	primaryEngine := nodeUtilPrimaryEngine
	if engineFilter != "" {
		primaryEngine = engineFilter
	}
	score := 0
	if row.Term == primaryTerm {
		score += 2
	}
	if row.Engine == primaryEngine {
		score += 1
	}
	return score
}

func nodeUtilRowToEngineRec(row nodeUtilRow, includeExplanation bool, currency string) *model.NodeUtilizationEngineRec {
	rec := &model.NodeUtilizationEngineRec{
		NodeCountReduction: row.NodeCountReduction,
		Notifications:      notifications.MapToKruizeFormatForNode(row.NotificationCodes, row.StrandedResource, "", 0),
		UpdatedAt:          row.UpdatedAt.Format(time.RFC3339),
	}
	if row.RecommendedCPUCores.Valid {
		rec.RecommendedCPUCores = float32(row.RecommendedCPUCores.Float64)
	}
	if row.RecommendedMemoryGiB.Valid {
		rec.RecommendedMemoryGiB = float32(row.RecommendedMemoryGiB.Float64)
	}
	if row.EstimatedMonthlySavings.Valid {
		rec.EstimatedMonthlySavings = money.FormatCentsToAmountPtr(&row.EstimatedMonthlySavings.Int64, currency)
	}
	if includeExplanation {
		var confidence *float32
		if row.ConfidenceLevel.Valid {
			v := float32(row.ConfidenceLevel.Float64)
			confidence = &v
		}
		rec.Explanation = model.BuildNodeExplanationAPI(
			confidence,
			nullInt32ToIntPtr(row.ExplDataDays),
			nullInt32Ptr(row.ExplTargetUtilizationBP),
			nullInt32Ptr(row.ExplPodSchedulingHeadroomBP),
			nullInt32Ptr(row.ExplEMAImbalanceBP),
			nullInt64Ptr(row.ExplCurrentCPUMC),
			nullInt64Ptr(row.ExplMaxCPUUsageP95MC),
			nullInt64Ptr(row.ExplCurrentMemKiB),
			nullInt64Ptr(row.ExplMaxMemUsageP95KiB),
			nullBoolPtr(row.ExplConsolidationApplied),
			nullStringPtr(row.ExplSizingFormula),
		)
	}
	return rec
}

func buildUtilLinks(r *http.Request, total, limit, offset int) model.PaginationLinks {
	return model.PaginationLinks{
		First:    buildLinkURL(r, 0, limit),
		Previous: buildPrevLink(r, offset, limit),
		Next:     buildNextLink(r, offset, limit, total),
		Last:     buildLinkURL(r, lastPageOffset(total, limit), limit),
	}
}

func buildLinkURL(r *http.Request, offset, limit int) string {
	q := r.URL.Query()
	// Offset links must not carry a cursor; a hybrid URL points at a page
	// that is neither the requested offset nor the cursor's continuation
	// (#1100).
	q.Del("after")
	q.Set("offset", strconv.Itoa(offset))
	q.Set("limit", strconv.Itoa(limit))
	params, _ := url.PathUnescape(q.Encode())
	return fmt.Sprintf("%s?%s", r.URL.Path, params)
}

func buildPrevLink(r *http.Request, offset, limit int) string {
	if offset <= 0 || limit <= 0 {
		return ""
	}
	prev := offset - limit
	if prev < 0 {
		prev = 0
	}
	return buildLinkURL(r, prev, limit)
}

func buildNextLink(r *http.Request, offset, limit, total int) string {
	if limit <= 0 || offset+limit >= total {
		return ""
	}
	return buildLinkURL(r, offset+limit, limit)
}

func lastPageOffset(total, limit int) int {
	if total <= 0 || limit <= 0 {
		return 0
	}
	return ((total - 1) / limit) * limit
}

// computePodSchedulingHeadroom returns (capacity - count) / capacity when capacity is known.
func computePodSchedulingHeadroom(podCount int64, podCapacity sql.NullInt64) *float32 {
	if !podCapacity.Valid || podCapacity.Int64 <= 0 {
		return nil
	}
	h := float32(podCapacity.Int64-podCount) / float32(podCapacity.Int64)
	return &h
}

func formatOptionalInt64(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

func formatOptionalFloat32(v *float32) string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%g", *v)
}

type nodeUtilFleetKey struct {
	clusterUUID    string
	machineSetName string
}

// enrichFleetConsolidationNotifications adds MachineSet-scoped fleet consolidation text to API notifications.
func enrichFleetConsolidationNotifications(recs []model.NodeUtilizationRec, rawRows []nodeUtilRow, termFilter, engineFilter string) {
	if len(recs) == 0 {
		return
	}
	term := nodeUtilPrimaryTerm
	if termFilter != "" {
		term = termFilter
	}
	engine := nodeUtilPrimaryEngine
	if engineFilter != "" {
		engine = engineFilter
	}

	totals := make(map[nodeUtilFleetKey]int)
	for _, row := range rawRows {
		if row.Term != term || row.Engine != engine {
			continue
		}
		if !row.MachineSetName.Valid || row.MachineSetName.String == "" || row.NodeCountReduction <= 0 {
			continue
		}
		k := nodeUtilFleetKey{clusterUUID: row.ClusterUUID, machineSetName: row.MachineSetName.String}
		totals[k] += row.NodeCountReduction
	}

	for i := range recs {
		if recs[i].MachineSetName == "" {
			continue
		}
		fleetTotal := totals[nodeUtilFleetKey{clusterUUID: recs[i].ClusterUUID, machineSetName: recs[i].MachineSetName}]
		if fleetTotal <= 0 {
			continue
		}
		termKey := model.NodeUtilTermAPIKey(term)
		termRec, ok := recs[i].RecommendationTerms[termKey]
		if !ok || termRec.RecommendationEngines == nil {
			continue
		}
		var engRec *model.NodeUtilizationEngineRec
		switch engine {
		case "performance":
			engRec = termRec.RecommendationEngines.Performance
		default:
			engRec = termRec.RecommendationEngines.Cost
		}
		if engRec == nil {
			continue
		}
		var codes []int16
		var stranded *string
		for _, row := range rawRows {
			if row.Node == recs[i].Node && row.ClusterUUID == recs[i].ClusterUUID && row.Term == term && row.Engine == engine {
				codes = row.NotificationCodes
				stranded = row.StrandedResource
				break
			}
		}
		engRec.Notifications = notifications.MapToKruizeFormatForNode(codes, stranded, recs[i].MachineSetName, fleetTotal)
	}
}

func nullInt32ToIntPtr(v sql.NullInt32) *int {
	if !v.Valid {
		return nil
	}
	i := int(v.Int32)
	return &i
}

func nullInt32Ptr(v sql.NullInt32) *int32 {
	if !v.Valid {
		return nil
	}
	return &v.Int32
}

func nullBoolPtr(v sql.NullBool) *bool {
	if !v.Valid {
		return nil
	}
	return &v.Bool
}

func nullStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}
