//go:build !ros_plugins_minimal

package plugin_test

import (
	"bytes"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	// The real production aggregator, so All() is the compiled-in set.
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
)

const aggregatorImportPrefix = "github.com/redhatinsights/ros-ocp-backend/internal/plugins/"

// registeredAtInit snapshots the production registry before any test can call
// resetRegistry (the package's TestMain clears the linkage flag, not the
// registry). Without the snapshot, test order would let a registry-mechanics
// test empty All() before this gate runs.
var registeredAtInit = func() []string {
	all := plugin.All()
	names := make([]string, 0, len(all))
	for _, p := range all {
		names = append(names, p.Name())
	}
	sort.Strings(names)
	return names
}()

// TestAggregatorImportFiles_MatchCatalogAndRegistry is the #1239 consistency
// gate: the compile-time catalog, the per-plugin import files, and the live
// registry must be the same set. A missing import file, an extra one, a
// misspelled blank import, or a catalog entry without a registration path all
// fail here. It runs untagged, where the full production set is compiled in.
func TestAggregatorImportFiles_MatchCatalogAndRegistry(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "plugins", "import_*.go"))
	require.NoError(t, err)
	require.NotEmpty(t, files,
		"no internal/plugins/import_*.go files matched; the consistency gate must not pass on an empty glob")

	fromFiles := make([]string, 0, len(files))
	for _, path := range files {
		base := filepath.Base(path)
		stem := strings.TrimSuffix(strings.TrimPrefix(base, "import_"), ".go")
		require.NotEmpty(t, stem, "%s has no plugin name in its filename", path)
		name := strings.ReplaceAll(stem, "_", "-")
		requireSingleBlankImport(t, path, aggregatorImportPrefix+name)
		fromFiles = append(fromFiles, name)
	}
	sort.Strings(fromFiles)

	catalog := append([]string(nil), plugin.KnownPlugins...)
	require.NotEmpty(t, catalog, "KnownPlugins is empty")
	require.True(t, sort.StringsAreSorted(catalog), "KnownPlugins must stay sorted: %v", catalog)

	registered := registeredAtInit
	require.NotEmpty(t, registered, "no plugins registered at init; the aggregator import is missing")

	// selectedByGo is the authoritative set: it is what the compiler includes
	// in an untagged build, not what happens to be on disk. A file can keep a
	// valid name/blank import and still be excluded by a bad build constraint;
	// only the compiler's selection catches that.
	selected := selectedUntaggedImportNames(t)

	assert.Equal(t, catalog, fromFiles,
		"KnownPlugins and the import files on disk must name the same plugins")
	assert.Equal(t, catalog, selected,
		"KnownPlugins and the Go-selected untagged aggregator files must match; a constraint-excluded file must not pass")
	assert.Equal(t, fromFiles, selected,
		"every import file on disk must be selected by an untagged build")
	assert.Equal(t, catalog, registered,
		"KnownPlugins and the registered plugin set must match; a leaf import in this test binary must not hide a missing import file")
}

// selectedUntaggedImportNames asks the Go command for the aggregator's real
// untagged file set. -tags= on the command line overrides GOFLAGS (including a
// persisted go env -w GOFLAGS), so this stays an untagged check even when the
// test invocation itself carries tags.
func selectedUntaggedImportNames(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-tags=", "-f",
		`{{range .GoFiles}}{{printf "%s\n" .}}{{end}}`, "./internal/plugins") //nolint:gosec // G204: fixed go-list argv; the package path is a literal.
	cmd.Dir = filepath.Join("..", "..")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "go list must select the untagged aggregator: %s", stderr.String())

	var names []string
	for _, file := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		file = strings.TrimSpace(file)
		if !strings.HasPrefix(file, "import_") || !strings.HasSuffix(file, ".go") {
			continue
		}
		stem := strings.TrimSuffix(strings.TrimPrefix(file, "import_"), ".go")
		names = append(names, strings.ReplaceAll(stem, "_", "-"))
	}
	sort.Strings(names)
	require.NotEmpty(t, names, "go list selected no aggregator import files")
	return names
}

func requireSingleBlankImport(t *testing.T, path, want string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	require.NoError(t, err, "parse %s", path)

	var blanks []string
	for _, imp := range file.Imports {
		if imp.Name == nil || imp.Name.Name != "_" {
			continue
		}
		path, err := strconv.Unquote(imp.Path.Value)
		require.NoError(t, err)
		blanks = append(blanks, path)
	}
	require.Len(t, blanks, 1, "%s must contain exactly one blank import", path)
	assert.Equal(t, want, blanks[0],
		"%s must blank-import the package its filename names", path)
}
