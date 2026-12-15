package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
)

// ClusterListItem is one row of GET .../clusters (#978): the cluster dimension
// of the recommendation set, one row per cluster.
//
// Unexported fields carry the aggregate the sort keys read; they are not
// serialized. The C2 payload embeds this row and adds the per-cluster detail.
type ClusterListItem struct {
	ClusterUUID             string            `json:"cluster_uuid"`
	ClusterAlias            string            `json:"cluster_alias"`
	LastReported            *string           `json:"last_reported"`
	RecommendationCount     int               `json:"recommendation_count"`
	StaleCount              int               `json:"stale_count"`
	IdleState               string            `json:"idle_state"`
	Category                string            `json:"category"`
	NoCostCount             int               `json:"no_cost_count"`
	HasCostData             bool              `json:"has_cost_data"`
	EstimatedMonthlySavings money.MoneyAmount `json:"estimated_monthly_savings"`

	lastReportedAt *time.Time

	savingsCents int64
	// costRecCount is the container+node+PVC count the fleet rollup uses for
	// has_cost_data; noCostCount is the same three tables' no-cost count.
	costRecCount int

	containerCents int64
	nodeCents      int64
	pvcCents       int64
	snapshotCents  int64
	vmCents        int64

	activeNS     int
	idleNS       int
	zombieNS     int
	catZombie    int
	catIdle      int
	catUndersize int
	catOversize  int
	catOptimized int
}

// ClusterByStatus is the C2 status split. The unit is explicit in the key
// names so a namespace count cannot be read as a recommendation count.
type ClusterByStatus struct {
	Namespaces      ClusterNamespaceStatus      `json:"namespaces"`
	Recommendations ClusterRecommendationStatus `json:"recommendations"`
}

// ClusterNamespaceStatus counts the cluster's namespaces by rolled-up idle state.
type ClusterNamespaceStatus struct {
	Active int `json:"active"`
	Idle   int `json:"idle"`
	Zombie int `json:"zombie"`
}

// ClusterRecommendationStatus counts the cluster's recommendation rows.
type ClusterRecommendationStatus struct {
	Total  int `json:"total"`
	Stale  int `json:"stale"`
	NoCost int `json:"no_cost"`
}

// ClusterDetailResponse is the C2 payload: the C1 row plus per-plugin savings,
// status counts and the cluster's namespace rows.
type ClusterDetailResponse struct {
	ClusterListItem
	ByPlugin        FleetSavingsByPlugin             `json:"by_plugin"`
	ByStatus        ClusterByStatus                  `json:"by_status"`
	Namespaces      []*model.NamespaceDetailResponse `json:"namespaces"`
	NamespacesTotal int                              `json:"namespaces_total"`
	GPUSavingsNote  string                           `json:"gpu_savings_note,omitempty"`
}

// clusterListPage is the resolved page after Go-side filter, sort and paging.
type clusterListPage struct {
	Results    []ClusterListItem
	Count      int
	HasNext    bool
	LastAnchor *ClusterListItem
}

// clusterStaleMode is the parsed filter[stale] contract (same as every list).
type clusterStaleMode int

const (
	clusterStaleExclude clusterStaleMode = iota // default: non-stale rows
	clusterStaleAll                             // true: every row
	clusterStaleOnly                            // only: stale rows only
)

// clusterAggregate carries the request-scoped inputs of the aggregate query.
type clusterAggregate struct {
	OrgID        string
	ClusterUUIDs []string // nil = no cluster restriction
	Engine       string
	Term         string
	Stale        clusterStaleMode
	TagFilters   []model.TagFilter
}

// GetClusterList serves GET .../clusters (#978): one row per cluster.
func GetClusterList(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	opts, optsErr := parseClusterListOptions(c)
	if optsErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": optsErr.Error()})
	}
	if err := applyClusterListCursor(c, &opts); err != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	if opts.Format == listoptions.ResponseFormatCSV {
		// #1028: a CSV export streams the whole set from the start, not the
		// JSON page the request happened to slice.
		opts.Limit = config.GetConfig().RecordLimitCSV
		opts.Offset = 0
		opts.HasCursor = false
	}

	engineProfile, termProfile, paramErr := clusterEngineTerm(c)
	if paramErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": paramErr.Error()})
	}
	staleMode, staleErr := clusterStaleModeFromRequest(c)
	if staleErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": staleErr.Error()})
	}
	idleFilters, idleErr := clusterIdleStateFilters(c)
	if idleErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": idleErr.Error()})
	}
	categoryFilters, catErr := queryparams.RecommendationCategoryFilter(c)
	if catErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": catErr.Error()})
	}
	tagFilters, tagErr := parseTagFiltersFromRequest(c)
	if tagErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": tagErr.Error()})
	}

	pool := database.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "database connection unavailable"})
	}
	ctx := c.Request().Context()

	clusterUUIDs, empty, scopeErr := clusterListRBACScope(ctx, pool, orgID, userPerms, c)
	if scopeErr != nil {
		return respondClusterFilterScopeError(c, scopeErr, "unable to fetch clusters")
	}
	if empty {
		return serveClusterList(c, clusterListPage{Results: []ClusterListItem{}, Count: 0}, opts, resolveListCurrencyFromRequest(c, orgID))
	}

	agg := clusterAggregate{
		OrgID:        orgID,
		ClusterUUIDs: clusterUUIDs,
		Engine:       engineProfile,
		Term:         termProfile,
		Stale:        staleMode,
		TagFilters:   tagFilters,
	}

	items, qErr := runClusterAggregate(ctx, pool, agg)
	if qErr != nil {
		hlog.Errorf("cluster list aggregate failed: %v", qErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch clusters"})
	}

	page := finalizeClusterList(items, opts, idleFilters, categoryFilters)
	currency := resolveClusterListCurrency(ctx, orgID, clusterUUIDs)
	// Apply to the page rows: the filters above may have copied the slice, so
	// the pre-filter slice no longer aliases what is served.
	applyClusterCurrency(page.Results, currency)

	return serveClusterList(c, page, opts, currency)
}

