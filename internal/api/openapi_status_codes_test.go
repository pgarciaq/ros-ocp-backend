package api

// #1192 guard: the status codes openapi.json documents and the ones a handler
// can actually answer must agree.
//
// The finding was that six operations documented a 500 their handler could not
// return and omitted the 503 that arrives when the database is unavailable —
// an already-wrong code that looked reviewed because it carried an
// ErrorResponse body. Nothing joined handler returns to documented codes, so
// the drift could reappear silently. This test is that join, derived from
// source rather than from a hand-kept list:
//
//   - the route table comes from the same census StartAPIServer builds, so a
//     new route is covered without editing this file;
//   - each route's Echo handler name resolves to its declaration under
//     internal/, and the status literals reachable from it (following
//     same-package calls) are collected with file:line evidence. When that name
//     lands on a registration function instead of a handler -- a factory
//     inlined into its registrar is named after the host on some toolchains --
//     the registration site answers instead, by exact path or by the literal
//     prefix a loop-built path starts with;
//   - openapi.json supplies the documented codes.
//
// Two failure directions, both of which are real client bugs:
//
//	handler can answer C, document omits C  -> a spec-generated client has no
//	                                           branch for a code that arrives
//	document lists C, handler cannot write C -> dead client error handling for
//	                                           a failure mode that cannot occur
//
// The middleware chain answers a few codes before or around every handler
// (query-key gate 400, identity 401, entitlement/RBAC 403, rate limiter 429),
// so those are exempt from the "dead" direction: the handler source cannot show
// them. A plugin-gated operation may also document 404 for the disabled-plugin
// guard. Everything else must have a path.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// handlerStatusNames maps net/http status constants to their numeric code. An
// unlisted http.Status* constant fails the test on purpose: a new status must
// be classified here and in the document rather than slipping through.
var handlerStatusNames = map[string]int{
	"StatusOK":                    200,
	"StatusCreated":               201,
	"StatusAccepted":              202,
	"StatusNoContent":             204,
	"StatusBadRequest":            400,
	"StatusUnauthorized":          401,
	"StatusForbidden":             403,
	"StatusNotFound":              404,
	"StatusMethodNotAllowed":      405,
	"StatusConflict":              409,
	"StatusRequestEntityTooLarge": 413,
	"StatusUnsupportedMediaType":  415,
	"StatusUnprocessableEntity":   422,
	"StatusTooManyRequests":       429,
	"StatusNotAcceptable":         406,
	"StatusInternalServerError":   500,
	"StatusNotImplemented":        501,
	"StatusBadGateway":            502,
	"StatusServiceUnavailable":    503,
}

const statusCensusAPIPrefix = "/api/cost-management/v1"

// statusSpecDoc is the slice of openapi.json this guard needs. It reads the
// authored file from the repo root rather than the cached production loader,
// whose path is relative to the server's working directory.
type statusSpecDoc struct {
	Paths map[string]json.RawMessage `json:"paths"`
}

func loadStatusSpec(t *testing.T) statusSpecDoc {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi.json"))
	require.NoError(t, err, "openapi.json must be readable at the repo root")
	var spec statusSpecDoc
	require.NoError(t, json.Unmarshal(raw, &spec))
	require.NotEmpty(t, spec.Paths, "openapi.json must document paths")
	return spec
}

// statusOperationDoc is the slice of a documented operation this guard needs.
type statusOperationDoc struct {
	Responses       map[string]json.RawMessage `json:"responses"`
	XPluginRequired string                     `json:"x-plugin-required"`
	XRequiresConfig []string                   `json:"x-requires-config"`
}

type statusPathItemDoc struct {
	Get    *statusOperationDoc `json:"get"`
	Put    *statusOperationDoc `json:"put"`
	Post   *statusOperationDoc `json:"post"`
	Delete *statusOperationDoc `json:"delete"`
}

func (p statusPathItemDoc) operation(method string) *statusOperationDoc {
	switch strings.ToUpper(method) {
	case "GET":
		return p.Get
	case "PUT":
		return p.Put
	case "POST":
		return p.Post
	case "DELETE":
		return p.Delete
	default:
		return nil
	}
}

