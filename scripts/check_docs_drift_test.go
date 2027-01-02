package scripts_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const gpuImportPath = "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"

// check-docs-drift.sh derives the production catalog from import_*.go through
// the go/parser helper. A quoted path followed by trailing text, a bare blank
// import outside an import declaration, or an extra import must not satisfy the
// blank-import check.
func TestCheckDocsDrift_RejectsMalformedBlankImport(t *testing.T) {
	valid := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
`
	validWithComment := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu" // leaf registration
`
	malformedLine := `import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu" trailing_garbage`
	malformed := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

` + malformedLine + "\n"
	validPlusMalformed := valid + "\n" + malformedLine + "\n"

	blockCommentGarbage := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu" /* first */ trailing_garbage /* second */
`
	bareOutsideImport := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
`
	wrongPath := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/vm"
`
	extraBlank := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import (
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
)
`
	extraNonBlank := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import (
	"fmt"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
)
`

	for _, tc := range []struct {
		name       string
		importFile string
		wantCode   int
		wantError  string
	}{
		{name: "valid blank import", importFile: valid, wantCode: 0},
		{name: "valid trailing comment", importFile: validWithComment, wantCode: 0},
		{
			name:       "quoted path followed by trailing garbage",
			importFile: malformed,
			wantCode:   1,
			wantError:  "Go parse error",
		},
		{
			name:       "malformed extra line cannot hide behind valid import",
			importFile: validPlusMalformed,
			wantCode:   1,
			wantError:  "Go parse error",
		},
		{
			name:       "block comment cannot swallow trailing garbage",
			importFile: blockCommentGarbage,
			wantCode:   1,
			wantError:  "Go parse error",
		},
		{
			name:       "bare blank import outside an import declaration",
			importFile: bareOutsideImport,
			wantCode:   1,
			wantError:  "Go parse error",
		},
		{
			name:       "path must match the filename-derived plugin",
			importFile: wrongPath,
			wantCode:   1,
			wantError:  "does not match the filename-derived plugin",
		},
		{
			name:       "two blank imports",
			importFile: extraBlank,
			wantCode:   1,
			wantError:  "expected exactly one blank import",
		},
		{
			name:       "unrelated non-blank import",
			importFile: extraNonBlank,
			wantCode:   1,
			wantError:  "unexpected non-blank import",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newDocsDriftFixture(t, tc.importFile)
			out, code := runDocsDrift(t, root)
			if tc.wantCode == 0 {
				require.Zero(t, code, out)
				assert.Contains(t, out, "README plugin table covers gpu")
				assert.Contains(t, out, "development.md Adding a plugin mentions the import-file mechanism")
				return
			}
			require.Equal(t, tc.wantCode, code, out)
			assert.Contains(t, out, "plugin import validation failed")
			assert.Contains(t, out, tc.wantError)
		})
	}
}

// The development-guide wording check must use a real import filename as a
// whole token. A suffix impostor such as import_gpu.goaway, a prefix impostor,
// or the generic placeholder must not satisfy it.
func TestCheckDocsDrift_RequiresRealImportFilename(t *testing.T) {
	valid := `//go:build ros_plugin_gpu || !ros_plugins_minimal

package plugins

import _ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/gpu"
`

	for _, tc := range []struct {
		name      string
		mention   string
		wantCode  int
		wantError string
	}{
		{
			name:     "real filename",
			mention:  "Use internal/plugins/import_gpu.go for the blank import.",
			wantCode: 0,
		},
		{
			name:     "real filename followed by punctuation",
			mention:  "See `internal/plugins/import_gpu.go`, then add the catalog entry.",
			wantCode: 0,
		},
		{
			name:      "suffix impostor",
			mention:   "Use internal/plugins/import_gpu.goaway for the blank import.",
			wantCode:  1,
			wantError: "must mention a real per-plugin import file",
		},
		{
			name:      "prefix impostor",
			mention:   "Use ximport_gpu.go for the blank import.",
			wantCode:  1,
			wantError: "must mention a real per-plugin import file",
		},
		{
			name:      "generic placeholder is not a real filename",
			mention:   "Use internal/plugins/import_<name>.go for the blank import.",
			wantCode:  1,
			wantError: "must mention a real per-plugin import file",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newDocsDriftFixture(t, valid)
			writeFixtureFile(t, root, "docs-site/development.md",
				"### Adding a plugin\n"+tc.mention+"\nDo **not** edit internal/plugin/registry.go.\n")
			out, code := runDocsDrift(t, root)
			if tc.wantCode == 0 {
				require.Zero(t, code, out)
				assert.Contains(t, out, "development.md Adding a plugin mentions the import-file mechanism and warns off registry.go")
				return
			}
			require.Equal(t, tc.wantCode, code, out)
			assert.Contains(t, out, tc.wantError)
		})
	}
}

