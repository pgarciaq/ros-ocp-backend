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

// docsRelativeOwnership names the service/route family that owns a schemeless
// method/path in the operations runbooks.
type docsRelativeOwnership int

const (
	docsRelativeUnclassified docsRelativeOwnership = iota
	docsRelativeROSRecommendation
	docsRelativeKoku
	docsRelativeInternalTags
)

func (o docsRelativeOwnership) String() string {
	switch o {
	case docsRelativeROSRecommendation:
		return "ROS recommendation"
	case docsRelativeKoku:
		return "Koku"
	case docsRelativeInternalTags:
		return "internal-tag"
	default:
		return "unclassified"
	}
}

// docsRelativeRequest is one backtick-delimited schemeless method/path in an
// operations page. file is the display path used in diagnostics.
type docsRelativeRequest struct {
	file   string
	line   int
	method string
	path   string
}

var docsInlineCodeSpan = regexp.MustCompile("`([^`\n]*)`")
var docsRelativeMethodPath = regexp.MustCompile(`^(GET|POST|PUT|DELETE|PATCH)[ \t]+(/api/\S*)$`)

// documentedRelativeRequests matches only backtick-delimited method/path forms.
// Bare inline prose and absolute URLs are deliberately outside this census.
func documentedRelativeRequests(file, src string) []docsRelativeRequest {
	var out []docsRelativeRequest
	for i, line := range strings.Split(src, "\n") {
		for _, span := range docsInlineCodeSpan.FindAllStringSubmatch(line, -1) {
			m := docsRelativeMethodPath.FindStringSubmatch(strings.TrimSpace(span[1]))
			if m == nil {
				continue
			}
			out = append(out, docsRelativeRequest{
				file:   file,
				line:   i + 1,
				method: m[1],
				path:   m[2],
			})
		}
	}
	return out
}

// classifyDocsRelativeRequest assigns ownership before any route check. A new
// relative path is unclassified and must fail, never silently leave the census.
func classifyDocsRelativeRequest(method, rawPath string) docsRelativeOwnership {
	method = strings.ToUpper(method)
	path := rawPath
	if q := strings.IndexByte(path, '?'); q >= 0 {
		path = path[:q]
	}
	if h := strings.IndexByte(path, '#'); h >= 0 {
		path = path[:h]
	}
	if len(path) > 1 {
		path = strings.TrimRight(path, "/")
	}

	const (
		rosPrefix      = "/api/cost-management/v1/recommendations/openshift"
		kokuEffective  = "/api/cost-management/v1/effective_rates"
		kokuCurrency   = "/api/cost-management/v1/user_currency"
		kokuExchange   = "/api/cost-management/v1/exchange_rate"
		internalSync   = "/api/cost-management/v1/internal/tags/sync"
		internalStatus = "/api/cost-management/v1/internal/tags/status"
	)

	if method == "GET" && (path == rosPrefix || strings.HasPrefix(path, rosPrefix+"/")) {
		return docsRelativeROSRecommendation
	}
	if method == "GET" {
		switch path {
		case kokuEffective, kokuCurrency, kokuExchange:
			return docsRelativeKoku
		}
	}
	if (method == "POST" && path == internalSync) || (method == "GET" && path == internalStatus) {
		return docsRelativeInternalTags
	}
	return docsRelativeUnclassified
}

func docsRelativeOwnershipReason(ownership docsRelativeOwnership) string {
	switch ownership {
	case docsRelativeROSRecommendation:
		return "ROS recommendation route, checked against this repository's route census"
	case docsRelativeKoku:
		return "Koku cost-report route, served by koku rather than this ROS router"
	case docsRelativeInternalTags:
		return "internal service-to-service tag route, outside the public recommendation GET surface"
	default:
		return ""
	}
}

