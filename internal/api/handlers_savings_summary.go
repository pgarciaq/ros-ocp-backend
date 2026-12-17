package api

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
)

const gpuSavingsFleetSummaryNote = "GPU savings are computed at API read time and are not included in this fleet summary. Query container GPU recommendations or node GPU endpoints for per-workload dollar estimates."

// fleetSavingsBound is the RBAC bound for one savings-summary query (#1162).
//
// ClusterUUIDs is the cluster set the rows must fall in (nil = no cluster
// bound); Namespaces is the namespace set (nil = no namespace bound); Nodes is
// the node grant, applied to node_recommendations — the one savings table with
// no namespace column, so it is bounded by the node grain instead.
type fleetSavingsBound struct {
	ClusterUUIDs []string
	Namespaces   []string
	Nodes        rbac.Decision
}

// nodeFilterSQL appends the caller's node bound to node_recommendations and
// returns the predicate to splice into the query, prefixed with the cluster
// filter. A caller naming no nodes gets a no-match predicate rather than the
// cluster's whole node population: a project grant names namespaces, not the
// nodes they run on (#1162).
func (b fleetSavingsBound) nodeFilterSQL(clusterFilter string, args []interface{}) (string, []interface{}) {
	switch b.Nodes.Mode {
	case rbac.ModeAll:
		return clusterFilter, args
	case rbac.ModeSome:
		return clusterFilter + fmt.Sprintf(" AND node = ANY($%d::text[])", len(args)+1),
			append(args, b.Nodes.Values)
	default:
		return " AND 1 = 0", args
	}
}

// namespaceFilterSQL appends the RBAC namespace bound over column and returns
// the predicate to splice into the query. Call it once the query's own
// arguments are final, so the placeholder number is len(args)+1.
//
// The column is already text, so no ::text cast is emitted. Measured at 20k
// rows for one org: the bound uses idx_ros_rs_org_workload_type_namespace
// (fleet summary, 15.7 ms org-wide → 1.9 ms) and idx_rs_keyset_page (savings
// sum, 9.1 ms → 1.3 ms).
func (b fleetSavingsBound) namespaceFilterSQL(column string, args []interface{}) (string, []interface{}) {
	if len(b.Namespaces) == 0 || column == "" {
		return "", args
	}
	return fmt.Sprintf(" AND %s = ANY($%d::text[])", column, len(args)+1),
		append(args, b.Namespaces)
}

// FleetSavingsByPlugin breaks down persisted savings by recommendation plugin.
type FleetSavingsByPlugin struct {
	Container money.MoneyAmount `json:"container"`
	GPU       money.MoneyAmount `json:"gpu"`
	Node      money.MoneyAmount `json:"node"`
	PVC       money.MoneyAmount `json:"pvc"`
	Snapshot  money.MoneyAmount `json:"snapshot"`
	VM        money.MoneyAmount `json:"vm"`
}

// FleetPluginSavingsBreakdown splits one plugin's signed total into savings
// (positive rows) and additional cost (negative rows, positive magnitude).
// Zero rows belong to neither side. Additive to by_plugin; existing signed
// totals are unchanged (#686).
type FleetPluginSavingsBreakdown struct {
	Savings             money.MoneyAmount `json:"savings"`
	AdditionalCost      money.MoneyAmount `json:"additional_cost"`
	SavingsCount        int               `json:"savings_count"`
	AdditionalCostCount int               `json:"additional_cost_count"`
}

// FleetSavingsBreakdownByPlugin breaks down savings vs additional cost per
// recommendation plugin.
type FleetSavingsBreakdownByPlugin struct {
	Container FleetPluginSavingsBreakdown `json:"container"`
	GPU       FleetPluginSavingsBreakdown `json:"gpu"`
	Node      FleetPluginSavingsBreakdown `json:"node"`
	PVC       FleetPluginSavingsBreakdown `json:"pvc"`
	Snapshot  FleetPluginSavingsBreakdown `json:"snapshot"`
	VM        FleetPluginSavingsBreakdown `json:"vm"`
}

// FleetClusterSavings aggregates savings for a single cluster.
type FleetClusterSavings struct {
	ClusterUUID             string            `json:"cluster_uuid"`
	ClusterAlias            string            `json:"cluster_alias"`
	EstimatedMonthlySavings money.MoneyAmount `json:"estimated_monthly_savings"`
	HasCostData             bool              `json:"has_cost_data"`
}

// FleetIdleStateSavingsRow is one idle_state group in savings-summary group_by[idle_state] responses.
type FleetIdleStateSavingsRow struct {
	IdleState             string            `json:"idle_state"`
	EstimatedMonthlyWaste money.MoneyAmount `json:"estimated_monthly_waste"`
	ContainerCount        int               `json:"container_count"`
}

// FleetSavingsByIdleMeta is metadata for group_by[idle_state] savings responses.
type FleetSavingsByIdleMeta struct {
	Count int `json:"count"`
}

// FleetSavingsByIdleStateResponse is returned when group_by[idle_state] is requested.
type FleetSavingsByIdleStateResponse struct {
	Data []FleetIdleStateSavingsRow `json:"data"`
	Meta FleetSavingsByIdleMeta     `json:"meta"`
}

// FleetSavingsSummaryResponse is the JSON payload for GET /recommendations/openshift/savings-summary.
type FleetSavingsSummaryResponse struct {
	Currency                string                        `json:"currency"`
	EstimatedMonthlySavings money.MoneyAmount             `json:"estimated_monthly_savings"`
	ByCluster               []FleetClusterSavings         `json:"by_cluster"`
	ByPlugin                FleetSavingsByPlugin          `json:"by_plugin"`
	ByPluginBreakdown       FleetSavingsBreakdownByPlugin `json:"by_plugin_breakdown"`
	GPUSavingsNote          string                        `json:"gpu_savings_note,omitempty"`
}

