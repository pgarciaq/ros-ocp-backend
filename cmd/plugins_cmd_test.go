package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

type pluginsCommandOutput struct {
	CompiledIn  []string `json:"compiled_in"`
	Unavailable []string `json:"unavailable"`
}

func runPluginsCommand(t *testing.T) (string, error) {
	t.Helper()

	// Execute through the root command with the same default output wiring as
	// production, but redirect os.Stdout itself. Unlike SetOut on the leaf
	// command, this catches root lifecycle output and direct fmt.Print* writes
	// to fd 1, not just Cobra's configured writer. A temp file avoids pipe-buffer
	// deadlock if a regression starts logging a lot.
	stdoutFile, err := os.CreateTemp(t.TempDir(), "plugins-stdout-*.json")
	require.NoError(t, err)
	originalStdout := os.Stdout
	os.Stdout = stdoutFile
	defer func() { os.Stdout = originalStdout }()

	rootCmd.SetArgs([]string{"plugins"})
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})

	execErr := rootCmd.Execute()
	os.Stdout = originalStdout
	require.NoError(t, stdoutFile.Close())
	stdout, err := os.ReadFile(stdoutFile.Name())
	require.NoError(t, err)
	return string(stdout), execErr
}

// #1239: the inspection command reads the init-populated registry directly.
// The env below is the one whose known-but-omitted fatal points operators at
// this command in a minimal build; the command must not call Boot/Init and must
// leave stdout as exactly one JSON document. Executing through root with
// os.Stdout redirected also makes lifecycle hooks and direct stdout writes
// part of that assertion.
func TestPluginsCommand_JSONShapeFromInitRegistry(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "container,vm")
	t.Setenv("ROS_DISABLED_PLUGINS", "")

	stdout, err := runPluginsCommand(t)
	require.NoError(t, err, "the command must exit 0 under the documented env")

	var got pluginsCommandOutput
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), "stdout must be one JSON document: %q", stdout)
	assert.Equal(t, plugin.KnownPlugins, got.CompiledIn,
		"the untagged test binary links the full catalog")
	assert.True(t, sort.StringsAreSorted(got.CompiledIn))
	assert.NotNil(t, got.Unavailable, "unavailable must be [] not null")
	assert.Empty(t, got.Unavailable)
	assert.Contains(t, stdout, `"unavailable":[]`,
		"an empty unavailable set must marshal as a JSON array, never null")
}

func TestPluginsCommand_ReportsKnownUnavailableSorted(t *testing.T) {
	// Simulate a partial build through the public registration seam, then
	// restore the init-populated registry for the rest of the cmd tests.
	var removed []plugin.Plugin
	for _, p := range plugin.All() {
		if p.Name() == "vm" || p.Name() == "gpu" {
			removed = append(removed, p)
		}
	}
	require.Len(t, removed, 2, "the untagged test binary must register vm and gpu")
	for _, p := range removed {
		plugin.Unregister(p)
	}
	t.Cleanup(func() {
		for _, p := range removed {
			plugin.Register(p)
		}
	})

	stdout, err := runPluginsCommand(t)
	require.NoError(t, err)

	var got pluginsCommandOutput
	require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
	assert.Equal(t, []string{"gpu", "vm"}, got.Unavailable)
	assert.NotContains(t, got.CompiledIn, "gpu")
	assert.NotContains(t, got.CompiledIn, "vm")
	assert.True(t, sort.StringsAreSorted(got.CompiledIn))
	assert.True(t, sort.StringsAreSorted(got.Unavailable))
}

func TestPluginsCommand_IsRegisteredOnRoot(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"plugins"})
	require.NoError(t, err)
	assert.Equal(t, pluginsCmd, cmd)
	assert.True(t, strings.HasPrefix(pluginsCmd.Use, "plugins"))
}

func TestLogCompiledInPlugins_SortedJoinedLine(t *testing.T) {
	var logs bytes.Buffer
	prev := logging.GetLogger().Logger.Out
	logging.SetOutput(&logs)
	t.Cleanup(func() { logging.SetOutput(prev) })

	logCompiledInPlugins()

	want := "compiled_in_plugins: [" + strings.Join(plugin.KnownPlugins, ", ") + "]"
	assert.Contains(t, logs.String(), want)
}
