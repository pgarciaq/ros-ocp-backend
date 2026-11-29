package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"

	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// gatedV1App builds the production route set behind the query-key gate, with
// Recover in place: a handler that panics on a bare test request is not what
// this census is about, but the gate's decision still has to be observable.
func gatedV1App(t *testing.T) *echo.Echo {
	t.Helper()
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	t.Setenv("ROS_VISUAL_INSIGHTS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()
	engine.InitThresholdDefaults(config.GetConfig())

	e := echo.New()
	e.Use(echomw.Recover())
	// Same two mounting points as StartAPIServer: the pre-auth v1 routes carry the
	// gate per route, the v1 group carries it as group middleware.
	RegisterPreAuthRoutes(e)
	v1 := e.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.QueryKeyGate())
	RegisterV1Routes(v1, nil)
	return e
}

// requestPath turns a registered pattern into a request path by substituting
// every path parameter.
func requestPath(pattern string) string {
	segments := strings.Split(pattern, "/")
	for i, seg := range segments {
		if strings.HasPrefix(seg, ":") {
			segments[i] = "sample"
		}
	}
	return strings.Join(segments, "/")
}

// gateRejected reports whether the response came from the gate rather than the
// handler. Handlers answer 400 for their own reasons (an invalid UUID in a path,
// a bad enum), and those must not be mistaken for a gate decision.
func gateRejected(body string) bool {
	return strings.Contains(body, "unsupported query key")
}

// TestQueryKeyGateCensus drives every vocabulary row through the real router:
// each accepted key must reach the handler, and a key no row mentions must be
// rejected with the message naming it.
//
// What this test cannot prove is that the table is complete: it asks the row
// which keys to try, so a key removed from the row is removed from the check too
// (verified by mutation — the check greened). Accept-direction completeness is
// TestRouteVocabularyMatchesHandlerSources, which reads the handlers instead.
func TestQueryKeyGateCensus(t *testing.T) {
	e := gatedV1App(t)

	send := func(method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	var failures []string
	checked := 0
	for _, key := range queryvocab.Keys() {
		method, pattern := splitRouteKey(t, key)
		rule, _ := queryvocab.Lookup(method, pattern)
		target := requestPath(pattern)

		// Accepted filters, in bracket form and through the resolver's aliases.
		accepted := append([]string{}, rule.Filters...)
		accepted = append(accepted, queryparamsAliases(rule)...)
		sort.Strings(accepted)
		for _, name := range accepted {
			checked++
			rec := send(method, target+"?filter["+name+"]=sample")
			if gateRejected(rec.Body.String()) {
				failures = append(failures, key+" rejects filter["+name+"], which its row lists: "+rec.Body.String())
			}
			exclude := send(method, target+"?exclude["+name+"]=sample")
			if gateRejected(exclude.Body.String()) {
				failures = append(failures, key+" rejects exclude["+name+"], which its row lists")
			}
		}

		for _, field := range rule.GroupBy {
			name := field
			if field == "tag:*" {
				name = "tag:any-key"
			}
			rec := send(method, target+"?group_by["+name+"]=*")
			if gateRejected(rec.Body.String()) {
				failures = append(failures, key+" rejects group_by["+name+"], which its row lists")
			}
		}

		if rule.AcceptsParam("order_by") {
			rec := send(method, target+"?order_by[cost]=asc")
			if gateRejected(rec.Body.String()) {
				failures = append(failures, key+" rejects order_by[...] although its row lists order_by")
			}
		}

		// Tag keys are exempt everywhere (ADR-0227).
		if rec := send(method, target+"?filter[tag:any-key]=sample"); gateRejected(rec.Body.String()) {
			failures = append(failures, key+" rejects a tag filter key, which must never be rejected")
		}

		// A key no row mentions must be rejected by the gate itself.
		sentinel := send(method, target+"?filter[__not_a_key__]=1")
		if !gateRejected(sentinel.Body.String()) {
			failures = append(failures, key+" accepted filter[__not_a_key__] (status "+http.StatusText(sentinel.Code)+")")
			continue
		}
		if sentinel.Code != http.StatusBadRequest {
			failures = append(failures, key+" rejected an unknown key with status "+http.StatusText(sentinel.Code)+", want 400")
		}
		if !strings.Contains(sentinel.Body.String(), "filter[__not_a_key__]") {
			failures = append(failures, key+" rejection message does not name the offending key: "+sentinel.Body.String())
		}
	}

	t.Logf("census: %d routes, %d accepted-key requests", len(queryvocab.Keys()), checked)
	sort.Strings(failures)
	if len(failures) > 0 {
		t.Fatalf("%d gate/vocabulary disagreement(s):\n  %s", len(failures), strings.Join(failures, "\n  "))
	}
}

// queryparamsAliases lists the extra spellings a rule's filters answer to, so
// the census exercises the alias path the handlers actually use.
func queryparamsAliases(rule queryvocab.Rule) []string {
	seen := map[string]bool{}
	for _, name := range rule.Filters {
		seen[name] = true
	}
	var out []string
	for _, alias := range []string{"cluster_uuid", "namespace", "node_name"} {
		if !seen[alias] && rule.AcceptsFilter(alias) {
			out = append(out, alias)
		}
	}
	return out
}

// TestQueryKeyGateRunsAfterRBAC pins the ordering in the production chain: a
// caller RBAC refuses must see 403, not a 400 that lists the keys its route
// accepts. The chain lives in server.go, so this reads that file rather than
// rebuilding the server (which would need a live RBAC endpoint).
func TestQueryKeyGateRunsAfterRBAC(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("read server.go: %v", err)
	}
	// Match the group registrations specifically: the pre-auth routes carry the
	// gate per route, before RBAC exists for them, which is the opposite ordering
	// and must not satisfy this check.
	rbacAt := strings.Index(string(src), "v1.Use(ros_middleware.Rbac)")
	gateAt := strings.Index(string(src), "v1.Use(ros_middleware.QueryKeyGate())")
	if rbacAt < 0 || gateAt < 0 {
		t.Fatalf("server.go no longer registers both middlewares (rbac=%d gate=%d); "+
			"update this test with the new wiring", rbacAt, gateAt)
	}
	if gateAt < rbacAt {
		t.Fatalf("QueryKeyGate is registered before Rbac in server.go: an unauthorized caller " +
			"would get a 400 naming the route's accepted keys instead of 403")
	}
}
