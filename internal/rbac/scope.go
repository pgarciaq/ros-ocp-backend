package rbac

import (
	"fmt"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// Mode is a decision's cardinality: everything, a listed set, or nothing.
//
// ModeNone is deliberately the zero value. Every handler carries a Scope, and a
// zero value that meant ModeAll would turn any unassigned scope into an
// org-wide read — the failure class #1162 exists to remove.
type Mode int

const (
	// ModeNone admits no value: the caller holds no grant at this grain.
	ModeNone Mode = iota
	// ModeSome admits the values in Decision.Values.
	ModeSome
	// ModeAll admits every value: unrestricted at this grain.
	ModeAll
)

// Decision is one grain's answer for one caller.
type Decision struct {
	Mode   Mode
	Values []string
}

// Allows reports whether the caller may read v at this grain.
//
// The wildcard is honoured inside ModeSome as well as through ModeAll: callers
// build Decisions from grants in several places, and a Decision that carries
// "*" must not admit only the literal string.
func (d Decision) Allows(v string) bool {
	switch d.Mode {
	case ModeAll:
		return true
	case ModeSome:
		for _, allowed := range d.Values {
			if allowed == v || allowed == "*" {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// Scope is a caller's readable grain, resolved once per request.
//
// Four answers are needed because there are four different questions, and the
// two booleans this replaces could only answer "does a filter apply". A
// project-only identity is unrestricted at no grain, yet it is not "filtered"
// at cluster grain either — it holds no cluster grant at all. Collapsing those
// two into one boolean is V21-LEG1-S01-01 and V21-LEG5-API-A-02.
type Scope struct {
	// Clusters bounds the namespace- and node-grain rows a caller may read.
	// ModeAll means the grant is not cluster-qualified (a project- or
	// node-only caller), not that the caller may read cluster-grain rows.
	Clusters Decision
	// Namespaces bounds the namespaces inside Clusters.
	Namespaces Decision
	// Nodes bounds the nodes inside Clusters.
	Nodes Decision
	// ClusterGrain answers whether rows that describe a whole cluster (and
	// carry its whole namespace list) are readable at all. Only an
	// openshift.cluster grant opens it: a namespace or node grant names no
	// cluster, so widening one to the other would expose the rest of the
	// cluster (#998).
	ClusterGrain Decision
}

// ResolveScope encodes the grain lattice (owner decision, #1162 2026-12-10).
//
// Rules, in order:
//   - RBAC disabled, or the global "*" wildcard: everything is unrestricted.
//   - An explicitly EMPTY openshift.cluster grant is no access at any grain.
//     Koku renders it as cluster IN (), which matches no row, so a namespace
//     grant alongside it cannot widen anything (#753).
//   - No affirmative grant among cluster/project/node: nothing is readable.
//     A settings-only role holds no data grant.
//   - An openshift.cluster grant bounds Clusters and opens ClusterGrain. Its
//     absent children (project, node) inherit that bound rather than
//     narrowing it further.
//   - openshift.project bounds Namespaces only. It opens no cluster grain,
//     with or without the wildcard: a project grant is not cluster-qualified.
//   - openshift.node bounds Nodes only. It names no namespace and no cluster.
//
// Clusters is ModeAll for a project- or node-only caller on purpose: neither
// grant is cluster-qualified, so there is no bound to apply. The deny happens
// at ClusterGrain, which is a separate question.
func ResolveScope(userPerms map[string][]string) Scope {
	if !config.GetConfig().RBACEnabled {
		return Scope{
			Clusters:     Decision{Mode: ModeAll},
			Namespaces:   Decision{Mode: ModeAll},
			Nodes:        Decision{Mode: ModeAll},
			ClusterGrain: Decision{Mode: ModeAll},
		}
	}
	if _, ok := userPerms["*"]; ok {
		return Scope{
			Clusters:     Decision{Mode: ModeAll},
			Namespaces:   Decision{Mode: ModeAll},
			Nodes:        Decision{Mode: ModeAll},
			ClusterGrain: Decision{Mode: ModeAll},
		}
	}

	clusterGrant, hasCluster := userPerms["openshift.cluster"]
	projectGrant, hasProject := userPerms["openshift.project"]
	nodeGrant, hasNode := userPerms["openshift.node"]

	if hasCluster && len(clusterGrant) == 0 {
		return Scope{}
	}
	if len(clusterGrant) == 0 && len(projectGrant) == 0 && len(nodeGrant) == 0 {
		return Scope{}
	}

	scope := Scope{
		Clusters:     Decision{Mode: ModeAll},
		Namespaces:   Decision{Mode: ModeNone},
		Nodes:        Decision{Mode: ModeNone},
		ClusterGrain: Decision{Mode: ModeNone},
	}

	if hasCluster {
		scope.Clusters = grantDecision(clusterGrant)
		scope.ClusterGrain = grantDecision(clusterGrant)
		// An absent child grant inherits the cluster bound instead of
		// narrowing it to nothing.
		scope.Namespaces = Decision{Mode: ModeAll}
		scope.Nodes = Decision{Mode: ModeAll}
	}
	if hasProject {
		scope.Namespaces = grantDecision(projectGrant)
	}
	if hasNode {
		scope.Nodes = grantDecision(nodeGrant)
	}
	return scope
}

// SQLBound renders this decision as a SQL predicate over col, with parameters
// numbered from startIdx. It returns the fragment, its arguments, and the next
// free parameter index.
//
// col is a SQL expression, not a bare identifier: a uuid column passes
// "cluster_uuid::text" (the column is uuid and the values bind as text[]), a
// text column passes "namespace" bare. Keeping text columns bare is for
// clarity, not plan shape — PostgreSQL strips the no-op ::text cast, so both
// forms reach the same index (measured: 20k-row org, namespace-bound fleet
// summary 1.9 ms either way, via idx_ros_rs_org_workload_type_namespace).
//
// ModeNone renders `AND 1 = 0` rather than an empty string. A handler that
// forgets its empty-shape branch then runs a query that matches nothing,
// instead of the org-wide read the previous boolean helpers produced — the
// failure #1162 exists to remove. ModeSome binds the values; nothing is
// interpolated.
func (d Decision) SQLBound(col string, startIdx int) (sql string, args []any, next int) {
	switch d.Mode {
	case ModeAll:
		return "", nil, startIdx
	case ModeSome:
		// A non-nil copy, empty or not: nil would bind SQL NULL, and
		// `x = ANY(NULL)` is NULL rather than a no-match predicate. The empty
		// list is the honest encoding of "no values granted".
		values := make([]string, len(d.Values))
		copy(values, d.Values)
		return fmt.Sprintf(" AND %s = ANY($%d::text[])", col, startIdx),
			[]any{values}, startIdx + 1
	default:
		return " AND 1 = 0", nil, startIdx
	}
}

// Narrowed reports whether this decision admits less than everything at its
// grain: ModeSome bounds it to a listed set, ModeNone admits nothing at all.
//
// It is the direct replacement for the boolean helpers that asked "does a
// filter apply" (fleetSummaryNeedsClusterFilter and friends): the boolean
// answered "no" for a caller that holds no grant at that grain, which read as
// unrestricted. Narrowed() answers "no" only for ModeAll — a real wildcard.
func (d Decision) Narrowed() bool {
	return d.Mode != ModeAll
}

// Narrowed reports whether the caller reads less than the whole organization at
// the namespace grain: either the cluster bound or the namespace bound excludes
// rows. A deny counts as narrowed, so a cache keyed on this never lets a denied
// caller share the org-wide entry.
func (s Scope) Narrowed() bool {
	return s.Clusters.Narrowed() || s.Namespaces.Narrowed()
}

// grantDecision normalises a raw grant list: empty is no access (#753), a
// wildcard is unrestricted, anything else is the listed set. The values are
// copied so a caller mutating its permissions map cannot change a Scope that
// has already been handed to a query.
func grantDecision(values []string) Decision {
	switch {
	case len(values) == 0:
		return Decision{Mode: ModeNone}
	case containsWildcard(values):
		return Decision{Mode: ModeAll}
	default:
		return Decision{Mode: ModeSome, Values: append([]string(nil), values...)}
	}
}

func containsWildcard(values []string) bool {
	for _, v := range values {
		if v == "*" {
			return true
		}
	}
	return false
}
