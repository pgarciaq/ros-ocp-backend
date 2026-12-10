package api

import (
	"net/http"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
)

// FleetSummaryResponse is the JSON payload for GET /recommendations/openshift/fleet-summary.
type FleetSummaryResponse struct {
	TotalContainers     int               `json:"total_containers"`
	ActiveContainers    int               `json:"active_containers"`
	IdleContainers      int               `json:"idle_containers"`
	AbandonedContainers int               `json:"abandoned_containers"`
	TotalMonthlySavings money.MoneyAmount `json:"total_monthly_savings"`
	ClusterCount        int               `json:"cluster_count"`
	Currency            string            `json:"currency"`
}

func fleetSummaryNeedsClusterFilter(userPerms map[string][]string) bool {
	cfg := config.GetConfig()
	if !cfg.RBACEnabled {
		return false
	}
	if _, ok := userPerms["*"]; ok {
		return false
	}
	// #753: absent-grant identities route through cluster resolution, which
	// filters to an empty set (and keys them to their own org:rbac:<hash>
	// cache entry instead of sharing org:all).
	if !rbac.OpenShiftDataAccessEligible(userPerms) {
		return true
	}
	clusterPerms, ok := userPerms["openshift.cluster"]
	if !ok || utils.StringInSlice("*", clusterPerms) {
		return false
	}
	return true
}

// GetFleetSummary returns aggregate recommendation statistics across every
// cluster the caller's RBAC scope admits: openshift.cluster bounds the
// clusters, openshift.project narrows to the caller's namespaces, and an
// identity naming no namespace (node-only, settings-only) gets the empty card
// (#1162).
//
// Every counter describes the live fleet: a row is counted only while stale is
// false. The card divides idle_containers and abandoned_containers by
// total_containers, so all three must come from one population — an unfiltered
// denominator against filtered numerators understates the idle share by exactly
// the stale cluster's weight, and abandoned_containers could exceed the total it
// is divided by. total_containers also drives the UI's hasData check, so a fleet
// with no live cluster renders no card instead of a phantom one. Consequence: a
// cluster that stops reporting leaves these counts at the liveness cutoff
// (ROS_CLUSTER_LIVENESS_HOURS) and returns if it reports again — the counts are
// as reversible as the stale flag itself. See ADR-0358.
func GetFleetSummary(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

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

	if cached, ok := fleetsummary.Get(orgID, rbacScoped, userPerms); ok {
		return c.JSON(http.StatusOK, cached)
	}

	var summary FleetSummaryResponse
	var totalSavingsUSD float64

	// #1162: the card counts container-grain rows, so it is readable only
	// inside a namespace grant. A node-only identity names no namespace — the
	// #789 reversal (owner decision) — and a settings-only or explicitly empty
	// grant reads nothing (#753). Both get the empty card rather than the org's
	// container counts and dollar totals.
	if scope.Namespaces.Mode == rbac.ModeNone || scope.Clusters.Mode == rbac.ModeNone {
		summary.Currency = resolveListCurrencyFromRequest(c, orgID)
		summary.TotalMonthlySavings = money.FormatUSDToAmount(0, summary.Currency)
		return c.JSON(http.StatusOK, summary)
	}

	// One query, bounded by whichever grains the caller holds: a cluster grant
	// narrows cluster_uuid, a project grant narrows namespace, and a wildcard
	// or an RBAC-disabled deployment renders neither predicate. Before #1162
	// this was two hand-copied queries selected by a boolean that read "no
	// cluster grant" as "no filter" — which served a project reader the org's
	// counts.
	clusterBound, boundArgs, next := canonicalClusterDecision(scope.Clusters).SQLBound("cluster_uuid::text", 2)
	namespaceBound, namespaceArgs, _ := scope.Namespaces.SQLBound("namespace", next)
	boundArgs = append(boundArgs, namespaceArgs...)

	err = pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE stale = false) AS total_containers,
			COUNT(*) FILTER (WHERE stale = false AND NOT (notification_codes @> ARRAY[5::smallint])) AS active_containers,
			COUNT(*) FILTER (WHERE stale = false AND notification_codes @> ARRAY[5::smallint]) AS idle_containers,
			COUNT(*) FILTER (WHERE stale = false AND idle_state = 'zombie') AS abandoned_containers,
			COALESCE(SUM(estimated_savings_cents) FILTER (WHERE stale = false), 0)::float / 100.0 AS total_monthly_savings_usd,
			COUNT(DISTINCT cluster_uuid) FILTER (WHERE stale = false) AS cluster_count
		FROM recommendation_sets
		WHERE org_id = $1 AND term = 'medium' AND engine = 'cost'`+clusterBound+namespaceBound,
		append([]any{orgID}, boundArgs...)...,
	).Scan(
		&summary.TotalContainers,
		&summary.ActiveContainers,
		&summary.IdleContainers,
		&summary.AbandonedContainers,
		&totalSavingsUSD,
		&summary.ClusterCount,
	)
	if err != nil {
		hlog.Errorf("fleet summary query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch fleet summary",
		})
	}

	orgClusters, _ := getClustersForOrg(ctx, orgID)
	storedCurrency := costdata.DefaultCurrency
	if len(orgClusters) > 0 {
		storedCurrency = fetchClusterCurrency(ctx, orgID, orgClusters[0])
	}
	summary.TotalMonthlySavings = money.FormatUSDToAmount(totalSavingsUSD, storedCurrency)

	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}
	convertAndPatchAmount(&summary.TotalMonthlySavings, rate, displayCurrency)
	summary.Currency = displayCurrency

	fleetsummary.Put(orgID, rbacScoped, userPerms, fleetsummary.CachedSummary(summary))
	return c.JSON(http.StatusOK, summary)
}