// checkDocsRelativeRequestRoutes checks only owned ROS recommendation GETs.
// Excluded paths never reach this function; unclassified paths are rejected by
// the caller before route resolution.
func checkDocsRelativeRequestRoutes(requests []docsRelativeRequest, shapes map[string]bool) []string {
	var violations []string
	for _, req := range requests {
		if classifyDocsRelativeRequest(req.method, req.path) != docsRelativeROSRecommendation {
			continue
		}
		shape, ok := documentedAPIShape(req.path)
		if !ok {
			violations = append(violations, fmt.Sprintf(
				"%s:%d  %s %s is owned by the ROS recommendation family but is not an API path shape",
				req.file, req.line, req.method, req.path))
			continue
		}
		if shapes[shape] {
			continue
		}
		violations = append(violations, fmt.Sprintf(
			"%s:%d  %s %s\n      resolves to %s, which no GET route serves (a literal segment here is matched as a path parameter)",
			req.file, req.line, req.method, req.path, shape))
	}
	return violations
}

// docsServedSpecURL matches a maintained page's full URL for the served API
// document. It anchors on the v1 prefix and the filename, so the route census
// decides whether what a page names exists.
var docsServedSpecURL = regexp.MustCompile("/api/cost-management/v1/[^\\s`\"'<>)]*openapi\\.json")

// TestDocsOperationsRelativePathsResolveToRegisteredRoutes is the #1179 B
// guard. The runbooks' copy-paste examples are schemeless backtick paths, which
// docsHTTPURL cannot see. It checks the six ROS recommendation GETs, explicitly
// classifies the Koku and internal-tag paths, and fails on any newly appearing
// relative path that has no owner.
func TestDocsOperationsRelativePathsResolveToRegisteredRoutes(t *testing.T) {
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

	var requests []docsRelativeRequest
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		path := filepath.Join(root, entry.Name())
		raw, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed docs tree inside the repo
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		display := filepath.ToSlash(filepath.Join("docs-site", "operations", entry.Name()))
		requests = append(requests, documentedRelativeRequests(display, string(raw))...)
	}

	// Count before exclusions. The absolute-URL guard's three URLs cannot mask
	// a matcher that stops seeing the runbooks' schemeless table rows.
	recognized := len(requests)
	owned := 0
	koku := 0
	internalTags := 0
	var unclassified []string
	for _, req := range requests {
		switch classifyDocsRelativeRequest(req.method, req.path) {
		case docsRelativeROSRecommendation:
			owned++
		case docsRelativeKoku:
			koku++
		case docsRelativeInternalTags:
			internalTags++
		default:
			unclassified = append(unclassified, fmt.Sprintf(
				"%s:%d  %s %s is unclassified; name its owning service or route family before the guard can ignore it",
				req.file, req.line, req.method, req.path))
		}
	}

	if recognized < 11 {
		t.Fatalf("only %d schemeless method/path example(s) recognized under %s; the relative-path matcher lost the runbook rows", recognized, root)
	}
	if owned < 6 {
		t.Fatalf("only %d ROS recommendation GET(s) recognized under %s; the six scale-test rows must be checked", owned, root)
	}
	if len(unclassified) > 0 {
		sort.Strings(unclassified)
		t.Fatalf("%d relative API path(s) have no owner:\n  %s",
			len(unclassified), strings.Join(unclassified, "\n  "))
	}
	if koku != 3 {
		t.Fatalf("classified %d Koku path(s), want exactly 3 (effective_rates, user_currency, exchange_rate)", koku)
	}
	if internalTags != 2 {
		t.Fatalf("classified %d internal-tag path(s), want exactly 2 (POST sync, GET status)", internalTags)
	}

	violations := checkDocsRelativeRequestRoutes(requests, shapes)
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d documented relative path(s) do not resolve to a registered GET route:\n  %s\n\n"+
			"Point the command at a route that exists (the app-level probes are /status, /healthz, /readyz) "+
			"or fix the path; do not add an alias route to satisfy the docs.",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("checked %d relative path(s): %d ROS recommendation GET(s), %d Koku, %d internal-tag", recognized, owned, koku, internalTags)
}