// TestDatabaseReadFailuresAnswer503 pins the family answer for a failed read.
//
// Sixty-odd read handlers share one message — "unable to fetch records from
// database" — and before #1192 fifteen of them answered 503 while seven
// answered 500. The split was invisible: both codes are in the 5xx class and
// both bodies validate against ErrorResponse, so nothing failed. The census
// test above cannot see the difference either, because a handler that returns
// 500 and documents 500 is internally consistent — it is the family that is
// wrong.
//
// A read that failed because its store is unavailable is a dependency failure,
// not a handler bug, and the product already says so elsewhere: Koku answers
// 424 Failed Dependency from middleware when the database connection drops
// (koku/koku/middleware.py, KokuTenantMiddleware.process_exception) and 503
// when a settings read fails (koku/api/settings/views.py). A bare 500 for the
// same condition is the one answer that tells a client "you sent something I
// could not handle" when the truth is "I could not reach my database; retry".
//
// This guard reads the source, so it covers every site without a database.
func TestDatabaseReadFailuresAnswer503(t *testing.T) {
	const readFailureMessage = "unable to fetch records from database"

	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var offences []string

	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		// The pairing under test is a handler answering a failed read. Only
		// handler files can express it; parsing is still the reliable way to
		// stay out of comments and string literals that merely mention it.
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", path, parseErr)
		}
		source, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed repo path inside the checkout
		if readErr != nil {
			return readErr
		}

		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			start := fset.Position(call.Pos())
			end := fset.Position(call.End())
			slice := string(source[start.Offset:end.Offset])
			if !strings.Contains(slice, "http.StatusInternalServerError") ||
				!strings.Contains(slice, readFailureMessage) {
				return true
			}
			offences = append(offences, fmt.Sprintf("%s:%d", filepath.Base(start.Filename), start.Line))
			return true
		})
		return nil
	})
	require.NoError(t, err)

	assert.Empty(t, offences,
		"%v answer 500 for %q; a failed read whose store is unavailable is a dependency failure — answer 503 like the rest of the family (#1192)",
		offences, readFailureMessage)
}

// handlerSource indexes the non-test Go declarations under internal/.
type handlerSource struct {
	module       string
	fset         *token.FileSet
	funcs        map[string]*ast.FuncDecl        // "dir.[(*Recv).]Name" -> declaration
	fileOf       map[string]*ast.File            // same key -> declaring file
	dirOf        map[string]string               // same key -> module-relative dir
	imports      map[*ast.File]map[string]string // file -> alias -> module-relative dir
	routes       map[string][]string             // "METHOD /full/v1/path" -> handler keys the sites name
	prefixRoutes []registrationPrefixRoute       // loop-mounted routes, matched by prefix
}

// registrationPrefixRoute is a route mounted from a path built at run time: the
// literal the expression starts from, plus the handler the call names.
type registrationPrefixRoute struct {
	method  string
	prefix  string
	handler string
}

func loadHandlerSource(t *testing.T) *handlerSource {
	t.Helper()

	root := filepath.Join("..", "..")
	gomod, err := os.ReadFile(filepath.Join(root, "go.mod")) //nolint:gosec // G304: fixed repo path inside the checkout
	require.NoError(t, err, "go.mod must be readable from internal/api")

	module := ""
	for _, line := range strings.Split(string(gomod), "\n") {
		if strings.HasPrefix(line, "module ") {
			module = strings.TrimSpace(strings.TrimPrefix(line, "module "))
			break
		}
	}
	require.NotEmpty(t, module, "go.mod must declare a module path")

	src := &handlerSource{
		module:  module,
		fset:    token.NewFileSet(),
		funcs:   map[string]*ast.FuncDecl{},
		fileOf:  map[string]*ast.File{},
		dirOf:   map[string]string{},
		imports: map[*ast.File]map[string]string{},
		routes:  map[string][]string{},
	}

	internalRoot := filepath.Join(root, "internal")
	err = filepath.WalkDir(internalRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(src.fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", path, parseErr)
		}

		rel, relErr := filepath.Rel(root, filepath.Dir(path))
		if relErr != nil {
			return relErr
		}
		dir := filepath.ToSlash(rel)

		aliases := map[string]string{}
		for _, imp := range file.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			alias := filepath.Base(ipath)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			switch {
			case ipath == module:
				aliases[alias] = "."
			case strings.HasPrefix(ipath, module+"/"):
				aliases[alias] = strings.TrimPrefix(ipath, module+"/")
			}
		}
		src.imports[file] = aliases

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			key := handlerFuncKey(dir, fn)
			src.funcs[key] = fn
			src.fileOf[key] = file
			src.dirOf[key] = dir
		}
		src.indexRegistrations(dir, file)
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, src.funcs, "no declarations indexed under internal/")

	return src
}