// GetClusterDetail serves GET .../clusters/:cluster (#978): the C1 row plus
// per-plugin savings, status counts and the cluster's namespace rows.
func GetClusterDetail(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	engineProfile, termProfile, paramErr := clusterEngineTerm(c)
	if paramErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": paramErr.Error()})
	}
	staleMode, staleErr := clusterStaleModeFromRequest(c)
	if staleErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": staleErr.Error()})
	}
	// C2 is one object: it takes no paging or ordering of its own
	// (namespaces[] is a fixed savings-desc slice sized by namespaces_limit),
	// so only the response format is parsed here. Accepting limit/offset/
	// order_by would answer 200 while ignoring them.
	format, formatErr := listoptions.ResolveResponseFormat(c.Request().Header.Get("Accept"), c.QueryParam("format"))
	if formatErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": formatErr.Error()})
	}

	pool := database.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "database connection unavailable"})
	}
	ctx := c.Request().Context()

	identity := c.Param("cluster")
	if identity == "" {
		identity = clusterIdentityValue(c)
	}
	if identity == "" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "cluster is required"})
	}

	// #1162: this row IS the cluster, so the grain is answered here rather than
	// by the shared detail resolver (which answers "which cluster"). ModeNone —
	// a project-only identity, a project wildcard, a node-only identity,
	// settings only, or an explicitly empty cluster grant — is not-found,
	// matching the list's empty page.
	if clusterGrainDenied(userPerms) {
		return c.JSON(http.StatusNotFound, echo.Map{"status": "error", "message": "cluster not found"})
	}

	scope, scopeErr := detailScopeForIdentity(ctx, pool, orgID, userPerms, identity, c)
	if scopeErr != nil {
		return respondClusterFilterScopeError(c, scopeErr, "unable to fetch cluster")
	}
	if len(scope.Clusters) == 0 {
		return c.JSON(http.StatusNotFound, echo.Map{"status": "error", "message": "cluster not found"})
	}
	if len(scope.Clusters) > 1 {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": clusterFilterAmbiguousMessage(scope.Label, len(scope.Clusters)),
		})
	}
	clusterUUID := scope.Clusters[0]

	items, qErr := runClusterAggregate(ctx, pool, clusterAggregate{
		OrgID:        orgID,
		ClusterUUIDs: []string{clusterUUID},
		Engine:       engineProfile,
		Term:         termProfile,
		Stale:        staleMode,
	})
	if qErr != nil {
		hlog.Errorf("cluster detail aggregate failed: %v", qErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch cluster"})
	}
	if len(items) == 0 {
		return c.JSON(http.StatusNotFound, echo.Map{"status": "error", "message": "cluster not found"})
	}

	currency := resolveClusterListCurrency(ctx, orgID, []string{clusterUUID})
	applyClusterCurrency(items, currency)
	row := items[0]

	namespacesLimit := clusterNamespacesLimit(c)
	namespaces, namespacesTotal, nsErr := clusterNamespaces(ctx, c, orgID, userPerms, clusterUUID, engineProfile, termProfile, namespacesLimit)
	if nsErr != nil {
		hlog.Errorf("cluster detail namespaces failed: %v", nsErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": "unable to fetch cluster"})
	}

	resp := ClusterDetailResponse{
		ClusterListItem: row,
		ByPlugin: FleetSavingsByPlugin{
			Container: money.FormatCentsToAmount(row.containerCents, currency),
			GPU:       money.FormatCentsToAmount(0, currency),
			Node:      money.FormatCentsToAmount(row.nodeCents, currency),
			PVC:       money.FormatCentsToAmount(row.pvcCents, currency),
			Snapshot:  money.FormatCentsToAmount(row.snapshotCents, currency),
			VM:        money.FormatCentsToAmount(row.vmCents, currency),
		},
		ByStatus: ClusterByStatus{
			Namespaces: ClusterNamespaceStatus{
				Active: row.activeNS,
				Idle:   row.idleNS,
				Zombie: row.zombieNS,
			},
			Recommendations: ClusterRecommendationStatus{
				Total:  row.RecommendationCount,
				Stale:  row.StaleCount,
				NoCost: row.NoCostCount,
			},
		},
		Namespaces:      namespaces,
		NamespacesTotal: namespacesTotal,
		GPUSavingsNote:  gpuSavingsFleetSummaryNote,
	}

	if format == listoptions.ResponseFormatCSV {
		// A single cluster's detail is still a collection response on the CSV
		// surface: one row, the same columns as the list.
		return serveClusterListCSV(c, clusterListPage{Results: []ClusterListItem{row}, Count: 1})
	}

	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, resp)
}

// parseClusterListOptions parses pagination, order and format for the cluster
// routes. The order map is the cluster allowlist (#978); the default order is
// cluster asc, unlike the namespace list's last_reported desc.
func parseClusterListOptions(c echo.Context) (listoptions.ListOptions, error) {
	limit, offset, err := listoptions.ParsePagination(c, listoptions.DefaultLimit)
	if err != nil {
		return listoptions.ListOptions{}, err
	}
	apiField, direction, err := queryparams.ParseOrderByAPIKey(
		c, listoptions.ClustersAllowedOrderBy, listoptions.DefaultClustersOrderBy, listoptions.OrderAsc,
	)
	if err != nil {
		return listoptions.ListOptions{}, err
	}
	format, err := listoptions.ResolveResponseFormat(c.Request().Header.Get("Accept"), c.QueryParam("format"))
	if err != nil {
		return listoptions.ListOptions{}, err
	}
	return listoptions.ListOptions{
		Limit:    limit,
		Offset:   offset,
		OrderBy:  apiField,
		OrderHow: direction,
		Format:   format,
	}, nil
}

