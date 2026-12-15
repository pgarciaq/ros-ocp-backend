package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

var nodeGPUTimeslicingOrderBy = map[string]string{
	"node_name":                 "t.node_name",
	"cluster_uuid":              "t.cluster_uuid::text",
	"gpu_model":                 "t.gpu_model",
	"gpu_model_name":            "t.gpu_model",
	"recommended_replicas":      "t.recommended_replicas",
	"confidence":                "t.confidence",
	"estimated_monthly_savings": "t.estimated_savings_cents",
	"total_node_savings":        "t.estimated_savings_cents",
	"total_node_savings_usd":    "t.estimated_savings_cents",
}

const nodeGPUTimeslicingSelectSQL = `
	SELECT t.org_id, t.cluster_uuid, t.node_name, t.gpu_model, t.term,
		t.recommended_replicas, t.confidence, t.confidence_level,
		t.candidate_count, t.impacted_count,
		t.candidate_containers, t.impacted_containers,
		t.notification_codes,
		t.estimated_savings_cents, t.savings_per_gpu_cents,
		t.last_seen_at, t.updated_at,
		t.expl_data_days, t.expl_candidate_count, t.expl_impacted_count, t.expl_classification_rule
	FROM node_gpu_timeslicing_recommendations t`

func orgHasPersistedNodeGPUTimeslicingRecs(ctx context.Context, pool *pgxpool.Pool, orgID string) (bool, error) {
	var exists bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM node_gpu_timeslicing_recommendations WHERE org_id = $1 LIMIT 1
		)`, orgID).Scan(&exists)
	return exists, err
}

// countPersistedNodeGPUTimeslicingRecs returns the number of actionable
// time-slicing recommendations in the persisted table, scoped to the given
// org and RBAC-filtered cluster UUIDs. When userPerms restricts node access,
// only matching node names are counted.
func countPersistedNodeGPUTimeslicingRecs(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string, userPerms map[string][]string) (int, error) {
	if len(clusterUUIDs) == 0 {
		return 0, nil
	}
	q := `SELECT COUNT(*) FROM node_gpu_timeslicing_recommendations t
		WHERE t.org_id = $1 AND t.cluster_uuid::text = ANY($2::text[])`
	args := []interface{}{orgID, clusterUUIDs}
	argIdx := 3

	if restrictNodes, allowedNodes := openshiftNodeRBACScope(userPerms); restrictNodes {
		if len(allowedNodes) == 0 {
			return 0, nil
		}
		q += fmt.Sprintf(" AND t.node_name = ANY($%d)", argIdx)
		args = append(args, allowedNodes)
	}

	var n int
	err := pool.QueryRow(ctx, q, args...).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count persisted node GPU timeslicing recs: %w", err)
	}
	return n, nil
}

func orgHasPersistedGPUMIGRecs(ctx context.Context, pool *pgxpool.Pool, orgID string) (bool, error) {
	var exists bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM gpu_mig_recommendation_sets WHERE org_id = $1 LIMIT 1
		)`, orgID).Scan(&exists)
	return exists, err
}

// countPersistedGPUMIGRecs returns the number of persisted MIG recommendation
// rows the org may see, scoped to the RBAC-allowed clusters and — when the
// identity holds node-scoped grants — to its permitted nodes, matching the
// node visibility the digest-derived path applies (#1126).
func countPersistedGPUMIGRecs(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string, userPerms map[string][]string) (int, error) {
	if len(clusterUUIDs) == 0 {
		return 0, nil
	}
	q := `SELECT COUNT(*) FROM gpu_mig_recommendation_sets m
		WHERE m.org_id = $1 AND m.cluster_uuid::text = ANY($2::text[])`
	args := []interface{}{orgID, clusterUUIDs}
	argIdx := 3

	if restrictNodes, allowedNodes := openshiftNodeRBACScope(userPerms); restrictNodes {
		if len(allowedNodes) == 0 {
			return 0, nil
		}
		q += fmt.Sprintf(" AND m.node_name = ANY($%d)", argIdx)
		args = append(args, allowedNodes)
	}

	var n int
	if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count persisted GPU MIG recs: %w", err)
	}
	return n, nil
}

