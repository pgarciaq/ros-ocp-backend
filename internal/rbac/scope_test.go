package rbac

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// The expected values below are built as plain structs on purpose: using
// ResolveScope's own constructors to state the expectation would let a
// normalisation bug agree with itself.
func allD() Decision  { return Decision{Mode: ModeAll} }
func noneD() Decision { return Decision{Mode: ModeNone} }
func someD(v ...string) Decision {
	return Decision{Mode: ModeSome, Values: v}
}

func modeName(m Mode) string {
	switch m {
	case ModeAll:
		return "All"
	case ModeNone:
		return "None"
	case ModeSome:
		return "Some"
	}
	return "Mode(?)"
}

func assertDecision(t *testing.T, field string, got, want Decision, ruleOut string) {
	t.Helper()
	if got.Mode != want.Mode {
		t.Errorf("%s: Mode = %s%v, want %s%v — %s",
			field, modeName(got.Mode), got.Values, modeName(want.Mode), want.Values, ruleOut)
		return
	}
	if want.Mode == ModeSome {
		assert.ElementsMatch(t, want.Values, got.Values, "%s: Values — %s", field, ruleOut)
	}
}

// TestResolveScope pins the grain lattice decided on #1162 (owner, 2026-12-10).
//
// One identity, four decisions: the cluster bound, the namespaces inside it,
// the nodes inside it, and whether the caller may read cluster-grain rows at
// all. Today two booleans answer all four, which is why a project-only identity
// reads org-wide cluster and fleet data (V21-LEG1-S01-01/S03-02,
// V21-LEG5-API-A-02).
//
// Each row's ruleOut names the pre-change behavior it forbids, so a failure
// says which surface would regress rather than only which field moved.
func TestResolveScope(t *testing.T) {
	withRBAC(t, func() {
		cases := []struct {
			name    string
			perms   map[string][]string
			want    Scope
			ruleOut string
		}{
			{
				name:  "global wildcard",
				perms: map[string][]string{"*": {}},
				want: Scope{
					Clusters: allD(), Namespaces: allD(), Nodes: allD(), ClusterGrain: allD(),
				},
				ruleOut: "the pass-through wildcard stays unrestricted on every grain",
			},
			{
				name:  "cluster grant bounds namespaces and nodes it inherits",
				perms: map[string][]string{"openshift.cluster": {"c1"}},
				want: Scope{
					Clusters: someD("c1"), Namespaces: allD(), Nodes: allD(), ClusterGrain: someD("c1"),
				},
				ruleOut: "an absent child grant under an affirmative cluster grant inherits that bound",
			},
			{
				name:  "cluster wildcard",
				perms: map[string][]string{"openshift.cluster": {"*"}},
				want: Scope{
					Clusters: allD(), Namespaces: allD(), Nodes: allD(), ClusterGrain: allD(),
				},
				ruleOut: "a cluster wildcard is unrestricted at cluster grain too",
			},
			{
				name:  "explicitly empty cluster grant",
				perms: map[string][]string{"openshift.cluster": {}},
				want: Scope{
					Clusters: noneD(), Namespaces: noneD(), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "an empty grant is no access (#753); Koku renders it as cluster IN () and it matches no row at any grain",
			},
			{
				// V21-LEG5-API-A-02. The bug: dataProjectScope reported a
				// wildcard project grant as "unscoped", so
				// clusterGrainDeniedForProjectOnly returned false and the
				// project-only guard let cluster-grain rows through.
				name:  "project grant denies cluster grain",
				perms: map[string][]string{"openshift.project": {"ns-a"}},
				want: Scope{
					Clusters: allD(), Namespaces: someD("ns-a"), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "a project grant is not cluster-qualified, so it must not widen to cluster-grain rows (pre-fix: unscoped at cluster grain)",
			},
			{
				// Same bug, the cell nothing pinned before: the wildcard made
				// the namespace scope "unscoped", which the cluster-grain guard
				// misread as a cluster grant.
				name:  "project wildcard grant still denies cluster grain",
				perms: map[string][]string{"openshift.project": {"*"}},
				want: Scope{
					Clusters: allD(), Namespaces: allD(), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "a project wildcard reads every namespace but still names no cluster (pre-fix: wildcard cleared the cluster-grain guard)",
			},
			{
				name:  "cluster and project compose",
				perms: map[string][]string{"openshift.cluster": {"c1"}, "openshift.project": {"ns-a"}},
				want: Scope{
					Clusters: someD("c1"), Namespaces: someD("ns-a"), Nodes: allD(), ClusterGrain: someD("c1"),
				},
				ruleOut: "the cluster bound and the namespace bound intersect rather than one replacing the other",
			},
			{
				name:  "node grant names nodes only",
				perms: map[string][]string{"openshift.node": {"n1"}},
				want: Scope{
					Clusters: allD(), Namespaces: noneD(), Nodes: someD("n1"), ClusterGrain: noneD(),
				},
				ruleOut: "openshift.node names nodes, not namespaces or clusters (#1020/#1119)",
			},
			{
				name:  "node wildcard names nodes only",
				perms: map[string][]string{"openshift.node": {"*"}},
				want: Scope{
					Clusters: allD(), Namespaces: noneD(), Nodes: allD(), ClusterGrain: noneD(),
				},
				ruleOut: "a wildcard node grant is still node-grain only",
			},
			{
				name:  "cluster and node compose",
				perms: map[string][]string{"openshift.cluster": {"c1"}, "openshift.node": {"n1"}},
				want: Scope{
					Clusters: someD("c1"), Namespaces: allD(), Nodes: someD("n1"), ClusterGrain: someD("c1"),
				},
				ruleOut: "a node grant narrows within the cluster bound instead of clearing it",
			},
			{
				name:  "no grant",
				perms: map[string][]string{},
				want: Scope{
					Clusters: noneD(), Namespaces: noneD(), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "an absent OpenShift grant is not unrestricted access (#753)",
			},
			{
				name:  "settings roles hold no data grant",
				perms: map[string][]string{"settings.read": {"*"}, "settings.write": {"*"}},
				want: Scope{
					Clusters: noneD(), Namespaces: noneD(), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "settings grants name no cluster, namespace or node",
			},
			{
				name:  "every key explicitly empty",
				perms: map[string][]string{"openshift.cluster": {}, "openshift.project": {}, "openshift.node": {}},
				want: Scope{
					Clusters: noneD(), Namespaces: noneD(), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "empty is no access, never unrestricted",
			},
			{
				name:  "empty cluster grant with a project grant still matches nothing",
				perms: map[string][]string{"openshift.cluster": {}, "openshift.project": {"ns-a"}},
				want: Scope{
					Clusters: noneD(), Namespaces: noneD(), Nodes: noneD(), ClusterGrain: noneD(),
				},
				ruleOut: "Koku intersects cluster IN () with the namespace grant, which matches no row",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got := ResolveScope(tc.perms)
				assertDecision(t, "Clusters", got.Clusters, tc.want.Clusters, tc.ruleOut)
				assertDecision(t, "Namespaces", got.Namespaces, tc.want.Namespaces, tc.ruleOut)
				assertDecision(t, "Nodes", got.Nodes, tc.want.Nodes, tc.ruleOut)
				assertDecision(t, "ClusterGrain", got.ClusterGrain, tc.want.ClusterGrain, tc.ruleOut)
			})
		}
	})

	t.Run("rbac disabled", func(t *testing.T) {
		cfg := config.GetConfig()
		orig := cfg.RBACEnabled
		cfg.RBACEnabled = false
		defer func() { cfg.RBACEnabled = orig }()

		got := ResolveScope(map[string][]string{})
		assertDecision(t, "Clusters", got.Clusters, allD(), "RBAC disabled: nothing restricts (dev/test mode)")
		assertDecision(t, "Namespaces", got.Namespaces, allD(), "RBAC disabled: nothing restricts (dev/test mode)")
		assertDecision(t, "Nodes", got.Nodes, allD(), "RBAC disabled: nothing restricts (dev/test mode)")
		assertDecision(t, "ClusterGrain", got.ClusterGrain, allD(), "RBAC disabled: nothing restricts (dev/test mode)")
	})
}

// TestScopeZeroValueFailsClosed pins that an unset Scope denies. Every handler
// will carry one of these, and a zero value that meant "All" would turn any
// missed assignment into an org-wide read — the class of bug #1162 exists to
// remove. ModeNone is therefore the zero Mode.
func TestScopeZeroValueFailsClosed(t *testing.T) {
	var s Scope
	for name, d := range map[string]Decision{
		"Clusters": s.Clusters, "Namespaces": s.Namespaces,
		"Nodes": s.Nodes, "ClusterGrain": s.ClusterGrain,
	} {
		assert.Equal(t, ModeNone, d.Mode, "%s: the zero Decision must be no access", name)
		assert.False(t, d.Allows("anything"), "%s: the zero Decision must admit nothing", name)
	}
}

// TestDecisionSQLBound pins the three modes as SQL. The `AND 1 = 0` row is the
// one that matters: ModeNone must deny inside the query as well as in the
// handler's early return, so a surface that forgets the empty-shape branch
// returns no rows instead of the org-wide read (#1162).
func TestDecisionSQLBound(t *testing.T) {
	cases := []struct {
		name     string
		dec      Decision
		start    int
		wantSQL  string
		wantArgs []any
		wantNext int
		ruleOut  string
	}{
		{
			name: "all renders no predicate",
			dec:  allD(), start: 3,
			wantSQL: "", wantArgs: nil, wantNext: 3,
			ruleOut: "ModeAll is the unrestricted grain; any fragment would narrow an org admin",
		},
		{
			name: "none renders a no-match predicate",
			dec:  noneD(), start: 4,
			wantSQL: " AND 1 = 0", wantArgs: nil, wantNext: 4,
			ruleOut: "ModeNone must match no row even when a handler skips its empty shape",
		},
		{
			name: "some binds the values at startIdx",
			dec:  someD("ns-a", "ns-b"), start: 2,
			wantSQL:  " AND namespace = ANY($2::text[])",
			wantArgs: []any{[]string{"ns-a", "ns-b"}}, wantNext: 3,
			ruleOut: "a listed grant must be bound as a parameter, numbered from startIdx",
		},
		{
			name: "some with no values matches nothing",
			dec:  Decision{Mode: ModeSome}, start: 2,
			wantSQL:  " AND namespace = ANY($2::text[])",
			wantArgs: []any{[]string{}}, wantNext: 3,
			ruleOut: "Some+empty is a mis-built decision; an empty ANY list must not fall open",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sql, args, next := tc.dec.SQLBound("namespace", tc.start)
			assert.Equal(t, tc.wantSQL, sql, tc.ruleOut)
			assert.Equal(t, tc.wantArgs, args, tc.ruleOut)
			assert.Equal(t, tc.wantNext, next, "the next parameter index must follow the args actually bound")
		})
	}
}

// TestDecisionSQLBoundCopiesValues pins that a bound fragment cannot be changed
// after it was built: callers hand these to a query while their permissions map
// is still reachable, and a later mutation must not alter an in-flight filter.
func TestDecisionSQLBoundCopiesValues(t *testing.T) {
	values := []string{"ns-a"}
	dec := Decision{Mode: ModeSome, Values: values}
	_, args, _ := dec.SQLBound("namespace", 2)
	values[0] = "ns-b"
	assert.Equal(t, []any{[]string{"ns-a"}}, args,
		"SQLBound must copy the grant list; a mutated permissions map would otherwise retarget a built query")
}

// TestScopeNarrowed pins which scopes may share the org-wide cache entry. A
// project-only or denied caller is narrowed even though its Clusters bound is
// All (it holds no cluster grant to narrow by), which is exactly the identity
// the pre-#1162 boolean called unscoped.
func TestScopeNarrowed(t *testing.T) {
	cases := []struct {
		name    string
		scope   Scope
		want    bool
		ruleOut string
	}{
		{"everything is not narrowed", Scope{Clusters: allD(), Namespaces: allD()}, false,
			"an unrestricted caller may share the org-wide entry"},
		{"cluster bound narrows", Scope{Clusters: someD("c1"), Namespaces: allD()}, true,
			"a cluster grant excludes the org's other clusters"},
		{"namespace bound narrows", Scope{Clusters: allD(), Namespaces: someD("ns-a")}, true,
			"a project grant excludes the org's other namespaces"},
		{"deny narrows", Scope{}, true,
			"a denied caller must never share the org-wide entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.scope.Narrowed(), tc.ruleOut)
		})
	}
}

// TestDecisionNarrowed pins the replacement for the retired boolean helpers
// (fleetSummaryNeedsClusterFilter and its four copies): Narrowed answers "does
// this grain admit less than everything", which is false for ModeAll only. The
// rows below are the identities the boolean got wrong — each of them holds no
// cluster grant, so the boolean said "no filter" and the readers served the
// org's rows.
func TestDecisionNarrowed(t *testing.T) {
	cases := []struct {
		name    string
		dec     Decision
		want    bool
		ruleOut string
	}{
		{"ModeAll is not narrowed", allD(), false,
			"a wildcard or RBAC-disabled caller reads everything"},
		{"ModeSome narrows", someD("c1"), true,
			"a listed grant excludes everything outside it"},
		{"ModeNone narrows", Decision{}, true,
			"a deny must not read as unrestricted — the #1162 failure class"},
		{"a Some decision with no values still narrows", Decision{Mode: ModeSome}, true,
			"an empty grant matches nothing and must key a scoped response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.dec.Narrowed(), tc.ruleOut)
		})
	}

	// The identities, end to end: a project-only and a node-only caller are
	// not cluster-narrowed (their grants are not cluster-qualified) but they
	// are not unrestricted either — the distinction the boolean collapsed.
	for _, tc := range []struct {
		name        string
		perms       map[string][]string
		clusterWant bool
		ruleOut     string
	}{
		{"project-only is not cluster-narrowed", map[string][]string{"openshift.project": {"ns-a"}}, false,
			"a project grant names no cluster; its readers narrow at the namespace grain"},
		{"node-only is not cluster-narrowed", map[string][]string{"openshift.node": {"node-a"}}, false,
			"a node grant names no cluster"},
		{"cluster grant narrows", map[string][]string{"openshift.cluster": {"c1"}}, true,
			"a cluster grant excludes the org's other clusters"},
		{"settings-only is narrowed to nothing", map[string][]string{"settings.read": {"*"}}, true,
			"a settings-only identity holds no data grant"},
		{"global wildcard is not narrowed", map[string][]string{"*": {"*"}}, false,
			"the global wildcard is unrestricted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RBAC_ENABLE", "true")
			config.ResetForTest()
			t.Cleanup(config.ResetForTest)
			assert.Equal(t, tc.clusterWant, ResolveScope(tc.perms).Clusters.Narrowed(), tc.ruleOut)
		})
	}
}

// TestDecisionAllows pins the three modes and the wildcard that ResolveScope
// normalises away. Allows is what resolved-detail paths call, so a Some grant
// that forgets the wildcard would deny an org admin on those paths only.
func TestDecisionAllows(t *testing.T) {
	cases := []struct {
		name    string
		dec     Decision
		value   string
		want    bool
		ruleOut string
	}{
		{"all admits anything", allD(), "c1", true, "ModeAll is the unrestricted grain"},
		{"none admits nothing", noneD(), "c1", false, "ModeNone is the deny grain"},
		{"some admits a listed value", someD("c1", "c2"), "c2", true, "a listed value is readable"},
		{"some rejects an unlisted value", someD("c1"), "c2", false, "an unlisted value is not readable"},
		{"some with no values admits nothing", Decision{Mode: ModeSome}, "c1", false, "Some+empty is a mis-built decision; it must not fall open"},
		{"wildcard inside some admits anything", someD("*"), "c1", true, "Koku's wildcard is a value grant; a caller-built Some(\"*\") must not deny"},
		{"empty value is not a wildcard", someD(""), "c1", false, "an empty string is a value, not a pass-through"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.dec.Allows(tc.value), tc.ruleOut)
		})
	}
}
