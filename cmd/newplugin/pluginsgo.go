package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const pluginImportPrefix = "github.com/redhatinsights/ros-ocp-backend/internal/plugins/"

// InsertBlankImport adds a blank import for pluginDir into plugins.go content,
// keeping the plugin imports sorted alphabetically by directory name. Idempotent.
//
// The registration block is edited through go/ast rather than by re-matching
// its lines (#1082): the previous regex rebuilt the whole import block from the
// lines it recognised, so a named import, a blank import from another module or
// an oddly indented line inside that block was silently deleted while the new
// one was added — breaking the build or unregistering a plugin.
func InsertBlankImport(content, pluginDir string) (string, error) {
	importPath := pluginImportPrefix + pluginDir

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "plugins.go", content, parser.ParseComments)
	if err != nil {
		return "", fmt.Errorf("parse plugins.go: %w", err)
	}
	for _, imp := range file.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == importPath {
			return content, nil
		}
	}

	decl := pluginImportDecl(file)
	if decl == nil {
		return "", fmt.Errorf("no blank plugin imports found in plugins.go")
	}

	pluginIdx := make([]int, 0, len(decl.Specs))
	for i, spec := range decl.Specs {
		if isPluginBlankImport(spec) {
			pluginIdx = append(pluginIdx, i)
		}
	}

	insertAt := pluginIdx[len(pluginIdx)-1] + 1
	for _, i := range pluginIdx {
		if importSpecPath(decl.Specs[i]) > importPath {
			insertAt = i
			break
		}
	}
	if decl.Lparen == token.NoPos {
		// A single unparenthesized import cannot hold a second spec; force the
		// block form the printer needs.
		decl.Lparen = decl.Pos()
	}
	decl.Specs = append(decl.Specs, nil)
	copy(decl.Specs[insertAt+1:], decl.Specs[insertAt:])
	decl.Specs[insertAt] = &ast.ImportSpec{
		Name: ast.NewIdent("_"),
		Path: &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(importPath)},
	}

	var buf bytes.Buffer
	if err := format.Node(&buf, fset, file); err != nil {
		return "", fmt.Errorf("format plugins.go: %w", err)
	}
	return buf.String(), nil
}

// pluginImportDecl returns the import declaration holding the plugin
// registration blanks, or nil when the file has none.
func pluginImportDecl(file *ast.File) *ast.GenDecl {
	for _, d := range file.Decls {
		decl, ok := d.(*ast.GenDecl)
		if !ok || decl.Tok != token.IMPORT {
			continue
		}
		for _, spec := range decl.Specs {
			if isPluginBlankImport(spec) {
				return decl
			}
		}
	}
	return nil
}

func isPluginBlankImport(spec ast.Spec) bool {
	is, ok := spec.(*ast.ImportSpec)
	if !ok || is.Name == nil || is.Name.Name != "_" {
		return false
	}
	return strings.HasPrefix(importSpecPath(is), pluginImportPrefix)
}

// importSpecPath returns the unquoted import path, or "" when it cannot be read
// (the parser already rejects that, so it only guards the sort comparator).
func importSpecPath(spec ast.Spec) string {
	is, ok := spec.(*ast.ImportSpec)
	if !ok || is.Path == nil {
		return ""
	}
	p, err := strconv.Unquote(is.Path.Value)
	if err != nil {
		return ""
	}
	return p
}

func readFile(path string) (string, error) {
	b, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: explicit CLI-supplied path
	if err != nil {
		return "", err
	}
	return string(b), nil
}
