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

// docsServedSpecURL matches a maintained page's full URL for the served API
// document. It anchors on the v1 prefix and the filename, so the route census
// decides whether what a page names exists.
var docsServedSpecURL = regexp.MustCompile("/api/cost-management/v1/[^\\s`\"'<>)]*openapi\\.json")

// TestDocsServedSpecURLsResolveToARegisteredRoute is the #1140 guard. Both sides
// of the business-hours pair pointed at /api/cost-management/v1/openapi.json,
// which matches no route: the handler is mounted at
// /recommendations/openshift/openapi.json by RegisterPreAuthRoutes. A reader
// following either page got a 404, while docs-site/openapi.md stated the right
// URL, so the site contradicted itself.
//
// The #1048 guard covers docs-site/operations/ only, which is why this survived.
// This one audits one URL, wherever the maintained docs spell it in full.
func TestDocsServedSpecURLsResolveToARegisteredRoute(t *testing.T) {
	var servedSpec string
	for _, r := range routeCensus(t).Routes() {
		if strings.HasSuffix(r.Path, "/openapi.json") {
			servedSpec = r.Method + " " + r.Path
			break
		}
	}
	if servedSpec == "" {
		t.Fatalf("the route census registers no /openapi.json route; this guard audits the served spec and must follow it")
	}

	root := filepath.Join("..", "..")
	var checked int
	var violations []string
	for _, dir := range []string{"docs-site", "docs"} {
		err := filepath.Walk(filepath.Join(root, dir), func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || filepath.Ext(path) != ".md" {
				return nil
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			// The changelog is a record of what was said when it was written; an
			// entry may quote a URL that has since been corrected.
			if rel == filepath.Join("docs-site", "changelog.md") {
				return nil
			}
			raw, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed docs trees inside the repo
			if readErr != nil {
				return readErr
			}
			for i, line := range strings.Split(string(raw), "\n") {
				for _, url := range docsServedSpecURL.FindAllString(line, -1) {
					checked++
					if servedSpec == "GET "+url {
						continue
					}
					violations = append(violations, fmt.Sprintf(
						"%s:%d  %s\n      matches no registered route; the document is served at %s",
						filepath.ToSlash(rel), i+1, url, servedSpec))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	if checked == 0 {
		t.Fatalf("no maintained page states the served-spec URL; docs-site/openapi.md is where a client looks for it")
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d documented served-spec URL(s) do not resolve:\n  %s\n\n"+
			"Use the path RegisterPreAuthRoutes mounts (%s); a URL missing the "+
			"/recommendations/openshift segment matches nothing and answers 404.",
			len(violations), strings.Join(violations, "\n  "), servedSpec)
	}
	t.Logf("checked %d documented served-spec URL(s) against the route census", checked)
}
