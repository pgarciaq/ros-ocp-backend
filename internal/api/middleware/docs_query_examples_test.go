package middleware

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// TestDocsQueryFilterExamplesPassGate is the #1058 guard for the corrected
// filter examples. The page taught `filter[project]` on
// /recommendations/openshift/workloads, a route that does not exist, so the
// example was a 404 before the key gate (#961) could even judge the key. A
// documented request must resolve to a registered, vocabulary-modelled route and
// pass the same key gate a client's request does.

// docsFencedBlock matches a fenced code block body; the capture is the body.
var docsFencedBlock = regexp.MustCompile("(?ms)^```[a-zA-Z]*[ \t]*\\n(.*?)^```")

// docsRequestLine matches the first line of a documented HTTP request.
var docsRequestLine = regexp.MustCompile(`^(GET|POST|PUT|DELETE|PATCH)\s+(/\S*)$`)

// docsRequest is one request lifted from a fenced example.
type docsRequest struct {
	line   int
	method string
	path   string
	params map[string][]string
}

// parseDocsRequests returns every method + path + query a fenced block shows,
// joining the wrapped `?…` / `&…` continuation lines the page uses.
func parseDocsRequests(src string) []docsRequest {
	var out []docsRequest
	for _, block := range docsFencedBlock.FindAllStringSubmatchIndex(src, -1) {
		body := src[block[2]:block[3]]
		fenceLine := 1 + strings.Count(src[:block[0]], "\n")
		lines := strings.Split(body, "\n")
		for i, raw := range lines {
			m := docsRequestLine.FindStringSubmatch(strings.TrimSpace(raw))
			if m == nil {
				continue
			}
			joined := m[2]
			for _, cont := range lines[i+1:] {
				next := strings.TrimSpace(cont)
				if !strings.HasPrefix(next, "?") && !strings.HasPrefix(next, "&") {
					break
				}
				joined += next
			}
			path, rawQuery, _ := strings.Cut(joined, "?")
			params := map[string][]string{}
			for _, part := range strings.Split(rawQuery, "&") {
				if part == "" {
					continue
				}
				key, value, _ := strings.Cut(part, "=")
				params[key] = append(params[key], value)
			}
			out = append(out, docsRequest{
				line:   fenceLine + 1 + i,
				method: m[1],
				path:   path,
				params: params,
			})
		}
	}
	return out
}

func TestDocsQueryFilterExamplesPassGate(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs-site", "plugin-reference", "query-parameters.md")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed docs site inside the repo
	require.NoError(t, err, "read %s", path)

	requests := parseDocsRequests(string(raw))
	// Only absolute API paths are checked: the page also shows shorthand detail
	// paths (`GET /recommendations/openshift/{uuid}?include=…`) that omit the
	// gateway prefix, and those illustrate an include token rather than a route.
	checked := 0
	var violations []string
	for _, req := range requests {
		if !strings.HasPrefix(req.path, "/api/") {
			continue
		}
		checked++
		rule, ok := queryvocab.Lookup(req.method, req.path)
		if !ok {
			violations = append(violations, fmt.Sprintf(
				"docs-site/plugin-reference/query-parameters.md:%d  %s %s has no registered route with a query vocabulary (the example teaches a 404)",
				req.line, req.method, req.path))
			continue
		}
		if unknown := unsupportedQueryKeys(rule, req.params); len(unknown) > 0 {
			violations = append(violations, fmt.Sprintf(
				"docs-site/plugin-reference/query-parameters.md:%d  %s %s: the query gate would reject %s (the route reads %s)",
				req.line, req.method, req.path, strings.Join(unknown, ", "), strings.Join(rule.Filters, ", ")))
		}
	}
	// The page shows the bracket and the flat example. Fewer means the parser
	// stopped matching and the guard would pass by checking nothing.
	require.GreaterOrEqual(t, checked, 2,
		"only %d absolute request(s) parsed from %s; the fenced-block parser lost the filter examples", checked, path)
	assert.Empty(t, violations, "%d documented request(s) do not pass the query gate:\n  %s\n\n"+
		"Point the example at a route the server registers and use only the filter keys that route reads.",
		len(violations), strings.Join(violations, "\n  "))
}
