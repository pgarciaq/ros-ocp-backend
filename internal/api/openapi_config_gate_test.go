package api

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// Four documented paths had a registration that two config switches can remove
// while their plugin stayed enabled, and three more are registered by
// RegisterV1Routes behind ROS_VISUAL_INSIGHTS_ENABLED. In every case the served
// document kept listing the path and the request got Echo's default 404, so the
// spec's own promise — a path in the served copy is a path you can call — was
// false in a state an operator can select (#1194).
//
// The guards below keep the three declarations honest: the registration source,
// the spec's x-requires-config, and the configGatedRoutes table. The source scan
// reads the registration functions themselves (RegisterV1Routes and each
// plugin's RegisterRoutes) and does not follow calls into helper functions, so a
// gated registration moved into a helper would leave the census — which is why
// the runtime tests below drive the real router rather than trusting the scan.

// configTokenByAccessor maps the config accessor a registration guard calls to
// the x-requires-config token the spec and the serve filter use. An accessor
// missing here fails TestConfigGatedRoutesMatchTheirRegistration, so a new
// switch cannot be added to a registration without a token.
var configTokenByAccessor = map[string]string{
	"VisualInsightsEnabled":    "visual-insights",
	"HourlyNodeDigestsEnabled": "hourly-node-digests",
	"HourlyVMDigestsEnabled":   "hourly-vm-digests",
}

// TestConfigGatedRoutesMatchTheirRegistration derives every config-gated route
// registration from the source and requires it to agree with the spec and with
// configGatedRoutes. A fifth gated registration, or a switch renamed on one side
// only, fails here naming the file, the path and the flag.
func TestConfigGatedRoutesMatchTheirRegistration(t *testing.T) {
	fromSource := configGatedRegistrationsFromSource(t)

	fromTable := map[string][]string{}
	for _, gated := range configGatedRoutes {
		fromTable[gated.method+" "+normalizeRoutePattern(gated.pattern)] = gated.configs
	}
	fromSpec := configGatedOperationsFromSpec(t)

	require.Equal(t, sortedKeysOf(fromSource), sortedKeysOf(fromTable),
		"the gated registrations in the source and the configGatedRoutes table name different routes")
	require.Equal(t, sortedKeysOf(fromSource), sortedKeysOf(fromSpec),
		"the gated registrations in the source and the spec's x-requires-config name different routes")

	for _, key := range sortedKeysOf(fromSource) {
		require.ElementsMatch(t, fromSource[key], fromTable[key],
			"%s: the registration reads switches %v, the configGatedRoutes table declares %v",
			key, fromSource[key], fromTable[key])
		require.ElementsMatch(t, fromSource[key], fromSpec[key],
			"%s: the registration reads switches %v, the spec's x-requires-config declares %v",
			key, fromSource[key], fromSpec[key])
	}
}

// TestConfigGatedTokensAreDeclared ties the token vocabulary to the runtime: a
// token in the spec with no configRequirements entry would be withheld in every
// state, which is the safe direction but silently hides a path.
func TestConfigGatedTokensAreDeclared(t *testing.T) {
	used := map[string]bool{}
	for _, gated := range configGatedRoutes {
		for _, token := range gated.configs {
			used[token] = true
			requirement, ok := configRequirements[token]
			require.True(t, ok, "token %q has no configRequirements entry", token)
			require.NotEmpty(t, requirement.envVar, "token %q names no environment variable", token)
			require.NotNil(t, requirement.enabled, "token %q has no predicate", token)
		}
	}
	for _, tokens := range configGatedOperationsFromSpec(t) {
		for _, token := range tokens {
			require.True(t, configTokenDeclared(token),
				"the spec uses x-requires-config token %q with no configRequirements entry", token)
		}
	}
	require.NotEmpty(t, used, "no gated route is declared")
}

func configTokenDeclared(token string) bool {
	_, ok := configRequirements[token]
	return ok
}

