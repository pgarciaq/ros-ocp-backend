package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// handlerReads is what a handler chain reads from the request.
type handlerReads struct {
	filters    map[string]bool
	groupBy    map[string]bool
	needsOrder bool
}

// routeSource maps a registered route shape to every handler registered for it,
// and every function in the packages under audit to its body.
//
// A shape may have more than one handler: a plugin registers a default-mode
// branch and, behind a flag, a compatibility branch for the same path
//
//	native := !plugin.EnabledFor(plugin.KruizePluginName)
//	if native { ...; return }
//	g.GET("...", rosapi.GetNamespaceRecommendationSet) // Kruize mode
//
// Which branch serves depends on configuration, and the gate that rejects
// unknown query keys applies to both, so a route's accepted keys are the union
// of what any branch reads. Keeping only one registration (whichever direction
// it resolved) made the accept-direction assertion vacuous on every such shape:
// the Kruize detail handlers read no filters at all, so *every* key looked
// accepted (#1193).
type routeSource struct {
	routes map[string][]string
	funcs  map[string]*ast.FuncDecl
}

// helperFilterReads are package functions that read a fixed key the call site
// never spells out. Keeping them here means the source census follows a call
// into a helper instead of losing the key.
//
// Known blind spot: the walk only parses functions defined in internal/api and
// the plugin packages. A handler that reads a key through a helper in another
// package (internal/engine, internal/services) is invisible here unless the
// helper is named below — add it when introducing one, or the row can be
// under-declared without this test noticing.
var helperFilterReads = map[string][]string{
	"TermFilterValues":                {"term"},
	"IncludeTermFilterValues":         {"term"},
	"TermExcludeFilterValues":         {"term"},
	"NormalizeTermFilterValues":       {"term"},
	"NormalizeTermFilters":            {"term"},
	"RecommendationCategoryFilter":    {"category"},
	"ClassificationFilterValues":      {"classification"},
	"CollectEngineFilterValues":       {"engine"},
	"HasExplicitTermAndEngineFilters": {"term", "engine"},
	// Tags are read as a family: model.ParseKokuTagFilterParams takes
	// filter[tag:<key>] and model.ParseTagFilters takes the legacy tag=<key>:<v>.
	"parseTagFiltersFromRequest": {"tag:*"},

	// Deliberately absent: ParseOrderBy and ResolveVariationOrderByKey. They do
	// read filter[term]/filter[engine], but only to resolve a variation order
	// key (`..._short_cost`) — they do not filter the served set. Counting them
	// as filter reads would green a route that documents "Filter by
	// recommendation term" and narrows nothing (#1199).
}

var helperGroupByReads = map[string][]string{
	"GroupByIdleState": {"idle_state"},
	"GroupByTagKey":    {"tag:*"},
}

var orderByReaders = map[string]bool{
	"ParseOrderBy":               true,
	"ParseOrderByAPIKey":         true,
	"flatOrderByAPIKey":          true,
	"bracketOrderByAPIKey":       true,
	"ResolveVariationOrderByKey": true,
}

// filterReadCall maps a call to the argument index that names the filter key.
var filterReadCall = map[string]int{
	"FirstFilter":            1,
	"IncludeValues":          1,
	"ExcludeValues":          1,
	"ExactValues":            1,
	"AllFilterValues":        1,
	"applyParamFilter":       2,
	"applyNativeParamFilter": 2,
}