// clusterEngineTerm resolves the single engine/term projection the aggregate
// uses. It matches GetFleetSavingsSummary (#978 design): the cluster savings
// number must equal the fleet rollup's by_cluster value for the same term, so
// multi-term expansion does not apply.
//
// #1172: the projection is single-valued, and both spellings of the same
// question answer it — filter[term] and filter[exact:term]. Before this the
// exact spelling passed the query gate and was silently replaced by the
// default, so a caller asking for `short` received `medium`'s numbers.
func clusterEngineTerm(c echo.Context) (engineProfile, termProfile string, err error) {
	engineProfile = queryparams.FirstFilter(c, "engine")
	if engineProfile == "" {
		engineProfile = "cost"
	}
	if engineProfile != "cost" && engineProfile != "performance" {
		return "", "", fmt.Errorf("invalid engine")
	}
	termRaw, err := clusterProjectionTerm(c)
	if err != nil {
		return "", "", err
	}
	termProfile, err = queryparams.NormalizeRecommendationTermFilter(termRaw)
	if err != nil {
		return "", "", err
	}
	return engineProfile, termProfile, nil
}

// clusterProjectionTerm picks the one term the detail body projects. A term is
// an identifier here, not a set: repeats and two disagreeing spellings are a
// 400 naming the contract rather than a silent first-value answer.
func clusterProjectionTerm(c echo.Context) (string, error) {
	includes := queryparams.IncludeValues(c, "term")
	exacts := queryparams.ExactValues(c, "term")
	if len(includes) > 1 {
		return "", fmt.Errorf("filter[term] takes one value on the cluster detail route, got %d", len(includes))
	}
	if len(exacts) > 1 {
		return "", fmt.Errorf("filter[exact:term] takes one value on the cluster detail route, got %d", len(exacts))
	}
	if len(includes) == 1 && len(exacts) == 1 {
		left, leftErr := queryparams.NormalizeRecommendationTermFilter(includes[0])
		right, rightErr := queryparams.NormalizeRecommendationTermFilter(exacts[0])
		if leftErr != nil {
			return "", leftErr
		}
		if rightErr != nil {
			return "", rightErr
		}
		if left != right {
			return "", fmt.Errorf("conflicting term filters: filter[term]=%s and filter[exact:term]=%s name different projections", includes[0], exacts[0])
		}
		return includes[0], nil
	}
	if len(includes) == 1 {
		return includes[0], nil
	}
	if len(exacts) == 1 {
		return exacts[0], nil
	}
	return "medium", nil
}

// clusterStaleModeFromRequest parses filter[stale] with the shared vocabulary.
func clusterStaleModeFromRequest(c echo.Context) (clusterStaleMode, error) {
	switch queryparams.FirstFilter(c, "stale") {
	case "", "false":
		return clusterStaleExclude, nil
	case "true":
		return clusterStaleAll, nil
	case "only":
		return clusterStaleOnly, nil
	default:
		raw := queryparams.FirstFilter(c, "stale")
		return 0, fmt.Errorf("invalid filter[stale] value: %q (valid: true, false, only)", raw)
	}
}

// clusterIdleStateFilters validates filter[idle_state] against the served
// active/idle/zombie vocabulary.
func clusterIdleStateFilters(c echo.Context) ([]string, error) {
	vals := queryparams.IncludeValues(c, "idle_state")
	if len(vals) == 0 {
		return nil, nil
	}
	return model.IdleStateFilterValues(strings.Join(vals, ","))
}

// clusterListRBACScope resolves the readable cluster set. nil means "no
// restriction": the aggregate then covers every cluster the org has
// recommendation rows for, including a cluster missing from `clusters`
// (the fleet rollup's LEFT JOIN behaviour). empty means the request resolved
// to nothing and renders the non-disclosing empty page.
//
// #1162: the grain is Scope.ClusterGrain. ModeNone — a project-only identity, a
// project wildcard, a node-only identity, settings only, or an explicitly empty
// cluster grant — is the empty page, the same answer GetClusterDetail gives
// through the same predicate. Before this, the list asked a boolean helper
// that reported "no filter" for every identity holding no cluster grant, so
// the list and the detail disagreed about one grain
// (V21-LEG1-S03-01/S03-02).
func clusterListRBACScope(ctx context.Context, pool *pgxpool.Pool, orgID string, userPerms map[string][]string, c echo.Context) ([]string, bool, error) {
	grain := rbac.ResolveScope(userPerms).ClusterGrain
	scope, err := resolveClusterFilterScope(ctx, pool, orgID, c)
	if err != nil {
		return nil, false, err
	}
	if grain.Mode == rbac.ModeNone {
		return nil, true, nil
	}
	if grain.Mode == rbac.ModeAll && !scope.Active() {
		return nil, false, nil
	}
	all, err := getClustersForOrg(ctx, orgID)
	if err != nil {
		return nil, false, err
	}
	allowed := filterClustersByRBAC(all, userPerms)
	allowed = applyClusterFilterScope(allowed, scope)
	if len(allowed) == 0 {
		return nil, true, nil
	}
	return allowed, false, nil
}

