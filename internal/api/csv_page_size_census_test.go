package api

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// #1028 / #1172 (A): `format=csv` streams the whole result set up to
// RECORD_LIMIT_CSV and ignores `offset`; the JSON page window must not leak into
// the export.
//
// The original census listed six handler names by hand, so a new route that
// declares `format` could ship without a window and no test noticed. This one
// drives from the router: every registered route whose queryvocab row declares
// `format` must map to a handler the table below classifies. Delegation counts
// (one hop), because /nodes and /nodes/utilization both land in
// respondNodeUtilizationRecs.
//
// The route set depends on config, so the census covers each set the switches
// produce (#1194 precedent): native engine routes, and the legacy Kruize set.
func TestCSVExportsUseRecordLimitCSV(t *testing.T) {
	type routeSet struct {
		name      string
		overrides map[string]string
	}
	sets := []routeSet{
		{name: "native", overrides: nil},
		{name: "kruize", overrides: map[string]string{"ROS_ENABLED_PLUGINS": "kruize"}},
	}

	funcs := parsePackageFuncs(t)

	// Handler classification. Every format-declaring route must resolve to one
	// of these names; the kind says where the page window lives.
	//
	// csvWindowSingle is a route that is one row by construction (a detail
	// object or a single aggregate): there is no page to widen, so a CSV export
	// is that row.
	classification := map[string]csvWindowKind{
		"GetClusterList":                                csvWindowHandler,
		"GetClusterQuotaRecommendations":                csvWindowHandler,
		"GetRecommendationHistory":                      csvWindowHandler,
		"GetMachineSetRecommendations":                  csvWindowHandler,
		"GetPVCRecommendations":                         csvWindowHandler,
		"GetQuotaRecommendations":                       csvWindowHandler,
		"GetSnapshotRecommendations":                    csvWindowHandler,
		"GetVMRecommendations":                          csvWindowHandler,
		"GetNodeRecommendations":                        csvWindowHandler,
		"GetGPUMIGRecommendations":                      csvWindowHandler,
		"GetNodeUtilizationRecs":                        csvWindowHandler,
		"GetNodeUtilizationRecsLegacyPath":              csvWindowHandler,
		"GetVMRecommendationHistory":                    csvWindowHandler,
		"GetRecommendationQuality":                      csvWindowHandler,
		"GetGPUMIGRecommendationQuality":                csvWindowHandler,
		"GetPVCRecommendationQuality":                   csvWindowHandler,
		"GetSnapshotRecommendationQuality":              csvWindowHandler,
		"GetVMRecommendationQuality":                    csvWindowHandler,
		"GetRecommendationSetList":                      csvWindowModel,
		"GetRecommendationSetListWithFallback":          csvWindowModel,
		"GetNativeCompatRecommendationSetList":          csvWindowModel,
		"GetNamespaceRecommendationSetList":             csvWindowModel,
		"GetNamespaceRecommendationSetListWithFallback": csvWindowModel,
		"GetHCPRecommendationSetList":                   csvWindowModel,
		"GetClusterDetail":                              csvWindowSingle,
		"GetFleetSavingsSummary":                        csvWindowSingle,
	}

	for _, set := range sets {
		t.Run(set.name, func(t *testing.T) {
			e := routeCensusWith(t, set.overrides)
			seen := map[string]string{} // handler -> route key that named it first
			for _, r := range e.Routes() {
				key := r.Method + " " + r.Path
				rule, ok := queryvocab.Routes[key]
				if !ok || !containsParam(rule.Params, "format") {
					continue
				}
				// A disabled-plugin route is a 404 stub: it declares the
				// vocabulary of the route it replaces but never serves a body.
				if strings.Contains(r.Name, "disabledPluginRoute404") {
					continue
				}
				handler, ok := handlerNameFromRouteName(r.Name)
				if !ok {
					t.Errorf("route %q declares format but its handler %q is not a plain package function; classify it explicitly or stop declaring format", key, r.Name)
					continue
				}
				seen[handler] = key
			}

			var names []string
			for handler := range seen {
				names = append(names, handler)
			}
			sort.Strings(names)

			for _, handler := range names {
				routeKey := seen[handler]
				kind, known := classification[handler]
				if !known {
					t.Errorf("route %q declares format but handler %s has no CSV window classification; add it to the table (handler window, model window, or single row)", routeKey, handler)
					continue
				}
				if kind != csvWindowHandler {
					continue
				}
				// The shared helper is the window for opts-shaped handlers; its
				// body is asserted once in TestCSVPageWindowHelper.
				if callPos := helperWindowCallPos(funcs[handler]); callPos.IsValid() {
					if fetchPos := csvPageWindowAssignments(funcs[handler]).fetchPos; fetchPos.IsValid() && callPos > fetchPos {
						t.Errorf("route %q (%s) applies the CSV page window after the query", routeKey, handler)
					}
					continue
				}
				window, ok := handlerCSVWindow(t, funcs, handler)
				if !ok {
					t.Errorf("%s not found in the api package sources", handler)
					continue
				}
				if !window.guarded {
					t.Errorf("route %q (%s) has no `if responseFormat == listoptions.ResponseFormatCSV` branch, so format=csv cannot raise the page window", routeKey, handler)
				}
				if !window.limitRaised {
					t.Errorf("route %q (%s) never sets limit = config.GetConfig().RecordLimitCSV: format=csv streams one truncated JSON page (#1028)", routeKey, handler)
				}
				if !window.offsetReset {
					t.Errorf("route %q (%s) never resets offset = 0 for a CSV export: format=csv starts mid-set (#1028)", routeKey, handler)
				}
				// The window has to precede the rows it widens. Only a fetch this
				// AST can see is provable; a handler that hides the query behind
				// a helper is asserted by the window alone.
				if window.fetchPos.IsValid() && window.windowPos > window.fetchPos {
					t.Errorf("route %q (%s) raises the CSV page window after the query: the export is still the already-sliced JSON page (#1028)", routeKey, handler)
				}
			}

			for handler := range classification {
				if _, used := seen[handler]; used {
					continue
				}
				// A row that no live route reaches is either a stale entry or a
				// route that stopped declaring format; both need a human look.
				if _, declared := funcs[handler]; !declared {
					t.Errorf("classification row %s names a function that does not exist", handler)
				}
			}
		})
	}
}

