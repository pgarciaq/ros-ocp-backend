package quota

import (
	"sort"
	"strings"
)

// NamespaceRoster is the single interpretation of a ClusterResourceQuota
// namespace selector. Empty, whitespace-only, and separator-only input means
// All=true (the documented legacy cluster-wide fallback); it must never be
// inferred from len(Names)==0 at a call site.
type NamespaceRoster struct {
	All   bool     // true when the trimmed roster has no explicit namespace
	Names []string // trimmed, de-duplicated, input order preserved
}

// ParseNamespaceRoster parses the comma-separated namespace selector stored on
// a ClusterResourceQuota. Explicit members are trimmed and de-duplicated in
// input order. Empty input selects the whole cluster.
func ParseNamespaceRoster(raw string) NamespaceRoster {
	parts := strings.Split(raw, ",")
	names := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	if len(names) == 0 {
		return NamespaceRoster{All: true}
	}
	return NamespaceRoster{Names: names}
}

// Selects reports whether namespace is included in the roster. The all-roster
// selects every namespace.
func (r NamespaceRoster) Selects(namespace string) bool {
	if r.All {
		return true
	}
	for _, name := range r.Names {
		if name == namespace {
			return true
		}
	}
	return false
}

// Missing returns the sorted explicit roster members absent from observed.
// The all-roster has no explicit members, so it never invents missing ones.
func (r NamespaceRoster) Missing(observed map[string]struct{}) []string {
	if r.All {
		return nil
	}
	missing := make([]string, 0)
	for _, name := range r.Names {
		if _, ok := observed[name]; !ok {
			missing = append(missing, name)
		}
	}
	sortStrings(missing)
	return missing
}

func sortStrings(values []string) {
	// Small rosters are the norm; insertion sort keeps this allocation-free
	// without pulling sort.Slice's reflection into the quota formula package.
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// AddObservedNoRecommendation records an authoritative digest that exists but
// carries no positive hard limit. The member is observed, so it is not
// "missing", but it contributes no known recommended value.
func (a *NamespaceQuotaClusterAggregate) AddObservedNoRecommendation() {
	a.AddMissing()
}

// NamespaceQuotaSnapshotIndex maps a namespace to positions in the coherent
// snapshot slice. Build it once when several rosters share the same snapshot
// population; the index preserves input order within each namespace.
type NamespaceQuotaSnapshotIndex map[string][]int

// IndexNamespaceQuotaSnapshots builds the reusable roster index.
func IndexNamespaceQuotaSnapshots(snapshots []NamespaceQuotaSnapshot) NamespaceQuotaSnapshotIndex {
	index := make(NamespaceQuotaSnapshotIndex, len(snapshots))
	for i := range snapshots {
		namespace := snapshots[i].Namespace
		index[namespace] = append(index[namespace], i)
	}
	return index
}

// AggregateNamespaceQuotaForRoster is the single server/CLI implementation of
// roster-scoped namespace aggregation. Expected all-roster membership is the
// union of snapshot namespaces and container-aggregate keys; authoritative
// observed membership is snapshots only. Explicit rosters use exactly their
// named members and AddMissing for absent names.
func AggregateNamespaceQuotaForRoster(
	orgID, clusterUUID string,
	roster NamespaceRoster,
	snapshots []NamespaceQuotaSnapshot,
	containerAggs map[string]ContainerQuotaAggregate,
	cfg QuotaRecConfig,
) NamespaceQuotaClusterAggregate {
	return AggregateNamespaceQuotaForRosterIndexed(
		orgID, clusterUUID, roster, snapshots,
		IndexNamespaceQuotaSnapshots(snapshots), containerAggs, cfg,
	)
}

// AggregateNamespaceQuotaForRosterIndexed is the reusable-index form used when
// many CRQ rosters share one snapshot population. It avoids both a
// population-sized map and a full-population scan per explicit roster.
func AggregateNamespaceQuotaForRosterIndexed(
	orgID, clusterUUID string,
	roster NamespaceRoster,
	snapshots []NamespaceQuotaSnapshot,
	index NamespaceQuotaSnapshotIndex,
	containerAggs map[string]ContainerQuotaAggregate,
	cfg QuotaRecConfig,
) NamespaceQuotaClusterAggregate {
	var agg NamespaceQuotaClusterAggregate

	addNamespace := func(namespace string) {
		members := index[namespace]
		if len(members) == 0 {
			// Container-only members are expected in the all-roster but are not
			// authoritative observations; explicit missing members are handled
			// separately below.
			agg.AddMissing()
			return
		}
		for _, i := range members {
			snap := snapshots[i]
			if !snap.HasHardLimits() {
				agg.AddObservedNoRecommendation()
				continue
			}
			agg.AddRecommendation(ComputeQuotaRecommendation(
				orgID, clusterUUID, snap, containerAggs[namespace], cfg,
			))
		}
	}

	if roster.All {
		members := make(map[string]struct{}, len(index)+len(containerAggs))
		for namespace := range index {
			members[namespace] = struct{}{}
		}
		for namespace := range containerAggs {
			members[namespace] = struct{}{}
		}
		names := make([]string, 0, len(members))
		for namespace := range members {
			names = append(names, namespace)
		}
		sort.Strings(names)
		for _, namespace := range names {
			addNamespace(namespace)
		}
		return agg
	}

	for _, namespace := range roster.Names {
		if len(index[namespace]) == 0 {
			agg.AddMissing()
			continue
		}
		addNamespace(namespace)
	}
	return agg
}
