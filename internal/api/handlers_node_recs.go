package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
)

// GetNodeRecommendations handles GET /recommendations/openshift/gpu/timeslicing.
// It computes GPU time-slicing recommendations by querying gpu_container_digests,
// grouping by node × GPU model, and running the time-slicing engine.
//
// TODO(future): Add `current_replicas` field once the operator reports nvidia.com/gpu.replicas from node labels.
//
// order_by sorting:
//   - DB-backed (SQL ORDER BY on gpu_container_digests triple pagination): node_name, cluster_uuid, gpu_model (gpu_model_name alias)
//   - Compute-at-read fallback only: recommended_replicas, confidence, estimated_monthly_savings
//     (aliases total_node_savings, total_node_savings_usd) are ordered in Go after the
//     per-triple aggregation, with the same NULLS LAST + (cluster, node, gpu_model, term)
//     tiebreak the persisted table's SQL uses (#1111). The persisted-table path already
//     sorts these in SQL, so the whole surface honours the keys the UI advertises.
func GetNodeRecommendations(c echo.Context) error {
	tGPU := time.Now()
	defer func() { metrics.ObserveRecommendation("gpu", tGPU) }()

	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgIDStr := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgIDStr)

	opts, err := listoptions.ListAPIOptions(c, listoptions.DefaultNodeRecsOrderBy, listoptions.NodeRecsAllowedOrderBy)
	if err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	// #1222: the CSV window has to be raised before the grouped dispatch below,
	// which reads opts.Limit — after it, a grouped export would be one JSON page.
	applyCSVPageWindow(&opts)
	opts.Limit = capNodeListLimit(opts.Limit)

	pool := database.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	now := time.Now().UTC()

	ctx := c.Request().Context()
	ctx = WithEnrichmentCache(ctx, orgIDStr)

	terms, err := engine.LoadTermConfigCached(ctx, pool, orgIDStr, "gpu")
	if err != nil {
		hlog.Warnf("GetNodeRecommendations: load term config failed: %v", err)
		terms = engine.DefaultTermsForPlugin("gpu")
	}
	start := now.AddDate(0, 0, -engine.MaxWindowDays(terms, 30))

	termFilterRaw := queryparams.FirstFilter(c, "term")
	termFilter, termNormErr := queryparams.NormalizeRecommendationTermFilter(termFilterRaw)
	if termNormErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": termNormErr.Error()})
	}
	if err := queryparams.ValidateGroupBy(c, "cluster"); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	gpuMinDataDays := engine.MinDataDaysForTerm(terms, termFilter)

	// #1222: an empty result answers the shape the request asked for — a
	// header-only CSV for a CSV export (grouped or flat), never a JSON body with
	// the wrong content type.
	emptyNodeGPUAnswer := func() error {
		setRecommendationNoStore(c)
		if opts.Format == listoptions.ResponseFormatCSV {
			if queryparams.GroupByField(c, "cluster") {
				return streamGroupedCSV(c, "gpu-timeslicing-groups", []gpuTSGroupedRow{}, generateGPUTSGroupedCSV)
			}
			return streamCSV(c, csvFilename("gpu-timeslicing"), func(ctx context.Context, w io.Writer) error {
				return generateNodeGPURecCSV(ctx, w, nil)
			})
		}
		return c.JSON(http.StatusOK, model.NodeRecommendationListResponse{
			Meta: model.NodeRecommendationMeta{
				Count:       0,
				Limit:       opts.Limit,
				Offset:      opts.Offset,
				Currency:    resolveListCurrencyFromRequest(c, orgIDStr),
				MinDataDays: gpuMinDataDays,
			},
			Data:  []model.NodeGPURecommendation{},
			Links: buildNodeLinks(c.Request(), 0, opts.Limit, opts.Offset),
		})
	}

	clusterUUIDs, err := getClustersForOrg(ctx, orgIDStr)
	if err != nil {
		hlog.Errorf("GetNodeRecommendations: failed to get clusters: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to resolve clusters for organization",
		})
	}

	clusterUUIDs = filterClustersByRBAC(clusterUUIDs, userPerms)

	// #970: filter[cluster], filter[exact:cluster] and exclude[cluster] narrow
	// the cluster set for BOTH downstream paths — the persisted-table filter
	// SQL and the triple-SQL digest path (which filters only by this set).
	// Before this only the first plain value was read. An unknown alias yields
	// an empty set (200 + count 0, the #790 contract).
	clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgIDStr, c)
	if clusterScopeErr != nil {
		// #953: a failed lookup must not render as "nothing matched".
		return respondClusterFilterScopeError(c, clusterScopeErr, "unable to resolve cluster filter")
	}
	clusterFilter := clusterScope.Label()
	if clusterScope.Active() {
		clusterUUIDs = applyClusterFilterScope(clusterUUIDs, clusterScope)
		if len(clusterUUIDs) == 0 {
			return emptyNodeGPUAnswer()
		}
	}

	nodeSel := resolveNodeSelection(c)
	gpuModelFilter := queryparams.FirstFilter(c, "gpu_model")

	if len(clusterUUIDs) == 0 {
		return emptyNodeGPUAnswer()
	}

	if queryparams.GroupByField(c, "cluster") {
		return getGPUTSRecsGrouped(
			c, ctx, pool, hlog, orgIDStr, userPerms, opts,
			clusterUUIDs, clusterFilter, nodeSel, gpuModelFilter, termFilter,
		)
	}

	hasPersisted, persistErr := orgHasPersistedNodeGPUTimeslicingRecs(ctx, pool, orgIDStr)
	if persistErr != nil {
		hlog.Warnf("GetNodeRecommendations: persisted table check failed: %v", persistErr)
	}
	if hasPersisted {
		return respondNodeGPURecommendationsFromTable(
			c, ctx, pool, orgIDStr, userPerms, opts, clusterUUIDs,
			clusterFilter, nodeSel, gpuModelFilter, termFilter,
			RequestIncludesExplanation(c.QueryParam("include")),
		)
	}

	// #1111: a key computed after per-triple aggregation cannot be pushed down
	// to the triple scan, but the fallback still answers it — the computed rows
	// are ordered in Go below — instead of rejecting a header the UI offers.
	return respondNodeGPURecommendationsTripleSQL(
		c, ctx, pool, orgIDStr, userPerms, opts, terms, clusterUUIDs, start, now,
		clusterFilter, nodeSel, gpuModelFilter, termFilter,
	)
}