// buildRouteSource parses the non-test sources of internal/api and the plugin
// packages, which is where every v1 route is registered (in production and in
// the census test alike).
func buildRouteSource(t *testing.T) *routeSource {
	t.Helper()
	fset := token.NewFileSet()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob api sources: %v", err)
	}
	pluginPaths, err := filepath.Glob("../plugins/*/*.go")
	if err != nil {
		t.Fatalf("glob plugin sources: %v", err)
	}

	src := &routeSource{routes: map[string][]string{}, funcs: map[string]*ast.FuncDecl{}}
	for _, path := range append(paths, pluginPaths...) {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			src.funcs[fn.Name.Name] = fn
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			switch sel.Sel.Name {
			case "GET", "PUT", "DELETE", "PATCH":
			default:
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			path, unquoteErr := strconv.Unquote(lit.Value)
			if unquoteErr != nil {
				return true
			}
			// Group routes are registered relative to /api/cost-management/v1;
			// StartAPIServer registers a few v1 routes on the app itself, with the
			// full path.
			switch {
			case strings.HasPrefix(path, "/recommendations"), strings.HasPrefix(path, "/openshift"):
				path = "/api/cost-management/v1" + path
			case strings.HasPrefix(path, "/api/cost-management/v1"):
			default:
				return true
			}
			handler := calleeName(call.Args[1])
			if handler == "" {
				return true
			}
			// Every registration is kept: see routeSource.routes.
			key := sel.Sel.Name + " " + path
			src.routes[key] = append(src.routes[key], handler)
			return true
		})
	}

	// RegisterThresholdSettingsRoutes mounts these from a loop variable, so the
	// path is not a literal. Each resolves to the factory below, whose closure
	// reads no query parameters; the row says so and this test keeps it honest.
	for _, rec := range []string{"container", "namespace", "node", "gpu", "pvc"} {
		base := "/api/cost-management/v1/recommendations/openshift/settings/" + rec
		src.routes["GET "+base] = []string{"makeGetThresholdSettings"}
		src.routes["PUT "+base] = []string{"makePutThresholdSettings"}
		src.routes["DELETE "+base] = []string{"makeDeleteThresholdSettings"}
	}
	return src
}

// calleeName returns the last identifier of a call argument that names a
// function: `Handler`, `pkg.Handler`, or `makeHandler(x)`.
func calleeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.CallExpr:
		return calleeName(e.Fun)
	}
	return ""
}

// readsAll resolves every handler registered for one route shape, transitively
// over the functions the audited packages define. Indirect reads (a helper
// taking the key as a parameter, a reader wrapped in another function) are
// exactly what a table generated from call-site literals misses, so the walk
// has to follow calls. A key is read by the route if any branch reads it,
// because whichever branch is active sees the same gate (#1193).
func (s *routeSource) readsAll(handlers []string) handlerReads {
	out := handlerReads{filters: map[string]bool{}, groupBy: map[string]bool{}}
	seen := map[string]bool{}
	for _, handler := range handlers {
		s.collect(handler, out.filters, out.groupBy, &out.needsOrder, seen)
	}
	return out
}

func (s *routeSource) collect(name string, filters, groupBy map[string]bool, needsOrder *bool, seen map[string]bool) {
	if seen[name] {
		return
	}
	seen[name] = true
	fn, ok := s.funcs[name]
	if !ok {
		return
	}
	if orderByReaders[name] {
		*needsOrder = true
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		callee := calleeName(call.Fun)

		if idx, ok := filterReadCall[callee]; ok && idx < len(call.Args) {
			if key := stringLit(call.Args[idx]); key != "" {
				filters[key] = true
			}
		}
		switch callee {
		case "GroupByField":
			if len(call.Args) > 1 {
				if field := stringLit(call.Args[1]); field != "" {
					groupBy[field] = true
				}
			}
		case "ValidateGroupBy":
			for _, arg := range call.Args[1:] {
				if field := stringLit(arg); field != "" {
					groupBy[field] = true
				}
			}
		case "QueryParam":
			if len(call.Args) > 0 {
				key := stringLit(call.Args[0])
				if strings.HasPrefix(key, "filter[") {
					filters[strings.TrimSuffix(strings.TrimPrefix(key, "filter["), "]")] = true
				}
				if key == "order_by" {
					*needsOrder = true
				}
			}
		}
		// A helper named parseXFilter(c, "key") carries the key in arg 1.
		if strings.HasPrefix(callee, "parse") && strings.Contains(callee, "Filter") && len(call.Args) > 1 {
			if key := stringLit(call.Args[1]); key != "" {
				filters[key] = true
			}
		}
		for _, key := range helperFilterReads[callee] {
			filters[key] = true
		}
		for _, field := range helperGroupByReads[callee] {
			groupBy[field] = true
		}
		if orderByReaders[callee] {
			*needsOrder = true
		}
		if _, defined := s.funcs[callee]; defined && callee != name {
			s.collect(callee, filters, groupBy, needsOrder, seen)
		}
		// A function value passed as an argument is a call the walk cannot see
		// through by callee name. `return getRecommendationSetList(c,
		// MapQueryParameters)` reads its filters inside MapQueryParameters, and
		// following only the callee left every container and namespace list and
		// detail route with no reads at all — which made the accept-direction
		// test vacuous for them (#1193).
		for _, arg := range call.Args {
			passed := funcValueName(arg)
			if passed == "" || passed == name {
				continue
			}
			if _, defined := s.funcs[passed]; defined {
				s.collect(passed, filters, groupBy, needsOrder, seen)
			}
		}
		return true
	})
}

