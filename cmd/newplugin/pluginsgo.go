package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const pluginImportPrefix = "github.com/redhatinsights/ros-ocp-backend/internal/plugins/"

// importFileName returns the aggregator import file for a plugin id. Hyphens
// become underscores because the same spelling is used in the build tag.
func importFileName(name string) string {
	return "import_" + strings.ReplaceAll(name, "-", "_") + ".go"
}

// importTagName returns the build-tag spelling for a plugin id.
func importTagName(name string) string {
	return "ros_plugin_" + strings.ReplaceAll(name, "-", "_")
}

// generateImportFile returns the per-plugin aggregator file: one blank import
// behind the compile-time tag. It deliberately does not call
// MarkAggregatorLinked; the unconditional container/namespace files own that
// flag for every build.
func generateImportFile(name string) string {
	return fmt.Sprintf(`//go:build %s || !ros_plugins_minimal

package plugins

import _ %q
`, importTagName(name), pluginImportPrefix+name)
}

// InsertKnownPlugin adds name to the KnownPlugins composite literal in
// catalog.go content, keeping the list sorted. The insertion point is located
// through go/ast but applied to the original source text, so unrelated
// declarations, comments, and formatting survive untouched. Duplicate names
// are an error: a duplicate catalog entry would corrupt known/omitted
// reporting.
func InsertKnownPlugin(content, name string) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "catalog.go", content, parser.ParseComments)
	if err != nil {
		return "", fmt.Errorf("parse catalog.go: %w", err)
	}
	lit := knownPluginsLiteral(file)
	if lit == nil {
		return "", fmt.Errorf("KnownPlugins literal not found in catalog.go")
	}

	insertAt := -1 // byte offset in content
	insertText := ""
	for _, elt := range lit.Elts {
		bl, ok := elt.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			return "", fmt.Errorf("KnownPlugins must contain only string literals")
		}
		value, err := strconv.Unquote(bl.Value)
		if err != nil {
			return "", fmt.Errorf("KnownPlugins contains invalid string literal %s: %w", bl.Value, err)
		}
		if value == name {
			return "", fmt.Errorf("plugin %q is already in KnownPlugins", name)
		}
		if insertAt == -1 && value > name {
			offset := fset.Position(bl.Pos()).Offset
			insertAt, insertText = insertionBefore(content, offset, bl.Value, name)
		}
	}
	if insertAt == -1 {
		offset := fset.Position(lit.Rbrace).Offset
		insertAt, insertText = insertionAtEnd(content, lit, fset, offset, name)
	}
	if insertAt < 0 || insertAt > len(content) {
		return "", fmt.Errorf("cannot locate KnownPlugins insertion point")
	}
	return content[:insertAt] + insertText + content[insertAt:], nil
}

// knownPluginsLiteral finds the []string literal assigned to KnownPlugins.
func knownPluginsLiteral(file *ast.File) *ast.CompositeLit {
	var out *ast.CompositeLit
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range vs.Names {
				if ident.Name != "KnownPlugins" || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.CompositeLit); ok {
					out = lit
				}
			}
		}
	}
	return out
}

// insertionBefore places name on its own line before an element that starts a
// line; otherwise it inserts inline. Line insertion keeps the repo's one-name-
// per-line catalog shape; inline insertion keeps unusual but valid literals
// parseable.
func insertionBefore(content string, offset int, existingLiteral, name string) (int, string) {
	lineStart := strings.LastIndex(content[:offset], "\n") + 1
	lineEnd := len(content)
	if next := strings.IndexByte(content[offset:], '\n'); next >= 0 {
		lineEnd = offset + next
	}
	quoted := strconv.Quote(name)
	if strings.TrimSpace(content[lineStart:offset]) == "" {
		rest := strings.TrimSpace(content[offset:lineEnd])
		if rest == existingLiteral || rest == existingLiteral+"," {
			indent := content[lineStart:offset]
			return lineStart, indent + quoted + ",\n"
		}
	}
	return offset, quoted + ", "
}

// insertionAtEnd appends name before the closing brace, preserving the
// literal's line style.
func insertionAtEnd(content string, lit *ast.CompositeLit, fset *token.FileSet, offset int, name string) (int, string) {
	lineStart := strings.LastIndex(content[:offset], "\n") + 1
	quoted := strconv.Quote(name)

	if strings.TrimSpace(content[lineStart:offset]) == "" {
		indent := "\t"
		if n := len(lit.Elts); n > 0 {
			last := lit.Elts[n-1]
			lastOffset := fset.Position(last.Pos()).Offset
			lastLineStart := strings.LastIndex(content[:lastOffset], "\n") + 1
			indent = content[lastLineStart:lastOffset]
		}
		return lineStart, indent + quoted + ",\n"
	}

	before := strings.TrimRight(content[:offset], " \t")
	switch {
	case strings.HasSuffix(before, "{"):
		return offset, quoted
	case strings.HasSuffix(before, ","):
		return offset, quoted + ", "
	default:
		return offset, ", " + quoted
	}
}

func readFile(path string) (string, error) {
	b, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: explicit CLI-supplied path
	if err != nil {
		return "", err
	}
	return string(b), nil
}
