package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
)

// TestResolveNodeSelection_AllSpellings is the #1172 node-filter contract on
// both node list surfaces: `node` is declared in the query vocabulary, so the
// gate lets filter[exact:node], exclude[node] and the node_name alias through.
// Before this the handler read FirstFilter(c, "node") — include only, first
// value only — so three of the four spellings changed nothing.
func TestResolveNodeSelection_AllSpellings(t *testing.T) {
	cases := []struct {
		name        string
		query       string
		wantInclude []string
		wantExclude []string
	}{
		{
			name:        "plain include",
			query:       "?filter%5Bnode%5D=gpu-1",
			wantInclude: []string{"gpu-1"},
		},
		{
			name:        "node_name alias",
			query:       "?filter%5Bnode_name%5D=gpu-1",
			wantInclude: []string{"gpu-1"},
		},
		{
			name:        "exact spelling selects the same set",
			query:       "?filter%5Bexact%3Anode%5D=gpu-1",
			wantInclude: []string{"gpu-1"},
		},
		{
			name:        "a repeat unions",
			query:       "?filter%5Bnode%5D=gpu-1&filter%5Bnode%5D=gpu-2",
			wantInclude: []string{"gpu-1", "gpu-2"},
		},
		{
			name:        "plain and exact union, duplicates collapse",
			query:       "?filter%5Bnode%5D=gpu-1&filter%5Bexact%3Anode%5D=gpu-1,gpu-2",
			wantInclude: []string{"gpu-1", "gpu-2"},
		},
		{
			name:        "exclude subtracts",
			query:       "?exclude%5Bnode%5D=gpu-9",
			wantExclude: []string{"gpu-9"},
		},
		{
			name:        "include and exclude compose",
			query:       "?filter%5Bnode%5D=gpu-1,gpu-2&exclude%5Bnode%5D=gpu-2",
			wantInclude: []string{"gpu-1", "gpu-2"},
			wantExclude: []string{"gpu-2"},
		},
		{
			name:        "no filter",
			query:       "",
			wantInclude: nil,
			wantExclude: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
			c := e.NewContext(req, httptest.NewRecorder())
			got := resolveNodeSelection(c)
			assert.Equal(t, tc.wantInclude, got.Include)
			assert.Equal(t, tc.wantExclude, got.Exclude)
			assert.Equal(t, len(tc.wantInclude) > 0 || len(tc.wantExclude) > 0, got.Active())
		})
	}
}

// TestNodePredicateSQL binds the two node surfaces to one predicate shape, so a
// node name stays an exact identifier (#958) and an exclusion is subtractive.
func TestNodePredicateSQL(t *testing.T) {
	cases := []struct {
		name      string
		selection nodeSelection
		wantSQL   string
		wantArgs  []any
		wantNext  int
	}{
		{
			name:      "empty selection adds nothing",
			selection: nodeSelection{},
			wantSQL:   "",
			wantNext:  3,
		},
		{
			name:      "include",
			selection: nodeSelection{Include: []string{"a", "b"}},
			wantSQL:   " AND nr.node = ANY($3)",
			wantArgs:  []any{[]string{"a", "b"}},
			wantNext:  4,
		},
		{
			name:      "exclude",
			selection: nodeSelection{Exclude: []string{"c"}},
			wantSQL:   " AND nr.node <> ALL($3)",
			wantArgs:  []any{[]string{"c"}},
			wantNext:  4,
		},
		{
			name:      "both",
			selection: nodeSelection{Include: []string{"a"}, Exclude: []string{"c"}},
			wantSQL:   " AND nr.node = ANY($3) AND nr.node <> ALL($4)",
			wantArgs:  []any{[]string{"a"}, []string{"c"}},
			wantNext:  5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sql, args, next := nodePredicateSQL("nr.node", tc.selection, 3)
			assert.Equal(t, tc.wantSQL, sql)
			assert.Equal(t, tc.wantArgs, args)
			assert.Equal(t, tc.wantNext, next)
		})
	}
}