func TestDocsRelativeRequestClassification(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		want   docsRelativeOwnership
	}{
		{"container list", "GET", "/api/cost-management/v1/recommendations/openshift?limit=20", docsRelativeROSRecommendation},
		{"container list filtered", "GET", "/api/cost-management/v1/recommendations/openshift?cluster_uuid=X&namespace=Y", docsRelativeROSRecommendation},
		{"namespace list", "GET", "/api/cost-management/v1/recommendations/openshift/namespace?limit=20", docsRelativeROSRecommendation},
		{"fleet summary", "GET", "/api/cost-management/v1/recommendations/openshift/fleet-summary", docsRelativeROSRecommendation},
		{"savings summary", "GET", "/api/cost-management/v1/recommendations/openshift/savings-summary", docsRelativeROSRecommendation},
		{"container detail", "GET", "/api/cost-management/v1/recommendations/openshift/{recommendation-id}", docsRelativeROSRecommendation},
		{"effective rates", "GET", "/api/cost-management/v1/effective_rates/", docsRelativeKoku},
		{"user currency", "GET", "/api/cost-management/v1/user_currency/?org_id=<org_id>", docsRelativeKoku},
		{"exchange rate", "GET", "/api/cost-management/v1/exchange_rate/?schema=<schema>&from=<from>&to=<to>", docsRelativeKoku},
		{"tag sync", "POST", "/api/cost-management/v1/internal/tags/sync", docsRelativeInternalTags},
		{"tag status", "GET", "/api/cost-management/v1/internal/tags/status?org_id=<org_id>", docsRelativeInternalTags},
		{"new unclassified path", "GET", "/api/cost-management/v1/unknown", docsRelativeUnclassified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyDocsRelativeRequest(tt.method, tt.path)
			if got != tt.want {
				t.Fatalf("classifyDocsRelativeRequest(%s, %s) = %v, want %v", tt.method, tt.path, got, tt.want)
			}
			if tt.want == docsRelativeKoku || tt.want == docsRelativeInternalTags {
				if reason := docsRelativeOwnershipReason(got); reason == "" {
					t.Fatalf("excluded path %s %s has no named ownership rationale", tt.method, tt.path)
				}
			}
		})
	}
}

func TestDocsRelativeRequest_StatusFailsAgainstParameterizedShape(t *testing.T) {
	reqs := documentedRelativeRequests("synthetic.md",
		"| `GET /api/cost-management/v1/recommendations/openshift/status` |\n")
	if len(reqs) != 1 {
		t.Fatalf("documentedRelativeRequests returned %d request(s), want 1", len(reqs))
	}
	if got := classifyDocsRelativeRequest(reqs[0].method, reqs[0].path); got != docsRelativeROSRecommendation {
		t.Fatalf("status path classified as %v, want the ROS recommendation family", got)
	}
	shapes := map[string]bool{
		"/api/cost-management/v1/recommendations/openshift/{}": true,
	}
	violations := checkDocsRelativeRequestRoutes(reqs, shapes)
	if len(violations) != 1 {
		t.Fatalf("got %d violation(s), want 1: %v", len(violations), violations)
	}
	if !strings.Contains(violations[0], "no GET route") ||
		!strings.Contains(violations[0], "path parameter") {
		t.Fatalf("violation does not name the parameterized-route capture: %s", violations[0])
	}
}

func TestDocsRelativeRequest_InlineProseIsNotMatched(t *testing.T) {
	src := "Use GET /api/cost-management/v1/recommendations/openshift here.\n" +
		"An absolute `GET https://example.test/api/cost-management/v1/recommendations/openshift` is not relative.\n"
	if got := documentedRelativeRequests("synthetic.md", src); len(got) != 0 {
		t.Fatalf("documentedRelativeRequests matched %d non-backtick/absolute form(s): %+v", len(got), got)
	}
}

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