func roundUSD(v float64) float64 {
	return math.Round(v*100) / 100
}

func runHeavyFleetSavingsQuery[T any](ctx context.Context, pool *pgxpool.Pool, fn func(ctx context.Context, q db.QueryRower) (T, error)) (T, error) {
	var zero T
	var result T
	err := db.WithHeavyStatementTimeout(ctx, pool, func(ctx context.Context, q db.QueryRower) error {
		var innerErr error
		result, innerErr = fn(ctx, q)
		return innerErr
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}

// GetFleetSavingsSummary returns aggregated savings across all clusters for the authenticated org.
func GetFleetSavingsSummary(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	engineProfile := queryparams.FirstFilter(c, "engine")
	if engineProfile == "" {
		engineProfile = "cost"
	}
	if engineProfile != "cost" && engineProfile != "performance" {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": "invalid engine"})
	}

	// Same term vocabulary and error contract as every other surface: both
	// published spellings in any case, unknown value is the shared 400
	// (#959). The summary compares against bare terms, so no translation.
	termRaw := queryparams.FirstFilter(c, "term")
	if termRaw == "" {
		termRaw = "medium"
	}
	termProfile, termErr := queryparams.NormalizeRecommendationTermFilter(termRaw)
	if termErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": termErr.Error()})
	}

	responseFormat, formatErr := listoptions.ResolveResponseFormat(c.Request().Header.Get("Accept"), c.QueryParam("format"))
	if formatErr != nil {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": formatErr.Error()})
	}
	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()
	scope := rbac.ResolveScope(userPerms)
	rbacScoped := scope.Narrowed()

	// renderEmpty answers with the response shape the request asked for and
	// zeroes throughout: the grouped shapes, CSV and the default JSON must not
	// silently become the default shape when the caller reads nothing
	// (#753 review).
	renderEmpty := func() error {
		emptyCurrency := resolveListCurrencyFromRequest(c, orgID)
		zero := money.FormatCentsToAmount(0, emptyCurrency)
		setRecommendationNoStore(c)
		if queryparams.GroupByIdleState(c) {
			// #1222: an empty grouped result is a header-only CSV, not JSON.
			if responseFormat == listoptions.ResponseFormatCSV {
				return streamGroupedCSV(c, "savings-summary-groups", []FleetIdleStateSavingsRow{}, generateFleetIdleStateCSV)
			}
			return c.JSON(http.StatusOK, FleetSavingsByIdleStateResponse{
				Data: []FleetIdleStateSavingsRow{},
				Meta: FleetSavingsByIdleMeta{Count: 0},
			})
		}
		if queryparams.GroupByTagKey(c) != "" && config.TagsFeatureEnabled() {
			// #1222: an empty grouped result is a header-only CSV, not JSON.
			if responseFormat == listoptions.ResponseFormatCSV {
				return streamGroupedCSV(c, "savings-summary-groups", []FleetTagSavingsRow{}, generateFleetTagCSV)
			}
			return c.JSON(http.StatusOK, FleetSavingsByTagResponse{
				Data: []FleetTagSavingsRow{},
				Meta: FleetSavingsByTagMeta{Count: 0},
			})
		}
		resp := FleetSavingsSummaryResponse{
			Currency:                emptyCurrency,
			EstimatedMonthlySavings: zero,
			ByCluster:               []FleetClusterSavings{},
			ByPlugin:                fleetSavingsByPluginZeros(emptyCurrency),
			ByPluginBreakdown:       fleetSavingsBreakdownZeros(emptyCurrency),
			GPUSavingsNote:          gpuSavingsFleetSummaryNote,
		}
		if responseFormat == listoptions.ResponseFormatCSV {
			return streamCSV(c, csvFilename("savings-summary"), func(ctx context.Context, w io.Writer) error {
				return generateFleetSavingsSummaryCSV(ctx, w, resp)
			})
		}
		return c.JSON(http.StatusOK, resp)
	}

	if !queryparams.GroupByIdleState(c) && (queryparams.GroupByTagKey(c) == "" || !config.TagsFeatureEnabled()) {
		if cached, ok := fleetsummary.GetSavings(orgID, rbacScoped, userPerms, engineProfile, termProfile); ok {
			resp := fleetSavingsSummaryFromCache(cached)
			setRecommendationNoStore(c)
			if responseFormat == listoptions.ResponseFormatCSV {
				return streamCSV(c, csvFilename("savings-summary"), func(ctx context.Context, w io.Writer) error {
					return generateFleetSavingsSummaryCSV(ctx, w, resp)
				})
			}
			return c.JSON(http.StatusOK, resp)
		}
	}

	// #1162: every row these rollups count is container-grain, so the summary
	// is readable only inside a namespace grant. A node-only identity names no
	// namespace — the #789 reversal (owner decision) — and a settings-only or
	// explicitly empty grant reads nothing (#753). Both get zeroes, not the
	// org's savings.
	if scope.Namespaces.Mode == rbac.ModeNone || scope.Clusters.Mode == rbac.ModeNone {
		return renderEmpty()
	}

	var clusterUUIDs []string
	if scope.Clusters.Mode == rbac.ModeSome {
		allClusters, qerr := getClustersForOrg(ctx, orgID)
		if qerr != nil {
			hlog.Errorf("fleet savings summary: get clusters failed: %v", qerr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to fetch fleet savings summary",
			})
		}
		clusterUUIDs = filterClustersByRBAC(allClusters, userPerms)
		if len(clusterUUIDs) == 0 {
			// The grouped query builders treat an empty cluster slice as NO
			// filter, which would serve org-wide grouped data (#753 review).
			return renderEmpty()
		}
	}
	var namespaces []string
	if scope.Namespaces.Mode == rbac.ModeSome {
		namespaces = scope.Namespaces.Values
	}
	bound := fleetSavingsBound{
		ClusterUUIDs: clusterUUIDs,
		Namespaces:   namespaces,
		Nodes:        scope.Nodes,
	}

	if queryparams.GroupByIdleState(c) {
		// #970: the grouped savings paths are the twelfth cluster surface.
		// filter[cluster], filter[exact:cluster] and exclude[cluster] narrow
		// the set the grouped query scopes on; before this only the first
		// plain value was read. The query builders treat an empty slice as NO
		// filter, so a zero-length result renders the grouped empty shape here.
		clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
		if clusterScopeErr != nil {
			return respondClusterFilterScopeError(c, clusterScopeErr, "unable to fetch fleet savings summary")
		}
		if clusterScope.Active() {
			// The caller's own cluster bound (a cluster grant) is already in
			// clusterUUIDs; a caller without one — a project-only identity —
			// must start from the org's clusters before the filter narrows
			// them, or intersect(nil, given) would render an empty page
			// (#1162).
			if scope.Clusters.Mode != rbac.ModeSome {
				allClusters, clErr := getClustersForOrg(ctx, orgID)
				if clErr != nil {
					hlog.Errorf("fleet savings by idle_state: get clusters failed: %v", clErr)
					return c.JSON(http.StatusServiceUnavailable, echo.Map{
						"status":  "error",
						"message": "unable to fetch fleet savings summary",
					})
				}
				clusterUUIDs = allClusters
			}
			clusterUUIDs = applyClusterFilterScope(clusterUUIDs, clusterScope)
			if len(clusterUUIDs) == 0 {
				setRecommendationNoStore(c)
				return c.JSON(http.StatusOK, FleetSavingsByIdleStateResponse{
					Data: []FleetIdleStateSavingsRow{},
					Meta: FleetSavingsByIdleMeta{Count: 0},
				})
			}
		}
		bound.ClusterUUIDs = clusterUUIDs
		byIdle, qerr := runHeavyFleetSavingsQuery(ctx, pool, func(ctx context.Context, q db.QueryRower) (FleetSavingsByIdleStateResponse, error) {
			return queryFleetSavingsByIdleState(ctx, q, orgID, bound, engineProfile, termProfile)
		})
		if qerr != nil {
			hlog.Errorf("fleet savings by idle_state query failed: %v", qerr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to fetch fleet savings summary",
			})
		}
		setRecommendationNoStore(c)
		if responseFormat == listoptions.ResponseFormatCSV {
			return streamGroupedCSV(c, "savings-summary-groups", byIdle.Data, generateFleetIdleStateCSV)
		}
		return c.JSON(http.StatusOK, byIdle)
	}

	groupByTagKey := queryparams.GroupByTagKey(c)
	if groupByTagKey != "" && config.TagsFeatureEnabled() {
		// #970: same three-mode resolution as the idle-state grouping.
		clusterScope, clusterScopeErr := resolveClusterFilterScope(ctx, pool, orgID, c)
		if clusterScopeErr != nil {
			return respondClusterFilterScopeError(c, clusterScopeErr, "unable to fetch fleet savings summary")
		}
		if clusterScope.Active() {
			if scope.Clusters.Mode != rbac.ModeSome {
				allClusters, clErr := getClustersForOrg(ctx, orgID)
				if clErr != nil {
					hlog.Errorf("fleet savings by tag: get clusters failed: %v", clErr)
					return c.JSON(http.StatusServiceUnavailable, echo.Map{
						"status":  "error",
						"message": "unable to fetch fleet savings summary",
					})
				}
				clusterUUIDs = allClusters
			}
			clusterUUIDs = applyClusterFilterScope(clusterUUIDs, clusterScope)
			if len(clusterUUIDs) == 0 {
				setRecommendationNoStore(c)
				return c.JSON(http.StatusOK, FleetSavingsByTagResponse{
					Data: []FleetTagSavingsRow{},
					Meta: FleetSavingsByTagMeta{Count: 0},
				})
			}
		}
		namespaceFilter := queryparams.FirstFilter(c, "project")
		bound.ClusterUUIDs = clusterUUIDs
		byTag, qerr := runHeavyFleetSavingsQuery(ctx, pool, func(ctx context.Context, q db.QueryRower) (FleetSavingsByTagResponse, error) {
			return queryFleetSavingsByTag(ctx, q, fleetSavingsByTagQuery{
				OrgID:           orgID,
				ClusterUUIDs:    bound.ClusterUUIDs,
				Namespaces:      bound.Namespaces,
				NamespaceFilter: namespaceFilter,
				EngineProfile:   engineProfile,
				TermProfile:     termProfile,
				TagKey:          groupByTagKey,
			})
		})
		if qerr != nil {
			hlog.Errorf("fleet savings by tag query failed: %v", qerr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to fetch fleet savings summary",
			})
		}
		setRecommendationNoStore(c)
		if responseFormat == listoptions.ResponseFormatCSV {
			return streamGroupedCSV(c, "savings-summary-groups", byTag.Data, generateFleetTagCSV)
		}
		return c.JSON(http.StatusOK, byTag)
	}

	storedCurrency := resolveFleetCurrency(ctx, orgID, bound.ClusterUUIDs)
	summary, qerr := runHeavyFleetSavingsQuery(ctx, pool, func(ctx context.Context, q db.QueryRower) (FleetSavingsSummaryResponse, error) {
		return queryFleetSavingsSummary(ctx, q, orgID, bound, engineProfile, termProfile, storedCurrency)
	})
	if qerr != nil {
		hlog.Errorf("fleet savings summary query failed: %v", qerr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch fleet savings summary",
		})
	}

	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}
	convertAndPatchAmount(&summary.EstimatedMonthlySavings, rate, displayCurrency)
	convertAndPatchAmount(&summary.ByPlugin.Container, rate, displayCurrency)
	convertAndPatchAmount(&summary.ByPlugin.GPU, rate, displayCurrency)
	convertAndPatchAmount(&summary.ByPlugin.Node, rate, displayCurrency)
	convertAndPatchAmount(&summary.ByPlugin.PVC, rate, displayCurrency)
	convertAndPatchAmount(&summary.ByPlugin.Snapshot, rate, displayCurrency)
	convertAndPatchAmount(&summary.ByPlugin.VM, rate, displayCurrency)
	convertBreakdownAmounts(&summary.ByPluginBreakdown, rate, displayCurrency)
	for i := range summary.ByCluster {
		convertAndPatchAmount(&summary.ByCluster[i].EstimatedMonthlySavings, rate, displayCurrency)
	}
	summary.Currency = displayCurrency

	summary.GPUSavingsNote = gpuSavingsFleetSummaryNote
	fleetsummary.PutSavings(orgID, rbacScoped, userPerms, engineProfile, termProfile, fleetSavingsSummaryToCache(summary))
	setRecommendationNoStore(c)
	if responseFormat == listoptions.ResponseFormatCSV {
		return streamCSV(c, csvFilename("savings-summary"), func(ctx context.Context, w io.Writer) error {
			return generateFleetSavingsSummaryCSV(ctx, w, summary)
		})
	}
	return c.JSON(http.StatusOK, summary)
}

