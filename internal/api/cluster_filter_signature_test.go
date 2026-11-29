package api

import "testing"

// TestClusterFilterSignature_SeparatesValueFromFamilyDelimiter is #984's
// regression test. Each case is two genuinely different client cluster filters
// that a delimiter-joined signature renders identically, so the fleet heatmap
// would serve one filter's cached payload to the other — including to a filter
// that matched nothing, whose documented outcome is an empty 200.
//
// The pairs are drawn from the query layer's actual vocabulary:
// filter[cluster], filter[exact:cluster] and exclude[cluster] are three
// families of the same parameter, and only "," is consumed by
// SplitCommaValues, so "|" and "=" reach this function intact.
func TestClusterFilterSignature_SeparatesValueFromFamilyDelimiter(t *testing.T) {
	cases := []struct {
		name string
		a    string
		b    string
	}{
		{
			name: "one include value embedding the exclude tag vs include plus exclude",
			a:    clusterFilterSignature([]string{"prod", "exclude=west"}, nil, nil),
			b:    clusterFilterSignature([]string{"prod"}, nil, []string{"west"}),
		},
		{
			name: "one include value embedding the exact tag vs include plus exact",
			a:    clusterFilterSignature([]string{"prod", "exact=west"}, nil, nil),
			b:    clusterFilterSignature([]string{"prod"}, []string{"west"}, nil),
		},
		{
			name: "one include value embedding both tags vs all three families",
			a:    clusterFilterSignature([]string{"prod|exact=stage|exclude=west"}, nil, nil),
			b:    clusterFilterSignature([]string{"prod"}, []string{"stage"}, []string{"west"}),
		},
	}
	for _, tc := range cases {
		if tc.a == tc.b {
			t.Errorf("%s: two distinct cluster filters share the signature %q, so one filter's cached heatmap is served to the other — the signature must not let a value impersonate a family delimiter", tc.name, tc.a)
		}
	}
}

// TestClusterFilterSignature_DistinctFiltersNeverShare is the injectivity
// property the type comment claims, checked over the boundaries that matter:
// which family a value is in, where one value ends and the next begins, and
// whether a value contains the separator characters at all.
func TestClusterFilterSignature_DistinctFiltersNeverShare(t *testing.T) {
	type filter struct {
		include, exact, exclude []string
	}
	filters := []filter{
		{},
		{include: []string{"a"}},
		{exact: []string{"a"}},
		{exclude: []string{"a"}},
		{include: []string{"a", "b"}},
		{include: []string{"a,b"}},
		{exclude: []string{"a", "b"}},
		{exclude: []string{"a,b"}},
		{include: []string{"a=b"}},
		{include: []string{"a|b"}},
		{include: []string{"a"}, exact: []string{"b"}},
		{include: []string{"a", "b"}, exclude: []string{"c"}},
		{exact: []string{"a"}, exclude: []string{"b"}},
		{include: []string{"a"}, exact: []string{"b"}, exclude: []string{"c"}},
		{include: []string{"a|exact=b"}},
		{include: []string{"a"}, exclude: []string{"b"}},
	}

	seen := make(map[string]int, len(filters))
	for i, f := range filters {
		sig := clusterFilterSignature(f.include, f.exact, f.exclude)
		if prev, dup := seen[sig]; dup {
			t.Fatalf("filters %d %+v and %d %+v share the signature %q — the signature is not injective over (include, exact, exclude)", prev, filters[prev], i, f, sig)
		}
		seen[sig] = i
	}
}

// TestClusterFilterSignature_OrderIndependent pins the property the sorted
// copy exists for: a cache entry must survive the client reordering the same
// values, which the UI does whenever a filter chip list is rewritten.
func TestClusterFilterSignature_OrderIndependent(t *testing.T) {
	ordered := clusterFilterSignature([]string{"a", "b"}, []string{"c", "d"}, []string{"e", "f"})
	reordered := clusterFilterSignature([]string{"b", "a"}, []string{"d", "c"}, []string{"f", "e"})
	if ordered != reordered {
		t.Errorf("same value sets in a different order produced different signatures %q and %q, so the cache misses on a reordered filter", ordered, reordered)
	}
}

// TestClusterFilterSignature_EmptyIsEmpty pins the contract the heatmap cache
// key depends on: fleetheatmap.CacheKey omits the cluster segment entirely when
// the fragment is "", so an empty fragment must not become a hash of nothing.
func TestClusterFilterSignature_EmptyIsEmpty(t *testing.T) {
	if sig := clusterFilterSignature(nil, nil, nil); sig != "" {
		t.Errorf("no cluster filter produced %q, want \"\" so the cache key omits the cluster segment", sig)
	}
	if sig := clusterFilterSignature(nil, []string{}, []string{}); sig != "" {
		t.Errorf("empty value slices produced %q, want \"\"", sig)
	}
}

// TestClusterFilterSignature_DoesNotMutateInput guards the sorted copy: callers
// keep using the caller-ordered slices afterwards (Label takes include[0]).
func TestClusterFilterSignature_DoesNotMutateInput(t *testing.T) {
	include := []string{"zeta", "alpha"}
	clusterFilterSignature(include, nil, nil)
	if include[0] != "zeta" || include[1] != "alpha" {
		t.Errorf("signature reordered the caller's slice to %v, which would change the display-currency label chosen downstream", include)
	}
}
