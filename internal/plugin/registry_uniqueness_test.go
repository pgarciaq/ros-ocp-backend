package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1078: a duplicate Name() makes plugins inseparable by
// ROS_ENABLED_PLUGINS/ROS_DISABLED_PLUGINS; both run every trait dispatch and
// nothing reports it. Registration is the only point where the whole registry
// is visible, so it must fail loudly there.
func TestRegister_duplicateNamePanicsNamingBoth(t *testing.T) {
	resetRegistry(t)

	Register(&stubPlugin{name: "dup"})
	assert.PanicsWithValue(t,
		`plugin.Register: duplicate plugin name "dup" (*plugin.stubPlugin already registered as *plugin.stubPlugin); plugin names must be unique because ROS_ENABLED_PLUGINS/ROS_DISABLED_PLUGINS select by name`,
		func() { Register(&stubPlugin{name: "dup"}) },
	)
	assert.Len(t, All(), 1, "the rejected duplicate must not enter the registry")
}

// Different plugin types sharing a name are the real-world case: both are
// named, so the operator can see which two implementations collided.
func TestRegister_duplicateNamePanicsAcrossTypes(t *testing.T) {
	resetRegistry(t)

	Register(&stubPlugin{name: "dup"})
	assert.PanicsWithValue(t,
		`plugin.Register: duplicate plugin name "dup" (*plugin.stubPlugin already registered as *plugin.csvIngestorStub); plugin names must be unique because ROS_ENABLED_PLUGINS/ROS_DISABLED_PLUGINS select by name`,
		func() { Register(&csvIngestorStub{stubPlugin: stubPlugin{name: "dup"}}) },
	)
}

func TestUnregister_removesByIdentity(t *testing.T) {
	resetRegistry(t)

	a := &stubPlugin{name: "a"}
	b := &stubPlugin{name: "b"}
	Register(a)
	Register(b)

	Unregister(a)
	Unregister(a) // idempotent
	require.Len(t, All(), 1)
	assert.Equal(t, "b", All()[0].Name())
}

// #1078: a misspelled allowlist/denylist entry used to be silent. The pure
// helper behind Boot's warning is what can be tested without freezing the
// process-wide Boot state.
func TestUnknownPluginNames_reportsBothSets(t *testing.T) {
	registered := []Plugin{
		&stubPlugin{name: "container"},
		&stubPlugin{name: "node"},
	}

	allowUnknown, denyUnknown := unknownPluginNames(
		map[string]bool{"container": true, "contaner": true, "gpu": true},
		map[string]bool{"node": true, "ndoe": true},
		registered,
	)

	assert.Equal(t, []string{"contaner", "gpu"}, allowUnknown,
		"every allowlist name with no registered plugin must be reported, sorted")
	assert.Equal(t, []string{"ndoe"}, denyUnknown,
		"every denylist name with no registered plugin must be reported")
}

func TestUnknownPluginNames_noneWhenAllMatch(t *testing.T) {
	registered := []Plugin{&stubPlugin{name: "container"}}
	allowUnknown, denyUnknown := unknownPluginNames(
		map[string]bool{"container": true},
		map[string]bool{"container": true},
		registered,
	)
	assert.Empty(t, allowUnknown)
	assert.Empty(t, denyUnknown)
}

// #1078: internal/plugin used to import "testing" in a non-test file, so the
// rosocp and robne binaries linked testing/flag/pprof for a helper only tests
// use. The test-only registration seam now lives in internal/plugintest; this
// guard fails the build if the dependency creeps back.
func TestProductionBinariesDoNotLinkTesting(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list over the module")
	}

	root := moduleRoot(t)
	cmd := exec.Command("go", "list", "-deps", "-test=false",
		"github.com/redhatinsights/ros-ocp-backend",
		"github.com/redhatinsights/ros-ocp-backend/cmd/robne",
	)
	cmd.Dir = root
	out, err := cmd.Output()
	require.NoError(t, err, "go list must succeed for the production binaries")

	var leaked []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "testing" {
			leaked = append(leaked, line)
		}
	}
	assert.Empty(t, leaked,
		"production binaries must not depend on the testing package (#1078); move test helpers behind internal/plugintest")
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "env", "GOMOD").Output()
	require.NoError(t, err)
	gomod := strings.TrimSpace(string(out))
	require.NotEmpty(t, gomod)
	require.NotEqual(t, os.DevNull, gomod, "run inside the module")
	return filepath.Dir(gomod)
}

// #1078: a fully mistyped allowlist used to disable every plugin silently and
// still boot. The validator is what Boot calls before Fatalf.
func TestValidateAllowlistNotEmpty(t *testing.T) {
	registered := []Plugin{
		&stubPlugin{name: "container"},
		&stubPlugin{name: "node"},
	}

	err := validateAllowlistNotEmpty(map[string]bool{"contaner": true, "ndoe": true}, registered)
	require.Error(t, err, "a typo-only allowlist must refuse startup")
	assert.Contains(t, err.Error(), "container, node",
		"the refusal must list the names the operator could have meant")
	assert.Contains(t, err.Error(), "no plugin is enabled")

	assert.NoError(t, validateAllowlistNotEmpty(map[string]bool{"node": true}, registered),
		"one matching name is enough")
	assert.NoError(t, validateAllowlistNotEmpty(nil, registered),
		"an empty allowlist means all plugins")
}
