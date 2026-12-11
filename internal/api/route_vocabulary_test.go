package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// routeCensus builds the route set exactly as StartAPIServer does and returns
// the Echo instance, so callers can inspect the full pattern list (including the
// app-level probes and the pre-auth v1 routes).
func routeCensus(t *testing.T) *echo.Echo {
	t.Helper()
	return routeCensusWith(t, nil)
}

// routeCensusWith is routeCensus with environment overrides, so a caller can
// census the route set a config switch produces (#1194).
func routeCensusWith(t *testing.T, overrides map[string]string) *echo.Echo {
	t.Helper()
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	// Visual-insights routes are kill-switched; pin the switch so a developer's
	// shell environment cannot shrink the census and turn rows stale.
	t.Setenv("ROS_VISUAL_INSIGHTS_ENABLED", "true")
	for name, value := range overrides {
		t.Setenv(name, value)
	}
	config.ResetForTest()
	_ = config.GetConfig()
	engine.InitThresholdDefaults(config.GetConfig())

	e := echo.New()
	// The app-level probes and pre-auth v1 routes are registered outside the v1
	// group; include them or their rows would read as stale and a new one would
	// escape the census.
	RegisterHealthRoutes(e)
	RegisterPreAuthRoutes(e)
	v1 := e.Group("/api/cost-management/v1")
	RegisterV1Routes(v1, nil)
	return e
}

// registeredV1Routes returns the census's v1 patterns as "METHOD /path".
func registeredV1Routes(t *testing.T) map[string]bool {
	t.Helper()
	e := routeCensus(t)
	out := make(map[string]bool, len(e.Routes()))
	for _, r := range e.Routes() {
		if !strings.HasPrefix(r.Path, "/api/cost-management/v1/") {
			continue
		}
		out[r.Method+" "+r.Path] = true
	}
	return out
}

// TestRouteVocabularyCoversEveryRegisteredRoute is the completeness half of the
// #961 contract: every route the server registers must declare its vocabulary,
// or the gate would have to guess. Routes are censused from the router, so a
// new route fails this test until its row is added.
func TestRouteVocabularyCoversEveryRegisteredRoute(t *testing.T) {
	registered := registeredV1Routes(t)

	var missing []string
	for key := range registered {
		if _, ok := queryvocab.Lookup(splitRouteKey(t, key)); !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("%d registered route(s) have no query vocabulary in internal/api/queryvocab/vocab.go:\n  %s\n\n"+
			"Add a row describing what the handler accepts (an empty Rule with a Note is fine "+
			"for a route that reads no query parameters).", len(missing), strings.Join(missing, "\n  "))
	}
}

