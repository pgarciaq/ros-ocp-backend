package api

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/labstack/echo/v4"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
)

var heatmapScanErrors = promauto.NewCounter(prometheus.CounterOpts{
	Name: "rosocp_fleet_heatmap_scan_errors_total",
	Help: "Number of fleet heatmap rows that failed to scan (schema mismatch or data corruption)",
})

// FleetHeatmapMeta is the metadata object for fleet heatmap responses.
type FleetHeatmapMeta struct {
	Count        int      `json:"count"`
	Metric       string   `json:"metric"`
	Term         string   `json:"term"`
	Engine       string   `json:"engine"`
	LatestUpdate string   `json:"latest_update"`
	DataWindow   string   `json:"data_window"`
	Currency     string   `json:"currency"`
	Warnings     []string `json:"warnings,omitempty"`
}

// FleetHeatmapNode is a single node cell in the fleet heatmap.
type FleetHeatmapNode struct {
	Node                  string  `json:"node"`
	ClusterUUID           string  `json:"cluster_uuid"`
	ClusterAlias          string  `json:"cluster_alias"`
	MachineSetName        string  `json:"machineset_name"`
	InstanceType          string  `json:"instance_type"`
	CPUUtilP95            float32 `json:"cpu_util_p95"`
	MemUtilP95            float32 `json:"mem_util_p95"`
	IdleState             string  `json:"idle_state"`
	UtilizationBand       string  `json:"utilization_band"`
	NodeCountReduction    int     `json:"node_count_reduction"`
	EstimatedSavingsCents int64   `json:"estimated_savings_cents"`
}

// FleetHeatmapResponse is the full response for GET /recommendations/openshift/fleet-heatmap.
type FleetHeatmapResponse struct {
	Meta FleetHeatmapMeta   `json:"meta"`
	Data []FleetHeatmapNode `json:"data"`
}

const (
	defaultHeatmapTerm   = "medium"
	defaultHeatmapEngine = "cost"
	defaultHeatmapMetric = "cpu"
)

// UtilizationBand maps a p95 utilization ratio and idle state to a display band.
func UtilizationBand(utilP95 float32, idleState string) string {
	if idleState == "idle" || idleState == "zombie" || utilP95 < 0.10 {
		return "idle"
	}
	if utilP95 < 0.30 {
		return "low"
	}
	if utilP95 < 0.65 {
		return "moderate"
	}
	if utilP95 < 0.85 {
		return "healthy"
	}
	return "hot"
}

func dataWindowLabel(term string, terms []engine.TermConfig) string {
	days, ok := windowDaysForTerm(term, terms)
	if !ok {
		// The term is validated upstream and every node config carries all
		// three, so this only keeps a corrupt or partial config from emitting
		// an empty description: fall back to the plugin's own table, never to
		// a literal (#1153).
		days, ok = windowDaysForTerm(term, engine.DefaultTermsForPlugin("node"))
	}
	if !ok {
		return ""
	}
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("%d %s (%s term p95)", days, unit, term)
}

func windowDaysForTerm(term string, terms []engine.TermConfig) (int, bool) {
	for _, t := range terms {
		if t.Name == term {
			return t.WindowDays, true
		}
	}
	return 0, false
}

