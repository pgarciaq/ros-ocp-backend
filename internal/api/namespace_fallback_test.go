package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

func newNamespaceFallbackContext(rawQuery string) echo.Context {
	target := "/"
	if rawQuery != "" {
		target = "/?" + rawQuery
	}
	return echo.New().NewContext(httptest.NewRequest(http.MethodGet, target, nil), httptest.NewRecorder())
}

// TestNamespaceFallbackRejectsFiltersTheLegacyMapperIgnores is the #1029 guard.
//
// The native namespace query is filter-aware, so a zero result for
// filter[category]=idle can mean "this org has no idle namespaces". The legacy
// Kruize fallback fired on that zero and answered 200 with the non-idle rows,
// because MapNamespaceQueryParameters has no reader for category, engine,
// idle_state or term. A filter the legacy path cannot honour must pin the
// response to the native answer instead of contradicting the request.
func TestNamespaceFallbackRejectsFiltersTheLegacyMapperIgnores(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"category bracket", "filter%5Bcategory%5D=idle"},
		{"category flat", "category=zombie"},
		{"category excluded", "exclude%5Bcategory%5D=idle"},
		{"category exact", "filter%5Bexact%3Acategory%5D=idle"},
		{"engine outside projection", "filter%5Bengine%5D=performance"},
		{"engine exact", "filter%5Bexact%3Aengine%5D=cost"},
		{"idle_state bracket", "filter%5Bidle_state%5D=idle"},
		{"term excluded", "exclude%5Bterm%5D=long_term"},
		{"term flat", "term=medium_term"},
		{"term long", "filter%5Bterm%5D=long_term"},
		{"term exact", "filter%5Bexact%3Aterm%5D=short_term"},
		{"term mixed include", "filter%5Bterm%5D=short_term&filter%5Bterm%5D=long_term"},
		{"stale excluded", "exclude%5Bstale%5D=only"},
		{"stale exact", "filter%5Bexact%3Astale%5D=only"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newNamespaceFallbackContext(tc.query)
			assert.False(t, shouldFallbackToLegacyNamespace(c, 0, false),
				"%s: the legacy Kruize mapper has no reader for this filter, so falling back "+
					"serves rows the request excluded; the native empty answer is the only honest one (#1029)",
				tc.query)
		})
	}
}

// TestNamespaceFallbackKeepsLegacyHonouredFilters pins the other direction: the
// filters MapNamespaceQueryParameters does read must still fall back, or an org
// whose rows only live in the legacy tables loses its data (#874).
func TestNamespaceFallbackKeepsLegacyHonouredFilters(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"no filters", ""},
		{"cluster bracket", "filter%5Bcluster%5D=550e8400-e29b-41d4-a716-446655440000"},
		{"cluster alias", "filter%5Bcluster_uuid%5D=550e8400-e29b-41d4-a716-446655440000"},
		{"project bracket", "filter%5Bproject%5D=payments"},
		{"project alias", "filter%5Bnamespace%5D=payments"},
		{"project excluded", "exclude%5Bnamespace%5D=payments"},
		{"project exact", "filter%5Bexact%3Aproject%5D=payments"},
		{"stale include", "filter%5Bstale%5D=only"},
		{"date range", "start_date=2026-11-01&end_date=2026-11-30"},
		{"UI default projection", "filter%5Bterm%5D=short_term&filter%5Bengine%5D=cost"},
		{"short term include", "term=short"},
		{"cost engine include", "filter%5Bengine%5D=cost"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newNamespaceFallbackContext(tc.query)
			assert.True(t, shouldFallbackToLegacyNamespace(c, 0, false),
				"%s: the legacy mapper honours this filter, so the fallback must stay available", tc.query)
		})
	}
}

// TestNamespaceFallbackDecisionPrecedence pins the two conditions that already
// suppressed the fallback: native rows win, and a tag filter keeps the native
// answer (the legacy path cannot express tag filters).
func TestNamespaceFallbackDecisionPrecedence(t *testing.T) {
	blocking := newNamespaceFallbackContext("filter%5Bcategory%5D=idle")

	assert.False(t, shouldFallbackToLegacyNamespace(blocking, 3, false),
		"a native page with rows is always served; the fallback is a zero-row path")
	assert.False(t, shouldFallbackToLegacyNamespace(blocking, 0, true),
		"tag filters already pin the native response, so the typed-filter rule must not re-enable the legacy path")
	assert.True(t, shouldFallbackToLegacyNamespace(newNamespaceFallbackContext("filter%5Bcluster%5D=c1"), 0, false),
		"a request the legacy mapper can honour keeps its fallback")
}

// TestNamespaceFallbackHonouredNamesAreInVocabulary keeps the honoured tables
// tied to the route vocabulary: a renamed filter would silently become "not
// honoured" (or a legacy-only name would linger), and both break the decision
// above. All three namespace-list spellings serve the same vocabulary, so the
// guard must be complete against every one of them.
func TestNamespaceFallbackHonouredNamesAreInVocabulary(t *testing.T) {
	paths := []string{
		namespaceListVocabPath,
		"/api/cost-management/v1/recommendations/openshift/namespace",
		"/api/cost-management/v1/openshift/namespace/recommendations",
	}
	honoured := make(map[string]bool, len(namespaceLegacyFilters)+
		len(namespaceLegacyIncludeOnlyFilters)+len(namespaceLegacyProjection))
	for name := range namespaceLegacyFilters {
		honoured[name] = true
	}
	for name := range namespaceLegacyIncludeOnlyFilters {
		honoured[name] = true
	}
	for name := range namespaceLegacyProjection {
		honoured[name] = true
	}

	base, ok := queryvocab.Lookup(http.MethodGet, paths[0])
	require.True(t, ok, "%s must have a vocabulary rule; the fallback decision reads its filter list", paths[0])

	for _, path := range paths {
		rule, ok := queryvocab.Lookup(http.MethodGet, path)
		require.True(t, ok, "%s must publish the namespace-list vocabulary", path)
		assert.ElementsMatch(t, base.Filters, rule.Filters,
			"%s serves the same namespace list, so a filter the guard reads on one spelling must exist on both", path)

		inVocab := make(map[string]bool, len(rule.Filters))
		for _, name := range rule.Filters {
			inVocab[name] = true
		}
		for name := range honoured {
			assert.True(t, inVocab[name],
				"%q is listed as honoured by the legacy namespace mapper but %s no longer has it; "+
					"update the honoured tables with the filter list", name, path)
		}
		assert.Contains(t, rule.Filters, "category",
			"the namespace vocabulary must keep the native-only filters this decision protects")
	}
}