// TestModelCSVReadersZeroTheOffset is the model-layer half of the same
// contract. The container, namespace and HCP list readers raise the page window
// themselves, so the handler census cannot see them; a package-wide check means
// a new reader inherits the assertion instead of needing a table row.
func TestModelCSVReadersZeroTheOffset(t *testing.T) {
	funcs := parseModelFuncs(t)
	var names []string
	for name, fn := range funcs {
		if csvPageWindowAssignments(fn).limitRaised {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatalf("no model reader raises limit = config.GetConfig().RecordLimitCSV; the scan is not seeing the model package")
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			window := csvPageWindowAssignments(funcs[name])
			if window.offsetReset {
				return
			}
			mentionsOffset := nodeMentions(funcs[name], "Offset")
			if !mentionsOffset {
				return // nothing to zero: the reader applies no offset
			}
			t.Fatalf("%s raises the CSV page window but still applies the request offset: format=csv&offset=N starts at row N+1 (#1172)", name)
		})
	}
}

type csvWindowKind int

const (
	csvWindowHandler csvWindowKind = iota
	csvWindowModel
	csvWindowSingle
)

// handlerCSVWindow resolves a handler's window, following one hop of
// same-package delegation (thin route wrappers call a shared responder, and a
// list handler picks its reader per request). One complete callee is enough:
// the branches that answer JSON for format=csv are a separate, recorded gap.
func handlerCSVWindow(t *testing.T, funcs map[string]*ast.FuncDecl, handler string) (csvPageWindow, bool) {
	t.Helper()
	fn, ok := funcs[handler]
	if !ok {
		return csvPageWindow{}, false
	}
	window := csvPageWindowAssignments(fn)
	if windowComplete(window) {
		return window, true
	}
	var names []string
	for name := range funcs {
		if name == handler {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names) // deterministic choice across runs
	for _, name := range names {
		if !nodeMentions(fn, name+"(") {
			continue
		}
		if delegated := csvPageWindowAssignments(funcs[name]); windowComplete(delegated) {
			return delegated, true
		}
	}
	return window, true
}

func windowComplete(w csvPageWindow) bool {
	return w.guarded && w.limitRaised && w.offsetReset
}

// helperWindowCallPos returns the position of the shared applyCSVPageWindow
// call in fn, or an invalid position when fn does not use it.
func helperWindowCallPos(fn *ast.FuncDecl) token.Pos {
	var pos token.Pos
	ast.Inspect(fn, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || pos.IsValid() {
			return true
		}
		if ident, isIdent := call.Fun.(*ast.Ident); isIdent && ident.Name == "applyCSVPageWindow" {
			pos = call.Pos()
		}
		return true
	})
	return pos
}

