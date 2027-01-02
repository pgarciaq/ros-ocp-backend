package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPrefix = "github.com/redhatinsights/ros-ocp-backend/internal/plugins"

func writeImportFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	full := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	return full
}

func TestValidateFile(t *testing.T) {
	marker := `import (
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins/container"
)

func init() { plugin.MarkAggregatorLinked() }
`

	cases := []struct {
		name     string
		filename string
		content  string
		wantName string
		wantPath string
		wantErr  string
	}{
		{
			name:     "direct blank import",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport _ \"" + testPrefix + "/gpu\"\n",
			wantName: "gpu",
			wantPath: testPrefix + "/gpu",
		},
		{
			name:     "trailing comment",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport _ \"" + testPrefix + "/gpu\" // leaf registration\n",
			wantName: "gpu",
			wantPath: testPrefix + "/gpu",
		},
		{
			name:     "marker import and init are tolerated",
			filename: "import_container.go",
			content:  "package plugins\n\n" + marker,
			wantName: "container",
			wantPath: testPrefix + "/container",
		},
		{
			name:     "underscore filename decodes to hyphen",
			filename: "import_cluster_quota.go",
			content:  "package plugins\n\nimport _ \"" + testPrefix + "/cluster-quota\"\n",
			wantName: "cluster-quota",
			wantPath: testPrefix + "/cluster-quota",
		},
		{
			name:     "trailing garbage after block comment",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport _ \"" + testPrefix + "/gpu\" /* first */ trailing_garbage /* second */\n",
			wantErr:  "Go parse error",
		},
		{
			name:     "bare blank import outside an import declaration",
			filename: "import_gpu.go",
			content:  "package plugins\n\n_ \"" + testPrefix + "/gpu\"\n",
			wantErr:  "Go parse error",
		},
		{
			name:     "path does not match filename",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport _ \"" + testPrefix + "/vm\"\n",
			wantErr:  "does not match the filename-derived plugin",
		},
		{
			name:     "two blank imports",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport (\n_ \"" + testPrefix + "/gpu\"\n_ \"" + testPrefix + "/gpu\"\n)\n",
			wantErr:  "expected exactly one blank import",
		},
		{
			name:     "unrelated non-blank import",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport (\n\"fmt\"\n_ \"" + testPrefix + "/gpu\"\n)\n",
			wantErr:  "unexpected non-blank import",
		},
		{
			name:     "marker import is only for container and namespace",
			filename: "import_gpu.go",
			content:  "package plugins\n\nimport (\n\"github.com/redhatinsights/ros-ocp-backend/internal/plugin\"\n_ \"" + testPrefix + "/gpu\"\n)\n",
			wantErr:  "unexpected non-blank import",
		},
		{
			name:     "duplicate marker import",
			filename: "import_container.go",
			content:  "package plugins\n\nimport (\n\"github.com/redhatinsights/ros-ocp-backend/internal/plugin\"\n\"github.com/redhatinsights/ros-ocp-backend/internal/plugin\"\n_ \"" + testPrefix + "/container\"\n)\n",
			wantErr:  "at most one",
		},
		{
			name:     "aliased marker import",
			filename: "import_container.go",
			content:  "package plugins\n\nimport (\nplugin \"github.com/redhatinsights/ros-ocp-backend/internal/plugin\"\n_ \"" + testPrefix + "/container\"\n)\n",
			wantErr:  "unexpected non-blank import",
		},
		{
			name:     "marker import without a blank import",
			filename: "import_container.go",
			content:  "package plugins\n\nimport \"github.com/redhatinsights/ros-ocp-backend/internal/plugin\"\n",
			wantErr:  "expected exactly one blank import",
		},
		{
			name:     "empty stem",
			filename: "import_.go",
			content:  "package plugins\n",
			wantErr:  "malformed plugin import filename",
		},
		{
			name:     "not a .go filename",
			filename: "import_gpu.goaway",
			content:  "package plugins\n",
			wantErr:  "does not end with .go",
		},
		{
			name:     "test file is not a production import",
			filename: "import_gpu_test.go",
			content:  "package plugins\n",
			wantErr:  "cannot be a production import file",
		},
		{
			name:     "uppercase filename",
			filename: "import_GPU.go",
			content:  "package plugins\n",
			wantErr:  "malformed plugin import filename",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := writeImportFile(t, dir, tc.filename, tc.content)
			got, err := validateFile(file, testPrefix)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.filename, got.filename)
			assert.Equal(t, tc.wantName, got.pluginName)
			assert.Equal(t, tc.wantPath, got.importPath)
		})
	}
}

func TestValidateFilesRejectsFileOutsideDir(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	file := writeImportFile(t, other, "import_gpu.go",
		"package plugins\n\nimport _ \""+testPrefix+"/gpu\"\n")

	_, err := validateFiles(dir, testPrefix, []string{file})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside")
}

// TestRealAggregatorInventory is the direct check that all ten production
// import files still extract correctly. The shell guard consumes this same
// inventory for the README table and the development-guide wording check.
func TestRealAggregatorInventory(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "plugins")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-dir", dir, "-prefix", testPrefix}, &stdout, &stderr)
	require.Zero(t, code, stderr.String())

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.Len(t, lines, 10, stdout.String())

	var names []string
	for _, line := range lines {
		parts := strings.Split(line, "\t")
		require.Len(t, parts, 3, line)
		assert.True(t, strings.HasPrefix(parts[0], "import_"), line)
		assert.True(t, strings.HasSuffix(parts[0], ".go"), line)
		assert.Equal(t, testPrefix+"/"+parts[1], parts[2], line)
		names = append(names, parts[1])
	}
	sort.Strings(names)
	assert.Equal(t, []string{
		"cluster-quota", "container", "gpu", "hcp", "namespace",
		"node", "pvc", "quota", "snapshot", "vm",
	}, names)
}
