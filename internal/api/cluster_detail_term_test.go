package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClusterProjectionTerm_AcceptsBothSpellings is #1172 B1: the cluster
// detail body projects one term, and filter[term] and filter[exact:term] are
// the same question about it. The exact spelling used to pass the query gate
// and be replaced by the default, so the caller received a different term's
// numbers under the term it asked for.
func TestClusterProjectionTerm_AcceptsBothSpellings(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{name: "no term projects medium", query: "", want: "medium"},
		{name: "plain include", query: "?filter%5Bterm%5D=short", want: "short"},
		{name: "exact spelling", query: "?filter%5Bexact%3Aterm%5D=short", want: "short"},
		{name: "agreeing spellings", query: "?filter%5Bterm%5D=short&filter%5Bexact%3Aterm%5D=short", want: "short"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			c := e.NewContext(req, httptest.NewRecorder())
			got, err := clusterProjectionTerm(c)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestClusterProjectionTerm_RefusesTwoQuestions pins the single-value contract:
// a projection that cannot satisfy every part of the request is a 400 naming
// both, not a silent first value.
func TestClusterProjectionTerm_RefusesTwoQuestions(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "two plain values",
			query: "?filter%5Bterm%5D=short,long",
			want:  "filter[term] takes one value",
		},
		{
			name:  "two exact values",
			query: "?filter%5Bexact%3Aterm%5D=short,long",
			want:  "filter[exact:term] takes one value",
		},
		{
			name:  "spellings disagree",
			query: "?filter%5Bterm%5D=short&filter%5Bexact%3Aterm%5D=long",
			want:  "conflicting term filters",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			c := e.NewContext(req, httptest.NewRecorder())
			_, err := clusterProjectionTerm(c)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// TestPinNamespaceProjection_KeepsTermExclusion is the served-behaviour half.
// MapNativeNamespaceQueryParameters binds exclude[term] as `ns.term NOT IN ?`;
// the detail route used to delete that key while pinning the projection, so the
// exclusion vanished. It must survive the pin, and excluding the projected term
// must leave an empty nest rather than every term.
func TestPinNamespaceProjection_KeepsTermExclusion(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet,
		"/?exclude%5Bterm%5D=medium&filter%5Bengine%5D=performance", nil)
	c := e.NewContext(req, httptest.NewRecorder())

	queryParams, err := MapNativeNamespaceQueryParameters(c)
	require.NoError(t, err)
	require.Equal(t, []string{"medium"}, queryParams["ns.term NOT IN ?"])

	pinNamespaceProjection(queryParams, "cluster-uuid", "cost", "short")

	assert.Equal(t, "cluster-uuid", queryParams["c.cluster_uuid = ?"])
	assert.Equal(t, []string{"short"}, queryParams["ns.term IN ?"], "the projection is one term")
	assert.Equal(t, []string{"cost"}, queryParams["ns.engine IN ?"], "the projection engine pins the nest")
	assert.Equal(t, []string{"medium"}, queryParams["ns.term NOT IN ?"],
		"exclude[term] is subtractive and must survive the projection pin")
}

// TestPinNamespaceProjection_OverwritesTermListButNotExclusion checks the other
// direction: the projection replaces the selecting list (a list would widen the
// nest beyond the projected term) while the subtracting list is untouched.
func TestPinNamespaceProjection_OverwritesTermListButNotExclusion(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet,
		"/?filter%5Bterm%5D=short,long&exclude%5Bterm%5D=long", nil)
	c := e.NewContext(req, httptest.NewRecorder())

	queryParams, err := MapNativeNamespaceQueryParameters(c)
	require.NoError(t, err)
	require.Equal(t, []string{"short", "long"}, queryParams["ns.term IN ?"])

	pinNamespaceProjection(queryParams, "cluster-uuid", "cost", "short")

	assert.Equal(t, []string{"short"}, queryParams["ns.term IN ?"])
	assert.Equal(t, []string{"long"}, queryParams["ns.term NOT IN ?"])
}
