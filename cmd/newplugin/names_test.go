package main

import (
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateName(t *testing.T) {
	t.Parallel()
	assert.NoError(t, ValidateName("machineset"))
	assert.NoError(t, ValidateName("foo-bar"))
	assert.Error(t, ValidateName(""))
	assert.Error(t, ValidateName("Foo"))
	assert.Error(t, ValidateName("1bad"))
	assert.Error(t, ValidateName("example"))
	assert.Error(t, ValidateName("foo--bar"))
	assert.Error(t, ValidateName("foo-"))
}

func TestPackageAndTypeName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "clusterquota", PackageName("cluster-quota"))
	assert.Equal(t, "ClusterQuotaPlugin", TypeName("cluster-quota"))
	assert.Equal(t, "machineset", PackageName("machineset"))
	assert.Equal(t, "MachinesetPlugin", TypeName("machineset"))
}

func TestGenerateImportFile(t *testing.T) {
	t.Parallel()
	out := generateImportFile("foo-bar")
	assert.Contains(t, out, "//go:build ros_plugin_foo_bar || !ros_plugins_minimal")
	assert.Contains(t, out, `import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/foo-bar"`)
	assert.Contains(t, out, "package plugins")
	assert.NotContains(t, out, "MarkAggregatorLinked",
		"only the unconditional container/namespace import files set the linkage flag")
	if _, err := parser.ParseFile(token.NewFileSet(), "import_foo_bar.go", out, parser.ParseComments); err != nil {
		t.Fatalf("generated import file does not parse: %v\n%s", err, out)
	}
}

func TestGenerateDefaultTraits(t *testing.T) {
	t.Parallel()
	traits, err := parseTraits("")
	require.NoError(t, err)
	o := Options{Name: "demo", Phase: 1, PhaseStr: "produce", Priority: 50, Traits: traits, Module: defaultModule}
	src := generatePluginGo(o)
	assert.Contains(t, src, "package demo")
	assert.Contains(t, src, "func (p *DemoPlugin) RegisterRoutes")
	assert.Contains(t, src, "func (p *DemoPlugin) RetentionTables")
	assert.Contains(t, src, "plugin.EnabledFor(p.Name())")
	// TermProvider commented by default
	assert.Contains(t, src, "// func (p *DemoPlugin) DefaultTerms()")
	assert.Contains(t, src, "MigrationProvider RESERVED")
	assert.Contains(t, src, "// func (p *DemoPlugin) OwnedTables()")
	assert.NotContains(t, src, "\nfunc (p *DemoPlugin) OwnedTables()")
}

func TestGenerateExtraTraits(t *testing.T) {
	t.Parallel()
	traits, err := parseTraits("csv,terms")
	require.NoError(t, err)
	o := Options{Name: "foo-bar", Phase: 2, PhaseStr: "enrich", Priority: 20, Traits: traits, Module: defaultModule}
	src := generatePluginGo(o)
	assert.Contains(t, src, "package foobar")
	assert.Contains(t, src, "type FooBarPlugin struct")
	assert.Contains(t, src, `return "foo-bar"`)
	assert.Contains(t, src, "plugin.PhaseEnrich")
	assert.Contains(t, src, "return 20")
	assert.Contains(t, src, "func (p *FooBarPlugin) SupportedCSVTypes()")
	assert.Contains(t, src, "func (p *FooBarPlugin) DefaultTerms()")
	assert.Contains(t, src, "// func (p *FooBarPlugin) HookAfterCSVTypes()")
}

