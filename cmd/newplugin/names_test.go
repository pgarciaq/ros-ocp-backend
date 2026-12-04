package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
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
	assert.Error(t, ValidateName("kruize"))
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

func TestInsertBlankImportSorted(t *testing.T) {
	t.Parallel()
	in := `package plugins

import (
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
)
`
	out, err := InsertBlankImport(in, "aaa")
	require.NoError(t, err)
	assert.Contains(t, out, `plugins/aaa"`)
	// aaa before container
	assert.Less(t, strings.Index(out, "plugins/aaa"), strings.Index(out, "plugins/container"))

	out2, err := InsertBlankImport(out, "aaa")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out2, `plugins/aaa"`))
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
	assert.Contains(t, src, "return \"foo-bar\"")
	assert.Contains(t, src, "plugin.PhaseEnrich")
	assert.Contains(t, src, "return 20")
	assert.Contains(t, src, "func (p *FooBarPlugin) SupportedCSVTypes()")
	assert.Contains(t, src, "func (p *FooBarPlugin) DefaultTerms()")
	assert.Contains(t, src, "// func (p *FooBarPlugin) HookAfterCSVTypes()")
}

func TestBuildPlanDryRunAndApply(t *testing.T) {
	root := t.TempDir()
	// Minimal fake repo
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/redhatinsights/ros-ocp-backend\n"), 0o600))
	pluginsDir := filepath.Join(root, "internal", "plugins")
	require.NoError(t, os.MkdirAll(pluginsDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, "plugins.go"), []byte(`package plugins

import (
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/vm"
)
`), 0o600))

	plan, err := BuildPlan(root, "zzz-demo", "produce", 50, "")
	require.NoError(t, err)
	_, err = os.Stat(plan.PluginDir)
	assert.True(t, os.IsNotExist(err))
	require.NoError(t, plan.Apply())
	_, err = os.Stat(plan.PluginGoPath)
	require.NoError(t, err)
	_, err = os.Stat(plan.PluginTestPath)
	require.NoError(t, err)

	updated, err := os.ReadFile(plan.PluginsGoPath)
	require.NoError(t, err)
	assert.Contains(t, string(updated), `plugins/zzz-demo"`)
	// sorted: container, vm, zzz-demo
	s := string(updated)
	assert.Less(t, strings.Index(s, "container"), strings.Index(s, "zzz-demo"))

	_, err = BuildPlan(root, "zzz-demo", "produce", 50, "")
	assert.Error(t, err) // conflict
}

// #1082: the regex rebuild dropped every import in the registration block that
// it did not recognise — a named import, a blank import from another module, a
// differently indented line — while inserting the new one, so the build broke
// or a plugin silently unregistered. The AST edit must keep all of them.
func TestInsertBlankImport_PreservesUnrecognizedImports(t *testing.T) {
	t.Parallel()
	in := `package plugins

import (
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"
	// keep this comment with the named import
	astutil "example.com/other/thing"
	_ "github.com/other/module/registration"
	   _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/vm"
)
`
	out, err := InsertBlankImport(in, "kafka")
	require.NoError(t, err)
	for _, want := range []string{
		`_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"`,
		`astutil "example.com/other/thing"`,
		`_ "github.com/other/module/registration"`,
		`_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/vm"`,
		`_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/kafka"`,
		`// keep this comment with the named import`,
	} {
		assert.Contains(t, out, want, "the scaffold must not drop %q", want)
	}
	// The result must still be valid Go, not just a string that looks right.
	if _, err := parser.ParseFile(token.NewFileSet(), "plugins.go", out, parser.ParseComments); err != nil {
		t.Fatalf("scaffolded plugins.go does not parse: %v\n%s", err, out)
	}
	// The new plugin import joins the registration group in sorted position.
	assert.Less(t, strings.Index(out, "plugins/container"), strings.Index(out, "plugins/kafka"))
	assert.Less(t, strings.Index(out, "plugins/kafka"), strings.Index(out, "plugins/vm"))
}

// The real registration file survives an insertion with every import intact.
func TestInsertBlankImport_RealRegistrationFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "internal", "plugins", "plugins.go")
	content, err := readFile(path)
	require.NoError(t, err)

	out, err := InsertBlankImport(content, "zzz-probe")
	require.NoError(t, err)

	before, err := parser.ParseFile(token.NewFileSet(), path, content, parser.ParseComments)
	require.NoError(t, err)
	reread := func(src string) map[string]bool {
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments)
		require.NoError(t, err)
		have := map[string]bool{}
		for _, imp := range f.Imports {
			have[imp.Path.Value] = true
		}
		return have
	}
	after := reread(out)
	for _, imp := range before.Imports {
		assert.True(t, after[imp.Path.Value], "import %s was dropped by the scaffold", imp.Path.Value)
	}
	assert.Len(t, after, len(before.Imports)+1)
	assert.True(t, after[`"github.com/redhatinsights/ros-ocp-backend/internal/plugins/zzz-probe"`])
}

// A single unparenthesized import is still a registration block once a second
// plugin is added.
func TestInsertBlankImport_SingleUnparenthesizedImport(t *testing.T) {
	t.Parallel()
	in := `package plugins

import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"
`
	out, err := InsertBlankImport(in, "vm")
	require.NoError(t, err)
	f, err := parser.ParseFile(token.NewFileSet(), "plugins.go", out, parser.ParseComments)
	require.NoError(t, err, "result must parse:\n%s", out)
	assert.Len(t, f.Imports, 2)
}

func TestInsertBlankImport_UnparsableContent(t *testing.T) {
	t.Parallel()
	_, err := InsertBlankImport("package plugins\n\nimport (\n", "vm")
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