// TestCSVPageWindowHelper checks the one place every opts-shaped handler takes
// its CSV window from, so the census can accept the call without trusting it.
func TestCSVPageWindowHelper(t *testing.T) {
	funcs := parsePackageFuncs(t)
	fn, ok := funcs["applyCSVPageWindow"]
	if !ok {
		t.Fatalf("applyCSVPageWindow is missing; the handlers that call it would have no CSV window")
	}
	window := csvPageWindowAssignments(fn)
	if !window.guarded {
		t.Fatalf("applyCSVPageWindow is not guarded by the CSV format: it would widen every JSON page")
	}
	if !window.limitRaised {
		t.Fatalf("applyCSVPageWindow never sets the limit to config.GetConfig().RecordLimitCSV")
	}
	if !window.offsetReset {
		t.Fatalf("applyCSVPageWindow never resets the offset: format=csv would start mid-set (#1172)")
	}
}

// isCSVBranchCond reports whether cond selects the CSV response format. The
// spelling varies across the tree (the constant in api, the "csv" literal in
// model), and the census must see both or a reader would pass by not matching.
func isCSVBranchCond(cond ast.Node) bool {
	return nodeMentions(cond, "ResponseFormatCSV") || nodeMentions(cond, `"csv"`)
}

// handlerNameFromRouteName strips the package prefix Echo records in Route.Name.
// Method values arrive as "...(*Type).Method-fm" and are reported as unknown.
func handlerNameFromRouteName(name string) (string, bool) {
	if strings.HasSuffix(name, "-fm") {
		return "", false
	}
	idx := strings.LastIndex(name, ".")
	if idx < 0 || idx == len(name)-1 {
		return "", false
	}
	return name[idx+1:], true
}

func containsParam(params []string, want string) bool {
	for _, p := range params {
		if p == want {
			return true
		}
	}
	return false
}

// parsePackageFuncs maps every function declared in the api package sources to
// its declaration.
func parsePackageFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	return parseDirFuncs(t, ".")
}

// parseModelFuncs is parsePackageFuncs for internal/model, where the container,
// namespace and HCP readers own their page window.
func parseModelFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	return parseDirFuncs(t, filepath.Join("..", "model"))
}

func parseDirFuncs(t *testing.T, dir string) map[string]*ast.FuncDecl {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	if len(paths) == 0 {
		t.Fatalf("no sources in %s", dir)
	}
	fset := token.NewFileSet()
	funcs := map[string]*ast.FuncDecl{}
	for _, path := range paths {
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
			funcs[fn.Name.Name] = fn
		}
	}
	return funcs
}

type csvPageWindow struct {
	guarded     bool
	limitRaised bool
	offsetReset bool
	windowPos   token.Pos
	fetchPos    token.Pos
}