// indexRegistrations records the handler each route registration names, so a
// route whose runtime handler name points at a registration function can still
// be attributed to the handler that answers it. A literal path is exact; a path
// built from a literal plus a loop or path variable is kept as the prefix it
// starts with, which is all the attribution needs.
func (s *handlerSource) indexRegistrations(dir string, file *ast.File) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !routeRegistrationVerb(sel.Sel.Name) {
				return true
			}
			handler := s.handlerExprKey(dir, file, call.Args[1])
			if handler == "" {
				return true
			}
			pathExpr := call.Args[0]
			if lit, ok := pathExpr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if path, ok := v1Path(lit); ok {
					key := sel.Sel.Name + " " + path
					s.routes[key] = append(s.routes[key], handler)
				}
				return true
			}
			prefix := longestStringLiteral(pathExpr)
			if prefix == "" {
				if ident, ok := pathExpr.(*ast.Ident); ok {
					prefix = longestStringLiteral(assignmentOf(fn, ident.Name))
				}
			}
			if normalized, ok := v1PathPrefix(prefix); ok {
				s.prefixRoutes = append(s.prefixRoutes, registrationPrefixRoute{
					method:  sel.Sel.Name,
					prefix:  normalized,
					handler: handler,
				})
			}
			return true
		})
	}
}

// routeRegistrationVerb reports whether name mounts a route on an Echo group.
func routeRegistrationVerb(name string) bool {
	switch name {
	case "GET", "PUT", "POST", "DELETE", "PATCH":
		return true
	}
	return false
}

// handlerExprKey resolves the handler expression a registration passes --
// `Handler`, `pkg.Handler` or a factory call `makeHandler(x)` -- to a
// declaration key.
func (s *handlerSource) handlerExprKey(dir string, file *ast.File, expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		if key := dir + "." + e.Name; s.funcs[key] != nil {
			return key
		}
	case *ast.SelectorExpr:
		base, ok := e.X.(*ast.Ident)
		if !ok {
			return ""
		}
		imported, ok := s.imports[file][base.Name]
		if !ok || imported == "" || imported == "." {
			return ""
		}
		if key := imported + "." + e.Sel.Name; s.funcs[key] != nil {
			return key
		}
	case *ast.CallExpr:
		return s.handlerExprKey(dir, file, e.Fun)
	}
	return ""
}

// assignmentOf returns the first right-hand side assigned to name in fn.
func assignmentOf(fn *ast.FuncDecl, name string) ast.Expr {
	var found ast.Expr
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if found != nil {
			return false
		}
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i, lhs := range assign.Lhs {
			if ident, ok := lhs.(*ast.Ident); ok && ident.Name == name {
				found = assign.Rhs[i]
				return false
			}
		}
		return true
	})
	return found
}

// longestStringLiteral returns the longest string literal inside expr, which is
// the fixed part of a built path.
func longestStringLiteral(expr ast.Expr) string {
	best := ""
	ast.Inspect(expr, func(node ast.Node) bool {
		lit, ok := node.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if len(value) > len(best) {
			best = value
		}
		return true
	})
	return best
}

// v1Path normalises a registration literal to the full v1 path the router
// mounts. Group routes are registered relative to /api/cost-management/v1;
// StartAPIServer registers a few on the app itself with the full path.
func v1Path(lit *ast.BasicLit) (string, bool) {
	path, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return v1PathPrefix(path)
}

