package api

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// #1028 (S01-05 / S01-06): every CSV export must query with RECORD_LIMIT_CSV and
// no offset, so it streams the whole set instead of the JSON page it happened to
// slice (VM: 10 rows, the other four: 20). A partial fix is invisible to anyone
// comparing endpoints, so the census covers all five handlers by name — the same
// shape handlers_history.go and handlers_machinesets.go already implement.
func TestCSVExportsUseRecordLimitCSV(t *testing.T) {
	sites := []struct {
		handler string
		file    string
	}{
		{"GetVMRecommendations", "handlers_vm_recs.go"},
		{"GetQuotaRecommendations", "handlers_quota_recs.go"},
		{"GetPVCRecommendations", "handlers_pvc.go"},
		{"GetClusterQuotaRecommendations", "handlers_cluster_quota_recs.go"},
		{"GetSnapshotRecommendations", "handlers_snapshot.go"},
		{"GetClusterList", "handlers_clusters.go"},
	}

	funcs := parsePackageFuncs(t)

	for _, site := range sites {
		t.Run(site.handler, func(t *testing.T) {
			fn, ok := funcs[site.handler]
			if !ok {
				t.Fatalf("%s not found in %s", site.handler, site.file)
			}
			window := csvPageWindowAssignments(fn)
			if !window.guarded {
				t.Fatalf("%s has no `if responseFormat == listoptions.ResponseFormatCSV` branch, so format=csv cannot raise the page window", site.handler)
			}
			if !window.limitRaised {
				t.Fatalf("%s never sets limit = config.GetConfig().RecordLimitCSV: format=csv streams one truncated JSON page (#1028)", site.handler)
			}
			if !window.offsetReset {
				t.Fatalf("%s never resets offset = 0 for a CSV export: format=csv starts mid-set (#1028)", site.handler)
			}
			// The window has to be in place before the rows are fetched: raising
			// it afterwards changes meta but not the exported data.
			if !window.fetchPos.IsValid() {
				t.Fatalf("%s: no in-function query call found, cannot prove the CSV window precedes the fetch", site.handler)
			}
			if window.windowPos > window.fetchPos {
				t.Fatalf("%s raises the CSV page window after the query: the export is still the already-sliced JSON page (#1028)", site.handler)
			}
		})
	}
}

// parsePackageFuncs maps every function declared in the api package sources to
// its declaration.
func parsePackageFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob api sources: %v", err)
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
		if !ok || !nodeMentions(ifStmt.Cond, "ResponseFormatCSV") {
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
				switch name {
				case "limit", "Limit":
					if nodeMentions(assign.Rhs[i], "RecordLimitCSV") {
						w.limitRaised = true
						if !w.windowPos.IsValid() {
							w.windowPos = assign.Pos()
						}
					}
				case "offset", "Offset":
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