// clusterNamespacesLimit bounds the C2 namespaces[] slice (default 10).
func clusterNamespacesLimit(c echo.Context) int {
	limit := 10
	raw := strings.TrimSpace(c.QueryParam("namespaces_limit"))
	if raw == "" {
		return limit
	}
	if n, err := strconv.Atoi(raw); err == nil && n > 0 {
		limit = n
	}
	if limit > listoptions.MaxLimit {
		limit = listoptions.MaxLimit
	}
	return limit
}

// clusterNamespaces returns the cluster's namespace rows for C2, ordered by
// estimated savings desc. It reuses the namespace list so the rows are exactly
// ~/namespaces?filter[cluster]=<uuid>'s rows (#978 binding comment).
func clusterNamespaces(
	ctx context.Context,
	c echo.Context,
	orgID string,
	userPerms map[string][]string,
	clusterUUID, engineProfile, termProfile string,
	limit int,
) ([]*model.NamespaceDetailResponse, int, error) {
	queryParams, err := MapNativeNamespaceQueryParameters(c)
	if err != nil {
		return nil, 0, err
	}
	// Pin the resolved cluster and the requested term/engine projection. The
	// request's other namespace filters (project, idle_state, category, tags)
	// narrow the rows the same way they narrow ~/namespaces.
	pinNamespaceProjection(queryParams, clusterUUID, engineProfile, termProfile)

	opts := listoptions.ListOptions{
		Limit:    limit,
		OrderBy:  listoptions.NsAllowedOrderBy["estimated_monthly_savings"],
		OrderHow: listoptions.OrderDesc,
		Format:   listoptions.ResponseFormatJSON,
	}
	page, err := model.GetNativeNamespaceRecommendations(orgID, opts, queryParams, userPerms, resolveListCurrencyFromRequest(c, orgID))
	if err != nil {
		return nil, 0, err
	}
	// The list route enriches unless the page is a single CSV row; C2 returns
	// top-N JSON rows, so it takes the same enrichment (display currency and
	// tags per namespace) the caller would see on ~/namespaces.
	EnrichNativeNamespaceListResults(ctx, orgID, page.Results)
	// #1155: these rows are namespace recommendations, so their
	// duration_in_hours follows the namespace family's effective terms, the
	// same one ~/namespaces reads.
	nsTerms, termErr := engine.LoadTermConfigCached(ctx, database.GetPool(), orgID, "namespace")
	if termErr != nil {
		nsTerms = engine.DefaultTermsForPlugin("namespace")
	}
	durationOpts := model.ListResponseOptions{TermDurationHours: effectiveTermDurationHours(nsTerms)}
	out := make([]*model.NamespaceDetailResponse, len(page.Results))
	for i := range page.Results {
		out[i] = model.BuildNamespaceDetailResponse(&page.Results[i], nil, nil, time.Time{}, durationOpts)
		model.StripNamespaceDetailBusinessHours(out[i])
	}
	return out, page.Count, nil
}

// pinNamespaceClusterFilter replaces every cluster spelling the request carried
// with the one UUID the C2 route resolved. filter[cluster] on a cluster-detail
// request is part of the identity resolution (detailScopeForIdentity), so
// leaving the mapper's atoms in place would narrow the namespace rows by a
// second, unrelated clause.
func pinNamespaceClusterFilter(queryParams map[string]interface{}, clusterUUID string) {
	for key := range queryParams {
		if strings.Contains(key, "c.cluster_uuid") || strings.Contains(key, "cluster_alias") {
			delete(queryParams, key)
		}
	}
	queryParams["c.cluster_uuid = ?"] = clusterUUID
}

// pinNamespaceProjection fixes the term/engine projection of the cluster detail
// body. The projection is one term and one engine, so their selecting keys are
// overwritten rather than unioned with the caller's list.
//
// #1172: the caller's exclude[term] is subtractive and stays bound. It narrowed
// nothing before — the handler deleted `ns.term NOT IN ?` — so
// `exclude[term]=medium` on a detail request answered as if nothing had been
// excluded. With the clause kept, excluding the projected term yields an empty
// namespaces[] (the projection and the subtraction cannot both hold), which is
// the honest answer; excluding any other term leaves the nest unchanged. The
// cluster scalars stay the projection either way, the documented rule for
// namespace-scoped filters.
func pinNamespaceProjection(queryParams map[string]interface{}, clusterUUID, engineProfile, termProfile string) {
	pinNamespaceClusterFilter(queryParams, clusterUUID)
	queryParams["ns.term IN ?"] = []string{termProfile}
	queryParams["ns.engine IN ?"] = []string{engineProfile}
}

// clusterRollupOrder is the tie priority of the cluster idle_state/category
// rollup: dominant by count, ties broken by this order (zombie highest).
var (
	clusterIdleRollupOrder = []string{"zombie", "idle", "active"}
	clusterCatRollupOrder  = []string{"zombie", "idle", "undersized", "oversized", "optimized"}
)