func respondNodeGPURecommendationsFromTable(
	c echo.Context,
	ctx context.Context,
	pool *pgxpool.Pool,
	orgIDStr string,
	userPerms map[string][]string,
	opts listoptions.ListOptions,
	clusterUUIDs []string,
	clusterFilter string, nodeSel nodeSelection, gpuModelFilter, termFilter string,
	includeExplanation bool,
) error {
	hlog := requestLogger(c, orgIDStr)

	gpuTerms, termLoadErr := engine.LoadTermConfigCached(ctx, database.GetPool(), orgIDStr, "gpu")
	if termLoadErr != nil {
		gpuTerms = engine.DefaultTermsForPlugin("gpu")
	}
	persistMinDataDays := engine.MinDataDaysForTerm(gpuTerms, termFilter)

	cursor, hasCursor, cursorErr := applyNodeGPUCursor(c, opts.OrderBy)
	if cursorErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": cursorErr.Error()})
	}
	if hasCursor {
		opts.Offset = 0
	}

	pageLimit := opts.Limit
	if opts.Format == listoptions.ResponseFormatCSV {
		pageLimit = capNodeListLimit(config.GetConfig().RecordLimitCSV)
		if pageLimit <= 0 {
			pageLimit = listoptions.MaxLimit
		}
		// #1172: the export is the whole set, so the request offset must not
		// slice it. Both branches below read opts.Offset (the tag-filtered Go
		// page and the SQL page), so zeroing it here covers both — before this
		// ?format=csv&offset=2 exported from the third recommendation onward.
		opts.Offset = 0
	}
	if pageLimit <= 0 {
		pageLimit = listoptions.DefaultLimit
	}

	orderByKey := opts.OrderBy
	if orderByKey == "" {
		orderByKey = listoptions.DefaultNodeRecsOrderBy
	}
	orderCol, ok := nodeGPUTimeslicingOrderBy[orderByKey]
	if !ok {
		if mapped, mappedOK := listoptions.NodeRecsAllowedOrderBy[orderByKey]; mappedOK {
			orderCol, ok = nodeGPUTimeslicingOrderBy[mapped]
		}
	}
	if !ok {
		orderCol = nodeGPUTimeslicingOrderBy[listoptions.DefaultNodeRecsOrderBy]
	}

	filterSQL, args, argIdx, tagFilterActive, tagFilterErr := buildNodeGPUTimeslicingFilterSQL(
		c, orgIDStr, clusterUUIDs, userPerms,
		nodeSel, gpuModelFilter, termFilter,
	)
	if tagFilterErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": tagFilterErr.Error()})
	}

	if tagFilterActive {
		allRecs, listErr := queryPersistedNodeGPURecs(ctx, pool, filterSQL, args, orderCol, opts.OrderHow, 0, 0, false, includeExplanation)
		if listErr != nil {
			hlog.Errorf("GetNodeRecommendations: persisted list failed: %v", listErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to load node GPU recommendations"})
		}
		allRecs = filterNodeRecsByRBAC(allRecs, userPerms)
		var tagErr error
		allRecs, tagErr = applyNodeGPURecTagFilters(ctx, c, pool, orgIDStr, allRecs)
		if tagErr != nil {
			return tagErr
		}
		if allRecs == nil {
			allRecs = []model.NodeGPURecommendation{}
		}
		totalCount := len(allRecs)
		paged, hasNext, nextCursor := paginateNodeGPURecs(allRecs, listoptions.ListOptions{
			Limit:    pageLimit,
			Offset:   opts.Offset,
			OrderBy:  opts.OrderBy,
			OrderHow: opts.OrderHow,
		}, cursor, hasCursor)
		if opts.Format == listoptions.ResponseFormatCSV && pageLimit > 0 && len(paged) > pageLimit {
			paged = paged[:pageLimit]
			hasNext = false
			nextCursor = ""
		}
		tagUserCurrency := resolveUserCurrency(ctx, orgIDStr, "")
		convertNodeGPURecsToUserCurrency(ctx, orgIDStr, paged, tagUserCurrency)
		nodeCurrency := nodeGPURecsDisplayCurrency(ctx, pool, orgIDStr, clusterFilter, paged, tagUserCurrency)
		totalSavings, sumWarnings := sumNodeGPUSavings(paged, nodeCurrency)
		return respondNodeGPURecommendations(c, listoptions.ListOptions{
			Limit: pageLimit, Offset: opts.Offset, OrderBy: opts.OrderBy, OrderHow: opts.OrderHow, Format: opts.Format,
		}, totalCount, paged, totalSavings, sumWarnings, nodeCurrency, hasNext, nextCursor, persistMinDataDays)
	}

	countQuery := `SELECT COUNT(*) FROM node_gpu_timeslicing_recommendations t WHERE t.org_id = $1` + filterSQL
	var totalCount int
	if err := pool.QueryRow(ctx, countQuery, args...).Scan(&totalCount); err != nil {
		hlog.Errorf("GetNodeRecommendations: persisted count failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to load node GPU recommendations"})
	}

	pageLimitPlusOne := pageLimit
	if pageLimit > 0 {
		pageLimitPlusOne++
	}
	paged, listErr := queryPersistedNodeGPURecsPage(
		ctx, pool, filterSQL, args, argIdx, orderCol, opts.OrderHow,
		pageLimitPlusOne, opts.Offset, cursor, hasCursor, includeExplanation,
	)
	if listErr != nil {
		if strings.Contains(listErr.Error(), "invalid after parameter") {
			return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": listErr.Error()})
		}
		hlog.Errorf("GetNodeRecommendations: persisted page failed: %v", listErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to load node GPU recommendations"})
	}

	hasNext := false
	nextCursor := ""
	if pageLimit > 0 && len(paged) > pageLimit {
		hasNext = true
		last := paged[pageLimit-1]
		nextCursor = nodeGPUNextCursor(last, nodeGPUSortValue(last, opts.OrderBy), opts.OrderBy)
		paged = paged[:pageLimit]
	}

	if opts.Format == listoptions.ResponseFormatCSV && pageLimit > 0 && len(paged) > pageLimit {
		paged = paged[:pageLimit]
		hasNext = false
		nextCursor = ""
	}

	persistUserCurrency := resolveUserCurrency(ctx, orgIDStr, "")
	convertNodeGPURecsToUserCurrency(ctx, orgIDStr, paged, persistUserCurrency)
	nodeCurrency := nodeGPURecsDisplayCurrency(ctx, pool, orgIDStr, clusterFilter, paged, persistUserCurrency)
	totalSavings, sumWarnings := sumNodeGPUSavings(paged, nodeCurrency)
	return respondNodeGPURecommendations(c, listoptions.ListOptions{
		Limit: pageLimit, Offset: opts.Offset, OrderBy: opts.OrderBy, OrderHow: opts.OrderHow, Format: opts.Format,
	}, totalCount, paged, totalSavings, sumWarnings, nodeCurrency, hasNext, nextCursor, persistMinDataDays)
}

