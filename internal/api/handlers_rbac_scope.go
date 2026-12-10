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
	// #1162: the cluster dimension is scoped exactly when the lattice bounds
	// it. A project-only caller holds Clusters = All — its grant is not
	// cluster-qualified, so there is no cluster set to filter by — and its
	// readers narrow at the namespace grain instead. The boolean this
	// replaces answered the same question by inspecting the raw grant keys,
	// which is how "holds no cluster grant" came to mean "unrestricted" on
	// the surfaces that needed a deny.
	if !rbac.ResolveScope(userPerms).Clusters.Narrowed() {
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
// applies these grants; node-grain surfaces are not project-scoped (#873
// grain rule).
func dataProjectScope(userPerms map[string][]string) ([]string, bool) {
	// #1162: one answer to the namespace grain, from the same resolver every
	// other reader uses. ModeNone covers both #1119's node-only identity and
	// the settings-only one, and also the combination that used to slip
	// through: an explicitly empty openshift.cluster grant beside a project
	// grant reads as no access at any grain (#753), because the cluster
	// predicate Koku renders for it matches no row.
	namespaces := rbac.ResolveScope(userPerms).Namespaces
	switch namespaces.Mode {
	case rbac.ModeAll:
		return nil, false
	case rbac.ModeSome:
		return namespaces.Values, true
	default:
		return []string{}, true
	}
}

// readerClusterAllowed reports whether the caller may resolve a row in the
// given cluster (#752). Detail and trend paths use this to return their
// not-found response for out-of-scope resolves — indistinguishable from
// unknown IDs (Koku's queryset convention: an RBAC-filtered queryset makes
// get_object 404).
//
// The rows these paths resolve are container- and namespace-grain, so the
// question is two decisions from the #1162 lattice, not one: does the caller
// hold a namespace grant at all, and does the cluster bound admit this
// cluster. Namespaces = ModeNone is what denies a node-only identity here
// (#1119); a project-only identity holds Namespaces = Some and
// Clusters = All (unqualified), which is why it keeps resolving its own
// namespace on every cluster.
func readerClusterAllowed(c echo.Context, cluster string) bool {
	userPerms := get_user_permissions(c)
	scope := rbac.ResolveScope(userPerms)
	if scope.Namespaces.Mode == rbac.ModeNone {
		return false
	}
	if scope.Clusters.Mode == rbac.ModeAll {
		return true
	}
	if scope.Clusters.Mode == rbac.ModeNone {
		return false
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

// canonicalClusterDecision canonicalises the UUID-shaped values of a cluster
// grant before they are compared as SQL text (#951). Every cluster column is a
// UUID that renders as lowercase canonical text, so an uppercase grant would
// match nothing; the pre-#1162 path went through filterClustersByRBAC, which
// canonicalised, and the SQL-bound path must keep that behaviour.
func canonicalClusterDecision(d rbac.Decision) rbac.Decision {
	if d.Mode != rbac.ModeSome {
		return d
	}
	values := make([]string, 0, len(d.Values))
	for _, v := range d.Values {
		if canon, ok := canonicalClusterUUID(v); ok {
			v = canon
		}
		values = append(values, v)
	}
	return rbac.Decision{Mode: rbac.ModeSome, Values: values}
}

// clusterGrainDenied reports whether the caller may read cluster-grain rows at
// all (#998, #1162).
//
// Cluster-grain rows describe a whole cluster — its count, its savings, its
// whole namespace list, its cluster quota — so they are readable only by a
// caller holding an openshift.cluster grant. Before #1162 this was answered by
// asking the namespace-grain helper dataProjectScope, which reports a project
// wildcard as "unscoped": the wildcard therefore read as a cluster grant and
// cleared the deny (V21-LEG5-API-A-02). The lattice answers it directly:
// ClusterGrain is ModeNone for project-only, project-wildcard, node-only,
// settings-only and an explicitly empty cluster grant, and only ModeSome or
// ModeAll for a real openshift.cluster grant.
//
// Handlers pick their own empty shape: SQL readers append `AND 1 = 0`,
// resolved detail paths return their not-found response.
func clusterGrainDenied(userPerms map[string][]string) bool {
	return rbac.ResolveScope(userPerms).ClusterGrain.Mode == rbac.ModeNone
}

// nodePopulationDenied reports whether a read of the org's node population is
// outside the caller's grants (#1162).
//
// The fleet heatmap is one row per node, so the grant that admits it names a
// node (openshift.node) or a cluster (openshift.cluster). A project grant names
// namespaces, and a heatmap row carries no namespace — narrowing it to a
// namespace set is not possible, and serving the whole node population instead
// is what a project-only identity read before this. Owner decision, #1162:
// deny rather than narrow. Node-only keeps the surface (#1020), which is why
// this is not ClusterGrain.
func nodePopulationDenied(userPerms map[string][]string) bool {
	scope := rbac.ResolveScope(userPerms)
	return scope.ClusterGrain.Mode == rbac.ModeNone && scope.Nodes.Mode == rbac.ModeNone
}