// funcValueName returns the function a bare expression names, for an argument
// passed as a value: `MapQueryParameters` or `pkg.Mapper`. A call expression is
// not one — its callee is already followed by the call path above.
func funcValueName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return ""
}

func stringLit(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return ""
	}
	return value
}

// TestRouteVocabularyMatchesHandlerSources is the accept-direction half of the
// #961 contract, read from the handler sources rather than from the table.
//
// The runtime census cannot catch under-acceptance on its own: it asks the row
// which keys to try, so a key deleted from the row is also deleted from the
// check. This test derives the keys from the call graph instead, so a row that
// forgets a key the handler reads fails here — which is how the /vm row was
// found missing has_gpu, guest_agent_detected and is_network_bound.
func TestRouteVocabularyMatchesHandlerSources(t *testing.T) {
	src := buildRouteSource(t)

	var failures []string
	for _, key := range queryvocab.Keys() {
		rule, _ := queryvocab.Lookup(splitRouteKey(t, key))
		handler, ok := src.routes[key]
		if !ok {
			failures = append(failures, key+" is in the vocabulary but no source registers it as a route")
			continue
		}
		reads := src.readsAll(handler)

		var missingFilters []string
		for filter := range reads.filters {
			if filter == "tag:*" {
				// rule.Tags is the vocabulary's tag-family declaration; tag keys
				// are never validated against a registry (ADR-0227, #807).
				if !rule.Tags {
					missingFilters = append(missingFilters, filter)
				}
				continue
			}
			if !rule.AcceptsFilter(filter) {
				missingFilters = append(missingFilters, filter)
			}
		}
		sort.Strings(missingFilters)
		if len(missingFilters) > 0 {
			failures = append(failures, key+" (handlers "+strings.Join(handler, ", ")+") reads filters its row does not accept: "+
				strings.Join(missingFilters, ", "))
		}

		var missingGroupBy []string
		for field := range reads.groupBy {
			if field != "tag:*" && !containsString(rule.GroupBy, field) {
				missingGroupBy = append(missingGroupBy, field)
			}
		}
		sort.Strings(missingGroupBy)
		if len(missingGroupBy) > 0 {
			failures = append(failures, key+" reads group_by fields its row does not accept: "+
				strings.Join(missingGroupBy, ", "))
		}

		if reads.needsOrder && !rule.AcceptsParam("order_by") {
			failures = append(failures, key+" parses order_by but its row does not list the order_by parameter")
		}
	}

	sort.Strings(failures)
	if len(failures) > 0 {
		t.Fatalf("%d vocabulary/handler disagreement(s):\n  %s\n\n"+
			"The gate rejects what the row does not list, so an under-declared row turns a working "+
			"filter into a 400. Add the key to internal/api/queryvocab/vocab.go.",
			len(failures), strings.Join(failures, "\n  "))
	}
}

func containsString(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}
