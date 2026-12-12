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
//     same-package calls) are collected with file:line evidence;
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
	module  string
	fset    *token.FileSet
	funcs   map[string]*ast.FuncDecl        // "dir.[(*Recv).]Name" -> declaration
	fileOf  map[string]*ast.File            // same key -> declaring file
	dirOf   map[string]string               // same key -> module-relative dir
	imports map[*ast.File]map[string]string // file -> alias -> module-relative dir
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
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, src.funcs, "no declarations indexed under internal/")

	return src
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
			if sel, ok := node.(*ast.SelectorExpr); ok {
				if base, ok := sel.X.(*ast.Ident); ok && base.Name == "http" {
					if code, ok := handlerStatusNames[sel.Sel.Name]; ok {
						pos := s.fset.Position(sel.Pos())
						out[code] = append(out[code], fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line))
					} else if strings.HasPrefix(sel.Sel.Name, "Status") && sel.Sel.Name != "StatusText" {
						unknown = append(unknown, sel.Sel.Name)
					}
				}
			}

			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch callee := call.Fun.(type) {
			case *ast.Ident:
				if next := dir + "." + callee.Name; s.funcs[next] != nil {
					walk(next, depth+1)
				}
			case *ast.SelectorExpr:
				base, ok := callee.X.(*ast.Ident)
				if !ok {
					return true
				}
				if imported, ok := s.imports[file][base.Name]; ok {
					if imported == "" || imported == "." {
						return true
					}
					if next := imported + "." + callee.Sel.Name; s.funcs[next] != nil {
						walk(next, depth+1)
					}
					return true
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
			return true
		})
	}

	walk(key, 0)
	return out, unknown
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

		handlerKey := src.resolveHandler(route.Name)
		require.NotEmpty(t, handlerKey,
			"%s %s: handler %q does not resolve to a declaration under internal/", route.Method, specPath, route.Name)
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