// GetFleetHeatmap returns all nodes colored by utilization, grouped by MachineSet.
func GetFleetHeatmap(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	pool := database.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()

	// filter[term] accepts both published spellings (short and short_term,
	// any case) like every other surface, but the heatmap payload and cache
	// key keep the bare form (#959). The old validator accepted only the bare
	// spelling, so a client passing the `_term` value its siblings accept got
	// a 400 here.
	term, termErr := queryparams.NormalizeRecommendationTermFilter(queryparams.FirstFilter(c, "term"))
	if termErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": termErr.Error()})
	}
	if term == "" {
		term = defaultHeatmapTerm
	}
	// Named engineFilter: the engine package is imported in this file for the
	// effective node term config (#1153), and a local `engine` would shadow it.
	engineFilter := queryparams.FirstFilter(c, "engine")
	if engineFilter == "" {
		engineFilter = defaultHeatmapEngine
	}
	if engineFilter != "cost" && engineFilter != "performance" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "invalid engine; must be 'cost' or 'performance'"})
	}
	metric := c.QueryParam("metric")
	if metric == "" {
		metric = defaultHeatmapMetric
	}
	if metric != "cpu" && metric != "memory" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "invalid metric; must be 'cpu' or 'memory'"})
	}

	// #1153: meta.data_window describes the window the p95 was computed over, so
	// it reads the effective node term config (org override > plugin default)
	// instead of a fixed 1/7/15 table. One cached lookup per request; the
	// settings path invalidates on write.
	nodeTerms, termsErr := engine.LoadTermConfigCached(ctx, pool, orgID, "node")
	if termsErr != nil {
		hlog.Warnf("fleet heatmap: load node term config failed, using plugin defaults: %v", termsErr)
		nodeTerms = engine.DefaultTermsForPlugin("node")
	}
	dataWindow := dataWindowLabel(term, nodeTerms)

	// #1162 (owner decision): a heatmap row is one node and carries no
	// namespace, so a project grant neither orders nor narrows it — it is
	// denied rather than served the org's node population. A node or cluster
	// grant keeps the surface, scoped as before.
	if nodePopulationDenied(userPerms) {
		setRecommendationNoStore(c)
		return c.JSON(http.StatusOK, FleetHeatmapResponse{
			Meta: FleetHeatmapMeta{
				Count:      0,
				Metric:     metric,
				Term:       term,
				Engine:     engineFilter,
				DataWindow: dataWindow,
				Currency:   resolveListCurrencyFromRequest(c, orgID),
			},
			Data: []FleetHeatmapNode{},
		})
	}

	// #970: filter[cluster], filter[exact:cluster] and exclude[cluster] are
	// resolved once. The cache key carries the whole scope (family tags plus
	// values, sorted), so a filtered request can never read an unfiltered entry
	// or another filter's entry; before this only the first plain value was
	// read and exact/exclude were dropped.
	clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
	if clusterScopeErr != nil {
		return respondClusterFilterScopeError(c, clusterScopeErr, "unable to resolve clusters for organization")
	}

	scope := rbac.ResolveScope(userPerms)
	rbacScoped := scope.Clusters.Narrowed()
	cacheKey := fleetheatmap.CacheKey(orgID, rbacScoped, userPerms, metric, term, engineFilter, clusterScope.Signature())
	maxNodes := config.GetConfig().FleetHeatmapMaxNodes
	if cached, ok := fleetheatmap.Get(cacheKey); ok {
		// #754: node RBAC scope is applied per request on EVERY path; the
		// cache holds the org-level pool, never a per-user filtered response.
		if p, ok := cached.(fleetHeatmapCachePayload); ok {
			return c.JSON(http.StatusOK, applyNodeScopeToHeatmap(p, userPerms, metric, term, engineFilter, maxNodes, dataWindow))
		}
		// Unexpected cached type: fall through and recompute.
	}

	var allowedClusters []string
	needsClusterFilter := scope.Clusters.Narrowed() || clusterScope.Active()

	if needsClusterFilter {
		allClusters, clErr := getClustersForOrg(ctx, orgID)
		if clErr != nil {
			hlog.Errorf("fleet heatmap: get clusters failed: %v", clErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to resolve clusters for organization",
			})
		}
		allowedClusters = filterClustersByRBAC(allClusters, userPerms)
		// The scope narrows within the grant, never widens it. An include that
		// matched nothing leaves the set empty, which the caller renders as
		// 200 + empty — the behaviour this surface already had.
		allowedClusters = applyClusterFilterScope(allowedClusters, clusterScope)
		if len(allowedClusters) == 0 {
			resp := FleetHeatmapResponse{
				Meta: FleetHeatmapMeta{Count: 0, Metric: metric, Term: term, Engine: engineFilter, DataWindow: dataWindow, Currency: resolveListCurrencyFromRequest(c, orgID)},
				Data: []FleetHeatmapNode{},
			}
			return c.JSON(http.StatusOK, resp)
		}
	}

	// maxNodes was read before the cache lookup (#754: the warm path needs it).

	var nodes []FleetHeatmapNode
	var latestUpdate time.Time
	var scanErrors int

	err = database.WithHeavyStatementTimeout(ctx, pool, func(ctx context.Context, q database.QueryRower) error {
		var rows pgx.Rows
		var qErr error
		if needsClusterFilter {
			rows, qErr = q.Query(ctx, fleetHeatmapSQL(true),
				orgID, term, engineFilter, allowedClusters, maxNodes+1,
			)
		} else {
			rows, qErr = q.Query(ctx, fleetHeatmapSQL(false),
				orgID, term, engineFilter, maxNodes+1,
			)
		}
		if qErr != nil {
			return qErr
		}
		defer rows.Close()

		for rows.Next() {
			var n FleetHeatmapNode
			var updatedAt sql.NullTime
			if scanErr := rows.Scan(
				&n.Node, &n.ClusterUUID, &n.ClusterAlias,
				&n.MachineSetName, &n.InstanceType,
				&n.CPUUtilP95, &n.MemUtilP95,
				&n.IdleState,
				&n.NodeCountReduction, &n.EstimatedSavingsCents,
				&updatedAt,
			); scanErr != nil {
				scanErrors++
				heatmapScanErrors.Inc()
				hlog.Warnf("fleet heatmap row scan failed: %v", scanErr)
				continue
			}

			utilP95 := n.CPUUtilP95
			if metric == "memory" {
				utilP95 = n.MemUtilP95
			}
			n.UtilizationBand = UtilizationBand(utilP95, n.IdleState)

			if updatedAt.Valid && updatedAt.Time.After(latestUpdate) {
				latestUpdate = updatedAt.Time
			}

			nodes = append(nodes, n)
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			return rowsErr
		}
		return nil
	})
	if err != nil {
		if database.IsStatementTimeoutCancellation(err) {
			database.RecordStatementTimeoutCancellation(err)
			hlog.Warnf("fleet heatmap query timed out: %v", err)
		} else {
			hlog.Errorf("fleet heatmap query failed: %v", err)
		}
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch fleet heatmap data",
		})
	}

	// #754: no node filtering or truncation here — the cache stores the
	// org-level pre-truncation pool; per-user rendering happens in
	// applyNodeScopeToHeatmap on every request (cold and warm).

	storedCurrency := resolveFleetCurrency(ctx, orgID, allowedClusters)
	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}
	if rate != costdata.PPBIdentity {
		for i := range nodes {
			nodes[i].EstimatedSavingsCents = costdata.ConvertCentsPPB(nodes[i].EstimatedSavingsCents, rate)
		}
	}

	latestStr := ""
	if !latestUpdate.IsZero() {
		latestStr = latestUpdate.Format(time.RFC3339)
	}

	if nodes == nil {
		nodes = []FleetHeatmapNode{}
	}

	payload := fleetHeatmapCachePayload{
		Nodes:           nodes,
		LatestUpdate:    latestStr,
		ScanErrors:      scanErrors,
		DisplayCurrency: displayCurrency,
	}
	if config.GetConfig() != nil {
		fleetheatmap.Put(cacheKey, payload)
	}
	return c.JSON(http.StatusOK, applyNodeScopeToHeatmap(payload, userPerms, metric, term, engineFilter, maxNodes, dataWindow))
}