// convertBreakdownAmounts converts every amount in a per-plugin savings/
// additional-cost split to the display currency. Counts are unaffected.
func convertBreakdownAmounts(split *FleetSavingsBreakdownByPlugin, ratePPB int64, displayCurrency string) {
	entries := []*FleetPluginSavingsBreakdown{
		&split.Container, &split.GPU, &split.Node, &split.PVC, &split.Snapshot, &split.VM,
	}
	for _, e := range entries {
		convertAndPatchAmount(&e.Savings, ratePPB, displayCurrency)
		convertAndPatchAmount(&e.AdditionalCost, ratePPB, displayCurrency)
	}
}

func fleetSavingsSummaryToCache(summary FleetSavingsSummaryResponse) fleetsummary.CachedSavingsSummary {
	byCluster := make([]fleetsummary.CachedClusterSavings, 0, len(summary.ByCluster))
	for _, row := range summary.ByCluster {
		byCluster = append(byCluster, fleetsummary.CachedClusterSavings{
			ClusterUUID:             row.ClusterUUID,
			ClusterAlias:            row.ClusterAlias,
			EstimatedMonthlySavings: row.EstimatedMonthlySavings,
			HasCostData:             row.HasCostData,
		})
	}
	return fleetsummary.CachedSavingsSummary{
		Currency:                summary.Currency,
		EstimatedMonthlySavings: summary.EstimatedMonthlySavings,
		ByCluster:               byCluster,
		ByPlugin: fleetsummary.CachedSavingsByPlugin{
			Container: summary.ByPlugin.Container,
			GPU:       summary.ByPlugin.GPU,
			Node:      summary.ByPlugin.Node,
			PVC:       summary.ByPlugin.PVC,
			Snapshot:  summary.ByPlugin.Snapshot,
			VM:        summary.ByPlugin.VM,
		},
		ByPluginBreakdown: cachedBreakdown(summary.ByPluginBreakdown),
		GPUSavingsNote:    summary.GPUSavingsNote,
	}
}