// csvPageWindowAssignments locates a handler's CSV-format branch that raises the
// limit to RecordLimitCSV and zeroes the offset, plus the position of the first
// row fetch it must precede.
func csvPageWindowAssignments(fn *ast.FuncDecl) csvPageWindow {
	var w csvPageWindow
	ast.Inspect(fn, func(n ast.Node) bool {
		call, isCall := n.(*ast.CallExpr)
		if isCall && isRowFetch(call) && !w.fetchPos.IsValid() {
			w.fetchPos = call.Pos()
		}
		ifStmt, ok := n.(*ast.IfStmt)
		if !ok || !isCSVBranchCond(ifStmt.Cond) {
			return true
		}
		w.guarded = true
		ast.Inspect(ifStmt.Body, func(m ast.Node) bool {
			assign, isAssign := m.(*ast.AssignStmt)
			if !isAssign {
				return true
			}
			for i, lhs := range assign.Lhs {
				if i >= len(assign.Rhs) {
					continue
				}
				// The window may be a local (limit/offset) or a struct field
				// (opts.Limit/opts.Offset); both raise the page window.
				name := ""
				switch l := lhs.(type) {
				case *ast.Ident:
					name = l.Name
				case *ast.SelectorExpr:
					name = l.Sel.Name
				}
				// The window may be a local (limit/offset), a struct field
				// (opts.Limit/opts.Offset) or a page-local name (pageLimit);
				// all of them widen the page.
				lower := strings.ToLower(name)
				switch {
				case strings.Contains(lower, "limit"):
					if nodeMentions(assign.Rhs[i], "RecordLimitCSV") {
						w.limitRaised = true
						if !w.windowPos.IsValid() {
							w.windowPos = assign.Pos()
						}
					}
				case strings.Contains(lower, "offset"):
					if lit, isLit := assign.Rhs[i].(*ast.BasicLit); isLit && lit.Value == "0" {
						w.offsetReset = true
						if !w.windowPos.IsValid() {
							w.windowPos = assign.Pos()
						}
					}
				}
			}
			return true
		})
		return true
	})
	return w
}

// isRowFetch reports whether call fetches list rows: a pool query, the VM
// engine's list accessor, or the cluster list's aggregate helper (which owns
// its own pool.Query behind the heavy-statement-timeout wrapper).
func isRowFetch(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		if ident, isIdent := call.Fun.(*ast.Ident); isIdent && ident.Name == "runClusterAggregate" {
			return true
		}
		return false
	}
	switch sel.Sel.Name {
	case "Query", "QueryRow":
		x, isIdent := sel.X.(*ast.Ident)
		return isIdent && x.Name == "pool"
	case "ListVMRecommendations":
		return true
	}
	return false
}

func nodeMentions(n ast.Node, needle string) bool {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), n); err != nil {
		return false
	}
	return strings.Contains(buf.String(), needle)
}

