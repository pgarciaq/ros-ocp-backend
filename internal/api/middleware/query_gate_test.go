package middleware

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

func gateTestApp(t *testing.T) *echo.Echo {
	t.Helper()
	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	v1.Use(QueryKeyGate())
	handler := func(c echo.Context) error { return c.String(http.StatusOK, "ok") }
	// One route with a full vocabulary, one with none, one that the table does
	// not know at all.
	v1.GET("/recommendations/openshift/test", handler)
	v1.GET("/recommendations/openshift/nothing", handler)
	e.GET("/api/cost-management/v1/ungated", handler)
	return e
}

func gateTestRule() queryvocab.Rule {
	return queryvocab.Rule{
		Params:  []string{"limit", "order_by"},
		Filters: []string{"cluster", "project"},
		GroupBy: []string{"cluster"},
		Tags:    true,
	}
}

func callGate(t *testing.T, e *echo.Echo, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestUnsupportedQueryKeys(t *testing.T) {
	rule := gateTestRule()
	cases := []struct {
		name   string
		params map[string][]string
		want   []string
	}{
		{"accepted filter", map[string][]string{"filter[cluster]": {"c1"}}, nil},
		{"filter alias", map[string][]string{"filter[cluster_uuid]": {"c1"}}, nil},
		{"project namespace alias", map[string][]string{"filter[namespace]": {"ns"}}, nil},
		{"exact prefix", map[string][]string{"filter[exact:project]": {"ns"}}, nil},
		{"exclude prefix", map[string][]string{"exclude[cluster]": {"c1"}}, nil},
		{"bare params untouched", map[string][]string{"_": {"123"}, "limit": {"10"}, "anything": {"x"}}, nil},
		{"accepted order_by", map[string][]string{"order_by[cost]": {"asc"}}, nil},
		{"accepted group_by", map[string][]string{"group_by[cluster]": {"*"}}, nil},
		{
			// Every spelling here is read by ParseKokuTagFilterParams (#1120) —
			// acceptance without a reader was the defect, so the two tables
			// must name the same four forms.
			"tag filter never rejected",
			map[string][]string{
				"filter[tag:any-key]":       {"v"},
				"filter[exact:tag:other]":   {"v"},
				"exclude[tag:third-key]":    {"v"},
				"exclude[exact:tag:fourth]": {"v"},
			},
			nil,
		},
		{
			"unknown filter",
			map[string][]string{"filter[bogus]": {"v"}},
			[]string{"filter[bogus]"},
		},
		{
			"unknown exclude",
			map[string][]string{"exclude[bogus]": {"v"}},
			[]string{"exclude[bogus]"},
		},
		{
			"unknown group_by field",
			map[string][]string{"group_by[bogus]": {"*"}},
			[]string{"group_by[bogus]"},
		},
		{
			"empty filter payload",
			map[string][]string{"filter[]": {"v"}},
			[]string{"filter[]"},
		},
		{
			"unclosed bracket",
			map[string][]string{"filter[bogus": {"v"}},
			[]string{"filter[bogus"},
		},
		{
			"several unknown keys are all reported, sorted",
			map[string][]string{"filter[zeta]": {"v"}, "filter[alpha]": {"v"}, "group_by[bogus]": {"*"}},
			[]string{"filter[alpha]", "filter[zeta]", "group_by[bogus]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := unsupportedQueryKeys(rule, tc.params)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("unsupportedQueryKeys() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnsupportedQueryKeys_OrderByNotAccepted(t *testing.T) {
	rule := queryvocab.Rule{Filters: []string{"cluster"}}
	got := unsupportedQueryKeys(rule, map[string][]string{"order_by[cost]": {"asc"}})
	want := []string{"order_by[cost]"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("unsupportedQueryKeys() = %v, want %v", got, want)
	}
}

func TestUnsupportedKeysMessage(t *testing.T) {
	rule := gateTestRule()
	msg := unsupportedKeysMessage(rule, []string{"filter[bogus]"})
	for _, want := range []string{
		`unsupported query key "filter[bogus]"`,
		"this route accepts:",
		"filter[cluster]",
		"filter[project]",
		"filter[tag:<key>]",
		"order_by[<field>]",
		"group_by[<field>]",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}

	plural := unsupportedKeysMessage(rule, []string{"filter[a]", "filter[b]"})
	if !strings.HasPrefix(plural, `unsupported query keys "filter[a]", "filter[b]"`) {
		t.Errorf("plural message = %q", plural)
	}

	empty := unsupportedKeysMessage(queryvocab.Rule{}, []string{"filter[cluster]"})
	if !strings.Contains(empty, "accepts no filter parameters") {
		t.Errorf("empty-rule message = %q", empty)
	}
}

func TestQueryKeyGate_RejectsUnknownKeyWith400(t *testing.T) {
	// Point the package table at the test route so the gate has a rule to apply.
	restore := swapVocabulary(t, map[string]queryvocab.Rule{
		"GET /api/cost-management/v1/recommendations/openshift/test": gateTestRule(),
		"GET /api/cost-management/v1/recommendations/openshift/nothing": {
			Note: "no query parameters",
		},
	})
	t.Cleanup(restore)

	e := gateTestApp(t)
	rec := callGate(t, e, "/api/cost-management/v1/recommendations/openshift/test?filter[bogus]=1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"status":"error"`) || !strings.Contains(body, `filter[bogus]`) {
		t.Fatalf("body = %s, want the ROS error shape naming the key", body)
	}

	ok := callGate(t, e, "/api/cost-management/v1/recommendations/openshift/test?filter[cluster]=c1&limit=5")
	if ok.Code != http.StatusOK {
		t.Fatalf("accepted request status = %d, want 200 (body %s)", ok.Code, ok.Body.String())
	}
}

func TestQueryKeyGate_FailsOpenWithoutVocabulary(t *testing.T) {
	restore := swapVocabulary(t, map[string]queryvocab.Rule{
		"GET /api/cost-management/v1/recommendations/openshift/test": gateTestRule(),
	})
	t.Cleanup(restore)

	e := gateTestApp(t)
	// Registered in the v1 group but absent from the table: must pass.
	rec := callGate(t, e, "/api/cost-management/v1/recommendations/openshift/nothing?filter[bogus]=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("unlisted route status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	// Not registered at all (404 path): the router's not-found chain must not be
	// gated either.
	missing := callGate(t, e, "/api/cost-management/v1/recommendations/openshift/test/extra?filter[bogus]=1")
	if missing.Code == http.StatusBadRequest {
		t.Fatalf("unmatched path answered 400; the gate must fail open (body %s)", missing.Body.String())
	}
}

// swapVocabulary replaces the package table for one test and returns a restore
// function. The gate reads queryvocab.Routes directly, so the census in
// internal/api and these unit tests cannot disagree about what a row means.
func swapVocabulary(t *testing.T, rows map[string]queryvocab.Rule) func() {
	t.Helper()
	saved := queryvocab.Routes
	queryvocab.Routes = rows
	return func() { queryvocab.Routes = saved }
}

// TestQueryKeyGateRunsAfterRbacInChain proves the ordering consequence in
// server.go: when RBAC refuses the caller, the response is 403 and the body
// names no accepted keys. The gate must not answer first, or an unauthorized
// caller could enumerate a route's vocabulary.
func TestQueryKeyGateRunsAfterRbacInChain(t *testing.T) {
	restore := swapVocabulary(t, map[string]queryvocab.Rule{
		"GET /api/cost-management/v1/recommendations/openshift/test": gateTestRule(),
	})
	t.Cleanup(restore)

	// get_user_permissions_from_rbac reads the live config singleton, which
	// other tests replace (config.ResetForTest), so mutate that rather than the
	// package-level cfg pointer.
	live := config.GetConfig()
	saved := struct{ proto, host, port string }{live.RBACProtocol, live.RBACHost, live.RBACPort}
	t.Cleanup(func() {
		live.RBACProtocol, live.RBACHost, live.RBACPort = saved.proto, saved.host, saved.port
	})

	// RBAC 403 is an authoritative denial, not an outage: (nil, nil) => 403.
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer deny.Close()
	live.RBACProtocol = "http"
	live.RBACHost = deny.Listener.Addr().(*net.TCPAddr).IP.String()
	live.RBACPort = fmt.Sprintf("%d", deny.Listener.Addr().(*net.TCPAddr).Port)

	build := func() *echo.Echo {
		e := echo.New()
		v1 := e.Group("/api/cost-management/v1")
		v1.Use(Rbac)
		v1.Use(QueryKeyGate())
		v1.GET("/recommendations/openshift/test", func(c echo.Context) error {
			return c.String(http.StatusOK, "ok")
		})
		return e
	}
	// Distinct identities keep the RBAC permission cache (keyed by identity) from
	// serving one leg the other leg's answer.
	send := func(e *echo.Echo, identity string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/test?filter[bogus]=1", nil)
		req.Header.Set("X-Rh-Identity", identity)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	denied := send(build(), "gate-order-denied-961")
	if denied.Code != http.StatusForbidden {
		t.Fatalf("denied request status = %d, want 403 (body %s)", denied.Code, denied.Body.String())
	}
	if strings.Contains(denied.Body.String(), "unsupported query key") {
		t.Fatalf("403 response leaked the accepted key set: %s", denied.Body.String())
	}

	// With RBAC granting the surface, the gate answers: 400 naming the key.
	allow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"permission":"cost-management:openshift.cluster:read"}]}`))
	}))
	defer allow.Close()
	live.RBACHost = allow.Listener.Addr().(*net.TCPAddr).IP.String()
	live.RBACPort = fmt.Sprintf("%d", allow.Listener.Addr().(*net.TCPAddr).Port)

	allowed := send(build(), "gate-order-allowed-961")
	if allowed.Code != http.StatusBadRequest {
		t.Fatalf("authorized request status = %d, want 400 (body %s)", allowed.Code, allowed.Body.String())
	}
	if !strings.Contains(allowed.Body.String(), "filter[bogus]") {
		t.Fatalf("400 body does not name the offending key: %s", allowed.Body.String())
	}
}