func cachedBreakdownEntry(e FleetPluginSavingsBreakdown) fleetsummary.CachedPluginSavingsBreakdown {
	return fleetsummary.CachedPluginSavingsBreakdown{
		Savings:             e.Savings,
		AdditionalCost:      e.AdditionalCost,
		SavingsCount:        e.SavingsCount,
		AdditionalCostCount: e.AdditionalCostCount,
	}
}

func cachedBreakdown(split FleetSavingsBreakdownByPlugin) fleetsummary.CachedSavingsBreakdownByPlugin {
	return fleetsummary.CachedSavingsBreakdownByPlugin{
		Container: cachedBreakdownEntry(split.Container),
		GPU:       cachedBreakdownEntry(split.GPU),
		Node:      cachedBreakdownEntry(split.Node),
		PVC:       cachedBreakdownEntry(split.PVC),
		Snapshot:  cachedBreakdownEntry(split.Snapshot),
		VM:        cachedBreakdownEntry(split.VM),
	}
}

func fleetSavingsSummaryFromCache(cached fleetsummary.CachedSavingsSummary) FleetSavingsSummaryResponse {
	byCluster := make([]FleetClusterSavings, 0, len(cached.ByCluster))
	for _, row := range cached.ByCluster {
		byCluster = append(byCluster, FleetClusterSavings{
			ClusterUUID:             row.ClusterUUID,
			ClusterAlias:            row.ClusterAlias,
			EstimatedMonthlySavings: row.EstimatedMonthlySavings,
			HasCostData:             row.HasCostData,
		})
	}
	return FleetSavingsSummaryResponse{
		Currency:                cached.Currency,
		EstimatedMonthlySavings: cached.EstimatedMonthlySavings,
		ByCluster:               byCluster,
		ByPlugin: FleetSavingsByPlugin{
			Container: cached.ByPlugin.Container,
			GPU:       cached.ByPlugin.GPU,
			Node:      cached.ByPlugin.Node,
			PVC:       cached.ByPlugin.PVC,
			Snapshot:  cached.ByPlugin.Snapshot,
			VM:        cached.ByPlugin.VM,
		},
		ByPluginBreakdown: fromCachedBreakdown(cached.ByPluginBreakdown),
		GPUSavingsNote:    cached.GPUSavingsNote,
	}
}