func buildNodeGPUTimeslicingFilterSQL(
	c echo.Context,
	orgID string,
	clusterUUIDs []string,
	userPerms map[string][]string,
	nodeSel nodeSelection, gpuModelFilter, termFilter string,
) (filterSQL string, args []interface{}, nextArgIdx int, tagFilterActive bool, err error) {
	args = []interface{}{orgID}
	argIdx := 2

	if len(clusterUUIDs) > 0 {
		filterSQL += " AND t.cluster_uuid::text = ANY($" + strconv.Itoa(argIdx) + ")"
		args = append(args, clusterUUIDs)
		argIdx++
	}
	// #970: the cluster scope is already resolved to clusterUUIDs by the
	// caller (filter[cluster] union, filter[exact:cluster], exclude[cluster],
	// all composed with RBAC), so this builder must not read the raw filter
	// again: re-applying it narrowed the scope a second time and turned a
	// repeated include back into its first value.
	// #958: filter[node] is an exact, case-sensitive identifier on every
	// surface (docs-site/features/node-recommendations.md). This builder was
	// the only site comparing case-insensitively; a case variant must return
	// the same empty/404 the /nodes router returns, not a match that teaches a
	// rule the other seven sites do not implement.
	//
	// #1172: include and exact name the same set (a repeat unions), and
	// exclude subtracts. Before this only the first include value reached the
	// query, so filter[exact:node] and exclude[node] were dropped here too.
	nodeSQL, nodeArgs, nextArg := nodePredicateSQL("t.node_name", nodeSel, argIdx)
	filterSQL += nodeSQL
	args = append(args, nodeArgs...)
	argIdx = nextArg
	if gpuModelFilter != "" {
		// #957: the value is user input, so route it through the canonical
		// contains-pattern constructor — otherwise % and _ act as wildcards
		// and filter[gpu_model]=% returns every row.
		filterSQL += " AND t.gpu_model ILIKE $" + strconv.Itoa(argIdx) + " ESCAPE '\\'"
		args = append(args, containsPattern(gpuModelFilter))
		argIdx++
	}
	if termFilter != "" {
		// #959: callers normalise filter[term] to the bare, lower-case
		// spelling before this builder, so an exact comparison is correct
		// and no lower() is needed (lower() would also defeat the index).
		filterSQL += " AND t.term = $" + strconv.Itoa(argIdx)
		args = append(args, termFilter)
		argIdx++
	}

	if restrictNodes, allowedNodes := openshiftNodeRBACScope(userPerms); restrictNodes {
		if len(allowedNodes) == 0 {
			filterSQL += " AND false"
		} else {
			filterSQL += " AND t.node_name = ANY($" + strconv.Itoa(argIdx) + ")"
			args = append(args, allowedNodes)
			argIdx++
		}
	}

	if config.TagsFeatureEnabled() {
		tagFilters, tagErr := parseTagFiltersFromRequest(c)
		if tagErr != nil {
			return "", nil, 0, false, tagErr
		}
		if len(tagFilters) > 0 {
			tagFilterActive = true
		}
	}

	return filterSQL, args, argIdx, tagFilterActive, nil
}