// TestGroupedCSVDispositionsArePinned is the other half of the census: a route
// that accepts `format=csv` *and* `group_by[...]` answers a different shape
// depending on which branch it dispatches to, and nothing in the route
// vocabulary says which. Before this the census walked ungrouped handlers only,
// so a grouped branch could answer JSON to a CSV request (or start answering
// CSV) with no test noticing.
//
// Every route declaring both keys must appear here with its disposition and the
// test that proves it. #1222 closed the six rows that answered JSON and the one
// that refused the pair; the table now pins all eleven as "csv", and each row
// names a test this package must contain, that must name the route's path and
// must assert a text/csv body. That is what makes a pin a contract rather than
// an assertion about code nobody exercised — the #1222 recon found /pvcs,
// /quota, /cluster-quota, /snapshots and /hcp already pinned "csv" with no
// grouped-CSV test anywhere.
func TestGroupedCSVDispositionsArePinned(t *testing.T) {
	const api = "/api/cost-management/v1"

	type pin struct {
		disposition string
		// tests are the test functions that prove this disposition. A test must
		// mention the route path and "text/csv" in its own body.
		tests []string
	}

	// disposition values:
	//   "csv" — the grouped branch serves a CSV body
	//   "400" — the pair is refused with a named error
	//   "#N"  — accepted, silently answers JSON: a pinned defect, not a contract
	pinned := map[string]pin{
		"GET " + api + "/recommendations/openshift/savings-summary": {"csv", []string{
			"TestContractIdleDetection_SavingsSummaryGroupedCSV",
			"TestFleetSavingsSummary_GroupByTag_CSV",
		}},
		"GET " + api + "/recommendations/openshift/nodes": {"csv", []string{
			"TestGetNodeUtilizationRecs_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/nodes/utilization": {"csv", []string{
			"TestGetNodeUtilizationRecsLegacyPath_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/gpu/timeslicing": {"csv", []string{
			"TestGetNodeRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/gpu/mig": {"csv", []string{
			"TestGetGPUMIGRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/vm": {"csv", []string{
			"TestVMRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/pvcs": {"csv", []string{
			"TestGetPVCRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/quota": {"csv", []string{
			"TestGetQuotaRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/cluster-quota": {"csv", []string{
			"TestGetClusterQuotaRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/snapshots": {"csv", []string{
			"TestGetSnapshotRecommendations_GroupedCSV",
		}},
		"GET " + api + "/recommendations/openshift/hcp": {"csv", []string{
			"TestHCPList_GroupedCSVHosted",
			"TestHCPList_GroupedCSVNamespace",
		}},
	}

	declared := map[string]bool{}
	for key, rule := range queryvocab.Routes {
		if !containsParam(rule.Params, "format") || len(rule.GroupBy) == 0 {
			continue
		}
		declared[key] = true
		if _, ok := pinned[key]; !ok {
			t.Errorf("route %q declares format and group_by but has no pinned grouped-CSV disposition; say whether its grouped branch serves CSV, refuses the pair, or is a known defect", key)
		}
	}

	for key, entry := range pinned {
		if !declared[key] {
			t.Errorf("pinned route %q no longer declares both format and group_by; drop the row or fix the vocabulary", key)
			continue
		}
		if entry.disposition == "csv" && len(entry.tests) == 0 {
			t.Errorf("pinned route %q is marked csv with no test; a disposition nobody exercises is the defect #1222 fixed, so name the test that proves it", key)
		}
	}

	// The pin is worthless if the table is empty or one row, so keep a floor.
	if len(declared) < 10 {
		t.Fatalf("only %d routes declare format and group_by; the pin would guard almost nothing", len(declared))
	}

	tests := parseTestFuncs(t)
	for key, entry := range pinned {
		if entry.disposition != "csv" {
			// A refusal or a known defect is proven by the handler returning it,
			// not by a body assertion; the pin only records the decision.
			continue
		}
		path := strings.TrimPrefix(key, "GET ")
		for _, name := range entry.tests {
			fn, ok := tests[name]
			if !ok {
				t.Errorf("pinned route %q names test %s, which does not exist in this package", key, name)
				continue
			}
			if !mentionsRoutePath(fn, path) {
				t.Errorf("pinned test %s does not mention route %q; it cannot be the test that proves the grouped CSV disposition", name, path)
			}
			if !nodeMentions(fn, "text/csv") {
				t.Errorf("pinned test %s never asserts a text/csv body; the disposition is about the response content type", name)
			}
		}
	}
}

// mentionsRoutePath reports whether fn's source mentions path as a whole path —
// `.../nodes` must not be satisfied by `.../nodes/utilization`.
func mentionsRoutePath(fn *ast.FuncDecl, path string) bool {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, token.NewFileSet(), fn); err != nil {
		return false
	}
	src := buf.String()
	for from := 0; from < len(src); {
		idx := strings.Index(src[from:], path)
		if idx < 0 {
			return false
		}
		end := from + idx + len(path)
		if end >= len(src) || !isPathByte(src[end]) {
			return true
		}
		from = end
	}
	return false
}

func isPathByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	case b == '/' || b == '_' || b == '-' || b == '.':
		return true
	}
	return false
}

// parseTestFuncs parses the package's test files, so the pin table can require
// that the test it names exists and actually exercises the route.
func parseTestFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	paths, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob test files: %v", err)
	}
	if len(paths) == 0 {
		t.Fatalf("no test sources in the api package")
	}
	fset := token.NewFileSet()
	funcs := map[string]*ast.FuncDecl{}
	for _, path := range paths {
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil {
				continue
			}
			funcs[fn.Name.Name] = fn
		}
	}
	return funcs
}