func fromCachedBreakdownEntry(e fleetsummary.CachedPluginSavingsBreakdown) FleetPluginSavingsBreakdown {
	return FleetPluginSavingsBreakdown{
		Savings:             e.Savings,
		AdditionalCost:      e.AdditionalCost,
		SavingsCount:        e.SavingsCount,
		AdditionalCostCount: e.AdditionalCostCount,
	}
}

func fromCachedBreakdown(cached fleetsummary.CachedSavingsBreakdownByPlugin) FleetSavingsBreakdownByPlugin {
	return FleetSavingsBreakdownByPlugin{
		Container: fromCachedBreakdownEntry(cached.Container),
		GPU:       fromCachedBreakdownEntry(cached.GPU),
		Node:      fromCachedBreakdownEntry(cached.Node),
		PVC:       fromCachedBreakdownEntry(cached.PVC),
		Snapshot:  fromCachedBreakdownEntry(cached.Snapshot),
		VM:        fromCachedBreakdownEntry(cached.VM),
	}
}

func queryFleetSavingsSummary(ctx context.Context, q db.QueryRower, orgID string, bound fleetSavingsBound, engineProfile, termProfile, currency string) (FleetSavingsSummaryResponse, error) {
	if currency == "" {
		currency = costdata.DefaultCurrency
	}
	resp := FleetSavingsSummaryResponse{
		Currency:  currency,
		ByCluster: []FleetClusterSavings{},
	}

	byPlugin, breakdown, totalCents, err := queryFleetSavingsByPlugin(ctx, q, orgID, bound, engineProfile, termProfile, currency)
	if err != nil {
		return resp, err
	}
	resp.ByPlugin = byPlugin
	resp.ByPluginBreakdown = breakdown
	resp.EstimatedMonthlySavings = money.FormatCentsToAmount(totalCents, currency)

	byCluster, err := queryFleetSavingsByCluster(ctx, q, orgID, bound, engineProfile, termProfile, currency)
	if err != nil {
		return resp, err
	}
	resp.ByCluster = byCluster
	return resp, nil
}

func fleetSavingsByPluginZeros(currency string) FleetSavingsByPlugin {
	zero := money.FormatCentsToAmount(0, currency)
	return FleetSavingsByPlugin{
		Container: zero,
		GPU:       zero,
		Node:      zero,
		PVC:       zero,
		Snapshot:  zero,
		VM:        zero,
	}
}

func fleetSavingsBreakdownZeros(currency string) FleetSavingsBreakdownByPlugin {
	return FleetSavingsBreakdownByPlugin{
		Container: breakdownZeros(currency),
		GPU:       breakdownZeros(currency),
		Node:      breakdownZeros(currency),
		PVC:       breakdownZeros(currency),
		Snapshot:  breakdownZeros(currency),
		VM:        breakdownZeros(currency),
	}
}

