package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStaleFilterHonoursAllThreeModes is the #1172 half of the stale contract.
//
// The query gate accepts filter[exact:stale] and exclude[stale] because the
// vocabulary declares `stale` for these routes, but every mapper read
// FirstFilter — include values only. So an exact or excluded stale filter
// passed the gate, changed nothing, and answered a different question than the
// caller asked:
//
//	filter[exact:stale]=true  answered as "stale excluded" (the default)
//	exclude[stale]=false      answered as "non-stale" (the default)
//	filter[stale]=true,only   answered 200 on the first value
//
// #1065 fixed the value vocabulary; this is the mode half of the same family.
func TestStaleFilterHonoursAllThreeModes(t *testing.T) {
	mappers := map[string]struct {
		mapFn func(echo.Context) (map[string]interface{}, error)
		key   string
	}{
		"container-legacy": {MapQueryParameters, "recommendation_sets.stale = ?"},
		"namespace-legacy": {MapNamespaceQueryParameters, "namespace_recommendation_sets.stale = ?"},
		"namespace-native": {MapNativeNamespaceQueryParameters, "ns.stale = ?"},
		"container-native": {MapNativeQueryParameters, "rs.stale = ?"},
	}

	type expectation struct {
		query   string
		present bool
		value   bool
	}

	cases := []expectation{
		// Defaults and the plain include mode keep their #1065 contract.
		{query: "", present: true, value: false},
		{query: "?filter%5Bstale%5D=false", present: true, value: false},
		{query: "?filter%5Bstale%5D=only", present: true, value: true},
		{query: "?filter%5Bstale%5D=true", present: false},

		// exact mode: the same boolean question, spelled exactly.
		{query: "?filter%5Bexact%3Astale%5D=true", present: true, value: true},
		{query: "?filter%5Bexact%3Astale%5D=false", present: true, value: false},

		// exclude mode is the complement.
		{query: "?exclude%5Bstale%5D=true", present: true, value: false},
		{query: "?exclude%5Bstale%5D=only", present: true, value: false},
		{query: "?exclude%5Bstale%5D=false", present: true, value: true},
	}

	for name, m := range mappers {
		m := m
		t.Run(name, func(t *testing.T) {
			for _, tc := range cases {
				e := echo.New()
				req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
				c := e.NewContext(req, httptest.NewRecorder())
				got, err := m.mapFn(c)
				require.NoErrorf(t, err, "query %q", tc.query)
				value, present := got[m.key]
				require.Equalf(t, tc.present, present, "query %q: stale predicate presence", tc.query)
				if tc.present {
					assert.Equalf(t, tc.value, value, "query %q: stale predicate value", tc.query)
				}
			}
		})
	}
}

// TestStaleFilterRejectsAmbiguousOrInvalidModes is the 400 half: an answer that
// cannot honour every part of the request is refused, not silently narrowed.
func TestStaleFilterRejectsAmbiguousOrInvalidModes(t *testing.T) {
	e := echo.New()

	bad := []struct {
		query string
		want  string
	}{
		// A boolean filter takes one value; two are two questions.
		{query: "?filter%5Bstale%5D=true,only", want: "filter[stale] takes one value"},
		{query: "?filter%5Bexact%3Astale%5D=true,false", want: "filter[exact:stale] takes one value"},
		{query: "?exclude%5Bstale%5D=true,false", want: "exclude[stale] takes one value"},
		// `only` selects the stale set; it is not a boolean for exact mode.
		{query: "?filter%5Bexact%3Astale%5D=only", want: "invalid filter[exact:stale] value"},
		// Unknown values name the valid set (#1065).
		{query: "?filter%5Bstale%5D=maybe", want: "invalid filter[stale] value"},
		{query: "?exclude%5Bstale%5D=maybe", want: "invalid exclude[stale] value"},
		// Two modes that disagree cannot both be honoured.
		{query: "?filter%5Bstale%5D=false&exclude%5Bstale%5D=false", want: "conflicting stale filters"},
		{query: "?filter%5Bstale%5D=only&exclude%5Bstale%5D=true", want: "conflicting stale filters"},
	}

	for _, tc := range bad {
		req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
		c := e.NewContext(req, httptest.NewRecorder())
		_, err := MapNativeQueryParameters(c)
		require.Errorf(t, err, "query %q must be refused", tc.query)
		assert.Containsf(t, err.Error(), tc.want, "query %q", tc.query)
	}
}

// TestStaleFilterAgreeingModesCompose pins the compatible overlaps: the same
// requirement stated twice is still one predicate, not a conflict.
func TestStaleFilterAgreeingModesCompose(t *testing.T) {
	e := echo.New()

	req := httptest.NewRequest(http.MethodGet, "/?filter%5Bexact%3Astale%5D=true&exclude%5Bstale%5D=false", nil)
	c := e.NewContext(req, httptest.NewRecorder())
	got, err := MapNativeQueryParameters(c)
	require.NoError(t, err)
	assert.Equal(t, true, got["rs.stale = ?"], "exact stale + exclude non-stale both mean stale")
}
