package api

import (
	"context"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
)

// workloadGrainDenied reports whether the caller holds no grant at cluster or
// namespace (workload) grain (#1119).
//
// Koku's lattice is per resource, and openshift.node names nodes only (#1020):
// a node-only identity is a legitimate caller of the node-grain surfaces
// (nodes, machinesets, GPU time-slicing) while holding no grant that names a
// cluster, a namespace, or the workloads inside one. The shared helpers below
// used to read an absent openshift.cluster/openshift.project grant as "no
// filter", so a node-only identity read the whole organization (#1119).
//
// RBAC disabled, the global wildcard, and a non-empty cluster or project grant
// all clear it. The predicate lives in internal/rbac so this check and the
// container/namespace builders (#1020) cannot drift.
func workloadGrainDenied(userPerms map[string][]string) bool {
	return !rbac.OpenShiftContainerNamespaceEligible(userPerms)
}

// dataClusterScope resolves the caller's allowed clusters for any data
// reader that consumes them (#752; promoted from #753's
// snapshotDataClusterScope). It is the shared implementation of ADR-0352's
// helper contract: server-owned resource scope for list/count/group/CSV and
// resolved-ID detail paths — a client-supplied cluster filter is never a
// substitute for this scope (they compose: the client filter intersects the
// allowed set).
//
// scoped is false when no filtering applies (RBAC disabled or a wildcard);
// scoped with an empty list means DENY — settings-only identities and
// explicitly-empty grants get no data (eligibility is inherited transitively
// through filterClustersByRBAC).
//
// Empty-set handling differs by caller shape: the SQL readers in this
// package append `= ANY($N)` and let an empty array match nothing (correct
// empty shapes for free); builders that OMIT the clause for empty slices
// (the engine's `len(x) > 0` pattern, e.g. GPU MIG) must early-return their
// empty shape instead — see ADR-0352's consequences.
func dataClusterScope(ctx context.Context, orgID string, userPerms map[string][]string) ([]string, bool, error) {
	// #1119: a node-only identity holds no cluster- or namespace-grain grant.
	// Scoped with an empty set (not unscoped) so every caller renders its own
	// empty shape instead of serving org-wide rows.
	if workloadGrainDenied(userPerms) {
		return []string{}, true, nil
	}
	if !fleetSummaryNeedsClusterFilter(userPerms) {
		return nil, false, nil
	}
	all, err := getClustersForOrg(ctx, orgID)
	if err != nil {
		return nil, true, err
	}
	return filterClustersByRBAC(all, userPerms), true, nil
}

// dataProjectScope returns the caller's server-owned project (namespace)
// scope from their openshift.project grants (#873): the allowed namespace
// list and whether scoping applies. Absent grants or a "*" grant mean
// unscoped (the org-admin shape); an explicitly empty grant list scopes to
// nothing (callers compose with ANY, which matches no rows). PVCs are
// namespace-scoped resources — the same grain as containers, whose list
// applies these grants; node-grain surfaces are not project-scoped (#789
// grain split).
func dataProjectScope(userPerms map[string][]string) ([]string, bool) {
	// #1119: node-only holds no namespace grant — scope to nothing rather than
	// reading the absent openshift.project key as unrestricted.
	if workloadGrainDenied(userPerms) {
		return []string{}, true
	}
	projectPerms, ok := userPerms["openshift.project"]
	if !ok || utils.StringInSlice("*", projectPerms) {
		return nil, false
	}
	return projectPerms, true
}

// readerClusterAllowed reports whether the caller's server-owned cluster
// scope admits the given cluster (#752). Detail and trend paths use this to
// return their not-found response for out-of-scope resolves —
// indistinguishable from unknown IDs (Koku's queryset convention: an
// RBAC-filtered queryset makes get_object 404).
func readerClusterAllowed(c echo.Context, cluster string) bool {
	userPerms := get_user_permissions(c)
	// #1119: node-only is denied at cluster/namespace grain outright.
	if workloadGrainDenied(userPerms) {
		return false
	}
	if !fleetSummaryNeedsClusterFilter(userPerms) {
		return true
	}
	return len(filterClustersByRBAC([]string{cluster}, userPerms)) > 0
}

// readerProjectAllowed reports whether the caller's server-owned project
// scope admits the given namespace (#998) — the namespace-grain counterpart
// of readerClusterAllowed, used by resolved detail and trend paths that have
// already pinned one namespace. Out-of-scope is indistinguishable from
// not-found, the same convention as the cluster scope above.
func readerProjectAllowed(c echo.Context, namespace string) bool {
	allowed, scoped := dataProjectScope(get_user_permissions(c))
	if !scoped {
		return true
	}
	return utils.StringInSlice(namespace, allowed)
}

// clusterGrainDeniedForProjectOnly reports whether the caller holds a project
// scope but no cluster grant at all (#998). Cluster-grain rows aggregate every
// namespace on the cluster — and carry the cluster's whole namespace list — so
// a project grant does not imply its parent cluster: widening one to the other
// would expose the rest of the cluster, the widening this predicate prevents.
// Project-only identities therefore get no cluster-grain data, which is also
// Koku's lattice (no openshift.cluster grant, no cluster-grain access; #753)
// and the #789 grain split. Handlers pick their own empty shape: SQL readers
// append `AND 1 = 0`, resolved detail paths return their not-found response.
func clusterGrainDeniedForProjectOnly(userPerms map[string][]string) bool {
	if _, projectScoped := dataProjectScope(userPerms); !projectScoped {
		return false
	}
	clusterPerms, ok := userPerms["openshift.cluster"]
	return !ok || len(clusterPerms) == 0
}