func v1PathPrefix(path string) (string, bool) {
	switch {
	case strings.HasPrefix(path, "/recommendations"), strings.HasPrefix(path, "/openshift"):
		return statusCensusAPIPrefix + path, true
	case strings.HasPrefix(path, statusCensusAPIPrefix+"/"):
		return path, true
	}
	return "", false
}

func handlerFuncKey(dir string, fn *ast.FuncDecl) string {
	key := dir + "."
	if fn.Recv != nil && len(fn.Recv.List) == 1 {
		key += handlerReceiverName(fn.Recv.List[0].Type) + "."
	}
	return key + fn.Name.Name
}

func handlerReceiverName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		if ident, ok := e.X.(*ast.Ident); ok {
			return "(*" + ident.Name + ")"
		}
	case *ast.Ident:
		return "(" + e.Name + ")"
	}
	return "(?)"
}

// handle turns a censused route into the declaration to walk, and refuses to
// guess when the two sources disagree.
//
// Echo's route name is the compiler's symbol for the handler
// (runtime.FuncForPC), which is exact while the handler is a plain function and
// toolchain-dependent once a factory is inlined into the function that
// registers it. Measured on the two toolchains this repo uses, for the same
// route:
//
//	go1.26.9 (go.mod's pin, what CI compiles with):
//	  .../internal/api.RegisterThresholdSettingsRoutes.makePutThresholdSettings.func2
//	go1.27.4 (local):
//	  .../internal/api.makePutThresholdSettings.func1
//
// resolveHandler matches the name against declared function keys, so on 1.26 it
// lands on the host RegisterThresholdSettingsRoutes: the factory is a
// package-level function, not a method of the registrar, so it is not a longer
// declared key. Walking the host unions all three verbs of all five paths into
// every one of those routes -- the GET route is told it can answer the DELETE's
// 204 -- and the census then fails on a document that is correct.
//
// So the name is primary and the registration site corroborates it. When the
// name lands on a function that mounts routes, the registration site answers
// instead. The corroboration runs on every route, which is what keeps the
// fallback honest on a toolchain that never needs it: the branch only one
// toolchain reaches is still exercised as an equality check.
func (s *handlerSource) handle(method, path, echoName string) (string, string) {
	key := s.resolveHandler(echoName)
	if key != "" && !s.registersRoutes(key) {
		return key, "runtime handler name"
	}
	switch sites := s.registeredHandlers(method, path); len(sites) {
	case 1:
		return sites[0], "registration site"
	case 0:
		return key, "runtime handler name"
	}
	return "", "registration site" // ambiguous; the caller reports the candidates
}

// registersRoutes reports whether key's body mounts routes, which means the
// name pointed at a registration function rather than at a handler.
func (s *handlerSource) registersRoutes(key string) bool {
	fn := s.funcs[key]
	if fn == nil || fn.Body == nil {
		return false
	}
	found := false
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return !found
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && routeRegistrationVerb(sel.Sel.Name) && len(call.Args) >= 2 {
			found = true
			return false
		}
		return true
	})
	return found
}

// registeredHandlers lists what the source mounts at path: the exact literals,
// or -- when no literal mounts it -- the literal prefix a loop-built path starts
// with.
func (s *handlerSource) registeredHandlers(method, path string) []string {
	if keys, ok := s.routes[method+" "+path]; ok {
		return dedupe(keys)
	}
	return s.prefixHandlers(method, path)
}

// exactHandlers lists only the sites that mount this exact path literal.
func (s *handlerSource) exactHandlers(method, path string) []string {
	return dedupe(s.routes[method+" "+path])
}

// prefixHandlers lists the loop-built sites whose literal the path extends by
// exactly one segment. A loop substitutes one path variable ("/settings/" +
// recType), so a deeper path is a route of some other registrar that merely
// shares the prefix -- /settings/business-hours/clusters/{id} must not be
// answered by the threshold loop.
func (s *handlerSource) prefixHandlers(method, path string) []string {
	best, bestLen := []string{}, 0
	for _, candidate := range s.prefixRoutes {
		if candidate.method != method || !strings.HasPrefix(path, candidate.prefix) {
			continue
		}
		if strings.Contains(strings.TrimPrefix(path, candidate.prefix), "/") {
			continue
		}
		switch {
		case len(candidate.prefix) > bestLen:
			best, bestLen = []string{candidate.handler}, len(candidate.prefix)
		case len(candidate.prefix) == bestLen:
			best = append(best, candidate.handler)
		}
	}
	return dedupe(best)
}

