package api

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// docsHTTPURL matches an absolute http(s) URL in a fenced command block.
var docsHTTPURL = regexp.MustCompile("https?://[^\\s\"'`)]+")

// docsPlaceholder rewrites a documentation placeholder to an Echo parameter, so
// "<token>", "{recommendation-id}", ":id" and "${REC_ID}" all compare as "{}".
var docsPlaceholder = regexp.MustCompile(`(?:\$\{[^}]*\}|[<{][^>}]*[>}]|:[A-Za-z][A-Za-z0-9_-]*)`)

// TestDocsOperationsURLsResolveToRegisteredRoutes is the #1048 guard. The upgrade
// runbook's final verification step curled
// /api/cost-management/v1/recommendations/openshift/status, which matches no
// static route: Echo matched "status" as :recommendation-id and the handler
// answered 400 "bad recommendation_id" on a perfectly healthy stack. A documented
// URL that only matches a parameterized route is therefore a failure, not a pass.
//
// Scope: docs-site/operations/. The rest of the site carries older illustrative
// paths (a /status/ suffix, legacy ingest URLs) whose correction belongs to their
// own issues; widening this guard first would mean editing pages this change does
// not own.
func TestDocsOperationsURLsResolveToRegisteredRoutes(t *testing.T) {
	census := routeCensus(t)
	shapes := map[string]bool{}
	for _, r := range census.Routes() {
		if r.Method != "GET" {
			continue
		}
		shapes[routeShape(r.Path)] = true
	}

	root := filepath.Join("..", "..", "docs-site", "operations")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}

	var violations []string
	checked := 0
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		path := filepath.Join(root, entry.Name())
		raw, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed docs tree inside the repo
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			for _, url := range docsHTTPURL.FindAllString(line, -1) {
				shape, owned := documentedAPIShape(url)
				if !owned {
					continue
				}
				checked++
				if shapes[shape] {
					continue
				}
				violations = append(violations, fmt.Sprintf(
					"docs-site/operations/%s:%d  %s\n      resolves to %s, which no GET route serves (a literal segment here is matched as a path parameter)",
					entry.Name(), i+1, url, shape))
			}
		}
	}
	if checked < 3 {
		t.Fatalf("only %d API URL(s) checked under %s; the guard is not reading the runbooks it thinks it is", checked, root)
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d documented URL(s) do not resolve to a registered route:\n  %s\n\n"+
			"Point the command at a route that exists (the app-level probes are /status, /healthz, /readyz) "+
			"or fix the path; do not add an alias route to satisfy the docs.",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("checked %d documented API URL(s) against %d registered GET shape(s)", checked, len(shapes))
}

// TestDocsHistoryPageGPURouteExists is the #1058 guard for the history page's
// GPU row. The row put GPU recommendation history under "Future work" while the
// route and its table had shipped; correcting the prose is only durable if the
// route it now names stays registered. The row writes the path with an ellipsis
// (`GET .../gpu/timeslicing/history`), so the v1 recommendations prefix is
// restored here.
func TestDocsHistoryPageGPURouteExists(t *testing.T) {
	census := routeCensus(t)
	shapes := map[string]bool{}
	for _, r := range census.Routes() {
		if r.Method == "GET" {
			shapes[routeShape(r.Path)] = true
		}
	}

	path := filepath.Join("..", "..", "docs-site", "features", "history-and-quality.md")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed docs site inside the repo
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	rowURL := docsShorthandRoute.FindStringSubmatch(gpuHistoryRow(t, string(raw)))
	if rowURL == nil {
		t.Fatalf("the GPU history row no longer shows a `GET .../path` route; this guard must follow the row")
	}
	want := "/api/cost-management/v1/recommendations/openshift" + rowURL[1]
	if !shapes[routeShape(want)] {
		t.Fatalf("docs-site/features/history-and-quality.md says %s ships, but no registered GET route serves it", want)
	}
}

// gpuHistoryRow returns the one line of the history table that makes the GPU
// claim. Selecting the row (not the page's first documented route) is what makes
// the guard follow this claim.
func gpuHistoryRow(t *testing.T, body string) string {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "**GPU recommendation history**") {
			return line
		}
	}
	t.Fatalf("docs-site/features/history-and-quality.md has no `**GPU recommendation history**` row; this guard must follow it")
	return ""
}

// docsShorthandRoute matches a documented route written with a leading ellipsis.
var docsShorthandRoute = regexp.MustCompile("`GET \\.\\.\\.(/[^`]*)`")

// documentedAPIShape reduces a documented URL to the routable path shape and
// reports whether this guard owns it: API paths, the app-level probes, and not
// the separate metrics listener.
func documentedAPIShape(rawURL string) (string, bool) {
	rest := rawURL
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	slash := strings.Index(rest, "/")
	if slash < 0 {
		return "", false
	}
	path := rest[slash:]
	if q := strings.IndexByte(path, '?'); q >= 0 {
		path = path[:q]
	}
	if h := strings.IndexByte(path, '#'); h >= 0 {
		path = path[:h]
	}
	path = docsPlaceholder.ReplaceAllString(path, "{}")
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}

	switch {
	case path == "/metrics":
		// Served by the metrics listener, not the Echo API router.
		return "", false
	case path == "/status" || path == "/healthz" || path == "/readyz":
		return path, true
	case strings.HasPrefix(path, "/api/cost-management/v1/"):
		return path, true
	default:
		return "", false
	}
}
