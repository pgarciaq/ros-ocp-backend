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

// check-docs-drift.sh derives the production catalog from import_*.go. A
// quoted path followed by trailing text is not a valid import declaration and
// must not satisfy the blank-import check.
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
			wantError:  "malformed blank import declaration",
		},
		{
			name:       "malformed extra line cannot hide behind valid import",
			importFile: validPlusMalformed,
			wantCode:   1,
			wantError:  "malformed blank import declaration",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newDocsDriftFixture(t, tc.importFile)
			script := filepath.Join(root, "scripts", "check-docs-drift.sh")
			cmd := exec.Command("bash", script) //nolint:gosec // G204: test fixture runs the repository script.
			var out bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &out
			err := cmd.Run()
			if tc.wantCode == 0 {
				require.NoError(t, err, out.String())
				assert.Contains(t, out.String(), "README plugin table covers gpu")
				return
			}
			require.Error(t, err, "malformed import must not satisfy the check:\n%s", out.String())
			var exitErr *exec.ExitError
			require.ErrorAs(t, err, &exitErr)
			assert.Equal(t, tc.wantCode, exitErr.ExitCode())
			assert.Contains(t, out.String(), tc.wantError)
		})
	}
}

// newDocsDriftFixture builds the minimal tree the drift script reads, leaving
// only the import file's contents to the caller.
func newDocsDriftFixture(t *testing.T, importFile string) string {
	t.Helper()
	root := t.TempDir()

	script, err := os.ReadFile("check-docs-drift.sh")
	require.NoError(t, err)

	files := map[string]string{
		"scripts/check-docs-drift.sh":      string(script),
		"internal/plugins/import_gpu.go":   importFile,
		"docs-site/configuration.md":       "> **Last verified:** 2027-01-02\nROS_TAGS_SOURCE: `api` (chart default)\n",
		"docs-site/quickstart.md":          "> **Last verified:** 2027-01-02\n",
		"docs-site/development.md":         "### Adding a plugin\nUse internal/plugins/import_<name>.go. Do **not** edit internal/plugin/registry.go.\n",
		"README.md":                        "| `gpu` | GPU recommendations |\n",
		"CONTRIBUTING.md":                  "Last-verified convention\n",
		"docs/plans/2027-01-02-fixture.md": "**Status:** Planned\n",
	}
	for path, content := range files {
		full := filepath.Join(root, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	return root
}
