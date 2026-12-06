package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine/pvc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// engineImportPath is the root package compat.go re-exports.
const engineImportPath = "github.com/redhatinsights/ros-ocp-backend/internal/engine"

// TestCompat_NoDeadExportedAliases fails on an exported alias in compat.go with
// no reference anywhere outside the file (#1072). This file's only reason to
// exist is backward compatibility for a previous root-engine import path, so an
// alias nothing calls is not "waiting for a caller" — it is dead surface that
// will drift from the sub-package it duplicates. The 2026-11 V20 review found
// five such names plus two unreferenced type aliases.
func TestCompat_NoDeadExportedAliases(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()

	declared, err := exportedNamesIn(filepath.Join(root, "internal", "engine", "compat.go"), fset)
	require.NoError(t, err)
	require.NotEmpty(t, declared, "compat.go must still declare aliases")

	used, err := referencedEngineNames(root, fset)
	require.NoError(t, err)

	var dead []string
	for _, name := range declared {
		if !used[name] {
			dead = append(dead, name)
		}
	}
	sort.Strings(dead)
	assert.Empty(t, dead, "compat.go exports aliases nothing references; delete them instead of "+
		"keeping dead surface (see the file's Maintenance note): %v", dead)
}

// TestCompat_PVCRecTypeLiteralsNotDuplicated keeps the PVC recommendation-type
// wire values single-sourced. A literal here would compile and read fine, then
// silently diverge from librobne if a wire value ever changed — and no reader
// would match the recommendation_type the engine wrote (#1072).
func TestCompat_PVCRecTypeLiteralsNotDuplicated(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join("..", "..", "internal", "engine", "compat.go"), nil, parser.SkipObjectResolution)
	require.NoError(t, err)

	sources := map[string]string{
		pvc.PVCRecTypeOversized: "PVCRecTypeOversized",
		pvc.PVCRecTypeNearFull:  "PVCRecTypeNearFull",
		pvc.PVCRecTypeOrphaned:  "PVCRecTypeOrphaned",
		pvc.PVCRecTypeHealthy:   "PVCRecTypeHealthy",
	}

	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		v, unquoteErr := strconv.Unquote(lit.Value)
		if unquoteErr != nil {
			return true
		}
		if alias, ok := sources[v]; ok {
			assert.Failf(t, "PVC wire value re-typed as a literal",
				"compat.go contains %s; alias pvc.%s so the value cannot drift from librobne",
				lit.Value, alias)
		}
		return true
	})
}

// exportedNamesIn returns the exported top-level type, const, and var names
// declared in path.
func exportedNamesIn(path string, fset *token.FileSet) ([]string, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || (gen.Tok != token.TYPE && gen.Tok != token.CONST && gen.Tok != token.VAR) {
			continue
		}
		for _, spec := range gen.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				if s.Name.IsExported() {
					names = append(names, s.Name.Name)
				}
			case *ast.ValueSpec:
				for _, n := range s.Names {
					if n.IsExported() {
						names = append(names, n.Name)
					}
				}
			}
		}
	}
	return names, nil
}

// referencedEngineNames walks every Go file outside vendor/ and compat.go and
// records which engine symbols are referenced. A reference counts when it is
// either an unqualified identifier inside the engine package or a selector
// (alias.Name) whose qualifier is that file's import alias for the engine
// package. Selectors on other packages are ignored, so pvc.PVCRecTypeOversized
// does not keep engine.PVCRecTypeOversized alive.
func referencedEngineNames(root string, fset *token.FileSet) (map[string]bool, error) {
	used := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case "vendor", ".git", ".muse", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || filepath.Base(p) == "compat.go" {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return relErr
		}
		// Librobne is a nested module; it cannot import internal/engine.
		if strings.HasPrefix(filepath.ToSlash(rel), "librobne/") {
			return nil
		}

		f, parseErr := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return parseErr
		}
		inEnginePkg := path.Dir(filepath.ToSlash(rel)) == "internal/engine" &&
			f.Name.Name == "engine"

		alias := ""
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, `"`) != engineImportPath {
				continue
			}
			alias = "engine"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			break
		}

		ast.Inspect(f, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				if alias == "" {
					return true
				}
				x, ok := node.X.(*ast.Ident)
				if ok && x.Name == alias {
					used[node.Sel.Name] = true
				}
				return false
			case *ast.Ident:
				if inEnginePkg && node.IsExported() {
					used[node.Name] = true
				}
			}
			return true
		})
		return nil
	})
	return used, err
}
