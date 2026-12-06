package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
func captureStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w
	callErr := fn()
	_ = w.Close()
	os.Stderr = old
	out, readErr := io.ReadAll(r)
	require.NoError(t, readErr)
	return string(out), callErr
}

func intPtr1073(v int) *int { return &v }

// #1073 leg 1: csv and table used to fail with "no HCP capacity observations to
// write" when every row had been filtered, while json exited 0 with an empty
// document. All formats now agree: exit 0, an empty but valid document, and a
// note on stderr.
func TestWriteRecs_HCPCapacityEmptyAllFormatsAgree(t *testing.T) {
	result := recommendResult{plugins: []string{"hcp"}}
	for _, format := range []string{"json", "csv", "table"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			stderr, err := captureStderr(t, func() error {
				return writeRecs(&buf, result, format)
			})
			require.NoError(t, err, "an empty capacity result is not a render failure")

			out := buf.String()
			require.NotEmpty(t, out, "each format writes a document")
			switch format {
			case "json":
				var doc map[string]any
				require.NoError(t, json.Unmarshal(buf.Bytes(), &doc), "stdout stays parseable")
				assert.NotContains(t, out, "hcp_recommendations",
					"an empty result omits the sibling, as before")
			case "csv":
				lines := strings.Split(strings.TrimSpace(out), "\n")
				require.Len(t, lines, 1, "header only")
				assert.Equal(t, "cluster_uuid,observed_at,scenario,max_hcs,limiting_resource,headroom,status,current_hc_count", lines[0])
				assert.Contains(t, stderr, "no HCP capacity observations survived filtering")
			case "table":
				assert.Contains(t, out, "CLUSTER")
				assert.Contains(t, out, "SCENARIO")
				assert.Contains(t, stderr, "no HCP capacity observations survived filtering")
			}
		})
	}
}

// Positive control: a populated result still renders rows and emits no
// empty-document note.
func TestWriteRecs_HCPCapacityPopulatedStillRenders(t *testing.T) {
	result := recommendResult{
		plugins: []string{"hcp"},
		HCPCapacity: []HCPCapacityOut{{
			ClusterUUID:    "mgmt-1",
			CurrentHCCount: 2,
			Scenarios: []hcpCapacityScenarioOut{{
				Name: "request", MaxHCs: 8, LimitingResource: "cpu", Status: "ok",
			}},
		}},
	}
	var buf bytes.Buffer
	stderr, err := captureStderr(t, func() error { return writeRecs(&buf, result, "csv") })
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "mgmt-1")
	assert.NotContains(t, stderr, "no HCP capacity observations")
}

// #1073 leg 2: an explicit 0 disables the short lane, matching the server's
// policy <= 0 skip. It must not fall back to the compiled default 3.
func TestZombiePolicyFromYAML_ExplicitZeroDisablesShortLane(t *testing.T) {
	disabled := zombiePolicyFromYAML(&zombieAdvisoryYAML{
		ShortWindowDays:   intPtr1073(0),
		ShortRequiredDays: intPtr1073(0),
	})
	assert.Equal(t, 0, disabled.ShortWindowDays)
	assert.Equal(t, 0, disabled.ShortRequiredDays,
		"short_required_days: 0 disables the lane instead of keeping the default")

	unset := zombiePolicyFromYAML(&zombieAdvisoryYAML{})
	assert.Equal(t, 3, unset.ShortRequiredDays, "unset keeps the compiled default")
	assert.Equal(t, 3, unset.ShortWindowDays)

	partial := zombiePolicyFromYAML(&zombieAdvisoryYAML{ShortRequiredDays: intPtr1073(0)})
	assert.Equal(t, 0, partial.ShortRequiredDays)
	assert.Equal(t, 3, partial.ShortWindowDays, "one zero does not reset the other knob")
}

// #1073 leg 3: the sample's enumeration and its prose both name every shipped
// plugin. Copying the commented list verbatim must not drop one.
func TestRobneYAMLSample_PluginListMatchesShipped(t *testing.T) {
	body, err := os.ReadFile("robne.yaml.sample")
	require.NoError(t, err)

	lines := strings.Split(string(body), "\n")
	var listed []string
	inList := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "# plugins:" {
			inList = true
			continue
		}
		if !inList {
			continue
		}
		if !strings.HasPrefix(trimmed, "#") {
			break
		}
		item := strings.TrimSpace(strings.TrimPrefix(trimmed, "#"))
		if !strings.HasPrefix(item, "-") {
			break
		}
		listed = append(listed, strings.TrimSpace(strings.TrimPrefix(item, "-")))
	}
	require.NotEmpty(t, listed, "the sample carries a commented plugins list")
	assert.Equal(t, allShippedPlugins(), listed,
		"the sample list must equal the shipped set")

	shipped := allShippedPlugins()
	for _, name := range shipped {
		assert.Contains(t, string(body), name,
			"the sample must mention %q somewhere", name)
	}
}

// #1073 leg 4: a relative XDG_CONFIG_HOME is ignored (XDG spec; the same
// os.UserConfigDir rule), so the config path cannot depend on the cwd.
func TestXDGConfigHome_RelativeValueIgnored(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "cfg")
	env, err := overlayEnvFromOS(true)
	require.NoError(t, err)
	assert.Empty(t, env.XDGConfigHome, "a relative value must not be joined onto cwd")
}

func TestXDGConfigHome_RelativeValueWarnsOnce(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "relative/cfg")
	stderr, err := captureStderr(t, func() error {
		_, callErr := overlayEnvFromOS(true)
		return callErr
	})
	require.NoError(t, err)
	assert.Contains(t, stderr, "ignoring relative XDG_CONFIG_HOME")
	assert.Contains(t, stderr, `"relative/cfg"`)
}

func TestXDGConfigHome_AbsoluteValueKept(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	env, err := overlayEnvFromOS(true)
	require.NoError(t, err)
	assert.Equal(t, dir, env.XDGConfigHome)
}

func TestFirstExistingUserFile_RelativeXDGDoesNotResolve(t *testing.T) {
	// Even when a robne/robne.yaml exists under the cwd, the overlay never
	// looks there via XDG_CONFIG_HOME.
	home := t.TempDir()
	cwd := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(cwd, "cfg", "robne"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "cfg", "robne", "robne.yaml"), []byte("org_id: cwd\n"), 0o600)) //nolint:gosec // test fixture

	got := firstExistingUserFile(overlayEnv{Home: home, XDGConfigHome: "", Cwd: cwd}, "robne.yaml", ".robne.yaml")
	assert.Empty(t, got, "the cwd-relative XDG path is never a candidate")
}

// #1073 leg 5: explain (and the other flag-only commands) reject positional
// arguments instead of silently ignoring them.
func TestFlagOnlyCommands_RejectPositionalArgs(t *testing.T) {
	for name, build := range map[string]func() *cobra.Command{
		"explain":   newExplainCmd,
		"recommend": newRecommendCmd,
		"validate":  newValidateCmd,
	} {
		t.Run(name, func(t *testing.T) {
			cmd := build()
			require.NotNil(t, cmd.Args, "the command must declare an Args validator")
			assert.Error(t, cmd.Args(cmd, []string{"extra"}))
			assert.NoError(t, cmd.Args(cmd, nil))
		})
	}
}