func respondNodeGPURecommendationsTripleSQL(
	c echo.Context,
	ctx context.Context,
	pool *pgxpool.Pool,
	orgIDStr string,
	userPerms map[string][]string,
	opts listoptions.ListOptions,
	terms []engine.TermConfig,
	clusterUUIDs []string,
	start, now time.Time,
	clusterFilter string, nodeSel nodeSelection, gpuModelFilter, termFilter string,
) error {
	hlog := requestLogger(c, orgIDStr)

	cursor, hasCursor, cursorErr := applyNodeGPUCursor(c, opts.OrderBy)
	if cursorErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": cursorErr.Error()})
	}
	if hasCursor {
		opts.Offset = 0
	}

	pageLimit := opts.Limit
	if opts.Format == listoptions.ResponseFormatCSV {
		pageLimit = config.GetConfig().RecordLimitCSV
		if pageLimit <= 0 {
			pageLimit = listoptions.MaxLimit
		}
		// #1172: the CSV export is the whole set, so the request offset must
		// not slice it; paginateNodeGPURecs applies opts.Offset below.
		opts.Offset = 0
	}
	if pageLimit <= 0 {
		pageLimit = listoptions.DefaultLimit
	}

	const tripleBatchSize = 50
	var allRecs []model.NodeGPURecommendation
	var gpuClusterErrors []error
	tripleOffset := 0
	var seek *engine.NodeGPUTripleSeek
	if hasCursor && engine.GPUOrderColumnSupportsTriplePagination(opts.OrderBy) {
		// A computed key (savings, replicas, confidence) has no triple column to
		// seek on: the whole fallback set is re-read and the cursor is resolved
		// against the sorted rows below (#1111).
		seek = nodeGPUCursorToTripleSeek(cursor)
	}

	for {
		triples, err := engine.ListNodeGPUTriplesPage(
			ctx, pool, orgIDStr, clusterUUIDs, start, now, now,
			nodeSel.Include, nodeSel.Exclude, gpuModelFilter, opts.OrderBy, opts.OrderHow == listoptions.OrderDesc,
			tripleBatchSize, tripleOffset, seek,
		)
		if err != nil {
			hlog.Errorf("GetNodeRecommendations: triple page failed: %v", err)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to load node GPU recommendations"})
		}
		if len(triples) == 0 {
			break
		}
		batchRecs, batchErrs := expandNodeGPURecsFromTriples(ctx, pool, orgIDStr, terms, triples, start, now)
		allRecs = append(allRecs, batchRecs...)
		gpuClusterErrors = append(gpuClusterErrors, batchErrs...)
		tripleOffset += len(triples)
		seek = nil
		if len(triples) < tripleBatchSize {
			break
		}
	}

	var warnings []string
	if len(gpuClusterErrors) > 0 {
		hlog.Warnf("GetNodeRecommendations: incomplete GPU queries: %v", errors.Join(gpuClusterErrors...))
		switch len(gpuClusterErrors) {
		case 1:
			warnings = append(warnings, fmt.Sprintf("GPU enrichment failed: %s", briefGPUEnrichmentErr(gpuClusterErrors[0])))
		default:
			warnings = append(warnings, fmt.Sprintf("GPU data unavailable for %d clusters", len(gpuClusterErrors)))
		}
	}

	allRecs = filterNodeRecsByRBAC(allRecs, userPerms)

	var tagFilterErr error
	allRecs, tagFilterErr = applyNodeGPURecTagFilters(ctx, c, pool, orgIDStr, allRecs)
	if tagFilterErr != nil {
		return tagFilterErr
	}

	if allRecs == nil {
		allRecs = []model.NodeGPURecommendation{}
	}

	if termFilter != "" {
		allRecs = filterNodeRecs(allRecs, "", "", termFilter)
	}

	// #1111: savings, replicas and confidence exist only after the per-triple
	// aggregation, so the triple scan's ORDER BY could not apply. Order the
	// computed rows here the way the persisted table's SQL does — NULLS LAST,
	// ties ascending by (cluster, node, gpu_model, term) so the cursor's tie
	// check sees the same sequence.
	if !engine.GPUOrderColumnSupportsTriplePagination(opts.OrderBy) {
		sortNodeGPURecsByComputedKey(allRecs, opts.OrderBy, opts.OrderHow)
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

	userCurrency := resolveUserCurrency(ctx, orgIDStr, "")
	convertNodeGPURecsToUserCurrency(ctx, orgIDStr, paged, userCurrency)
	// #954(b): the page currency follows the page's first row (falling back to
	// the resolved filter for an empty page), so a page that starts after the
	// stream's first cluster does not label every row foreign.
	displayCurrency := nodeGPURecsDisplayCurrency(ctx, pool, orgIDStr, clusterFilter, paged, userCurrency)
	totalSavings, currencyWarnings := sumNodeGPUSavings(paged, displayCurrency)
	warnings = append(warnings, currencyWarnings...)
	return respondNodeGPURecommendations(c, listoptions.ListOptions{
		Limit:    pageLimit,
		Offset:   opts.Offset,
		OrderBy:  opts.OrderBy,
		OrderHow: opts.OrderHow,
		Format:   opts.Format,
	}, totalCount, paged, totalSavings, warnings, displayCurrency, hasNext, nextCursor,
		engine.MinDataDaysForTerm(terms, termFilter))
}