// TestRouteVocabularyHasNoStaleEntries is the other half: an entry naming a
// route the server no longer serves is a contract for nothing, and would let a
// removed route's vocabulary linger after a rename.
func TestRouteVocabularyHasNoStaleEntries(t *testing.T) {
	registered := registeredV1Routes(t)

	var stale []string
	for _, key := range queryvocab.Keys() {
		if !registered[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Fatalf("%d query vocabulary entr(ies) name routes the server does not register "+
			"(renamed or removed?):\n  %s", len(stale), strings.Join(stale, "\n  "))
	}
}

// TestRouteVocabularyRowsAreWellFormed rejects rows that would silently accept
// nothing: an empty Rule is allowed only when it says why.
func TestRouteVocabularyRowsAreWellFormed(t *testing.T) {
	for _, key := range queryvocab.Keys() {
		rule, _ := queryvocab.Lookup(splitRouteKey(t, key))
		empty := len(rule.Params) == 0 && len(rule.Filters) == 0 &&
			len(rule.GroupBy) == 0 && !rule.Tags
		if empty && strings.TrimSpace(rule.Note) == "" {
			t.Errorf("%s: empty Rule needs a Note explaining why the route has no vocabulary", key)
		}
	}
}

// TestRouteVocabularyFilterAliases proves the table and the resolver agree on
// aliases: filter[cluster_uuid] must be accepted wherever filter[cluster] is,
// or the gate would reject a spelling the API has always answered.
func TestRouteVocabularyFilterAliases(t *testing.T) {
	rule := queryvocab.Rule{Filters: []string{"cluster", "project", "node"}}
	for _, key := range []string{"cluster", "cluster_uuid", "project", "namespace", "node", "node_name"} {
		if !rule.AcceptsFilter(key) {
			t.Errorf("AcceptsFilter(%q) = false, want true (alias of a listed filter)", key)
		}
	}
	for _, key := range []string{"container", "bogus"} {
		if rule.AcceptsFilter(key) {
			t.Errorf("AcceptsFilter(%q) = true, want false", key)
		}
	}
}

// TestOpenAPISpecOnlyAdvertisesAcceptedParameters is the public half of the
// #961 contract. The vocabulary says what the gate will accept; openapi.json
// says what clients may send. A spec parameter the vocabulary refuses is a
// client trap: today the server ignores it, and once the gate lands it would
// answer 400 to a request the published API invites.
//
// The spec is not required to document every route (it omits several), and it
// documents some routes outside the gated set (for example
// /recommendations/openshift/notification-codes), so this test checks the
// implication spec => vocabulary, not equality. Path parameter names differ
// between the spec and the router ({node-id} vs :id), so paths are compared by
// shape, not by name.
func TestOpenAPISpecOnlyAdvertisesAcceptedParameters(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi.json"))
	if err != nil {
		t.Fatalf("read openapi.json: %v", err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name string `json:"name"`
				In   string `json:"in"`
				Ref  string `json:"$ref"`
			} `json:"parameters"`
		} `json:"paths"`
		Components struct {
			Parameters map[string]struct {
				Name string `json:"name"`
				In   string `json:"in"`
			} `json:"parameters"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse openapi.json: %v", err)
	}
	// The twelve cluster list surfaces share their three cluster parameters
	// through components.parameters (#970), so a documented parameter may be a
	// $ref. Resolving it here keeps the gate honest: a shared entry the
	// vocabulary refuses still fails, and an unresolvable ref is a spec bug.
	resolveParam := func(p struct {
		Name string `json:"name"`
		In   string `json:"in"`
		Ref  string `json:"$ref"`
	}) (string, string, bool) {
		if p.Ref == "" {
			return p.Name, p.In, true
		}
		const prefix = "#/components/parameters/"
		if !strings.HasPrefix(p.Ref, prefix) {
			return p.Ref, "", false
		}
		shared, ok := spec.Components.Parameters[strings.TrimPrefix(p.Ref, prefix)]
		if !ok {
			return p.Ref, "", false
		}
		return shared.Name, shared.In, true
	}

	checked, outside := 0, 0
	var violations []string
	for specPath, item := range spec.Paths {
		for method, op := range item {
			switch method {
			case "get", "put", "post", "delete":
			default:
				continue
			}
			rule, ok := vocabRuleByShape(methodUpper(method), specPath)
			if !ok {
				outside++
				continue
			}
			checked++
			for _, p := range op.Parameters {
				name, in, resolved := resolveParam(p)
				if !resolved {
					violations = append(violations, fmt.Sprintf(
						"%s %s advertises an unresolvable $ref %q", methodUpper(method), specPath, name))
					continue
				}
				if in != "" && in != "query" {
					continue
				}
				if reason, accepted := ruleAccepts(rule, name); !accepted {
					violations = append(violations, fmt.Sprintf(
						"%s %s advertises %q, which the vocabulary refuses (%s)",
						methodUpper(method), specPath, name, reason))
				}
			}
		}
	}

	// With the shape-normalized join every documented operation resolves, so
	// `outside` is informational; a collapsed join shows up as `checked`
	// falling to zero.
	if checked < 100 {
		t.Fatalf("the spec/vocabulary join matched only %d documented operations (outside=%d); "+
			"path shapes or the v1 prefix changed", checked, outside)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("openapi.json advertises parameters the route vocabulary does not accept (%d):\n  %s\n\n"+
			"Either the handler reads the parameter (add it to its queryvocab.Rule) or the "+
			"spec should stop advertising it (the gate would reject it in phase 18).",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("checked %d documented operations against the vocabulary; %d documented operations are outside the gate",
		checked, outside)
}

// ruleAccepts classifies one documented query parameter against a Rule.
func ruleAccepts(rule queryvocab.Rule, name string) (string, bool) {
	switch {
	case name == "tag" || strings.HasPrefix(name, "filter[tag:") || strings.HasPrefix(name, "exclude[tag:"):
		if rule.Tags {
			return "", true
		}
		return "route does not accept tag parameters", false

	case strings.HasPrefix(name, "group_by["):
		field := strings.TrimSuffix(strings.TrimPrefix(name, "group_by["), "]")
		if rule.AcceptsGroupBy(field) {
			return "", true
		}
		return "group_by field is not accepted", false

	case name == "group_by":
		if len(rule.GroupBy) > 0 {
			return "", true
		}
		return "route has no group_by", false

	case strings.HasPrefix(name, "filter[exact:"):
		key := strings.TrimSuffix(strings.TrimPrefix(name, "filter[exact:"), "]")
		if rule.AcceptsFilter(key) {
			return "", true
		}
		return "filter key is not read by the handler", false

	case strings.HasPrefix(name, "filter["):
		key := strings.TrimSuffix(strings.TrimPrefix(name, "filter["), "]")
		if rule.AcceptsFilter(key) {
			return "", true
		}
		return "filter key is not read by the handler", false

	case strings.HasPrefix(name, "exclude["):
		key := strings.TrimSuffix(strings.TrimPrefix(name, "exclude["), "]")
		if rule.AcceptsFilter(key) {
			return "", true
		}
		return "filter key is not read by the handler", false
	}

	// A flat parameter and a flat filter key are the same request: the filter
	// resolvers read ?cluster= for filter[cluster].
	if rule.AcceptsParam(name) || rule.AcceptsFilter(name) {
		return "", true
	}
	return "parameter is not read by the handler", false
}

// routeShape replaces path parameter names with {} so spec and router paths
// compare structurally: the spec writes {recommendation-id} and {node-id} where
// the router writes :recommendation-id and :id.
func routeShape(path string) string {
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		if strings.HasPrefix(seg, ":") || (strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")) {
			segments[i] = "{}"
		}
	}
	return strings.Join(segments, "/")
}

// vocabRuleByShape resolves a documented operation to its queryvocab.Rule.
//
// queryvocab.Lookup is an exact key match and the table writes router patterns
// (`/nodes/:node`) while openapi.json writes its own names (`/nodes/{node}`), so
// a Lookup on the raw spec path silently misses every parameterized route. The
// index below normalizes both sides first; without it the detail routes were
// never checked, which is how four flat filter spellings survived the first pass
// of #1136.
func vocabRuleByShape(method, specPath string) (queryvocab.Rule, bool) {
	vocabByShapeOnce.Do(func() {
		vocabByShape = make(map[string]queryvocab.Rule, len(queryvocab.Routes))
		for key, rule := range queryvocab.Routes {
			keyMethod, keyPath, ok := strings.Cut(key, " ")
			if !ok {
				continue
			}
			vocabByShape[keyMethod+" "+routeShape(keyPath)] = rule
		}
	})
	rule, ok := vocabByShape[methodUpper(method)+" "+routeShape("/api/cost-management/v1"+specPath)]
	return rule, ok
}

var (
	vocabByShapeOnce sync.Once
	vocabByShape     map[string]queryvocab.Rule
)

func methodUpper(method string) string { return strings.ToUpper(method) }

func splitRouteKey(t *testing.T, key string) (method, path string) {
	t.Helper()
	method, path, ok := strings.Cut(key, " ")
	if !ok || method == "" || path == "" {
		t.Fatalf("malformed route key %q", key)
	}
	return method, path
}

// TestRouteVocabularyDeclaresGrain is the §5 half of the #1162 contract: every
// route the server registers must declare the RBAC grain its data is bounded
// by, so a new surface's grain is a reviewed decision instead of whatever
// helper it happened to call. This is the one gate that would have failed before
// #1162 — the surfaces that issue fixed were wrong not because a helper was
// buggy in isolation but because nobody had written down which grant was
// supposed to narrow them.
//
// Honest limit, repeated here because a reader will look for it: this checks the
// declaration, not the behavior. Nothing generically proves that a route
// declaring GrainNamespace actually applies the namespace predicate — the
// behavioral coverage is the per-surface probes (#1162's section 4 tests, #1188
// for the VM family).
func TestRouteVocabularyDeclaresGrain(t *testing.T) {
	registered := registeredV1Routes(t)

	var undeclared []string
	for key := range registered {
		method, path := splitRouteKey(t, key)
		rule, ok := queryvocab.Lookup(method, path)
		if !ok {
			// Covered (and reported) by TestRouteVocabularyCoversEveryRegisteredRoute.
			continue
		}
		if rule.Grain == "" {
			undeclared = append(undeclared, key)
			continue
		}
		if !rule.Grain.Known() {
			t.Errorf("%s: unknown grain %q (want one of org, cluster, namespace, node, none)", key, rule.Grain)
		}
	}
	sort.Strings(undeclared)
	if len(undeclared) > 0 {
		t.Fatalf("%d registered route(s) declare no RBAC grain in internal/api/queryvocab/vocab.go:\n  %s\n\n"+
			"Add Grain to the row: GrainNone for a route serving no org data (spec, health, "+
			"static reference), GrainOrg for org-scoped configuration no OpenShift grant "+
			"narrows, or the grant dimension the served rows carry.",
			len(undeclared), strings.Join(undeclared, "\n  "))
	}
}

// TestGrainVocabularyIsClosed pins the declared vocabulary. A sixth grain would
// silently exempt a surface from the review the five existing values describe.
func TestGrainVocabularyIsClosed(t *testing.T) {
	for _, g := range []queryvocab.Grain{
		queryvocab.GrainOrg,
		queryvocab.GrainCluster,
		queryvocab.GrainNamespace,
		queryvocab.GrainNode,
		queryvocab.GrainNone,
	} {
		if !g.Known() {
			t.Errorf("declared constant %q does not report Known()", g)
		}
	}
	if queryvocab.Grain("workload").Known() {
		t.Error("an undeclared grain reports Known(); the vocabulary is not closed")
	}
}