func queryFleetSavingsByPlugin(ctx context.Context, q db.QueryRower, orgID string, bound fleetSavingsBound, engineProfile, termProfile, currency string) (FleetSavingsByPlugin, FleetSavingsBreakdownByPlugin, int64, error) {
	var out FleetSavingsByPlugin
	var split FleetSavingsBreakdownByPlugin
	if currency == "" {
		currency = costdata.DefaultCurrency
	}
	clusterFilter, args, engineParam, termParam, vmTermParam := savingsSummaryQueryArgs(orgID, bound.ClusterUUIDs, engineProfile, termProfile)
	engineRef := fmt.Sprintf("$%d", engineParam)
	termRef := fmt.Sprintf("$%d", termParam)
	vmTermRef := fmt.Sprintf("$%d", vmTermParam)

	// Namespace membership applies to every table here except
	// node_recommendations, which carries no namespace column; its rows are
	// governed by the node grant instead (#1162).
	namespaceFilter, args := bound.namespaceFilterSQL("namespace", args)
	scopedFilter := clusterFilter + namespaceFilter
	nodeFilter, args := bound.nodeFilterSQL(clusterFilter, args)

	var containerCents, nodeCents, pvcCents, snapshotCents, vmCents int64
	var containerSave, containerCost, nodeSave, nodeCost, pvcSave, pvcCost, snapshotSave, snapshotCost, vmSave, vmCost int64
	var containerSaveN, containerCostN, nodeSaveN, nodeCostN, pvcSaveN, pvcCostN, snapshotSaveN, snapshotCostN, vmSaveN, vmCostN int64
	err := q.QueryRow(ctx, `
		SELECT
			COALESCE((
				SELECT SUM(estimated_savings_cents)
				FROM recommendation_sets
				WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND stale = false`+scopedFilter+`
			), 0),
			COALESCE((
				SELECT SUM(estimated_savings_cents)
				FROM node_recommendations
				WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+nodeFilter+`
			), 0),
			COALESCE((
				SELECT SUM(estimated_savings_cents)
				FROM pvc_recommendation_sets
				WHERE org_id = $1 AND term = `+termRef+scopedFilter+`
			), 0),
			COALESCE((
				SELECT SUM(estimated_cost_cents)
				FROM snapshot_recommendation_sets
				WHERE org_id = $1`+scopedFilter+`
			), 0),
			COALESCE((
				SELECT SUM(estimated_savings_cents)
				FROM vm_recommendations
				WHERE org_id = $1 AND term = `+vmTermRef+` AND engine = `+engineRef+scopedFilter+`
			), 0),
			COALESCE((SELECT SUM(estimated_savings_cents) FROM recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND stale = false AND estimated_savings_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT -SUM(estimated_savings_cents) FROM recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND stale = false AND estimated_savings_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND stale = false AND estimated_savings_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND stale = false AND estimated_savings_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT SUM(estimated_savings_cents) FROM node_recommendations WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND estimated_savings_cents > 0`+nodeFilter+`), 0),
			COALESCE((SELECT -SUM(estimated_savings_cents) FROM node_recommendations WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND estimated_savings_cents < 0`+nodeFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM node_recommendations WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND estimated_savings_cents > 0`+nodeFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM node_recommendations WHERE org_id = $1 AND term = `+termRef+` AND engine = `+engineRef+` AND estimated_savings_cents < 0`+nodeFilter+`), 0),
			COALESCE((SELECT SUM(estimated_savings_cents) FROM pvc_recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND estimated_savings_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT -SUM(estimated_savings_cents) FROM pvc_recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND estimated_savings_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM pvc_recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND estimated_savings_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM pvc_recommendation_sets WHERE org_id = $1 AND term = `+termRef+` AND estimated_savings_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT SUM(estimated_cost_cents) FROM snapshot_recommendation_sets WHERE org_id = $1 AND estimated_cost_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT -SUM(estimated_cost_cents) FROM snapshot_recommendation_sets WHERE org_id = $1 AND estimated_cost_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM snapshot_recommendation_sets WHERE org_id = $1 AND estimated_cost_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM snapshot_recommendation_sets WHERE org_id = $1 AND estimated_cost_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT SUM(estimated_savings_cents) FROM vm_recommendations WHERE org_id = $1 AND term = `+vmTermRef+` AND engine = `+engineRef+` AND estimated_savings_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT -SUM(estimated_savings_cents) FROM vm_recommendations WHERE org_id = $1 AND term = `+vmTermRef+` AND engine = `+engineRef+` AND estimated_savings_cents < 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM vm_recommendations WHERE org_id = $1 AND term = `+vmTermRef+` AND engine = `+engineRef+` AND estimated_savings_cents > 0`+scopedFilter+`), 0),
			COALESCE((SELECT COUNT(*) FROM vm_recommendations WHERE org_id = $1 AND term = `+vmTermRef+` AND engine = `+engineRef+` AND estimated_savings_cents < 0`+scopedFilter+`), 0)`,
		args...,
	).Scan(&containerCents, &nodeCents, &pvcCents, &snapshotCents, &vmCents,
		&containerSave, &containerCost, &containerSaveN, &containerCostN,
		&nodeSave, &nodeCost, &nodeSaveN, &nodeCostN,
		&pvcSave, &pvcCost, &pvcSaveN, &pvcCostN,
		&snapshotSave, &snapshotCost, &snapshotSaveN, &snapshotCostN,
		&vmSave, &vmCost, &vmSaveN, &vmCostN)
	if err != nil {
		return out, split, 0, err
	}

	zero := money.FormatCentsToAmount(0, currency)
	out = FleetSavingsByPlugin{
		Container: money.FormatCentsToAmount(containerCents, currency),
		GPU:       zero,
		Node:      money.FormatCentsToAmount(nodeCents, currency),
		PVC:       money.FormatCentsToAmount(pvcCents, currency),
		Snapshot:  money.FormatCentsToAmount(snapshotCents, currency),
		VM:        money.FormatCentsToAmount(vmCents, currency),
	}
	split = FleetSavingsBreakdownByPlugin{
		Container: breakdownEntry(containerSave, containerCost, containerSaveN, containerCostN, currency),
		GPU:       breakdownZeros(currency),
		Node:      breakdownEntry(nodeSave, nodeCost, nodeSaveN, nodeCostN, currency),
		PVC:       breakdownEntry(pvcSave, pvcCost, pvcSaveN, pvcCostN, currency),
		Snapshot:  breakdownEntry(snapshotSave, snapshotCost, snapshotSaveN, snapshotCostN, currency),
		VM:        breakdownEntry(vmSave, vmCost, vmSaveN, vmCostN, currency),
	}
	totalCents := containerCents + nodeCents + pvcCents + snapshotCents + vmCents
	return out, split, totalCents, nil
}

// breakdownEntry formats one plugin's positive/negative split. costCents is
// already a positive magnitude (negated at query time).
func breakdownEntry(saveCents, costCents, saveN, costN int64, currency string) FleetPluginSavingsBreakdown {
	return FleetPluginSavingsBreakdown{
		Savings:             money.FormatCentsToAmount(saveCents, currency),
		AdditionalCost:      money.FormatCentsToAmount(costCents, currency),
		SavingsCount:        int(saveN),
		AdditionalCostCount: int(costN),
	}
}

// breakdownZeros returns an empty split for plugins without persisted
// savings (GPU is computed at API read time, not summed here).
func breakdownZeros(currency string) FleetPluginSavingsBreakdown {
	zero := money.FormatCentsToAmount(0, currency)
	return FleetPluginSavingsBreakdown{
		Savings:             zero,
		AdditionalCost:      zero,
		SavingsCount:        0,
		AdditionalCostCount: 0,
	}
}

func queryFleetSavingsByCluster(ctx context.Context, q db.QueryRower, orgID string, bound fleetSavingsBound, engineProfile, termProfile, currency string) ([]FleetClusterSavings, error) {
	if currency == "" {
		currency = costdata.DefaultCurrency
	}
	clusterFilter, args, engineParam, termParam, vmTermParam := savingsSummaryQueryArgs(orgID, bound.ClusterUUIDs, engineProfile, termProfile)
	engineRef := fmt.Sprintf("$%d", engineParam)
	termRef := fmt.Sprintf("$%d", termParam)
	vmTermRef := fmt.Sprintf("$%d", vmTermParam)
	noCostCode := fmt.Sprintf("%d", engine.NotifNoCostData)
	namespaceFilter, args := bound.namespaceFilterSQL("namespace", args)
	nodeFilter, args := bound.nodeFilterSQL(clusterFilter, args)

	rows, err := q.Query(ctx, fleetSavingsByClusterSQL(clusterFilter+namespaceFilter, nodeFilter, engineRef, termRef, vmTermRef, noCostCode), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []FleetClusterSavings
	for rows.Next() {
		var row FleetClusterSavings
		var savingsUSD float64
		if err := rows.Scan(&row.ClusterUUID, &row.ClusterAlias, &savingsUSD, &row.HasCostData); err != nil {
			return nil, err
		}
		row.EstimatedMonthlySavings = money.FormatUSDToAmount(roundUSD(savingsUSD), currency)
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].ClusterAlias == result[j].ClusterAlias {
			return result[i].ClusterUUID < result[j].ClusterUUID
		}
		return result[i].ClusterAlias < result[j].ClusterAlias
	})

	if result == nil {
		result = []FleetClusterSavings{}
	}
	return result, nil
}

// fleetSavingsByClusterSQL is the by-cluster fleet savings query. Org scoping
// is on recommendation tables (org_id = $1). clusters is joined only for
// cluster_alias, predicated on c.org_id so a colliding UUID cannot pick
// another tenant's alias (#445 slice B).
//
// Two bounds: scopedFilter (cluster + namespace) applies to every table that
// carries a namespace, and nodeFilter applies to node_recommendations, which
// carries none — it is the caller's cluster bound plus node grant, or a
// no-match predicate when they name no nodes (#1162).
func fleetSavingsByClusterSQL(scopedFilter, nodeFilter, engineRef, termRef, vmTermRef, noCostCode string) string {
	return `
		WITH rec_clusters AS (
			SELECT DISTINCT cluster_uuid::text AS cluster_uuid
			FROM recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + ` AND stale = false` + scopedFilter + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM node_recommendations
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + nodeFilter + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM pvc_recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + scopedFilter + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM snapshot_recommendation_sets
			WHERE org_id = $1` + scopedFilter + `
			UNION
			SELECT DISTINCT cluster_uuid::text
			FROM vm_recommendations
			WHERE org_id = $1 AND term = ` + vmTermRef + ` AND engine = ` + engineRef + scopedFilter + `
		),
		container_savings AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COALESCE(SUM(estimated_savings_cents), 0)::float / 100.0 AS savings
			FROM recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + ` AND stale = false` + scopedFilter + `
			GROUP BY cluster_uuid
		),
		node_savings AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COALESCE(SUM(estimated_savings_cents), 0)::float / 100.0 AS savings
			FROM node_recommendations
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + nodeFilter + `
			GROUP BY cluster_uuid
		),
		pvc_savings AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COALESCE(SUM(estimated_savings_cents), 0)::float / 100.0 AS savings
			FROM pvc_recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + scopedFilter + `
			GROUP BY cluster_uuid
		),
		snapshot_savings AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COALESCE(SUM(estimated_cost_cents), 0)::float / 100.0 AS savings
			FROM snapshot_recommendation_sets
			WHERE org_id = $1` + scopedFilter + `
			GROUP BY cluster_uuid
		),
		vm_savings AS (
			SELECT cluster_uuid::text AS cluster_uuid,
			       COALESCE(SUM(estimated_savings_cents), 0)::float / 100.0 AS savings
			FROM vm_recommendations
			WHERE org_id = $1 AND term = ` + vmTermRef + ` AND engine = ` + engineRef + scopedFilter + `
			GROUP BY cluster_uuid
		),
		cost_recs AS (
			SELECT cluster_uuid::text AS cluster_uuid, notification_codes
			FROM recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + ` AND stale = false` + scopedFilter + `
			UNION ALL
			SELECT cluster_uuid::text, notification_codes
			FROM node_recommendations
			WHERE org_id = $1 AND term = ` + termRef + ` AND engine = ` + engineRef + nodeFilter + `
			UNION ALL
			SELECT cluster_uuid::text, notification_codes
			FROM pvc_recommendation_sets
			WHERE org_id = $1 AND term = ` + termRef + scopedFilter + `
		),
		cost_data AS (
			SELECT cluster_uuid,
			       COUNT(*) AS total_recs,
			       COUNT(*) FILTER (WHERE notification_codes @> ARRAY[` + noCostCode + `::smallint]) AS no_cost_recs
			FROM cost_recs
			GROUP BY cluster_uuid
		)
		SELECT rc.cluster_uuid,
		       COALESCE(c.cluster_alias, rc.cluster_uuid) AS cluster_alias,
		       COALESCE(cs.savings, 0) + COALESCE(ns.savings, 0) + COALESCE(ps.savings, 0) + COALESCE(ss.savings, 0) + COALESCE(vs.savings, 0) AS savings,
		       COALESCE(cd.total_recs, 0) > 0
		           AND COALESCE(cd.no_cost_recs, 0) < COALESCE(cd.total_recs, 0) AS has_cost_data
		FROM rec_clusters rc
		LEFT JOIN clusters c ON c.cluster_uuid::text = rc.cluster_uuid AND c.org_id = $1
		LEFT JOIN container_savings cs ON cs.cluster_uuid = rc.cluster_uuid
		LEFT JOIN node_savings ns ON ns.cluster_uuid = rc.cluster_uuid
		LEFT JOIN pvc_savings ps ON ps.cluster_uuid = rc.cluster_uuid
		LEFT JOIN snapshot_savings ss ON ss.cluster_uuid = rc.cluster_uuid
		LEFT JOIN vm_savings vs ON vs.cluster_uuid = rc.cluster_uuid
		LEFT JOIN cost_data cd ON cd.cluster_uuid = rc.cluster_uuid`
}

// savingsSummaryClusterArgsForColumn builds a cluster UUID filter on column (optionally qualified, e.g. "ock.cluster_uuid").
func savingsSummaryClusterArgsForColumn(orgID string, clusterUUIDs []string, column string) (filterSQL string, args []interface{}) {
	args = []interface{}{orgID}
	if len(clusterUUIDs) == 0 {
		return "", args
	}
	args = append(args, clusterUUIDs)
	return ` AND ` + column + `::text = ANY($2::text[])`, args
}

func savingsSummaryQueryArgs(orgID string, clusterUUIDs []string, engineProfile, termProfile string) (filterSQL string, args []interface{}, engineParam, termParam, vmTermParam int) {
	return savingsSummaryQueryArgsForColumn(orgID, clusterUUIDs, engineProfile, termProfile, "cluster_uuid")
}

func savingsSummaryQueryArgsForColumn(orgID string, clusterUUIDs []string, engineProfile, termProfile, clusterColumn string) (filterSQL string, args []interface{}, engineParam, termParam, vmTermParam int) {
	filterSQL, args = savingsSummaryClusterArgsForColumn(orgID, clusterUUIDs, clusterColumn)
	engineParam = len(args) + 1
	args = append(args, engineProfile)
	termParam = len(args) + 1
	args = append(args, termProfile)
	vmTermParam = len(args) + 1
	args = append(args, savingsSummaryVMTerm(termProfile))
	return filterSQL, args, engineParam, termParam, vmTermParam
}

// savingsSummaryVMTerm maps container/node term names to vm_recommendations term values.
func savingsSummaryVMTerm(term string) string {
	switch term {
	case "short":
		return "short_term"
	case "long":
		return "long_term"
	default:
		return "medium_term"
	}
}

// popVMTermArg drops the trailing vmTerm arg the shared query-args helper
// appends for callers that reference it (#540). It errors unless the tail is
// exactly that value, so a future helper reorder/removal fails loud instead
// of silently rebinding $N to the wrong value (#565). Callers surface the
// error through the existing generic-503 unable path.
func popVMTermArg(args []interface{}, termProfile string) ([]interface{}, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("savings query args are empty; expected trailing vmTerm")
	}
	want := savingsSummaryVMTerm(termProfile)
	got, _ := args[len(args)-1].(string)
	if got != want {
		return nil, fmt.Errorf("savings query args do not end with vmTerm %q; shared helper shape changed", want)
	}
	return args[:len(args)-1], nil
}

func queryFleetSavingsByIdleState(ctx context.Context, q db.QueryRower, orgID string, bound fleetSavingsBound, engineProfile, termProfile string) (FleetSavingsByIdleStateResponse, error) {
	resp := FleetSavingsByIdleStateResponse{
		Data: []FleetIdleStateSavingsRow{},
		Meta: FleetSavingsByIdleMeta{Count: 0},
	}
	clusterFilter, args, engineParam, termParam, _ := savingsSummaryQueryArgs(orgID, bound.ClusterUUIDs, engineProfile, termProfile)
	// This query never references vmTerm: pop it through the checked helper
	// so a future helper reorder/removal errors instead of silently dropping
	// a real arg (#565; pgx rejected the silent surplus before, #540).
	args, err := popVMTermArg(args, termProfile)
	if err != nil {
		return resp, err
	}
	engineRef := fmt.Sprintf("$%d", engineParam)
	termRef := fmt.Sprintf("$%d", termParam)
	// The idle-state table is recommendation_sets, which carries a namespace,
	// so the RBAC namespace bound applies (#1162).
	namespaceFilter, args := bound.namespaceFilterSQL("namespace", args)

	rows, err := q.Query(ctx, `
		SELECT idle_state,
		       COUNT(DISTINCT (cluster_uuid::text, namespace, workload, container_name))::int AS container_count,
		       COALESCE(SUM(estimated_waste_cents), 0)::float / 100.0 AS waste_usd
		FROM recommendation_sets
		WHERE org_id = $1
		  AND term = `+termRef+`
		  AND engine = `+engineRef+`
		  AND stale = false
		  AND idle_state IN ('idle', 'zombie')`+clusterFilter+namespaceFilter+`
		GROUP BY idle_state
		ORDER BY idle_state`,
		args...,
	)
	if err != nil {
		return resp, err
	}
	defer rows.Close()

	storedCurrency := resolveFleetCurrency(ctx, orgID, bound.ClusterUUIDs)
	for rows.Next() {
		var row FleetIdleStateSavingsRow
		var wasteUSD float64
		if err := rows.Scan(&row.IdleState, &row.ContainerCount, &wasteUSD); err != nil {
			return resp, err
		}
		row.EstimatedMonthlyWaste = money.FormatUSDToAmount(roundUSD(wasteUSD), storedCurrency)
		resp.Data = append(resp.Data, row)
	}
	if err := rows.Err(); err != nil {
		return resp, err
	}

	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}
	for i := range resp.Data {
		convertAndPatchAmount(&resp.Data[i].EstimatedMonthlyWaste, rate, displayCurrency)
	}

	resp.Meta.Count = len(resp.Data)
	return resp, nil
}

func sampleClusterUUIDFromRecommendations(ctx context.Context, orgID string) string {
	pool := db.GetPool()
	if pool == nil {
		return ""
	}
	var clusterUUID string
	err := pool.QueryRow(ctx, `
		SELECT cluster_uuid::text
		FROM recommendation_sets
		WHERE org_id = $1 AND stale = false
		LIMIT 1`, orgID).Scan(&clusterUUID)
	if err != nil {
		return ""
	}
	return clusterUUID
}

func resolveFleetCurrency(ctx context.Context, orgID string, clusterUUIDs []string) string {
	if len(clusterUUIDs) > 0 {
		return fetchClusterCurrency(ctx, orgID, clusterUUIDs[0])
	}
	clusters, err := getClustersForOrg(ctx, orgID)
	if err == nil && len(clusters) > 0 {
		return fetchClusterCurrency(ctx, orgID, clusters[0])
	}
	if sample := sampleClusterUUIDFromRecommendations(ctx, orgID); sample != "" {
		return fetchClusterCurrency(ctx, orgID, sample)
	}
	return costdata.DefaultCurrency
}