// finalizeClusterList computes the rollup, applies the status filters, sorts
// and pages. Paging runs in Go because the cluster aggregate is grouped per
// cluster (tens to low thousands of rows), and cluster_uuid is the unconditional
// tiebreak.
func finalizeClusterList(rows []ClusterListItem, opts listoptions.ListOptions, idleFilters, categoryFilters []string) clusterListPage {
	for i := range rows {
		rows[i].IdleState = rollupClusterState(rows[i])
		rows[i].Category = rollupClusterCategory(rows[i])
	}

	if len(idleFilters) > 0 {
		rows = filterClusterRows(rows, func(r ClusterListItem) bool {
			for _, v := range idleFilters {
				if r.IdleState == v {
					return true
				}
			}
			return false
		})
	}
	if len(categoryFilters) > 0 {
		rows = filterClusterRows(rows, func(r ClusterListItem) bool {
			for _, v := range categoryFilters {
				if r.Category == v {
					return true
				}
			}
			return false
		})
	}

	sort.SliceStable(rows, func(i, j int) bool {
		return clusterRowLess(rows[i], rows[j], opts.OrderBy, opts.OrderHow)
	})

	// Count is the size of the filtered set, not the size of this page: it stays
	// constant across offset pages and across a cursor walk, matching every
	// other list surface (#978).
	total := len(rows)
	if opts.HasCursor {
		anchor := clusterCursorAnchor(opts)
		start := sort.Search(len(rows), func(i int) bool {
			return clusterRowLess(anchor, rows[i], opts.OrderBy, opts.OrderHow)
		})
		rows = rows[start:]
	} else if opts.Offset > 0 {
		if opts.Offset >= len(rows) {
			rows = nil
		} else {
			rows = rows[opts.Offset:]
		}
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = listoptions.DefaultLimit
	}
	hasNext := len(rows) > limit
	if hasNext {
		rows = rows[:limit]
	}
	var lastAnchor *ClusterListItem
	if hasNext && len(rows) > 0 {
		last := rows[len(rows)-1]
		lastAnchor = &last
	}
	if rows == nil {
		rows = []ClusterListItem{}
	}
	return clusterListPage{Results: rows, Count: total, HasNext: hasNext, LastAnchor: lastAnchor}
}

// rollupClusterState picks the cluster idle_state: the namespace state with the
// most occurrences, ties broken zombie > idle > active. No namespaces reads as
// active (the namespace list's own empty-state spelling).
func rollupClusterState(r ClusterListItem) string {
	counts := map[string]int{"active": r.activeNS, "idle": r.idleNS, "zombie": r.zombieNS}
	if best := dominantClusterKey(counts, clusterIdleRollupOrder); best != "" {
		return best
	}
	return "active"
}

// rollupClusterCategory picks the cluster category: the namespace category with
// the most occurrences, ties broken zombie > idle > undersized > oversized >
// optimized. No categorized namespaces reads as "".
func rollupClusterCategory(r ClusterListItem) string {
	counts := map[string]int{
		"zombie":     r.catZombie,
		"idle":       r.catIdle,
		"undersized": r.catUndersize,
		"oversized":  r.catOversize,
		"optimized":  r.catOptimized,
	}
	return dominantClusterKey(counts, clusterCatRollupOrder)
}

func dominantClusterKey(counts map[string]int, order []string) string {
	best, bestN := "", 0
	for _, key := range order {
		if n := counts[key]; n > bestN {
			best, bestN = key, n
		}
	}
	return best
}