func nodeGPUCursorToTripleSeek(cursor NodeGPUCursor) *engine.NodeGPUTripleSeek {
	if cursor.ClusterUUID == "" {
		return nil
	}
	seek := &engine.NodeGPUTripleSeek{
		ClusterUUID: cursor.ClusterUUID,
		NodeName:    cursor.NodeName,
		GPUModel:    cursor.GPUModel,
	}
	if len(cursor.SortValue) > 0 {
		if sortVal, err := decodeCursorSortValue(cursor.SortValue); err == nil {
			seek.SortValue = sortVal
		}
	}
	return seek
}

// nodeTripleKey identifies the node a persisted (node, model) triple belongs to,
// so one digest read per node can serve each of its models (#1172).
type nodeTripleKey struct {
	ClusterUUID string
	NodeName    string
}

func expandNodeGPURecsFromTriples(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgIDStr string,
	terms []engine.TermConfig,
	triples []engine.NodeGPUTriple,
	start, now time.Time,
) ([]model.NodeGPURecommendation, []error) {
	costProvider := getGPUCostProvider()
	clusterRates := make(map[string]*float32)
	// Node GPU card inventory bounds each node's total savings (#1002); keyed by
	// cluster so one query serves every node × model triple of that cluster.
	// The nodes are the page's own triples — the page is what asks for them —
	// so the read is one probe per node instead of a scan of each cluster's
	// window (#1189). Duplicates are dropped by the query, so appending per
	// triple is enough.
	clusterNodes := make(map[string][]string, len(triples))
	for _, t := range triples {
		if t.NodeName != "" {
			clusterNodes[t.ClusterUUID] = append(clusterNodes[t.ClusterUUID], t.NodeName)
		}
	}
	clusterCards := make(map[string]map[string]int)
	var gpuClusterErrors []error
	for _, t := range triples {
		if _, ok := clusterRates[t.ClusterUUID]; ok {
			continue
		}
		var gpuRate *float32
		if costProvider != nil && orgIDStr != "" {
			if cd := GetCachedCostRates(ctx, orgIDStr, t.ClusterUUID, start, now); cd != nil {
				if rate := engine.GPUMonthlyRate(cd); rate > 0 {
					r := float32(float64(rate) / float64(engine.MicroCentsPerDollar))
					gpuRate = &r
				}
			}
		}
		clusterRates[t.ClusterUUID] = gpuRate
		cards, err := engine.QueryNodeGPUCards(ctx, pool, orgIDStr, t.ClusterUUID, start, now, clusterNodes[t.ClusterUUID])
		if err != nil {
			// Unknown inventory is still bounded (one card per node); warn so the
			// payload does not look like a full inventory reading.
			gpuClusterErrors = append(gpuClusterErrors, fmt.Errorf("cluster %s: %w", t.ClusterUUID, err))
		}
		clusterCards[t.ClusterUUID] = cards
	}

	var byCluster = make(map[string][]*engine.TimeslicingRec, len(clusterCards))
	// #1172 (V21-LEG5-SVC-A-04-S01): the digest read is scoped to the node, not
	// to the (node, model) triple. Applying the triple's model as a row filter
	// read the window through the persisted identity, so a container that moved
	// from V100 to H100 had its "latest digest" chosen among the V100 rows and
	// kept answering a V100 group on a node that no longer runs one. Group from
	// every model the node reported, then keep only the groups the triple scan
	// asked for: a triple whose container has since changed model matches
	// nothing and drops out instead of resurrecting the stale model.
	wantedModels := make(map[nodeTripleKey]map[string]bool, len(triples))
	for _, t := range triples {
		key := nodeTripleKey{ClusterUUID: t.ClusterUUID, NodeName: t.NodeName}
		if wantedModels[key] == nil {
			wantedModels[key] = make(map[string]bool, 1)
		}
		wantedModels[key][t.GPUModel] = true
	}
	nodesRead := make(map[nodeTripleKey]bool, len(triples))

	for _, tr := range triples {
		key := nodeTripleKey{ClusterUUID: tr.ClusterUUID, NodeName: tr.NodeName}
		if nodesRead[key] {
			continue // one node read serves every model the triple scan asked of it
		}
		nodesRead[key] = true
		f := &engine.GPUQueryFilters{NodeNameExact: tr.NodeName}
		gpuRecs, nodeMap, nodeLastSeen, err := engine.QueryGPURecommendations(ctx, pool, orgIDStr, tr.ClusterUUID, start, now, terms, f)
		if err != nil {
			gpuClusterErrors = append(gpuClusterErrors, fmt.Errorf("cluster %s: %w", tr.ClusterUUID, err))
			continue
		}
		if gpuRecs == nil {
			continue
		}
		groups := engine.GroupGPURecsByNodeAndModel(gpuRecs, nodeMap, nodeLastSeen, clusterCards[tr.ClusterUUID], tr.ClusterUUID)
		gpuRate := clusterRates[tr.ClusterUUID]
		for _, group := range groups {
			if group.NodeName != tr.NodeName || !wantedModels[key][group.GPUModel] {
				continue
			}
			tsRec := engine.ComputeNodeTimeslicingRecForOrg(ctx, pool, orgIDStr, group, gpuRate, now)
			if tsRec == nil {
				continue
			}
			byCluster[tr.ClusterUUID] = append(byCluster[tr.ClusterUUID], tsRec)
		}
	}

	// The node bound is applied once across models and terms (#1163), the same
	// post-pass the persist path runs. This path answers per (node, model,
	// term), so bounding each answer separately is what let a two-model node
	// claim two cards and a three-term node claim its cap three times.
	clusters := make([]string, 0, len(byCluster))
	for clusterUUID := range byCluster {
		clusters = append(clusters, clusterUUID)
	}
	sort.Strings(clusters)

	var allRecs []model.NodeGPURecommendation
	for _, clusterUUID := range clusters {
		recs := byCluster[clusterUUID]
		engine.BoundNodeTimeslicingRecs(recs, clusterCards[clusterUUID])
		currency := fetchClusterCurrency(ctx, orgIDStr, clusterUUID)
		for _, tsRec := range recs {
			allRecs = append(allRecs, toNodeGPURecommendation(tsRec, currency))
		}
	}
	return allRecs, gpuClusterErrors
}