func dedupe(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// resolveHandler turns an Echo route name (the fully qualified function Echo
// recorded) into a declaration key. A closure such as
// ".../api.makePutThresholdSettings.func1" resolves to its enclosing function,
// whose body contains the literal.
func (s *handlerSource) resolveHandler(echoName string) string {
	name := strings.TrimSuffix(echoName, "-fm")
	name = strings.TrimPrefix(name, s.module+"/")

	best := ""
	for key := range s.funcs {
		if name != key && !strings.HasPrefix(name, key+".") {
			continue
		}
		if len(key) > len(best) {
			best = key
		}
	}
	return best
}

// statuses collects every status code reachable from key, following
// same-package calls and calls into other internal/ packages. Evidence is
// "file.go:line" so a failure names the return site.
func (s *handlerSource) statuses(key string) (map[int][]string, []string) {
	out := map[int][]string{}
	var unknown []string

	// followFuncValues is off here on purpose: a handler passed as a value is
	// not evidence of a status the route answers, and turning it on would
	// change which codes the #1192 census sees.
	s.walkCalls(key, false, func(dir string, file *ast.File, call *ast.CallExpr) {
		ast.Inspect(call, func(node ast.Node) bool {
			sel, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			base, ok := sel.X.(*ast.Ident)
			if !ok || base.Name != "http" {
				return true
			}
			pos := s.fset.Position(sel.Pos())
			if code, ok := handlerStatusNames[sel.Sel.Name]; ok {
				out[code] = append(out[code], fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line))
			} else if strings.HasPrefix(sel.Sel.Name, "Status") && sel.Sel.Name != "StatusText" {
				unknown = append(unknown, sel.Sel.Name)
			}
			return true
		})
	})
	return out, unknown
}

// walkCalls visits every call reachable from key: same-package idents, calls
// into other internal packages through the file's imports, and receiver methods
// the package declares exactly one of. With followFuncValues, an argument that
// names a declared function is walked too -- `getRecommendationSetList(c,
// MapQueryParameters)` reads its query parameters inside the mapper, and a walk
// that stops at the callee sees none of them (#1193).
func (s *handlerSource) walkCalls(key string, followFuncValues bool, visit func(dir string, file *ast.File, call *ast.CallExpr)) {
	seen := map[string]bool{}

	var walk func(key string, depth int)
	walk = func(key string, depth int) {
		if seen[key] || depth > 12 {
			return
		}
		seen[key] = true

		fn := s.funcs[key]
		file := s.fileOf[key]
		if fn == nil || fn.Body == nil || file == nil {
			return
		}
		dir := s.dirOf[key]

		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			visit(dir, file, call)

			switch callee := call.Fun.(type) {
			case *ast.Ident:
				if next := dir + "." + callee.Name; s.funcs[next] != nil {
					walk(next, depth+1)
				}
			case *ast.SelectorExpr:
				base, ok := callee.X.(*ast.Ident)
				if !ok {
					break
				}
				if imported, ok := s.imports[file][base.Name]; ok {
					if imported == "" || imported == "." {
						break
					}
					if next := imported + "." + callee.Sel.Name; s.funcs[next] != nil {
						walk(next, depth+1)
					}
					break
				}
				// Receiver value: follow the method when the package declares
				// exactly one with that name and this directory.
				var matches []string
				for candidate := range s.funcs {
					if s.dirOf[candidate] != dir {
						continue
					}
					if strings.HasSuffix(candidate, ")."+callee.Sel.Name) {
						matches = append(matches, candidate)
					}
				}
				if len(matches) == 1 {
					walk(matches[0], depth+1)
				}
			}

			if !followFuncValues {
				return true
			}
			for _, arg := range call.Args {
				passed := funcValueName(arg)
				if passed == "" {
					continue
				}
				if next := dir + "." + passed; s.funcs[next] != nil && next != key {
					walk(next, depth+1)
				}
			}
			return true
		})
	}

	walk(key, 0)
}