// fleetHeatmapCachePayload is the org-level cached state: the
// pre-truncation node pool and org-level metadata. Per-user concerns (node
// RBAC scope, maxNodes truncation, Count, cap warning) are applied per
// request by applyNodeScopeToHeatmap and are never baked into the shared
// cache (#754). The pool is treated as immutable after Put: only read-only
// views are handed out.
type fleetHeatmapCachePayload struct {
	Nodes           []FleetHeatmapNode
	LatestUpdate    string
	ScanErrors      int
	DisplayCurrency string
}

// applyNodeScopeToHeatmap renders a per-user response from the org-level
// cached pool: the node RBAC filter builds a NEW slice (the shared pool is
// never mutated — #754 criterion: no in-place filtering), then maxNodes
// truncation and per-user Count/cap warning. Pure function of its inputs.
//
// Immutability contract (#754 review): when no restriction and no truncation
// apply, the returned Data aliases the cached pool's backing array. That is
// safe only because the handler serializes the response and nothing further
// touches Data — any future response enrichment or in-place edit of Data
// MUST copy first, or it corrupts the shared cache for every other caller.
func applyNodeScopeToHeatmap(p fleetHeatmapCachePayload, userPerms map[string][]string, metric, term, engine string, maxNodes int, dataWindow string) FleetHeatmapResponse {
	nodes := p.Nodes
	if restrict, allowed := openshiftNodeRBACScope(userPerms); restrict {
		allowedSet := make(map[string]bool, len(allowed))
		for _, name := range allowed {
			allowedSet[name] = true
		}
		filtered := make([]FleetHeatmapNode, 0, len(nodes))
		for _, n := range nodes {
			if allowedSet[n.Node] {
				filtered = append(filtered, n)
			}
		}
		nodes = filtered
	}
	var warnings []string
	if len(nodes) > maxNodes {
		nodes = nodes[:maxNodes]
		warnings = append(warnings, fmt.Sprintf(
			"Results capped at %d nodes. Filter by cluster to narrow scope.", maxNodes))
	}
	if p.ScanErrors > 0 {
		rowWord := "rows"
		if p.ScanErrors == 1 {
			rowWord = "row"
		}
		warnings = append(warnings, fmt.Sprintf("%d %s could not be read", p.ScanErrors, rowWord))
	}
	if nodes == nil {
		nodes = []FleetHeatmapNode{}
	}
	return FleetHeatmapResponse{
		Meta: FleetHeatmapMeta{
			Count:        len(nodes),
			Metric:       metric,
			Term:         term,
			Engine:       engine,
			LatestUpdate: p.LatestUpdate,
			DataWindow:   dataWindow,
			Currency:     p.DisplayCurrency,
			Warnings:     warnings,
		},
		Data: nodes,
	}
}