func respondNodeGPURecommendations(
	c echo.Context,
	opts listoptions.ListOptions,
	totalCount int,
	data []model.NodeGPURecommendation,
	totalSavings *money.MoneyAmount,
	warnings []string,
	nodeCurrency string,
	hasNext bool,
	nextCursor string,
	minDataDays int,
) error {
	setRecommendationNoStore(c)
	if opts.Format == listoptions.ResponseFormatCSV {
		if data == nil {
			data = []model.NodeGPURecommendation{}
		}
		return streamCSV(c, csvFilename("gpu-timeslicing"), func(ctx context.Context, w io.Writer) error {
			return generateNodeGPURecCSV(ctx, w, data)
		})
	}
	links := buildNodeLinks(c.Request(), totalCount, opts.Limit, opts.Offset)
	resp := model.NodeRecommendationListResponse{
		Meta: model.NodeRecommendationMeta{
			Count:                   totalCount,
			Limit:                   opts.Limit,
			Offset:                  opts.Offset,
			HasNext:                 hasNext,
			NextCursor:              nextCursor,
			Currency:                nodeCurrency,
			MinDataDays:             minDataDays,
			EstimatedMonthlySavings: totalSavings,
		},
		Data:     data,
		Links:    links,
		Warnings: warnings,
	}
	if hasNext && nextCursor != "" {
		q := c.Request().URL.Query()
		q.Set("limit", strconv.Itoa(opts.Limit))
		q.Del("offset")
		q.Set("after", nextCursor)
		params, _ := url.PathUnescape(q.Encode())
		resp.Links.Next = fmt.Sprintf("%v?%v", c.Request().URL.Path, params)
	}
	if !hasNext {
		// Final cursor page: drop the offset-derived next link (#1100).
		resp.Links.Next = ""
	}
	return c.JSON(http.StatusOK, resp)
}

func nodeGPUSortValue(r model.NodeGPURecommendation, orderBy string) interface{} {
	switch orderBy {
	case "cluster_uuid":
		return r.ClusterUUID
	case "gpu_model", "gpu_model_name":
		return r.GPUModel
	case "recommended_replicas":
		return r.RecommendedReplicas
	case "confidence":
		return r.Confidence
	case "total_node_savings", "total_node_savings_usd", "estimated_monthly_savings":
		// #1172 (V21-LEG1-S01-03): "no savings estimate" and "savings are
		// exactly 0.00" are different sort positions — savingsObjectUSDValue
		// collapsed both to 0, so a page boundary on a value-less row encoded a
		// real zero and the resumed seek sat inside the valued rows instead of
		// at the NULLS LAST block. Return nil for absence so the cursor omits
		// the value and the seek falls back to the tie key, which is the block's
		// own ordering.
		if v, ok := nodeGPUComputedSortValue(r, orderBy); ok {
			return v
		}
		return nil
	default:
		return r.NodeName
	}
}

// nodeGPUKeyOrdersAbsenceLast reports whether orderBy names a key whose absence
// is its own sort position. The persisted table orders it NULLS LAST and
// sortNodeGPURecsByComputedKey places value-less rows last in both directions.
func nodeGPUKeyOrdersAbsenceLast(orderBy string) bool {
	switch orderBy {
	case "total_node_savings", "total_node_savings_usd", "estimated_monthly_savings":
		return true
	default:
		return false
	}
}