// TestOpenAPIResponseCodesMatchHandlers is the #1192 guard. See the file comment
// for the model. It fails when a handler can answer a code the document omits,
// or the document lists a code no handler path and no middleware produces.
func TestOpenAPIResponseCodesMatchHandlers(t *testing.T) {
	spec := loadStatusSpec(t)
	src := loadHandlerSource(t)
	census := routeCensus(t)

	// Written by the middleware chain around every v1 request; handler source
	// cannot show them.
	middleware := map[int]bool{400: true, 401: true, 403: true, 429: true}

	specByShape := map[string]string{}
	for documented := range spec.Paths {
		specByShape[routeShape(documented)] = documented
	}

	visited := map[string]bool{}
	for _, route := range census.Routes() {
		if !strings.HasPrefix(route.Path, statusCensusAPIPrefix+"/") {
			continue // app-level probes: /status, /healthz, /readyz
		}
		routePath := strings.TrimPrefix(route.Path, statusCensusAPIPrefix)
		if routePath == "/recommendations/openshift/openapi.json" {
			continue // the document itself, not an operation
		}
		specPath, ok := specByShape[routeShape(routePath)]
		require.True(t, ok, "%s %s is registered but absent from openapi.json", route.Method, routePath)
		var item statusPathItemDoc
		require.NoError(t, json.Unmarshal(spec.Paths[specPath], &item))
		op := item.operation(route.Method)
		require.NotNil(t, op, "%s %s is registered but the operation is not documented", route.Method, specPath)
		visited[route.Method+" "+specPath] = true

		nameKey := src.resolveHandler(route.Name)
		sites := src.registeredHandlers(route.Method, route.Path)
		handlerKey, attributedBy := src.handle(route.Method, route.Path, route.Name)
		require.NotEmpty(t, handlerKey,
			"%s %s: handler %q resolves to nothing under internal/ and %d registration site(s) claim the path, so the route cannot be attributed (attributed by %s). Teach indexRegistrations the shape this route is mounted with, or the census would union unrelated handlers (#1192)",
			route.Method, specPath, route.Name, len(sites), attributedBy)
		require.False(t, src.registersRoutes(handlerKey),
			"%s %s: handler %q resolved to %s, a function that registers routes rather than answering them (attributed by %s) (#1192)",
			route.Method, specPath, route.Name, handlerKey, attributedBy)
		// Whichever source answered, the other must not contradict it. On a
		// toolchain whose names are exact this is the only exercise the
		// registration-site branch gets, so the fallback cannot rot here and
		// then fail on the toolchain that needs it.
		if exact := src.exactHandlers(route.Method, route.Path); nameKey != "" &&
			!src.registersRoutes(nameKey) && len(exact) > 0 {
			require.Contains(t, exact, nameKey,
				"%s %s: the runtime handler name resolves to %s but the registration site names %v; one of them followed the wrong branch (#1192)",
				route.Method, specPath, nameKey, exact)
		}
		handlerCodes, unknown := src.statuses(handlerKey)
		require.Empty(t, unknown,
			"%s %s: unclassified status constant(s) %v; add them to handlerStatusNames", route.Method, specPath, unknown)

		docCodes := map[int]bool{}
		for code := range op.Responses {
			n, convErr := strconv.Atoi(code)
			require.NoError(t, convErr, "%s %s: response key %q is not a status code", route.Method, specPath, code)
			docCodes[n] = true
		}

		gated := op.XPluginRequired != "" || len(op.XRequiresConfig) > 0

		var missing []string
		for code := range handlerCodes {
			if docCodes[code] {
				continue
			}
			missing = append(missing, fmt.Sprintf("%d (%s)", code, strings.Join(handlerCodes[code], ", ")))
		}
		sort.Strings(missing)

		var dead []int
		for code := range docCodes {
			if handlerCodes[code] != nil || middleware[code] {
				continue
			}
			if code == 404 && gated {
				continue // disabled-plugin / missing-config guard
			}
			dead = append(dead, code)
		}
		sort.Ints(dead)

		assert.Empty(t, missing,
			"%s %s (%s): the handler can answer status code(s) the document omits, so a spec-generated client has no branch for them (#1192)",
			route.Method, specPath, handlerKey)
		assert.Empty(t, dead,
			"%s %s (%s): the document lists status code(s) no handler path and no middleware produces (#1192)",
			route.Method, specPath, handlerKey)
	}

	// A join that silently skipped operations would pass by checking nothing.
	for path, rawItem := range spec.Paths {
		var item statusPathItemDoc
		require.NoError(t, json.Unmarshal(rawItem, &item))
		for method, op := range map[string]*statusOperationDoc{
			"GET": item.Get, "PUT": item.Put, "POST": item.Post, "DELETE": item.Delete,
		} {
			if op == nil {
				continue
			}
			require.True(t, visited[method+" "+path],
				"%s %s is documented but no registered route reached it; the census and the document disagree", method, path)
		}
	}
}

