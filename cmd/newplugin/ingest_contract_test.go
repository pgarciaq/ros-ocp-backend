package main

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGeneratedIngestSignaturesMatchPluginInterfaces is the #1168 guard: the
// generated package asserts plugin.CSVIngestor / plugin.IngestHook in its test
// file, so a stale method signature compiles under `go build` but fails `go
// vet`. Join both generated signatures to the canonical interfaces here.
func TestGeneratedIngestSignaturesMatchPluginInterfaces(t *testing.T) {
	traits, err := parseTraits("csv,ingest-hook")
	require.NoError(t, err)
	o := Options{
		Name:     "probeplugin",
		Phase:    1,
		PhaseStr: "produce",
		Priority: 50,
		Traits:   traits,
		Module:   defaultModule,
	}
	src := generatePluginGo(o)

	pluginPath := filepath.Join("..", "..", "internal", "plugin", "plugin.go")
	for _, tc := range []struct {
		iface  string
		method string
	}{
		{iface: "CSVIngestor", method: "IngestCSV"},
		{iface: "IngestHook", method: "AfterIngest"},
	} {
		want := interfaceMethodSignature(t, pluginPath, tc.iface, tc.method)
		got := generatedMethodSignature(t, src, tc.method)
		// The interface is declared inside package plugin; the scaffold lives in
		// a different package and therefore qualifies the type.
		got = strings.ReplaceAll(got, "plugin.IngestResult", "IngestResult")
		assert.Equal(t, want, got, "%s.%s drifted in the scaffold", tc.iface, tc.method)
	}

	assert.NotContains(t, src, "internal/ingestion",
		"the generated plugin uses plugin.IngestResult and must not import ingestion")
}

// The commented trait blocks are the default authoring path too: a new plugin
// starts from these examples before any optional trait is uncommented.
func TestDefaultScaffoldHasNoRetiredMetricRowSignatures(t *testing.T) {
	traits, err := parseTraits("")
	require.NoError(t, err)
	src := generatePluginGo(Options{
		Name:     "probeplugin",
		Phase:    1,
		PhaseStr: "produce",
		Priority: 50,
		Traits:   traits,
		Module:   defaultModule,
	})

	assert.NotContains(t, src, "[]ingestion.MetricRow")
	assert.NotContains(t, src, "AfterIngest(ctx context.Context, pool *pgxpool.Pool, rows")
}

func interfaceMethodSignature(t *testing.T, path, interfaceName, methodName string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	require.NoError(t, err)

	var signature string
	ast.Inspect(file, func(node ast.Node) bool {
		typeSpec, ok := node.(*ast.TypeSpec)
		if !ok || typeSpec.Name.Name != interfaceName {
			return true
		}
		iface, ok := typeSpec.Type.(*ast.InterfaceType)
		if !ok {
			return false
		}
		for _, field := range iface.Methods.List {
			for _, name := range field.Names {
				if name.Name == methodName {
					signature = formatNode(t, fset, field.Type)
				}
			}
		}
		return false
	})
	require.NotEmpty(t, signature, "%s.%s not found in %s", interfaceName, methodName, path)
	return signature
}

func generatedMethodSignature(t *testing.T, src, methodName string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "plugin.go", src, 0)
	require.NoError(t, err)

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != methodName {
			continue
		}
		return formatNode(t, fset, fn.Type)
	}
	t.Fatalf("generated method %s not found", methodName)
	return ""
}

func formatNode(t *testing.T, fset *token.FileSet, node any) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, format.Node(&buf, fset, node))
	return buf.String()
}