// nodeGPURecTieLess is the ascending tiebreak the persisted table's SQL and
// the GPU cursor both use: cluster, node, gpu_model, term.
func nodeGPURecTieLess(a, b model.NodeGPURecommendation) bool {
	if a.ClusterUUID != b.ClusterUUID {
		return a.ClusterUUID < b.ClusterUUID
	}
	if a.NodeName != b.NodeName {
		return a.NodeName < b.NodeName
	}
	if a.GPUModel != b.GPUModel {
		return a.GPUModel < b.GPUModel
	}
	return a.Term < b.Term
}

// nodeGPUComputedSortValue returns the numeric value a computed sort key orders
// on and whether the row has one. A missing value (no savings estimate) sorts
// last in both directions, mirroring the persisted path's NULLS LAST.
func nodeGPUComputedSortValue(r model.NodeGPURecommendation, orderBy string) (float64, bool) {
	switch orderBy {
	case "recommended_replicas":
		return float64(r.RecommendedReplicas), true
	case "confidence":
		return float64(r.Confidence), true
	case "total_node_savings", "total_node_savings_usd", "estimated_monthly_savings":
		if r.EstimatedMonthlySavings == nil || r.EstimatedMonthlySavings.Value == "" {
			return 0, false
		}
		v, err := strconv.ParseFloat(r.EstimatedMonthlySavings.Value, 64)
		if err != nil {
			return 0, false
		}
		return v, true
	default:
		return 0, false
	}
}

// sortNodeGPURecsByComputedKey orders the compute-at-read fallback's rows on a
// key the triple scan cannot push down (#1111). Without it the request answered
// 200 for the sort value but kept the triple scan's order, while the key is
// advertised by the UI — the #1003 drift class.
func sortNodeGPURecsByComputedKey(recs []model.NodeGPURecommendation, orderBy, orderHow string) {
	if len(recs) < 2 {
		return
	}
	desc := orderHow == listoptions.OrderDesc
	sort.SliceStable(recs, func(i, j int) bool {
		av, aok := nodeGPUComputedSortValue(recs[i], orderBy)
		bv, bok := nodeGPUComputedSortValue(recs[j], orderBy)
		if aok != bok {
			return aok
		}
		if aok && av != bv {
			if desc {
				return av > bv
			}
			return av < bv
		}
		return nodeGPURecTieLess(recs[i], recs[j])
	})
}

const maxGPUWarningErrLen = 160

func briefGPUEnrichmentErr(err error) string {
	if err == nil {
		return "unknown error"
	}
	s := err.Error()
	if len(s) <= maxGPUWarningErrLen {
		return s
	}
	return s[:maxGPUWarningErrLen] + "..."
}

func collectNodeGPURecsForCluster(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgIDStr, clusterUUID string,
	start, now time.Time,
	terms []engine.TermConfig,
	costProvider costdata.CostDataProvider,
) ([]model.NodeGPURecommendation, error) {
	gpuRecs, nodeMap, nodeLastSeen, err := engine.QueryGPURecommendations(ctx, pool, orgIDStr, clusterUUID, start, now, terms, nil)
	if err != nil {
		return nil, err
	}
	if gpuRecs == nil {
		return nil, nil
	}

	var gpuRate *float32
	if costProvider != nil && orgIDStr != "" {
		if cd := GetCachedCostRates(ctx, orgIDStr, clusterUUID, start, now); cd != nil {
			if rate := engine.GPUMonthlyRate(cd); rate > 0 {
				r := float32(float64(rate) / float64(engine.MicroCentsPerDollar))
				gpuRate = &r
			}
		}
	}

	// Node GPU card inventory bounds the per-node totals (#1002). An unavailable
	// inventory is not fatal: every node then counts as one card, which
	// understates but never leaves the total unbounded. The nodes are the ones
	// the recommendation query just reported, so this is one probe per node
	// rather than a scan of the cluster's window (#1189).
	cards, err := engine.QueryNodeGPUCards(ctx, pool, orgIDStr, clusterUUID, start, now, engine.ContainerNodes(nodeMap))
	if err != nil {
		logging.ForOrg(orgIDStr, clusterUUID).Warnf(
			"node GPU card inventory unavailable; time-slicing savings bounded to one card per node: %v", err)
		cards = nil
	}

	groups := engine.GroupGPURecsByNodeAndModel(gpuRecs, nodeMap, nodeLastSeen, cards, clusterUUID)
	var recs []model.NodeGPURecommendation
	for _, group := range groups {
		tsRec := engine.ComputeNodeTimeslicingRecForOrg(ctx, pool, orgIDStr, group, gpuRate, now)
		if tsRec == nil {
			continue
		}
		currency := fetchClusterCurrency(ctx, orgIDStr, clusterUUID)
		recs = append(recs, toNodeGPURecommendation(tsRec, currency))
	}
	return recs, nil
}

func getClustersForOrg(ctx context.Context, orgID string) ([]string, error) {
	return clustercache.GetClustersForOrg(ctx, orgID)
}