// TestLoopMountedRoutesResolveFromTheirRegistrationSite pins the attribution for
// the routes whose handler name cannot be trusted.
//
// RegisterThresholdSettingsRoutes mounts fifteen routes from one loop, each
// through a factory. Echo names the handler from the compiler's symbol, and that
// symbol moves with the toolchain: on go1.26.9 (go.mod's pin) a route here is
// "...RegisterThresholdSettingsRoutes.makePutThresholdSettings.func2", on
// go1.27.4 it is "...api.makePutThresholdSettings.func1". Resolved against
// declared keys the 1.26 form lands on the registrar, which unions three
// handlers into every route -- the GET route would be told it can answer the
// DELETE handler's 204 -- and the census would fail on a correct document.
//
// The name below is the 1.26 form on purpose: this test fails if the
// registration-site fallback is ever removed, whatever toolchain runs it.
func TestLoopMountedRoutesResolveFromTheirRegistrationSite(t *testing.T) {
	src := loadHandlerSource(t)
	const coarseName = "github.com/redhatinsights/ros-ocp-backend/internal/api.RegisterThresholdSettingsRoutes"
	// The census mounts a route on the v1 group, so the path it hands over is
	// the full one; a registration prefix is written relative to that group and
	// only matches the full form.
	base := statusCensusAPIPrefix + "/recommendations/openshift/settings/container"

	for _, tc := range []struct{ method, want string }{
		{"GET", "internal/api.makeGetThresholdSettings"},
		{"PUT", "internal/api.makePutThresholdSettings"},
		{"DELETE", "internal/api.makeDeleteThresholdSettings"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			key, attributedBy := src.handle(tc.method, base, coarseName)
			require.Equal(t, tc.want, key,
				"%s %s resolved to %s via the %s; each verb must reach its own factory or the census unions the three handlers",
				tc.method, base, key, attributedBy)
			require.False(t, src.registersRoutes(key), "%s must not resolve to a registration function", key)
		})
	}

	// The union the name-based answer would have produced, stated as a test: the
	// GET route must not be credited with the DELETE handler's 204.
	getCodes, _ := src.statuses("internal/api.makeGetThresholdSettings")
	deleteCodes, _ := src.statuses("internal/api.makeDeleteThresholdSettings")
	require.NotNil(t, getCodes[200])
	require.NotNil(t, deleteCodes[204])
	assert.Nil(t, getCodes[204],
		"the GET handler answers no 204, so a route resolved to it must not be credited with one")
}