// No glob match must stay a hard failure: an empty inventory must never read as
// "no plugins to check".
func TestCheckDocsDrift_NoImportFilesFailsClosed(t *testing.T) {
	root := newDocsDriftFixture(t, `package plugins

import _ "`+gpuImportPath+`"
`)
	require.NoError(t, os.Remove(filepath.Join(root, "internal/plugins/import_gpu.go")))

	out, code := runDocsDrift(t, root)
	require.Equal(t, 1, code, out)
	assert.Contains(t, out, "no internal/plugins/import_*.go files found")
}

// A file literally named import_*.go is a glob match, not a valid plugin
// filename. It must fail rather than being treated as a plugin named "*".
func TestCheckDocsDrift_RejectsLiteralGlobFilename(t *testing.T) {
	root := newDocsDriftFixture(t, `package plugins

import _ "`+gpuImportPath+`"
`)
	require.NoError(t, os.Remove(filepath.Join(root, "internal/plugins/import_gpu.go")))
	writeFixtureFile(t, root, "internal/plugins/import_*.go", `package plugins

import _ "`+gpuImportPath+`"
`)

	out, code := runDocsDrift(t, root)
	require.Equal(t, 1, code, out)
	assert.Contains(t, out, "plugin import validation failed")
	assert.Contains(t, out, "malformed plugin import filename")
}

// newDocsDriftFixture builds the minimal tree the drift script reads, leaving
// only the import file's contents to the caller.
func newDocsDriftFixture(t *testing.T, importFile string) string {
	t.Helper()
	root := t.TempDir()

	script, err := os.ReadFile("check-docs-drift.sh")
	require.NoError(t, err)
	helper, err := os.ReadFile(filepath.Join("plugin-imports", "main.go"))
	require.NoError(t, err)

	files := map[string]string{
		"scripts/check-docs-drift.sh":               string(script),
		"scripts/plugin-imports/main.go":            string(helper),
		"go.mod":                                    "module github.com/redhatinsights/ros-ocp-backend\n\ngo 1.26.9\n",
		"internal/plugins/import_gpu.go":            importFile,
		"docs-site/configuration.md":                "> **Last verified:** 2027-01-02\nROS_TAGS_SOURCE: `api` (chart default)\n",
		"docs-site/quickstart.md":                   "> **Last verified:** 2027-01-02\n",
		"docs-site/development.md":                  "### Adding a plugin\nUse internal/plugins/import_gpu.go. Do **not** edit internal/plugin/registry.go.\n",
		"docs-site/operations/configuration.md":     "# fixture\n",
		"docs-site/features/tag-filtering.md":       "# fixture\n",
		"docs-site/architecture/configurability.md": "# fixture\n",
		"README.md":                        "| `gpu` | GPU recommendations |\n",
		"CONTRIBUTING.md":                  "Last-verified convention\n",
		"docs/plans/2027-01-02-fixture.md": "**Status:** Planned\n",
	}
	for path, content := range files {
		writeFixtureFile(t, root, path, content)
	}
	return root
}

func writeFixtureFile(t *testing.T, root, path, content string) {
	t.Helper()
	full := filepath.Join(root, path)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
}

func runDocsDrift(t *testing.T, root string) (string, int) {
	t.Helper()
	script := filepath.Join(root, "scripts", "check-docs-drift.sh")
	cmd := exec.Command("bash", script) //nolint:gosec // G204: test fixture runs the repository script.
	// Keep the fixture module independent of any host/persisted GOFLAGS.
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOENV=off", "GOWORK=off")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err == nil {
		return out.String(), 0
	}
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, out.String())
	return out.String(), exitErr.ExitCode()
}