func toNodeGPURecommendation(tsRec *engine.TimeslicingRec, currency string) model.NodeGPURecommendation {
	rec := model.NodeGPURecommendation{
		NodeName:                tsRec.NodeName,
		ClusterUUID:             tsRec.ClusterUUID,
		Term:                    tsRec.Term,
		RecommendationType:      "gpu_time_slicing",
		GPUModel:                tsRec.GPUModel,
		RecommendedReplicas:     tsRec.RecommendedReplicas,
		SavingsPerGPU:           money.FormatUSDPtrToAmountPtr(tsRec.SavingsPerGPU, currency),
		EstimatedMonthlySavings: money.FormatUSDPtrToAmountPtr(tsRec.TotalNodeSavings, currency),
		Confidence:              tsRec.Confidence,
		ConfidenceLevel:         tsRec.Confidence,
		NotificationCodes:       tsRec.NotificationCodes,
	}
	for _, c := range tsRec.CandidateContainers {
		rec.CandidateContainers = append(rec.CandidateContainers, model.NodeContainerRef{
			Namespace:      c.Namespace,
			Workload:       c.Workload,
			Container:      c.Container,
			SMActiveAvg:    c.SMActiveAvg,
			Classification: string(c.Classification),
		})
	}
	for _, c := range tsRec.ImpactedContainers {
		rec.ImpactedContainers = append(rec.ImpactedContainers, model.NodeContainerRef{
			Namespace:      c.Namespace,
			Workload:       c.Workload,
			Container:      c.Container,
			SMActiveAvg:    c.SMActiveAvg,
			Classification: string(c.Classification),
		})
	}
	if rec.CandidateContainers == nil {
		rec.CandidateContainers = []model.NodeContainerRef{}
	}
	if rec.ImpactedContainers == nil {
		rec.ImpactedContainers = []model.NodeContainerRef{}
	}
	rec.Classification = dominantClassification(rec.CandidateContainers)
	return rec
}

func filterNodeRecs(recs []model.NodeGPURecommendation, nodeName, gpuModel, term string) []model.NodeGPURecommendation {
	if nodeName == "" && gpuModel == "" && term == "" {
		return recs
	}
	filtered := make([]model.NodeGPURecommendation, 0, len(recs))
	for _, r := range recs {
		// Node identity is exact and case-sensitive on every surface (#958).
		// The term below stays case-insensitive on purpose: that is the term
		// vocabulary (#959), not an identifier. gpu_model stays a
		// case-insensitive substring (#957).
		if nodeName != "" && r.NodeName != nodeName {
			continue
		}
		if gpuModel != "" && !strings.Contains(strings.ToLower(r.GPUModel), strings.ToLower(gpuModel)) {
			continue
		}
		if term != "" && !strings.EqualFold(r.Term, term) {
			continue
		}
		filtered = append(filtered, r)
	}
	return filtered
}

// sortNodeRecs sorts recommendations in-place by the given column and direction.
func sortNodeRecs(recs []model.NodeGPURecommendation, orderBy, orderHow string) {
	if len(recs) <= 1 {
		return
	}
	desc := orderHow == listoptions.OrderDesc
	slices.SortFunc(recs, func(a, b model.NodeGPURecommendation) int {
		if desc {
			a, b = b, a
		}
		return compareNodeRecs(a, b, orderBy)
	})
}

