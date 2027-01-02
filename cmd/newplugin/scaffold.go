package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const defaultModule = "github.com/redhatinsights/ros-ocp-backend"

// specialFilenameSuffixes are the final-token suffixes Go treats specially:
// _test.go files are test-only, and _<GOOS>.go / _<GOARCH>.go files are
// implicitly build-constrained. These are go/build's filename-matching lists
// (past, present and future names), which only grow, so a generated import
// file ending in one would silently disappear from some builds.
var specialFilenameSuffixes = func() map[string]struct{} {
	out := map[string]struct{}{"test": {}}
	for _, s := range strings.Fields("aix android darwin dragonfly freebsd hurd illumos ios js linux nacl netbsd openbsd plan9 solaris wasip1 windows zos") {
		out[s] = struct{}{}
	}
	for _, s := range strings.Fields("386 amd64 amd64p32 arm armbe arm64 arm64be loong64 mips mipsle mips64 mips64le mips64p32 mips64p32le ppc ppc64 ppc64le riscv riscv64 s390 s390x sparc sparc64 wasm") {
		out[s] = struct{}{}
	}
	return out
}()

// Plan is the set of filesystem actions the scaffolder will perform.
type Plan struct {
	Opts           Options
	PluginDir      string
	PluginGoPath   string
	PluginTestPath string
	ImportPath     string
	CatalogPath    string
	PluginGo       string
	PluginTestGo   string
	ImportGo       string
	CatalogNext    string
}

// validateImportFilename rejects names whose generated aggregator file Go
// would treat specially. Hyphens become underscores in the filename, so e.g.
// foo-linux would be a linux-only file and foo-test a test file.
func validateImportFilename(name string) error {
	stem := strings.ReplaceAll(name, "-", "_")
	suffix := stem
	if i := strings.LastIndexByte(stem, '_'); i >= 0 {
		suffix = stem[i+1:]
	}
	if _, unsafe := specialFilenameSuffixes[suffix]; unsafe {
		return fmt.Errorf("NAME %q would generate %s, whose _%s suffix Go treats specially (test/GOOS/GOARCH); choose a different name",
			name, importFileName(name), suffix)
	}
	return nil
}

// BuildPlan validates options and prepares file contents without writing.
func BuildPlan(repoRoot string, name, phaseStr string, priority int, traitsCSV string) (*Plan, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if err := validateImportFilename(name); err != nil {
		return nil, err
	}
	phase, phaseLabel, err := parsePhase(phaseStr)
	if err != nil {
		return nil, err
	}
	if priority < 0 {
		return nil, fmt.Errorf("PRIORITY must be >= 0 (got %d)", priority)
	}
	traits, err := parseTraits(traitsCSV)
	if err != nil {
		return nil, err
	}

	pluginDir := filepath.Join(repoRoot, "internal", "plugins", name)
	if st, err := os.Stat(pluginDir); err == nil && st.IsDir() {
		return nil, fmt.Errorf("plugin directory already exists: %s", pluginDir)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	importPath := filepath.Join(repoRoot, "internal", "plugins", importFileName(name))
	if _, err := os.Stat(importPath); err == nil {
		return nil, fmt.Errorf("plugin import file already exists: %s", importPath)
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	catalogPath := filepath.Join(repoRoot, "internal", "plugin", "catalog.go")
	catalog, err := readFile(catalogPath)
	if err != nil {
		return nil, fmt.Errorf("read catalog.go: %w", err)
	}
	catalogNext, err := InsertKnownPlugin(catalog, name)
	if err != nil {
		return nil, err
	}

	o := Options{
		Name:     name,
		Phase:    phase,
		PhaseStr: phaseLabel,
		Priority: priority,
		Traits:   traits,
		Module:   defaultModule,
	}

	return &Plan{
		Opts:           o,
		PluginDir:      pluginDir,
		PluginGoPath:   filepath.Join(pluginDir, "plugin.go"),
		PluginTestPath: filepath.Join(pluginDir, "plugin_test.go"),
		ImportPath:     importPath,
		CatalogPath:    catalogPath,
		PluginGo:       generatePluginGo(o),
		PluginTestGo:   generatePluginTestGo(o),
		ImportGo:       generateImportFile(name),
		CatalogNext:    catalogNext,
	}, nil
}

// Apply writes the plan to disk.
func (p *Plan) Apply() error {
	if err := os.MkdirAll(p.PluginDir, 0o755); err != nil { //nolint:gosec // G301: generated plugin source tree follows repo 0755 dirs
		return err
	}
	if err := os.WriteFile(p.PluginGoPath, []byte(p.PluginGo), 0o644); err != nil { //nolint:gosec // G306: generated Go source follows repo 0644 files
		return err
	}
	if err := os.WriteFile(p.PluginTestPath, []byte(p.PluginTestGo), 0o644); err != nil { //nolint:gosec // G306: generated Go source follows repo 0644 files
		return err
	}
	if err := os.WriteFile(p.ImportPath, []byte(p.ImportGo), 0o644); err != nil { //nolint:gosec // G306: generated Go source follows repo 0644 files
		return err
	}
	if err := os.WriteFile(p.CatalogPath, []byte(p.CatalogNext), 0o644); err != nil { //nolint:gosec // G306: generated Go source follows repo 0644 files
		return err
	}
	return nil
}

func (p *Plan) summarize(dryRun bool) string {
	var b string
	prefix := "Will create"
	if !dryRun {
		prefix = "Created"
	}
	b += fmt.Sprintf("%s:\n", prefix)
	b += fmt.Sprintf("  %s\n", p.PluginGoPath)
	b += fmt.Sprintf("  %s\n", p.PluginTestPath)
	b += fmt.Sprintf("  %s (tagged blank import)\n", p.ImportPath)
	b += fmt.Sprintf("Update:\n  %s (KnownPlugins += %q, sorted)\n", p.CatalogPath, p.Opts.Name)
	b += fmt.Sprintf("\nPackage: %s\nType:    %s\nPhase:   %s (%d)\nPriority: %d\n",
		p.Opts.packageName(), p.Opts.typeName(), p.Opts.PhaseStr, p.Opts.Phase, p.Opts.Priority)
	b += "Live traits: Plugin"
	for _, t := range allOptionalTraits {
		if p.Opts.Traits[t] {
			b += ", " + t
		}
	}
	b += "\n"
	return b
}