// TestRegistrationPrefixIsOneSegment pins the two ways the registration-site
// fallback could silently answer the wrong handler, both found by running it:
// a loop substitutes one path variable, and a literal registration beats the
// loop that happens to share its prefix.
func TestRegistrationPrefixIsOneSegment(t *testing.T) {
	src := loadHandlerSource(t)
	const (
		coarseName = "github.com/redhatinsights/ros-ocp-backend/internal/api.RegisterThresholdSettingsRoutes"
		base       = statusCensusAPIPrefix + "/recommendations/openshift/settings"
	)

	// /settings/business-hours/clusters/{cluster_id} hangs off /settings/ but is
	// registered by its own handler. Answered by prefix, it would be handed the
	// threshold DELETE factory and told it can answer a 204 it does not write.
	t.Run("deeper path is not swallowed", func(t *testing.T) {
		path := base + "/business-hours/clusters/{cluster_id}"
		assert.Empty(t, src.prefixHandlers("DELETE", path),
			"the threshold loop substitutes exactly one segment, so it must not claim %s", path)
	})

	// /settings/thresholds is an exact literal registration in the same function
	// as the loop and matches the loop's prefix. The literal is the real handler;
	// the loop's factory serves the per-type aliases only.
	t.Run("exact literal beats the shared prefix", func(t *testing.T) {
		path := base + "/thresholds"
		key, attributedBy := src.handle("GET", path, coarseName)
		assert.Equal(t, "internal/api.GetThresholdSettings", key,
			"GET %s is mounted by a literal, so the loop's factory must not answer for it (attributed by %s)",
			path, attributedBy)
	})
}

// TestEveryErrorResponseCarriesABody is #1192 acceptance case 3: a code that is
// kept must say what arrives with it.
//
// The finding's root cause was not only a wrong number. The `500`s that six
// operations documented carried `ErrorResponse` bodies, which made an already
// wrong code look reviewed. Correcting the numbers without holding the bodies
// would leave the same disguise available to the next drift: a documented error
// with no schema reads as reviewed because the entry exists, and a
// spec-generated client gets a typeless error to handle.
//
// A shared `#/components/responses` entry counts when it resolves, and the
// schema may be the specific one rather than the generic ErrorResponse --
// settings-write 403s carry SettingsWriteForbidden, which is strictly more
// informative. What must not appear is an error code with no resolvable
// application/json schema behind it.
func TestEveryErrorResponseCarriesABody(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi.json"))
	require.NoError(t, err)
	var doc struct {
		Paths      map[string]statusPathItemDoc `json:"paths"`
		Components struct {
			Responses map[string]statusResponseDoc `json:"responses"`
			Schemas   map[string]json.RawMessage   `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.NotEmpty(t, doc.Components.Responses, "the document must define shared responses")

	checked := 0
	for path, item := range doc.Paths {
		for method, op := range map[string]*statusOperationDoc{
			"GET": item.Get, "PUT": item.Put, "POST": item.Post, "DELETE": item.Delete,
		} {
			if op == nil {
				continue
			}
			for code, rawResp := range op.Responses {
				if !statusCodeIsError(code) {
					continue
				}
				checked++
				var resp statusResponseDoc
				require.NoError(t, json.Unmarshal(rawResp, &resp),
					"%s %s %s: unparseable response", method, path, code)
				if resp.Ref != "" {
					name := strings.TrimPrefix(resp.Ref, "#/components/responses/")
					shared, ok := doc.Components.Responses[name]
					require.True(t, ok, "%s %s %s: $ref %q does not resolve", method, path, code, resp.Ref)
					resp = shared
				}
				schema := resp.Content["application/json"].Schema.Ref
				require.NotEmpty(t, schema, "%s %s %s: documents an error with no application/json schema, so a spec-generated client has a typeless error and the entry reads as reviewed (#1192)",
					method, path, code)
				require.True(t, strings.HasPrefix(schema, "#/components/schemas/"),
					"%s %s %s: schema %q is not a component reference", method, path, code, schema)
				name := strings.TrimPrefix(schema, "#/components/schemas/")
				require.Contains(t, doc.Components.Schemas, name,
					"%s %s %s: schema %q is not defined", method, path, code, schema)
			}
		}
	}
	require.Positive(t, checked, "no error responses were checked, so this test proves nothing")
}

// statusResponseDoc is one response object, either inline or a shared $ref.
type statusResponseDoc struct {
	Ref     string `json:"$ref"`
	Content map[string]struct {
		Schema struct {
			Ref string `json:"$ref"`
		} `json:"schema"`
	} `json:"content"`
}

func statusCodeIsError(code string) bool {
	if code == "" || code[0] < '4' || code[0] > '5' {
		return false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
