package docsgen

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestIngestHookSignatureDocsMatchCanonical is the #1168 guard: the
// architecture page is a teaching surface, so its AfterIngest declaration must
// be the one the compiler enforces. Derive the expected signature from the
// interface instead of pinning a copy that can drift independently.
func TestIngestHookSignatureDocsMatchCanonical(t *testing.T) {
	canonical := "AfterIngest" + strings.TrimPrefix(
		interfaceMethodFuncType(t, filepath.Join(repoRoot, "internal/plugin/plugin.go"), "IngestHook", "AfterIngest"),
		"func",
	)

	matches := 0
	err := filepath.WalkDir(filepath.Join(repoRoot, "docs-site"), func(path string, entry fs.DirEntry, err error) error {
		require.NoError(t, err)
		if entry.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: docs files discovered under the fixed repo docs tree
		require.NoError(t, err)
		for lineNo, line := range strings.Split(string(data), "\n") {
			idx := strings.Index(line, "AfterIngest(")
			if idx < 0 {
				continue
			}
			matches++
			got := strings.ReplaceAll(strings.TrimSpace(line[idx:]), "plugin.IngestResult", "IngestResult")
			if !strings.HasPrefix(got, canonical) {
				rel, relErr := filepath.Rel(repoRoot, path)
				require.NoError(t, relErr)
				t.Errorf("%s:%d publishes a stale AfterIngest signature\n got: %s\nwant: %s", rel, lineNo+1, got, canonical)
			}
		}
		return nil
	})
	require.NoError(t, err)
	require.Positive(t, matches, "the docs scan found no AfterIngest declaration; the guard is not checking anything")
}

// TestPluginReferencePagesMatchStreamingDigestOwnership guards the #1168
// ownership correction. On the production streaming container path the
// pipeline writes node/GPU digests; the hooks see an empty Rows slice and
// return early. The old pages taught the opposite.
func TestPluginReferencePagesMatchStreamingDigestOwnership(t *testing.T) {
	pages := []string{
		"docs-site/plugin-reference/gpu.md",
		"docs-site/plugin-reference/node.md",
		"docs-site/plugin-reference/index.md",
	}
	for _, rel := range pages {
		data, err := os.ReadFile(filepath.Join(repoRoot, rel)) //nolint:gosec // G304: fixed repo-relative docs page
		require.NoError(t, err)
		page := string(data)
		requireSubstring(t, rel, page, "streaming pipeline", "must name the streaming pipeline as digest writer")
		requireSubstring(t, rel, page, "Rows", "must explain the Rows boundary")
	}

	retired := map[string][]string{
		"docs-site/plugin-reference/gpu.md": {
			"upserts `gpu_container_digests`",
		},
		"docs-site/plugin-reference/node.md": {
			"hook derives node digests",
			"Yes — extracts node capacity/usage after container CSV",
			"After container ingest, upsert node allocatable",
		},
		"docs-site/plugin-reference/index.md": {
			"CSVs: node hook derives node digests",
			"CSVs (hook) + recs (MIG history",
			"observer reads container rows via hook",
		},
	}
	for rel, claims := range retired {
		data, err := os.ReadFile(filepath.Join(repoRoot, rel)) //nolint:gosec // G304: fixed repo-relative docs page
		require.NoError(t, err)
		for _, claim := range claims {
			if strings.Contains(string(data), claim) {
				t.Errorf("%s restored the retired hook-owned streaming write claim %q", rel, claim)
			}
		}
	}
}

func TestPluginTraitsPageMatchesStreamingDigestOwnership(t *testing.T) {
	const rel = "docs-site/architecture/plugin-traits.md"
	data, err := os.ReadFile(filepath.Join(repoRoot, rel))
	require.NoError(t, err)
	page := string(data)

	requireSubstring(t, rel, page, "streaming pipeline", "must name the streaming pipeline as digest writer")
	requireSubstring(t, rel, page, "Rows", "must explain the Rows boundary")
	if strings.Contains(page, "Classic pattern: `gpu` and `node` hook after `container` CSV to upsert domain digests") {
		t.Errorf("%s still teaches the retired hook-owned streaming write pattern", rel)
	}
}

func requireSubstring(t *testing.T, page, body, want, why string) {
	t.Helper()
	if !strings.Contains(body, want) {
		t.Errorf("%s %s (missing %q)", page, why, want)
	}
}

func interfaceMethodFuncType(t *testing.T, path, interfaceName, methodName string) string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	require.NoError(t, err)

	var funcType *ast.FuncType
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
					funcType, _ = field.Type.(*ast.FuncType)
				}
			}
		}
		return false
	})
	require.NotNil(t, funcType, "%s.%s not found in %s", interfaceName, methodName, path)

	var buf bytes.Buffer
	require.NoError(t, format.Node(&buf, fset, funcType))
	return buf.String()
}