func TestBuildPlanDryRunAndApply(t *testing.T) {
	root := t.TempDir()
	// Minimal fake repo: the aggregator directory and the catalog are the only
	// pre-existing files the scaffolder needs.
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/redhatinsights/ros-ocp-backend\n"), 0o600))
	pluginsDir := filepath.Join(root, "internal", "plugins")
	require.NoError(t, os.MkdirAll(pluginsDir, 0o750))
	pluginDir := filepath.Join(root, "internal", "plugin")
	require.NoError(t, os.MkdirAll(pluginDir, 0o750))
	catalogPath := filepath.Join(pluginDir, "catalog.go")
	require.NoError(t, os.WriteFile(catalogPath, []byte(`package plugin

// KnownPlugins is the build-time universe.
var KnownPlugins = []string{
	"container",
	"vm",
}
`), 0o600))

	plan, err := BuildPlan(root, "zzz-demo", "produce", 50, "")
	require.NoError(t, err)
	_, err = os.Stat(plan.PluginDir)
	assert.True(t, os.IsNotExist(err))
	assert.Equal(t, filepath.Join(pluginsDir, "import_zzz_demo.go"), plan.ImportPath)
	assert.Contains(t, plan.ImportGo, "//go:build ros_plugin_zzz_demo || !ros_plugins_minimal")
	assert.Contains(t, plan.ImportGo, `import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/zzz-demo"`)
	assert.NotContains(t, plan.ImportGo, "MarkAggregatorLinked")
	require.NoError(t, plan.Apply())
	_, err = os.Stat(plan.PluginGoPath)
	require.NoError(t, err)
	_, err = os.Stat(plan.PluginTestPath)
	require.NoError(t, err)
	_, err = os.Stat(plan.ImportPath)
	require.NoError(t, err)

	s, err := readFile(catalogPath)
	require.NoError(t, err)
	assert.Contains(t, s, `"zzz-demo"`)
	assert.Less(t, strings.Index(s, `"container"`), strings.Index(s, `"vm"`))
	assert.Less(t, strings.Index(s, `"vm"`), strings.Index(s, `"zzz-demo"`))
	assert.Contains(t, s, "// KnownPlugins is the build-time universe.",
		"the catalog edit must preserve comments")

	_, err = BuildPlan(root, "zzz-demo", "produce", 50, "")
	assert.Error(t, err) // conflict
}

func TestInsertKnownPlugin_SortedPreservesFile(t *testing.T) {
	t.Parallel()
	in := `// Package plugin docs.
package plugin

import "sort"

// KnownPlugins is the build-time universe.
var KnownPlugins = []string{
	"container",
	"vm",
}

var other = map[string]bool{"keep": true}

func helper() { _ = sort.Strings }
`
	out, err := InsertKnownPlugin(in, "kafka")
	require.NoError(t, err)
	assert.Contains(t, out, "// KnownPlugins is the build-time universe.")
	assert.Contains(t, out, `var other = map[string]bool{"keep": true}`)
	assert.Contains(t, out, "func helper() { _ = sort.Strings }")
	assert.Less(t, strings.Index(out, `"container"`), strings.Index(out, `"kafka"`))
	assert.Less(t, strings.Index(out, `"kafka"`), strings.Index(out, `"vm"`))
	if _, err := parser.ParseFile(token.NewFileSet(), "catalog.go", out, parser.ParseComments); err != nil {
		t.Fatalf("catalog does not parse after insertion: %v\n%s", err, out)
	}

	dup, err := InsertKnownPlugin(out, "kafka")
	assert.Error(t, err)
	assert.Empty(t, dup)
}

func TestInsertKnownPlugin_OneLineLiteral(t *testing.T) {
	t.Parallel()
	out, err := InsertKnownPlugin(`package plugin

var KnownPlugins = []string{"container", "vm"}
`, "kafka")
	require.NoError(t, err)
	assert.Equal(t, `package plugin

var KnownPlugins = []string{"container", "kafka", "vm"}
`, out)

	out, err = InsertKnownPlugin(`package plugin

var KnownPlugins = []string{"container", "vm"}
`, "zzz")
	require.NoError(t, err)
	assert.Equal(t, `package plugin

var KnownPlugins = []string{"container", "vm", "zzz"}
`, out)
}