func compareNodeRecs(a, b model.NodeGPURecommendation, orderBy string) int {
	var primary int
	switch orderBy {
	case "cluster_uuid":
		primary = strings.Compare(a.ClusterUUID, b.ClusterUUID)
	case "gpu_model", "gpu_model_name":
		primary = strings.Compare(a.GPUModel, b.GPUModel)
	case "recommended_replicas":
		primary = cmpInt(a.RecommendedReplicas, b.RecommendedReplicas)
	case "confidence":
		primary = cmpFloat32(a.Confidence, b.Confidence)
	case "total_node_savings", "total_node_savings_usd", "estimated_monthly_savings":
		primary = cmpFloat64(savingsObjectUSDValue(a.EstimatedMonthlySavings), savingsObjectUSDValue(b.EstimatedMonthlySavings))
	default: // node_name
		primary = strings.Compare(a.NodeName, b.NodeName)
	}
	if primary != 0 {
		return primary
	}
	if c := strings.Compare(a.ClusterUUID, b.ClusterUUID); c != 0 {
		return c
	}
	if c := strings.Compare(a.NodeName, b.NodeName); c != 0 {
		return c
	}
	if c := strings.Compare(a.GPUModel, b.GPUModel); c != 0 {
		return c
	}
	return strings.Compare(a.Term, b.Term)
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func cmpFloat32(a, b float32) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func cmpFloat64(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func savingsObjectUSDValue(s *money.MoneyAmount) float64 {
	if s == nil || s.Value == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s.Value, 64)
	if err != nil {
		return 0
	}
	return v
}

// sumNodeGPUSavings totals EstimatedMonthlySavings across the page, for rows
// denominated in currency only (#954b). A row keeps its stored currency when no
// exchange rate to the user's currency exists, and pages can span clusters with
// different cost-model currencies, so the page can hold more than one
// denomination. Adding those values and formatting the sum as the page currency
// would present foreign amounts as if they were converted; they are excluded
// instead and named in the returned warning.
func sumNodeGPUSavings(recs []model.NodeGPURecommendation, currency string) (*money.MoneyAmount, []string) {
	var sum float64
	hasSavings := false
	excluded := map[string]int{}
	for _, r := range recs {
		if r.EstimatedMonthlySavings == nil {
			continue
		}
		if r.EstimatedMonthlySavings.Units != currency {
			excluded[r.EstimatedMonthlySavings.Units]++
			continue
		}
		sum += savingsObjectUSDValue(r.EstimatedMonthlySavings)
		hasSavings = true
	}
	var warnings []string
	if len(excluded) > 0 {
		warnings = append(warnings, excludedSavingsWarning(excluded, currency))
	}
	if !hasSavings {
		return nil, warnings
	}
	cents := money.USDToCents(sum)
	return money.FormatCentsToAmountPtr(&cents, currency), warnings
}

// excludedSavingsWarning names the denominations a page total left out. It
// states what is true — those rows are not in the page currency — without
// claiming which exchange-rate pair was missing: the conversion targets the
// user's currency, which is not always the page currency.
func excludedSavingsWarning(excluded map[string]int, pageCurrency string) string {
	curs := make([]string, 0, len(excluded))
	total := 0
	for cur, n := range excluded {
		curs = append(curs, cur)
		total += n
	}
	sort.Strings(curs)
	parts := make([]string, 0, len(curs))
	for _, cur := range curs {
		label := cur
		if label == "" {
			label = "an unset currency"
		}
		parts = append(parts, fmt.Sprintf("%d in %s", excluded[cur], label))
	}
	rowWord := "recommendations"
	if total == 1 {
		rowWord = "recommendation"
	}
	return fmt.Sprintf(
		"estimated monthly savings total excludes %d %s not in %s (%s)",
		total, rowWord, pageCurrency, strings.Join(parts, ", "))
}

// dominantClassification picks the most common classification from candidate containers.
// On ties, the most severe wins: idle > underutilized > compute_bound_underutil > well_utilized.
func dominantClassification(containers []model.NodeContainerRef) string {
	if len(containers) == 0 {
		return ""
	}
	counts := make(map[string]int)
	for _, c := range containers {
		if c.Classification != "" {
			counts[c.Classification]++
		}
	}
	if len(counts) == 0 {
		return ""
	}
	severityOrder := map[string]int{
		"idle":                    4,
		"underutilized":           3,
		"compute_bound_underutil": 2,
		"well_utilized":           1,
	}
	var best string
	var bestCount int
	for cls, cnt := range counts {
		if cnt > bestCount || (cnt == bestCount && severityOrder[cls] > severityOrder[best]) {
			best = cls
			bestCount = cnt
		}
	}
	return best
}

// applyNodeGPURecTagFilters keeps node GPU recs with at least one candidate container matching tag filters.
func applyNodeGPURecTagFilters(
	ctx context.Context,
	c echo.Context,
	pool *pgxpool.Pool,
	orgID string,
	recs []model.NodeGPURecommendation,
) ([]model.NodeGPURecommendation, error) {
	if !config.TagsFeatureEnabled() {
		return recs, nil
	}
	tagFilters, err := parseTagFiltersFromRequest(c)
	if err != nil {
		return recs, c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	if len(tagFilters) == 0 {
		return recs, nil
	}
	allowedKeys, keysErr := model.MatchingContainerKeys(ctx, pool, orgID, tagFilters)
	if keysErr != nil {
		return recs, c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to apply tag filters"})
	}
	filtered := recs[:0]
	for _, r := range recs {
		for _, cand := range r.CandidateContainers {
			if allowedKeys.Contains(r.ClusterUUID, cand.Namespace, cand.Workload, cand.Container) {
				filtered = append(filtered, r)
				break
			}
		}
	}
	return filtered, nil
}

// applyNodePagination returns the slice corresponding to the given offset and limit.
func applyNodePagination(recs []model.NodeGPURecommendation, offset, limit int) []model.NodeGPURecommendation {
	if offset >= len(recs) {
		return []model.NodeGPURecommendation{}
	}
	recs = recs[offset:]
	if limit > 0 && limit < len(recs) {
		recs = recs[:limit]
	}
	return recs
}

func paginateNodeGPURecs(recs []model.NodeGPURecommendation, opts listoptions.ListOptions, cursor NodeGPUCursor, hasCursor bool) ([]model.NodeGPURecommendation, bool, string) {
	if len(recs) == 0 {
		return []model.NodeGPURecommendation{}, false, ""
	}
	start := 0
	if hasCursor {
		found := false
		for i, r := range recs {
			if nodeGPURecAfterCursor(r, cursor, opts.OrderBy, opts.OrderHow) {
				start = i
				found = true
				break
			}
		}
		if !found {
			return []model.NodeGPURecommendation{}, false, ""
		}
	} else if opts.Offset > 0 {
		if opts.Offset >= len(recs) {
			return []model.NodeGPURecommendation{}, false, ""
		}
		start = opts.Offset
	}
	end := len(recs)
	if opts.Limit > 0 {
		end = start + opts.Limit + 1
		if end > len(recs) {
			end = len(recs)
		}
	}
	slice := recs[start:end]
	hasNext := opts.Limit > 0 && len(slice) > opts.Limit
	var nextCursor string
	if hasNext {
		last := slice[opts.Limit-1]
		nextCursor = nodeGPUNextCursor(last, nodeGPUSortValue(last, opts.OrderBy), opts.OrderBy)
		slice = slice[:opts.Limit]
	}
	return slice, hasNext, nextCursor
}

func nodeGPURecAfterCursor(r model.NodeGPURecommendation, cursor NodeGPUCursor, orderBy, orderHow string) bool {
	// #1172 (V21-LEG1-S01-03): for a key with a NULLS LAST block, presence is
	// part of the order, and compareSortValues cannot express it (it maps
	// absence to 0, the value of a real $0.00). A value-less row follows every
	// valued row in both directions, and a valued row precedes the whole
	// value-less block, so the boundary is decided here rather than by the
	// numeric comparison.
	if nodeGPUKeyOrdersAbsenceLast(orderBy) {
		_, rowHasValue := nodeGPUComputedSortValue(r, orderBy)
		if len(cursor.SortValue) == 0 {
			// The cursor already sits in the value-less block (or at its edge).
			// Every valued row precedes that block in both directions, so only
			// rows without a value can follow it — and the tie key orders those.
			if rowHasValue {
				return false
			}
		} else if !rowHasValue {
			// A value-less row follows every valued row, so it is past a cursor
			// that carries a value in both directions.
			return true
		}
	}
	if len(cursor.SortValue) > 0 {
		sortVal, err := decodeCursorSortValue(cursor.SortValue)
		if err != nil {
			return false
		}
		cur := nodeGPUSortValue(r, orderBy)
		if orderHow == listoptions.OrderDesc {
			return compareSortValues(cur, sortVal) < 0 || (compareSortValues(cur, sortVal) == 0 && nodeGPURecTieAfter(r, cursor))
		}
		return compareSortValues(cur, sortVal) > 0 || (compareSortValues(cur, sortVal) == 0 && nodeGPURecTieAfter(r, cursor))
	}
	return nodeGPURecTieAfter(r, cursor)
}

func nodeGPURecTieAfter(r model.NodeGPURecommendation, cursor NodeGPUCursor) bool {
	tie := r.ClusterUUID + "\x00" + r.NodeName + "\x00" + r.GPUModel + "\x00" + r.Term
	cur := cursor.ClusterUUID + "\x00" + cursor.NodeName + "\x00" + cursor.GPUModel + "\x00" + cursor.Term
	return tie > cur
}

// buildNodeLinks produces pagination links consistent with the standard Collection shape.
func buildNodeLinks(req *http.Request, count, limit, offset int) model.NodeRecommendationLinks {
	q := req.URL.Query()
	// Offset links must not inherit the request's cursor (#1100).
	q.Del("after")
	makeLink := func(o int) string {
		q.Set("limit", strconv.Itoa(limit))
		q.Set("offset", strconv.Itoa(o))
		params, _ := url.PathUnescape(q.Encode())
		return fmt.Sprintf("%v?%v", req.URL.Path, params)
	}

	links := model.NodeRecommendationLinks{
		First: makeLink(0),
	}
	if limit <= 0 {
		return links
	}
	lastOffset := 0
	if count > 0 {
		lastOffset = ((count - 1) / limit) * limit
	}
	links.Last = makeLink(lastOffset)
	if offset > 0 {
		prev := offset - limit
		if prev < 0 {
			prev = 0
		}
		links.Previous = makeLink(prev)
	}
	if offset+limit < count {
		links.Next = makeLink(offset + limit)
	}
	return links
}

// filterClustersByRBAC restricts the cluster UUIDs to those the user has
// openshift.cluster read permission for. Returns the full list when RBAC is
// disabled, the user has a global wildcard, or cluster permissions are "*".
func filterClustersByRBAC(clusterUUIDs []string, userPerms map[string][]string) []string {
	if !config.GetConfig().RBACEnabled {
		return clusterUUIDs
	}
	if _, ok := userPerms["*"]; ok {
		return clusterUUIDs
	}
	// #753: Koku's lattice starts empty — no OpenShift grant at all is not
	// unrestricted access. Settings-only identities get no clusters.
	if !rbac.OpenShiftDataAccessEligible(userPerms) {
		return nil
	}
	clusterPerms, hasCluster := userPerms["openshift.cluster"]
	if !hasCluster {
		return clusterUUIDs
	}
	if utils.StringInSlice("*", clusterPerms) {
		return clusterUUIDs
	}
	allowed := make(map[string]bool, len(clusterPerms))
	for _, p := range clusterPerms {
		// #951: the grants and the cluster set are both text, and Go compares
		// them byte-wise while the set holds canonical lowercase DB UUIDs.
		// Canonicalize the grant; a non-UUID permission keeps its meaning.
		if canon, ok := canonicalClusterUUID(p); ok {
			p = canon
		}
		allowed[p] = true
	}
	filtered := make([]string, 0, len(clusterUUIDs))
	for _, uuid := range clusterUUIDs {
		if allowed[uuid] {
			filtered = append(filtered, uuid)
		}
	}
	return filtered
}

// openshiftNodeRBACScope reports whether node-level RBAC restricts visible node names.
// When restrict is false, all nodes in allowed clusters are visible.
func openshiftNodeRBACScope(userPerms map[string][]string) (restrict bool, allowed []string) {
	if !config.GetConfig().RBACEnabled {
		return false, nil
	}
	if _, ok := userPerms["*"]; ok {
		return false, nil
	}
	nodePerms, hasNode := userPerms["openshift.node"]
	if !hasNode {
		return false, nil
	}
	if utils.StringInSlice("*", nodePerms) {
		return false, nil
	}
	return true, nodePerms
}

// filterNodeRecsByRBAC restricts node recommendations to those whose NodeName
// the user has openshift.node read permission for. Returns the full list when
// RBAC is disabled, the user has a global wildcard, or node permissions are "*".
func filterNodeRecsByRBAC(recs []model.NodeGPURecommendation, userPerms map[string][]string) []model.NodeGPURecommendation {
	restrict, allowed := openshiftNodeRBACScope(userPerms)
	if !restrict {
		return recs
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, n := range allowed {
		allowedSet[n] = true
	}
	filtered := make([]model.NodeGPURecommendation, 0, len(recs))
	for _, r := range recs {
		if allowedSet[r.NodeName] {
			filtered = append(filtered, r)
		}
	}
	return filtered
}