func filterClusterRows(rows []ClusterListItem, keep func(ClusterListItem) bool) []ClusterListItem {
	out := make([]ClusterListItem, 0, len(rows))
	for _, r := range rows {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// clusterRowLess is the total order of the cluster list: the active key, then
// cluster_uuid asc. A nil last_reported sorts last in both directions, matching
// SQLOrderByFragment's NULLS LAST.
func clusterRowLess(a, b ClusterListItem, key, how string) bool {
	if key == "last_reported" {
		switch {
		case a.lastReportedAt == nil && b.lastReportedAt == nil:
			return a.ClusterUUID < b.ClusterUUID
		case a.lastReportedAt == nil:
			return false
		case b.lastReportedAt == nil:
			return true
		case !a.lastReportedAt.Equal(*b.lastReportedAt):
			if how == listoptions.OrderDesc {
				return a.lastReportedAt.After(*b.lastReportedAt)
			}
			return a.lastReportedAt.Before(*b.lastReportedAt)
		default:
			return a.ClusterUUID < b.ClusterUUID
		}
	}

	cmp := compareClusterKey(a, b, key)
	if cmp != 0 {
		if how == listoptions.OrderDesc {
			return cmp > 0
		}
		return cmp < 0
	}
	return a.ClusterUUID < b.ClusterUUID
}

// compareClusterKey returns the ascending comparison of the active key, with
// cluster_uuid as the final tiebreak handled by the caller.
func compareClusterKey(a, b ClusterListItem, key string) int {
	switch key {
	case "estimated_monthly_savings":
		return compareInt64(a.savingsCents, b.savingsCents)
	case "stale":
		return compareInt64(int64(a.StaleCount), int64(b.StaleCount))
	case "no_cost":
		return compareInt64(int64(a.NoCostCount), int64(b.NoCostCount))
	case "idle_state":
		return strings.Compare(a.IdleState, b.IdleState)
	case "category":
		return strings.Compare(a.Category, b.Category)
	default: // "cluster"
		return strings.Compare(a.ClusterAlias, b.ClusterAlias)
	}
}

func compareInt64(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// clusterCursorAnchor rebuilds the seek row from the decoded cursor. The sort
// value travels as a string for every key (see clusterNextCursor), so numeric
// keys parse back without float precision loss.
func clusterCursorAnchor(opts listoptions.ListOptions) ClusterListItem {
	anchor := ClusterListItem{ClusterUUID: opts.AfterClusterUUID}
	raw, _ := opts.AfterClusterSortValue.(string)
	switch opts.OrderBy {
	case "estimated_monthly_savings":
		anchor.savingsCents, _ = strconv.ParseInt(raw, 10, 64)
	case "stale":
		if n, err := strconv.Atoi(raw); err == nil {
			anchor.StaleCount = n
		}
	case "no_cost":
		if n, err := strconv.Atoi(raw); err == nil {
			anchor.NoCostCount = n
		}
	case "idle_state":
		anchor.IdleState = raw
	case "category":
		anchor.Category = raw
	case "last_reported":
		if raw != "" {
			if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				anchor.lastReportedAt = &t
			}
		}
	default:
		anchor.ClusterAlias = raw
	}
	return anchor
}

// clusterSortValueString renders the active key's value for the cursor. Every
// value is a string so DecodePaginationSortValue's type probing cannot turn an
// integer key into a float64.
func clusterSortValueString(r ClusterListItem, key string) string {
	switch key {
	case "estimated_monthly_savings":
		return strconv.FormatInt(r.savingsCents, 10)
	case "stale":
		return strconv.Itoa(r.StaleCount)
	case "no_cost":
		return strconv.Itoa(r.NoCostCount)
	case "idle_state":
		return r.IdleState
	case "category":
		return r.Category
	case "last_reported":
		if r.lastReportedAt == nil {
			return ""
		}
		return r.lastReportedAt.UTC().Format(time.RFC3339Nano)
	default:
		return r.ClusterAlias
	}
}

// applyClusterListCursor decodes the after parameter into the list options.
func applyClusterListCursor(c echo.Context, opts *listoptions.ListOptions) error {
	after := c.QueryParam("after")
	if after == "" {
		return nil
	}
	cursor, err := DecodeClusterCursor(after)
	if err != nil {
		return fmt.Errorf("invalid after parameter: %w", err)
	}
	if cursorSortMismatch(cursor.OrderBy, opts.OrderBy, cursor.SortValue) {
		return nil // sort changed; discard stale cursor, start from page 1
	}
	opts.HasCursor = true
	opts.AfterClusterUUID = cursor.ClusterUUID
	opts.AfterClusterSortPresent = true
	if len(cursor.SortValue) > 0 {
		var raw string
		if err := json.Unmarshal(cursor.SortValue, &raw); err != nil {
			return fmt.Errorf("invalid after parameter: %w", err)
		}
		opts.AfterClusterSortValue = raw
	}
	return nil
}

// clusterNextCursor encodes the page anchor for the next request.
func clusterNextCursor(page clusterListPage, orderBy, orderHow string) string {
	if !page.HasNext || page.LastAnchor == nil {
		return ""
	}
	anchor := page.LastAnchor
	raw, _ := json.Marshal(clusterSortValueString(*anchor, orderBy))
	return EncodeClusterCursor(ClusterCursor{
		ClusterUUID: anchor.ClusterUUID,
		SortValue:   raw,
		OrderBy:     orderBy,
		OrderHow:    orderHow,
	})
}

// serveClusterList renders the resolved page as JSON or CSV.
func serveClusterList(c echo.Context, page clusterListPage, opts listoptions.ListOptions, currency string) error {
	if opts.Format == listoptions.ResponseFormatCSV {
		return serveClusterListCSV(c, page)
	}
	offset := opts.Offset
	if opts.HasCursor {
		offset = 0
	}
	nextCursor := clusterNextCursor(page, opts.OrderBy, opts.OrderHow)
	resp := PaginatedCollectionResponse[ClusterListItem](page.Results, c.Request(), page.Count, opts.Limit, offset, page.HasNext, nextCursor)
	resp.Meta.Currency = currency
	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, resp)
}

// serveClusterListCSV streams the resolved rows, one per cluster.
func serveClusterListCSV(c echo.Context, page clusterListPage) error {
	return streamCSV(c, csvFilename("clusters"), func(_ context.Context, w io.Writer) error {
		return generateClusterListCSV(w, page.Results)
	})
}

// generateClusterListCSV writes the cluster list as CSV. It deliberately uses
// the same column names as the fleet savings by_cluster export where they
// overlap.
func generateClusterListCSV(w io.Writer, rows []ClusterListItem) error {
	writer := csv.NewWriter(w)
	header := []string{
		"cluster_uuid", "cluster_alias", "last_reported",
		"recommendation_count", "stale_count", "idle_state", "category",
		"no_cost_count", "has_cost_data",
		"estimated_monthly_savings_value", "estimated_monthly_savings_units",
	}
	if err := writer.Write(header); err != nil {
		return err
	}
	for _, r := range rows {
		lastReported := ""
		if r.LastReported != nil {
			lastReported = *r.LastReported
		}
		if err := writer.Write(sanitizeCSVRow([]string{
			r.ClusterUUID, r.ClusterAlias, lastReported,
			strconv.Itoa(r.RecommendationCount), strconv.Itoa(r.StaleCount),
			r.IdleState, r.Category,
			strconv.Itoa(r.NoCostCount), strconv.FormatBool(r.HasCostData),
			r.EstimatedMonthlySavings.Value, r.EstimatedMonthlySavings.Units,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

// resolveClusterListCurrency resolves the stored currency for the scoped set
// and converts to the caller's display currency, mirroring the fleet summary.
func resolveClusterListCurrency(ctx context.Context, orgID string, clusterUUIDs []string) string {
	stored := resolveFleetCurrency(ctx, orgID, clusterUUIDs)
	user := resolveUserCurrency(ctx, orgID, stored)
	rate := fetchExchangeRate(ctx, orgID, stored, user)
	if rate == costdata.PPBIdentity && stored != user {
		return stored
	}
	return user
}

// applyClusterCurrency rewrites each row's MoneyAmount into the display currency.
func applyClusterCurrency(rows []ClusterListItem, currency string) {
	for i := range rows {
		rows[i].EstimatedMonthlySavings = money.FormatCentsToAmount(rows[i].savingsCents, currency)
	}
}

// ---- Aggregate query ----

// clusterAggregateSQL builds the per-cluster aggregate. It mirrors
// fleetSavingsByClusterSQL's tables and predicates (#978 design), adding the
// counts and the namespace rollup.
//
// Argument layout comes from the shared savings helper, so the cluster filter
// and the engine/term/vm-term placeholders cannot drift from the fleet rollup
// it is meant to agree with.
func clusterAggregateSQL(agg clusterAggregate) (string, []any) {
	clusterFilter, args, engineParam, termParam, vmTermParam := savingsSummaryQueryArgs(
		agg.OrgID, agg.ClusterUUIDs, agg.Engine, agg.Term,
	)
	// The same UUID set, qualified for the namespace CTE's alias.
	nsClusterFilter, _ := savingsSummaryClusterArgsForColumn(agg.OrgID, agg.ClusterUUIDs, "ns.cluster_uuid")
	engineRef := fmt.Sprintf("$%d", engineParam)
	termRef := fmt.Sprintf("$%d", termParam)
	vmTermRef := fmt.Sprintf("$%d", vmTermParam)
	noCostCode := fmt.Sprintf("%d", engine.NotifNoCostData)

	var tagCTE, tagJoin string
	// Tag filtering keeps a cluster whose containers match, whether or not the
	// cluster also has namespace rows: the tag catalog is container-level, so
	// binding it through namespace_recommendation_sets would silently drop
	// node/PVC-only clusters. rec_clusters is defined first, so the correlated
	// EXISTS can read its text UUID (cast back for the UUID column).
	if clause, tagArgs, _ := model.TagFilterExistsClause(agg.OrgID, "rc.cluster_uuid::uuid", "", agg.TagFilters, len(args)+1); clause != "" {
		args = append(args, tagArgs...)
		tagCTE = `,
		tag_clusters AS (
			SELECT DISTINCT rc.cluster_uuid
			FROM rec_clusters rc
			WHERE ` + clause + `
		)`
		tagJoin = "\n\t\tJOIN tag_clusters tc ON tc.cluster_uuid = rc.cluster_uuid"
	}

	containerCond := "TRUE"
	nsStale := ""
	nonContainer := ""
	switch agg.Stale {
	case clusterStaleExclude:
		containerCond = "stale = false"
		nsStale = " AND ns.stale = false"
	case clusterStaleOnly:
		containerCond = "stale = true"
		nsStale = " AND ns.stale = true"
		nonContainer = " AND FALSE"
	}

	return `
		WITH rec_clusters AS (
			SELECT DISTINCT cluster_uuid::text AS cluster_uuid
			FROM recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + clusterFilter + `
			  AND ` + containerCond + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM node_recommendations
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + clusterFilter + nonContainer + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM pvc_recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + clusterFilter + nonContainer + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM snapshot_recommendation_sets
			WHERE org_id = $1` + clusterFilter + nonContainer + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM vm_recommendations
			WHERE org_id = $1 AND term = ` + vmTermRef + ` AND engine = ` + engineRef + clusterFilter + nonContainer + `
		),
		container_stats AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COUNT(*) FILTER (WHERE ` + containerCond + `)::int AS rec_count,
			       COUNT(*) FILTER (WHERE stale = true)::int AS stale_count,
			       COUNT(*) FILTER (WHERE ` + containerCond + ` AND notification_codes @> ARRAY[` + noCostCode + `::smallint])::int AS no_cost_count,
			       COALESCE(SUM(estimated_savings_cents) FILTER (WHERE ` + containerCond + `), 0)::bigint AS savings_cents
			FROM recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + clusterFilter + `
			GROUP BY cluster_uuid
		),
		node_stats AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COUNT(*)::int AS rec_count,
			       COUNT(*) FILTER (WHERE notification_codes @> ARRAY[` + noCostCode + `::smallint])::int AS no_cost_count,
			       COALESCE(SUM(estimated_savings_cents), 0)::bigint AS savings_cents
			FROM node_recommendations
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + clusterFilter + nonContainer + `
			GROUP BY cluster_uuid
		),
		pvc_stats AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COUNT(*)::int AS rec_count,
			       COUNT(*) FILTER (WHERE notification_codes @> ARRAY[` + noCostCode + `::smallint])::int AS no_cost_count,
			       COALESCE(SUM(estimated_savings_cents), 0)::bigint AS savings_cents
			FROM pvc_recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + clusterFilter + nonContainer + `
			GROUP BY cluster_uuid
		),
		snapshot_stats AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COUNT(*)::int AS rec_count,
			       COALESCE(SUM(estimated_cost_cents), 0)::bigint AS savings_cents
			FROM snapshot_recommendation_sets
			WHERE org_id = $1` + clusterFilter + nonContainer + `
			GROUP BY cluster_uuid
		),
		vm_stats AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COUNT(*)::int AS rec_count,
			       COALESCE(SUM(estimated_savings_cents), 0)::bigint AS savings_cents
			FROM vm_recommendations
			WHERE org_id = $1 AND term = ` + vmTermRef + ` AND engine = ` + engineRef + clusterFilter + nonContainer + `
			GROUP BY cluster_uuid
		),
		cluster_ns AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COUNT(*) FILTER (WHERE COALESCE(NULLIF(idle_state, ''), 'active') = 'active')::int AS active_ns,
			       COUNT(*) FILTER (WHERE idle_state = 'idle')::int AS idle_ns,
			       COUNT(*) FILTER (WHERE idle_state = 'zombie')::int AS zombie_ns,
			       COUNT(*) FILTER (WHERE category = 'zombie')::int AS cat_zombie,
			       COUNT(*) FILTER (WHERE category = 'idle')::int AS cat_idle,
			       COUNT(*) FILTER (WHERE category = 'undersized')::int AS cat_undersized,
			       COUNT(*) FILTER (WHERE category = 'oversized')::int AS cat_oversized,
			       COUNT(*) FILTER (WHERE category = 'optimized')::int AS cat_optimized
			FROM namespace_recommendation_sets ns
			WHERE ns.org_id = $1 AND ns.term = ` + termRef + ` AND ns.engine = ` + engineRef + nsStale + nsClusterFilter + `
			GROUP BY ns.cluster_uuid
		)` + tagCTE + `
		SELECT rc.cluster_uuid,
		       COALESCE(c.cluster_alias, rc.cluster_uuid) AS cluster_alias,
		       c.last_reported_at,
		       (COALESCE(cs.rec_count, 0) + COALESCE(ns.rec_count, 0) + COALESCE(ps.rec_count, 0) + COALESCE(ss.rec_count, 0) + COALESCE(vs.rec_count, 0))::int AS recommendation_count,
		       COALESCE(cs.stale_count, 0)::int AS stale_count,
		       (COALESCE(cs.rec_count, 0) + COALESCE(ns.rec_count, 0) + COALESCE(ps.rec_count, 0))::int AS cost_rec_count,
		       (COALESCE(cs.no_cost_count, 0) + COALESCE(ns.no_cost_count, 0) + COALESCE(ps.no_cost_count, 0))::int AS no_cost_count,
		       (COALESCE(cs.savings_cents, 0) + COALESCE(ns.savings_cents, 0) + COALESCE(ps.savings_cents, 0) + COALESCE(ss.savings_cents, 0) + COALESCE(vs.savings_cents, 0))::bigint AS savings_cents,
		       COALESCE(cs.savings_cents, 0)::bigint AS container_cents,
		       COALESCE(ns.savings_cents, 0)::bigint AS node_cents,
		       COALESCE(ps.savings_cents, 0)::bigint AS pvc_cents,
		       COALESCE(ss.savings_cents, 0)::bigint AS snapshot_cents,
		       COALESCE(vs.savings_cents, 0)::bigint AS vm_cents,
		       COALESCE(cn.active_ns, 0)::int AS active_ns,
		       COALESCE(cn.idle_ns, 0)::int AS idle_ns,
		       COALESCE(cn.zombie_ns, 0)::int AS zombie_ns,
		       COALESCE(cn.cat_zombie, 0)::int AS cat_zombie,
		       COALESCE(cn.cat_idle, 0)::int AS cat_idle,
		       COALESCE(cn.cat_undersized, 0)::int AS cat_undersized,
		       COALESCE(cn.cat_oversized, 0)::int AS cat_oversized,
		       COALESCE(cn.cat_optimized, 0)::int AS cat_optimized
		FROM rec_clusters rc` + tagJoin + `
		LEFT JOIN (
			-- clusters.cluster_uuid is not globally unique (two sources can
			-- register the same cluster): fan-out here would duplicate a list
			-- row and break the (sort value, cluster_uuid) cursor. Pick one
			-- alias per cluster deterministically.
			SELECT DISTINCT ON (org_id, cluster_uuid)
			       org_id, cluster_uuid, cluster_alias, last_reported_at
			FROM clusters
			WHERE org_id = $1
			ORDER BY org_id, cluster_uuid, last_reported_at DESC NULLS LAST, cluster_alias
		) c ON c.cluster_uuid::text = rc.cluster_uuid
		LEFT JOIN container_stats cs ON cs.cluster_uuid = rc.cluster_uuid
		LEFT JOIN node_stats ns ON ns.cluster_uuid = rc.cluster_uuid
		LEFT JOIN pvc_stats ps ON ps.cluster_uuid = rc.cluster_uuid
		LEFT JOIN snapshot_stats ss ON ss.cluster_uuid = rc.cluster_uuid
		LEFT JOIN vm_stats vs ON vs.cluster_uuid = rc.cluster_uuid
		LEFT JOIN cluster_ns cn ON cn.cluster_uuid = rc.cluster_uuid
		ORDER BY rc.cluster_uuid`, args
}

// runClusterAggregate executes the aggregate and maps rows to ClusterListItem.
func runClusterAggregate(ctx context.Context, pool *pgxpool.Pool, agg clusterAggregate) ([]ClusterListItem, error) {
	sql, args := clusterAggregateSQL(agg)
	return runHeavyFleetSavingsQuery(ctx, pool, func(ctx context.Context, q database.QueryRower) ([]ClusterListItem, error) {
		rows, err := q.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		items := []ClusterListItem{}
		for rows.Next() {
			var r ClusterListItem
			var lastReported *time.Time
			var savingsCents, containerCents, nodeCents, pvcCents, snapshotCents, vmCents int64
			if err := rows.Scan(
				&r.ClusterUUID, &r.ClusterAlias, &lastReported,
				&r.RecommendationCount, &r.StaleCount, &r.costRecCount, &r.NoCostCount,
				&savingsCents, &containerCents, &nodeCents, &pvcCents, &snapshotCents, &vmCents,
				&r.activeNS, &r.idleNS, &r.zombieNS,
				&r.catZombie, &r.catIdle, &r.catUndersize, &r.catOversize, &r.catOptimized,
			); err != nil {
				return nil, err
			}
			r.savingsCents = savingsCents
			r.containerCents = containerCents
			r.nodeCents = nodeCents
			r.pvcCents = pvcCents
			r.snapshotCents = snapshotCents
			r.vmCents = vmCents
			r.HasCostData = r.costRecCount > 0 && r.NoCostCount < r.costRecCount
			if lastReported != nil {
				s := lastReported.UTC().Format(time.RFC3339)
				r.LastReported = &s
				r.lastReportedAt = lastReported
			}
			items = append(items, r)
		}
		return items, rows.Err()
	})
}
