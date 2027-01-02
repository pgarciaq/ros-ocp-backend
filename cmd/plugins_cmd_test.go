package cmd

import (
	"bytes"
	"encoding/json"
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
	var out bytes.Buffer
	pluginsCmd.SetOut(&out)
	t.Cleanup(func() { pluginsCmd.SetOut(nil) })
	err := pluginsCmd.RunE(pluginsCmd, nil)
	return out.String(), err
}

// #1239: the inspection command reads the init-populated registry directly.
// It must not call Boot/Init: the env below is the one whose known-but-omitted
// fatal points operators at this command in a minimal build, and a full build
// still must not emit Boot's stdout log records before the JSON.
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