// fleetHeatmapSQL is the fleet heatmap node query. Org scoping is on
// node_recommendations.org_id. clusters is joined only for cluster_alias,
// predicated on c.org_id so a colliding UUID cannot pick another tenant's
// alias (#445 slice B).
func fleetHeatmapSQL(filterClusters bool) string {
	clusterPred := ""
	limitParam := "$4"
	if filterClusters {
		clusterPred = `
					AND nr.cluster_uuid::text = ANY($4)`
		limitParam = "$5"
	}
	return `
				SELECT nr.node, nr.cluster_uuid::text, COALESCE(c.cluster_alias, nr.cluster_uuid::text),
					COALESCE(nr.machineset_name, ''), COALESCE(nr.instance_type, ''),
					COALESCE(nr.cpu_util_p95, 0), COALESCE(nr.mem_util_p95, 0),
					COALESCE(nr.idle_state, 'active'),
					COALESCE(nr.node_count_reduction, 0), COALESCE(nr.estimated_savings_cents, 0),
					nr.updated_at
				FROM node_recommendations nr
				LEFT JOIN clusters c ON nr.cluster_uuid = c.cluster_uuid AND c.org_id = $1
				WHERE nr.org_id = $1 AND nr.term = $2 AND nr.engine = $3` + clusterPred + `
				-- #754 review: (machineset_name, node) is not a total order —
				-- the same names can exist in multiple clusters, leaving ties
				-- at the LIMIT boundary. cluster_uuid breaks every remaining
				-- tie (PK: org, cluster, node, term, engine), so which nodes
				-- survive maxNodes truncation is deterministic.
				ORDER BY nr.machineset_name NULLS LAST, nr.node, nr.cluster_uuid
				LIMIT ` + limitParam
}