// TestServeFilterOmitsConfigGatedPaths walks the real spec through the serve
// filter for each switch in turn and requires the omitted set to be exactly the
// paths that depend on it.
func TestServeFilterOmitsConfigGatedPaths(t *testing.T) {
	spec := loadSpecDocument(t)
	allPaths := specPathKeys(t, spec)

	cases := []struct {
		envVar   string
		requires string
		expected []string
	}{
		{
			envVar:   "ROS_VISUAL_INSIGHTS_ENABLED",
			requires: "visual-insights",
			expected: []string{
				"/recommendations/openshift/containers/{recommendation-id}/oom-timeline",
				"/recommendations/openshift/fleet-heatmap",
				"/recommendations/openshift/node/{node-id}/hourly-utilization",
				"/recommendations/openshift/quota/{quota-id}/trend",
				"/recommendations/openshift/snapshots/age-distribution",
				"/recommendations/openshift/snapshots/cost-by-type",
				"/recommendations/openshift/vm/hourly-activity",
			},
		},
		{
			envVar:   "ROS_HOURLY_NODE_DIGESTS_ENABLED",
			requires: "hourly-node-digests",
			expected: []string{"/recommendations/openshift/node/{node-id}/hourly-utilization"},
		},
		{
			envVar:   "ROS_HOURLY_VM_DIGESTS_ENABLED",
			requires: "hourly-vm-digests",
			expected: []string{"/recommendations/openshift/vm/hourly-activity"},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.envVar, func(t *testing.T) {
			t.Setenv("ROS_ENABLED_PLUGINS", "")
			t.Setenv("ROS_DISABLED_PLUGINS", "")
			t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
			t.Setenv("ROS_VISUAL_INSIGHTS_ENABLED", "true")
			t.Setenv("ROS_HOURLY_NODE_DIGESTS_ENABLED", "true")
			t.Setenv("ROS_HOURLY_VM_DIGESTS_ENABLED", "true")
			t.Setenv(testCase.envVar, "false")
			config.ResetForTest()
			_ = config.GetConfig()

			served := filterSpecByPlugins(spec)
			servedPaths := specPathKeys(t, served)

			var omitted []string
			for path := range allPaths {
				if !servedPaths[path] {
					omitted = append(omitted, path)
				}
			}
			sort.Strings(omitted)

			require.Equal(t, testCase.expected, omitted,
				"with %s=false the served copy must omit exactly the paths that need the %q switch, "+
					"and omit nothing else — a path left in is one a client will call and get a 404 from",
				testCase.envVar, testCase.requires)
		})
	}
}

// TestConfigGatedRoutesAnswerDocumented404 pins the second half: with the
// plugin enabled and a switch off, the request answers the not_found body and
// names the switch, instead of Echo's default page. Each switch is turned off
// alone, so the test also pins that no route is gated on a switch it does not
// need — over-gating would hide a path that works.
func TestConfigGatedRoutesAnswerDocumented404(t *testing.T) {
	states := []struct{ token, envVar string }{
		{"visual-insights", "ROS_VISUAL_INSIGHTS_ENABLED"},
		{"hourly-node-digests", "ROS_HOURLY_NODE_DIGESTS_ENABLED"},
		{"hourly-vm-digests", "ROS_HOURLY_VM_DIGESTS_ENABLED"},
	}

	for _, state := range states {
		state := state
		t.Run(state.envVar, func(t *testing.T) {
			e := routeCensusWith(t, map[string]string{state.envVar: "false"})
			for _, gated := range configGatedRoutes {
				gated := gated
				t.Run(gated.pattern, func(t *testing.T) {
					recorder := serveGatedRoute(e, gated)

					if !containsString(gated.configs, state.token) {
						require.NotContains(t, recorder.Body.String(), "feature disabled",
							"%s %s must keep working: it does not need %s",
							gated.method, gated.pattern, state.envVar)
						return
					}

					require.Equal(t, http.StatusNotFound, recorder.Code,
						"%s %s must answer 404 while %s is off",
						gated.method, gated.pattern, state.envVar)

					var body map[string]interface{}
					require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
					require.Equal(t, "not_found", body["status"],
						"%s %s answered %s, not the documented not_found body",
						gated.method, gated.pattern, recorder.Body.String())

					message, _ := body["message"].(string)
					for _, token := range gated.configs {
						require.Contains(t, message, configRequirements[token].envVar,
							"%s %s must name %s in its message so the operator can act on it",
							gated.method, gated.pattern, configRequirements[token].envVar)
					}
				})
			}
		})
	}
}

func serveGatedRoute(e *echo.Echo, gated configGatedRoute) *httptest.ResponseRecorder {
	requestPath := "/api/cost-management/v1" + concreteRoutePath(gated.pattern)
	request := httptest.NewRequest(gated.method, requestPath, nil)
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)
	return recorder
}

// TestConfigGated404DescriptionsNameTheirSwitches closes the document side: the
// 404 an operator reads in the spec must name the same environment variables the
// runtime message names, or the two surfaces disagree about how to turn the path
// on (#1194).
func TestConfigGated404DescriptionsNameTheirSwitches(t *testing.T) {
	descriptions := configGated404DescriptionsFromSpec(t)

	for _, gated := range configGatedRoutes {
		t.Run(gated.pattern, func(t *testing.T) {
			key := gated.method + " " + normalizeRoutePattern(gated.pattern)
			description, ok := descriptions[key]
			require.True(t, ok, "%s documents no 404 description", key)
			for _, token := range gated.configs {
				require.Contains(t, description, configRequirements[token].envVar,
					"%s: the documented 404 must name %s, the variable its message names",
					key, configRequirements[token].envVar)
			}
		})
	}
}

