package rbac

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// OpenShiftDataAccessEligible reports whether the user holds any affirmative
// OpenShift data-read grant, or a pass-through wildcard.
//
// It mirrors Koku's permission lattice (koku/koku/rbac.py): resources start
// EMPTY — an ABSENT OpenShift grant is not unrestricted access (#753). A
// settings-only role (settings.read / settings.write) is therefore NOT
// data-read eligible.
//
// Semantics:
//   - RBAC disabled              → true (dev/test mode: nothing restricts)
//   - global "*" wildcard        → true
//   - an openshift.* key with a NON-EMPTY list → true. The grant must be
//     affirmative: an explicitly EMPTY list (producible by the middleware
//     from resource definitions that yield no values) is NOT eligibility —
//     Koku treats an empty grant as no access, and the container/namespace
//     builders do not filter on node grants, so an empty node grant must
//     not authorize them (#753 review).
//   - otherwise                  → false (data scope is empty)
//
// Absent CHILD grants (e.g. no openshift.node under an affirmative
// openshift.cluster) still inherit the parent's scope — that inheritance is
// each data helper's existing behavior and is intentionally unchanged.
func OpenShiftDataAccessEligible(userPerms map[string][]string) bool {
	return openShiftGrantEligible(userPerms, "openshift.cluster", "openshift.node", "openshift.project")
}

// OpenShiftContainerNamespaceEligible reports whether the user holds a grant
// that authorizes container and namespace (workload-grain) reads.
//
// #1020: Koku's lattice is per resource. openshift.cluster and
// openshift.project name the workloads and namespaces a caller may read;
// openshift.node names nodes only. A node-only identity is therefore a
// legitimate caller of the node surfaces (nodes, machinesets, GPU
// time-slicing) while holding no grant that names a workload or a namespace —
// the container and namespace builders must answer empty rather than
// unfiltered. Before this predicate they called OpenShiftDataAccessEligible,
// which is true for any affirmative grant, then found neither cluster nor
// project permissions and added no WHERE clause at all.
//
// Semantics: RBAC disabled → true; global "*" → true; a non-empty
// openshift.cluster or openshift.project list → true; otherwise → false.
func OpenShiftContainerNamespaceEligible(userPerms map[string][]string) bool {
	return openShiftGrantEligible(userPerms, "openshift.cluster", "openshift.project")
}

// OpenShiftNodeEligible reports whether the user holds a grant that authorizes
// node-grain reads. It follows ResolveScope's Nodes decision rather than the
// broader OpenShiftDataAccessEligible:
//
//   - a non-empty openshift.node grant authorizes nodes directly;
//   - an absent openshift.node child inherits an affirmative cluster grant;
//   - openshift.project names namespaces only, so a project-only identity is
//     NOT node-eligible — the node query builder previously fell through to an
//     unfiltered read for that caller;
//   - an explicitly empty node grant narrows cluster inheritance to nothing.
//
// RBAC disabled and the global wildcard are unrestricted; an empty cluster
// grant, settings-only roles, and no permissions are not eligible.
func OpenShiftNodeEligible(userPerms map[string][]string) bool {
	return ResolveScope(userPerms).Nodes.Mode != ModeNone
}

// openShiftGrantEligible is the shared lattice predicate: RBAC disabled and the
// global wildcard pass through, and any listed resource key with a NON-EMPTY
// value list is affirmative (an empty grant is no access, #753).
func openShiftGrantEligible(userPerms map[string][]string, keys ...string) bool {
	if !config.GetConfig().RBACEnabled {
		return true
	}
	if _, ok := userPerms["*"]; ok {
		return true
	}
	for _, key := range keys {
		if v, ok := userPerms[key]; ok && len(v) > 0 {
			return true
		}
	}
	return false
}