func TestInsertKnownPlugin_RealCatalog(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "internal", "plugin", "catalog.go")
	content, err := readFile(path)
	require.NoError(t, err)

	out, err := InsertKnownPlugin(content, "zzz-probe")
	require.NoError(t, err)

	before, err := parser.ParseFile(token.NewFileSet(), path, content, parser.ParseComments)
	require.NoError(t, err)
	after, err := parser.ParseFile(token.NewFileSet(), path, out, parser.ParseComments)
	require.NoError(t, err)
	assert.Len(t, after.Imports, len(before.Imports))

	// The real catalog is gofmt-formatted; the insertion must be too.
	formatted, err := format.Source([]byte(out))
	require.NoError(t, err)
	assert.Equal(t, string(formatted), out, "catalog insertion must preserve gofmt layout")

	values := knownPluginValues(t, out)
	original := knownPluginValues(t, content)
	assert.Len(t, values, len(original)+1)
	assert.Contains(t, values, "zzz-probe")
	assert.True(t, sort.StringsAreSorted(values), "KnownPlugins must stay sorted: %v", values)
	for _, name := range original {
		assert.Contains(t, values, name)
	}
}

func TestInsertKnownPlugin_Errors(t *testing.T) {
	t.Parallel()
	_, err := InsertKnownPlugin("package plugin\n\nvar KnownPlugins = []string{\n", "vm")
	assert.Error(t, err)

	_, err = InsertKnownPlugin("package plugin\n\nvar Other = []string{\"vm\"}\n", "vm")
	assert.Error(t, err)

	_, err = InsertKnownPlugin("package plugin\n\nvar KnownPlugins = []string{\"vm\", 3}\n", "aaa")
	assert.Error(t, err)
}

// #1082: `newplugin type` passed the pattern, wrote `package type` into every
// generated file and had already added the blank import, so `go build ./...`
// failed and internal/plugins stayed broken until the run was reverted.
func TestValidateName_RejectsGoKeywords(t *testing.T) {
	t.Parallel()
	for _, kw := range []string{
		"type", "func", "var", "const", "map", "chan", "go", "defer", "select",
		"range", "interface", "struct", "package", "import", "return", "if",
		"else", "for", "switch", "case", "default", "break", "continue",
		"fallthrough", "goto",
	} {
		assert.Error(t, ValidateName(kw), "%q is a Go keyword and cannot be a package name", kw)
	}
	// Keywords are only rejected as whole words: a name that merely starts with
	// one is a legal package.
	for _, ok := range []string{"typewriter", "gopher", "ranger", "maptile"} {
		assert.NoError(t, ValidateName(ok), "%q is a legal package name", ok)
	}
}

// The generated import filename must not end in a suffix Go treats specially:
// a _test file is test-only, and _<GOOS>/_<GOARCH> files are implicitly
// build-constrained (review focus #5).
func TestValidateImportFilename_RejectsSpecialFilenameSuffixes(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"test", "foo-test", "linux", "foo-linux", "foo-amd64", "foo-arm64",
		"foo-386", "foo-wasip1", "foo-wasm", "foo-zos", "foo-ppc64le",
	} {
		assert.Error(t, validateImportFilename(bad), "%q must not generate a Go-special filename", bad)
	}
	for _, ok := range []string{
		"foo-bar", "contest", "latest", "foo-testable", "linuxoid",
		"linux-tools", "foo-amd64-tools", "armchair", "darwinian",
	} {
		assert.NoError(t, validateImportFilename(ok), "%q has a safe import filename", ok)
	}
}

// The rejection belongs to the scaffold path: BuildPlan must fail before it
// stats or writes anything, even when the repo root is empty.
func TestBuildPlan_RejectsUnsafeImportFilename(t *testing.T) {
	t.Parallel()
	_, err := BuildPlan(t.TempDir(), "foo-linux", "produce", 50, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "import_foo_linux.go")
}

func knownPluginValues(t *testing.T, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "catalog.go", src, parser.ParseComments)
	require.NoError(t, err)
	lit := knownPluginsLiteral(file)
	require.NotNil(t, lit)
	out := make([]string, 0, len(lit.Elts))
	for _, elt := range lit.Elts {
		bl, ok := elt.(*ast.BasicLit)
		require.True(t, ok)
		value, err := strconv.Unquote(bl.Value)
		require.NoError(t, err)
		out = append(out, value)
	}
	return out
}