// configGated404DescriptionsFromSpec returns the 404 description of every
// operation that carries x-requires-config.
func configGated404DescriptionsFromSpec(t *testing.T) map[string]string {
	t.Helper()
	spec := loadSpecDocument(t)
	paths, ok := spec["paths"].(map[string]interface{})
	require.True(t, ok, "spec has no paths object")

	out := map[string]string{}
	for path, rawItem := range paths {
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			continue
		}
		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]interface{})
			if !ok {
				continue
			}
			if _, present := operation["x-requires-config"]; !present {
				continue
			}
			responses, ok := operation["responses"].(map[string]interface{})
			require.True(t, ok, "%s %s has no responses", method, path)
			notFound, ok := responses["404"].(map[string]interface{})
			require.True(t, ok, "%s %s has no 404 — a gated path must document the body it answers", method, path)
			description, ok := notFound["description"].(string)
			require.True(t, ok, "%s %s has a 404 without a description", method, path)
			out[strings.ToUpper(method)+" "+normalizeRoutePattern(path)] = description
		}
	}
	return out
}

// TestDisabledPlugin404StillWins guards the ordering: when the plugin itself is
// disabled, the plugin guard answers (and names the plugin), not the config gate.
func TestDisabledPlugin404StillWins(t *testing.T) {
	e := routeCensusWith(t, map[string]string{
		"ROS_VISUAL_INSIGHTS_ENABLED":     "false",
		"ROS_HOURLY_NODE_DIGESTS_ENABLED": "false",
		"ROS_DISABLED_PLUGINS":            "node",
	})

	request := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/node/n1/hourly-utilization", nil)
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusNotFound, recorder.Code)
	require.Contains(t, recorder.Body.String(), "plugin 'node' is not enabled",
		"a disabled plugin must still answer with the plugin message")
}

// configGatedRegistrationsFromSource reads the route registrations whose
// enclosing conditions name a config switch, from RegisterV1Routes and every
// plugin RegisterRoutes.
func configGatedRegistrationsFromSource(t *testing.T) map[string][]string {
	t.Helper()

	root := repoRoot(t)
	files := []string{filepath.Join(root, "internal", "api", "router.go")}
	pluginFiles, err := filepath.Glob(filepath.Join(root, "internal", "plugins", "*", "plugin.go"))
	require.NoError(t, err)
	files = append(files, pluginFiles...)
	require.GreaterOrEqual(t, len(files), 4, "expected router.go plus the plugin files")

	out := map[string][]string{}
	fileSet := token.NewFileSet()
	for _, name := range files {
		file, parseErr := parser.ParseFile(fileSet, name, nil, 0)
		require.NoError(t, parseErr, "parse %s", name)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			if fn.Name.Name != "RegisterRoutes" && fn.Name.Name != "RegisterV1Routes" {
				continue
			}
			collectGatedRegistrations(t, fn.Body.List, nil, map[string][]string{}, out)
		}
	}
	require.NotEmpty(t, out, "no config-gated registration found; the scan lost its subjects")
	return out
}

func collectGatedRegistrations(
	t *testing.T,
	stmts []ast.Stmt,
	inherited []string,
	locals map[string][]string,
	out map[string][]string,
) {
	t.Helper()

	scope := make(map[string][]string, len(locals))
	for name, tokens := range locals {
		scope[name] = tokens
	}

	for _, stmt := range stmts {
		switch node := stmt.(type) {
		case *ast.AssignStmt:
			if len(node.Lhs) != 1 || len(node.Rhs) != 1 {
				continue
			}
			if id, ok := node.Lhs[0].(*ast.Ident); ok {
				tokens, unknown := tokensInCondition(node.Rhs[0], scope)
				require.Empty(t, unknown,
					"config accessor %v guards a route registration but has no "+
						"configTokenByAccessor entry — declare its x-requires-config token", unknown)
				if len(tokens) > 0 {
					scope[id.Name] = tokens
				}
			}
		case *ast.IfStmt:
			tokens, unknown := tokensInCondition(node.Cond, scope)
			require.Empty(t, unknown,
				"config accessor %v guards a route registration but has no "+
					"configTokenByAccessor entry — declare its x-requires-config token", unknown)
			combined := unionTokens(inherited, tokens)
			collectGatedRegistrations(t, node.Body.List, combined, scope, out)
			if node.Else != nil {
				collectGatedRegistrations(t, []ast.Stmt{node.Else}, inherited, scope, out)
			}
		case *ast.BlockStmt:
			collectGatedRegistrations(t, node.List, inherited, scope, out)
		case *ast.ForStmt:
			collectGatedRegistrations(t, node.Body.List, inherited, scope, out)
		case *ast.RangeStmt:
			collectGatedRegistrations(t, node.Body.List, inherited, scope, out)
		case *ast.ExprStmt:
			call, ok := node.X.(*ast.CallExpr)
			if !ok {
				continue
			}
			method, pattern, ok := routeRegistration(call)
			if !ok || len(inherited) == 0 {
				continue
			}
			out[method+" "+normalizeRoutePattern(pattern)] = append([]string(nil), inherited...)
		}
	}
}