func queryPersistedNodeGPURecsPage(
	ctx context.Context,
	pool *pgxpool.Pool,
	filterSQL string,
	args []interface{},
	argIdx int,
	orderCol, orderHow string,
	limit, offset int,
	cursor NodeGPUCursor,
	hasCursor bool,
	includeExplanation bool,
) ([]model.NodeGPURecommendation, error) {
	query := nodeGPUTimeslicingSelectSQL + `
		WHERE t.org_id = $1` + filterSQL

	if hasCursor {
		seekSQL, seekArgs, nextIdx, seekErr := nodeGPUTimeslicingSeekSQL(orderCol, orderHow, cursor, cursor.OrderBy != "", argIdx)
		if seekErr != nil {
			return nil, seekErr
		}
		query += " AND " + seekSQL
		args = append(args, seekArgs...)
		argIdx = nextIdx
	}

	query += " ORDER BY " + nodeGPUTimeslicingOrderNulls(orderCol, orderHow) +
		", t.cluster_uuid ASC, t.node_name ASC, t.gpu_model ASC, t.term ASC"

	if limit > 0 {
		query += " LIMIT $" + strconv.Itoa(argIdx)
		args = append(args, limit)
		argIdx++
		if !hasCursor {
			query += " OFFSET $" + strconv.Itoa(argIdx)
			args = append(args, offset)
		}
	}

	recs, err := queryPersistedNodeGPURecRows(ctx, pool, query, args, includeExplanation)
	return recs, err
}