// routeRegistration recognizes g.GET("/path", handler) and its siblings.
func routeRegistration(call *ast.CallExpr) (method, pattern string, ok bool) {
	selector, isSelector := call.Fun.(*ast.SelectorExpr)
	if !isSelector || len(call.Args) < 2 {
		return "", "", false
	}
	switch selector.Sel.Name {
	case "GET", "PUT", "POST", "DELETE":
		method = selector.Sel.Name
	default:
		return "", "", false
	}
	literal, isLiteral := call.Args[0].(*ast.BasicLit)
	if !isLiteral || literal.Kind != token.STRING {
		return "", "", false
	}
	pattern, err := strconv.Unquote(literal.Value)
	if err != nil {
		return "", "", false
	}
	return method, pattern, true
}

// tokensInCondition returns the x-requires-config tokens an expression reads,
// resolving local variables assigned from a condition, and the config accessors
// it could not map.
func tokensInCondition(node ast.Node, locals map[string][]string) ([]string, []string) {
	set := map[string]bool{}
	unknown := map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			selector, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := selector.X.(*ast.Ident)
			if !ok || ident.Name != "config" {
				return true
			}
			token, known := configTokenByAccessor[selector.Sel.Name]
			if !known {
				unknown[selector.Sel.Name] = true
				return true
			}
			set[token] = true
		case *ast.Ident:
			for _, token := range locals[x.Name] {
				set[token] = true
			}
		}
		return true
	})
	return sortedKeysOf(set), sortedKeysOf(unknown)
}

func unionTokens(left, right []string) []string {
	set := map[string]bool{}
	for _, token := range left {
		set[token] = true
	}
	for _, token := range right {
		set[token] = true
	}
	return sortedKeysOf(set)
}

// configGatedOperationsFromSpec reads x-requires-config off the real document.
func configGatedOperationsFromSpec(t *testing.T) map[string][]string {
	t.Helper()
	spec := loadSpecDocument(t)
	paths, ok := spec["paths"].(map[string]interface{})
	require.True(t, ok, "spec has no paths object")

	out := map[string][]string{}
	for path, rawItem := range paths {
		item, ok := rawItem.(map[string]interface{})
		if !ok {
			continue
		}
		for method, rawOperation := range item {
			operation, ok := rawOperation.(map[string]interface{})
			if !ok {
				continue
			}
			raw, present := operation["x-requires-config"]
			if !present {
				continue
			}
			tokens, valid := configRequirementsFromSpec(raw)
			require.True(t, valid, "%s %s: x-requires-config is not an array of strings", method, path)
			require.NotEmpty(t, tokens, "%s %s: x-requires-config is empty", method, path)
			out[strings.ToUpper(method)+" "+normalizeRoutePattern(path)] = tokens
		}
	}
	return out
}

func loadSpecDocument(t *testing.T) map[string]interface{} {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "openapi.json"))
	require.NoError(t, err)
	var spec map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &spec))
	return spec
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)
	return filepath.Join(filepath.Dir(thisFile), "..", "..")
}

func specPathKeys(t *testing.T, spec map[string]interface{}) map[string]bool {
	t.Helper()
	paths, ok := spec["paths"].(map[string]interface{})
	require.True(t, ok, "spec has no paths object")
	out := make(map[string]bool, len(paths))
	for path := range paths {
		out[path] = true
	}
	return out
}

// normalizeRoutePattern renders Echo's ":param" and OpenAPI's "{param}" as one
// placeholder so the two declarations can be compared by route identity and not
// by parameter spelling. They do disagree today: the spec names the node path
// parameter {node-id} while the route spells it :id. That difference is
// client-visible and belongs to the spelling work, not here, so this guard
// compares structure and leaves the name alone.
func normalizeRoutePattern(pattern string) string {
	segments := strings.Split(pattern, "/")
	for i, segment := range segments {
		if strings.HasPrefix(segment, ":") ||
			(strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")) {
			segments[i] = "{param}"
		}
	}
	return strings.Join(segments, "/")
}

// concreteRoutePath turns a pattern into a request path with placeholder values.
func concreteRoutePath(pattern string) string {
	segments := strings.Split(pattern, "/")
	for i, segment := range segments {
		if strings.HasPrefix(segment, ":") {
			segments[i] = "placeholder"
		}
	}
	return strings.Join(segments, "/")
}

func sortedKeysOf[V any](input map[string]V) []string {
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