func queryPersistedNodeGPURecs(
	ctx context.Context,
	pool *pgxpool.Pool,
	filterSQL string,
	args []interface{},
	orderCol, orderHow string,
	limit, offset int,
	useOffset bool,
	includeExplanation bool,
) ([]model.NodeGPURecommendation, error) {
	query := nodeGPUTimeslicingSelectSQL + `
		WHERE t.org_id = $1` + filterSQL +
		" ORDER BY " + nodeGPUTimeslicingOrderNulls(orderCol, orderHow) +
		", t.cluster_uuid ASC, t.node_name ASC, t.gpu_model ASC, t.term ASC"
	if limit > 0 {
		query += " LIMIT " + strconv.Itoa(limit)
	}
	if useOffset && offset > 0 {
		query += " OFFSET " + strconv.Itoa(offset)
	}
	return queryPersistedNodeGPURecRows(ctx, pool, query, args, includeExplanation)
}

func queryPersistedNodeGPURecRows(ctx context.Context, pool *pgxpool.Pool, query string, args []interface{}, includeExplanation bool) ([]model.NodeGPURecommendation, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	clusterCurrency := make(map[string]string)
	var recs []model.NodeGPURecommendation
	for rows.Next() {
		row, scanErr := scanNodeGPUTimeslicingRow(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		clusterID := row.ClusterUUID.String()
		currency, ok := clusterCurrency[clusterID]
		if !ok {
			currency = fetchClusterCurrency(ctx, row.OrgID, clusterID)
			clusterCurrency[clusterID] = currency
		}
		recs = append(recs, persistedRowToNodeGPURecommendation(row, currency, includeExplanation))
	}
	if recs == nil {
		recs = []model.NodeGPURecommendation{}
	}
	return recs, rows.Err()
}

func scanNodeGPUTimeslicingRow(row pgx.Row) (model.NodeGPUTimeslicingRecommendation, error) {
	var r model.NodeGPUTimeslicingRecommendation
	var notificationCodes []int16
	err := row.Scan(
		&r.OrgID, &r.ClusterUUID, &r.NodeName, &r.GPUModel, &r.Term,
		&r.RecommendedReplicas, &r.Confidence, &r.ConfidenceLevel,
		&r.CandidateCount, &r.ImpactedCount,
		&r.CandidateContainers, &r.ImpactedContainers,
		&notificationCodes,
		&r.EstimatedSavingsCents, &r.SavingsPerGPUCents,
		&r.LastSeenAt, &r.UpdatedAt,
		&r.ExplDataDays, &r.ExplCandidateCount, &r.ExplImpactedCount, &r.ExplClassificationRule,
	)
	if err != nil {
		return r, err
	}
	r.NotificationCodes = model.SmallintArray(notificationCodes)
	return r, nil
}

func persistedRowToNodeGPURecommendation(row model.NodeGPUTimeslicingRecommendation, currency string, includeExplanation bool) model.NodeGPURecommendation {
	rec := model.NodeGPURecommendation{
		NodeName:            row.NodeName,
		ClusterUUID:         row.ClusterUUID.String(),
		Term:                row.Term,
		RecommendationType:  "gpu_time_slicing",
		GPUModel:            row.GPUModel,
		RecommendedReplicas: int(row.RecommendedReplicas),
		Confidence:          row.Confidence,
		ConfidenceLevel:     row.ConfidenceLevel,
		NotificationCodes:   []int16(row.NotificationCodes),
	}
	if row.SavingsPerGPUCents != nil {
		rec.SavingsPerGPU = money.FormatCentsToAmountPtr(row.SavingsPerGPUCents, currency)
	}
	if row.EstimatedSavingsCents != nil {
		rec.EstimatedMonthlySavings = money.FormatCentsToAmountPtr(row.EstimatedSavingsCents, currency)
	}
	rec.CandidateContainers = []model.NodeContainerRef(row.CandidateContainers)
	if rec.CandidateContainers == nil {
		rec.CandidateContainers = []model.NodeContainerRef{}
	}
	rec.ImpactedContainers = []model.NodeContainerRef(row.ImpactedContainers)
	if rec.ImpactedContainers == nil {
		rec.ImpactedContainers = []model.NodeContainerRef{}
	}
	rec.Classification = dominantClassification(rec.CandidateContainers)
	if includeExplanation {
		rec.Explanation = model.BuildNodeGPUTimeslicingExplanationAPI(
			row.ExplDataDays, row.ExplCandidateCount, row.ExplImpactedCount, row.ExplClassificationRule,
		)
	}
	return rec
}

func nodeGPUTimeslicingSeekSQL(orderCol, orderHow string, cursor NodeGPUCursor, hasSort bool, argIdx int) (string, []interface{}, int, error) {
	tie := "(t.cluster_uuid::text, t.node_name, t.gpu_model, t.term)"
	if hasSort {
		var sortVal interface{}
		if len(cursor.SortValue) > 0 {
			var err error
			sortVal, err = decodeCursorSortValue(cursor.SortValue)
			if err != nil {
				return "", nil, argIdx, fmt.Errorf("invalid after parameter: %w", err)
			}
		}
		clause, args := nodeGPUTimeslicingKeysetSeek(orderCol, orderHow, sortVal, cursor)
		clause, args, argIdx = bindSeekClause(clause, args, argIdx)
		return clause, args, argIdx, nil
	}
	clause := tie + " > ($" + strconv.Itoa(argIdx) + ", $" + strconv.Itoa(argIdx+1) + ", $" + strconv.Itoa(argIdx+2) + ", $" + strconv.Itoa(argIdx+3) + ")"
	args := []interface{}{cursor.ClusterUUID, cursor.NodeName, cursor.GPUModel, cursor.Term}
	return clause, args, argIdx + 4, nil
}

func nodeGPUTimeslicingKeysetSeek(orderCol, orderHow string, sortValue interface{}, cursor NodeGPUCursor) (string, []interface{}) {
	tie := "(t.cluster_uuid::text, t.node_name, t.gpu_model, t.term)"
	tieArgs := []interface{}{cursor.ClusterUUID, cursor.NodeName, cursor.GPUModel, cursor.Term}
	if sortValue == nil {
		clause := fmt.Sprintf("((%s) IS NULL AND %s > (?, ?, ?, ?))", orderCol, tie)
		return clause, tieArgs
	}
	if orderHow == listoptions.OrderDesc {
		clause := fmt.Sprintf("((%s) < ? OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?, ?, ?)))",
			orderCol, orderCol, orderCol, tie)
		return clause, append([]interface{}{sortValue, sortValue}, tieArgs...)
	}
	clause := fmt.Sprintf("((%s) > ? OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?, ?, ?)))",
		orderCol, orderCol, orderCol, tie)
	return clause, append([]interface{}{sortValue, sortValue}, tieArgs...)
}

func nodeGPUTimeslicingOrderNulls(orderCol, orderDir string) string {
	if orderDir == listoptions.OrderDesc {
		return orderCol + " DESC NULLS LAST"
	}
	return orderCol + " ASC NULLS LAST"
}

// nodeGPURecsDisplayCurrency picks the page-level display currency from the
// first row's cluster, so the total and meta.currency describe the rows
// actually shown. Preferring a reference cluster that is not on the page would
// make every visible row look foreign once currency is per-cluster (#954b:
// only rows matching the page currency may contribute to the total).
//
// An empty page falls back to the resolved cluster filter (#798: an alias must
// reach the currency layer as its UUID — the raw value fails the Koku lookup
// and falls back to USD), and then to the user's currency.
func nodeGPURecsDisplayCurrency(ctx context.Context, pool *pgxpool.Pool, orgID, clusterFilter string, recs []model.NodeGPURecommendation, userCurrency string) string {
	refCluster := ""
	if len(recs) > 0 {
		refCluster = recs[0].ClusterUUID
	}
	if refCluster == "" {
		refCluster = resolveClusterFilterUUID(ctx, pool, orgID, clusterFilter)
	}
	if refCluster == "" {
		return userCurrency
	}
	sc := fetchClusterCurrency(ctx, orgID, refCluster)
	r := fetchExchangeRate(ctx, orgID, sc, userCurrency)
	if r == costdata.PPBIdentity && sc != userCurrency {
		return sc
	}
	return userCurrency
}
