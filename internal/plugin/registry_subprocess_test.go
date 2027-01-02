package plugin

import (
	"fmt"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1239: the Boot-time known-but-omitted gate needs three registry states the
// ordinary test binary cannot provide at once:
//
//   - stub-only:   no aggregator linkage, one catalog-named stub; proves a
//     stub named "container" does not trip registry-awareness;
//   - flag-partial: linkage set, only a subset of the catalog registered;
//   - full:        linkage set, the entire catalog registered (a deterministic
//     stand-in for a full production build).
//
// The mode is selected in the re-executed test binary's environment; each
// mode runs the real Boot and exits, so logrus Fatalf/os.Exit is observable.
const (
	registryHelperModeEnv = "ROS_PLUGIN_REGISTRY_HELPER_MODE"

	registryModeStubOnly    = "stub-only"
	registryModeFlagPartial = "flag-partial"
	registryModeFull        = "full"
)

// runRegistryHelperMode replaces the init-populated registry with the mode's
// deterministic set, runs Boot, prints the enabled set, and exits. It is
// called only from TestMain in registry_uniqueness_test.go.
func runRegistryHelperMode(mode string) {
	regMu.Lock()
	registry = nil
	regMu.Unlock()

	switch mode {
	case registryModeStubOnly:
		// Deliberately a catalog name. If registration contents alone made the
		// process registry-aware, this case would trip the omitted gate.
		Register(&stubPlugin{name: "container"})
	case registryModeFlagPartial:
		Register(&stubPlugin{name: "container"})
		MarkAggregatorLinked()
	case registryModeFull:
		for _, name := range KnownPlugins {
			Register(&stubPlugin{name: name})
		}
		MarkAggregatorLinked()
	default:
		fmt.Fprintf(os.Stderr, "%s: unknown mode %q\n", registryHelperModeEnv, mode)
		os.Exit(2)
	}

	Boot()
	for _, p := range Enabled() {
		fmt.Printf("ENABLED_PLUGIN=%s\n", p.Name())
	}
	os.Exit(0)
}

func runRegistryModeBoot(t *testing.T, mode string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$") //nolint:gosec // G204: re-runs this test binary with fixed args
	cmd.Env = append(os.Environ(), registryHelperModeEnv+"="+mode)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRegistryBoot_StubOnlyFlagUnsetNeverFatalsOnOmitted(t *testing.T) {
	t.Setenv(envEnabledPlugins, "container,vm")
	t.Setenv(envDisabledPlugins, "")

	out, err := runRegistryModeBoot(t, registryModeStubOnly)
	require.NoError(t, err, "flag unset must not apply the known-but-omitted fatal: %s", out)
	assert.Contains(t, out, "ENABLED_PLUGIN=container")
	assert.NotContains(t, out, "not compiled into this build")
	assert.Empty(t, lineContainingAll(out, "level=fatal"),
		"the stub-only env may warn about vm, but must not fatal: %s", out)
}

func TestRegistryBoot_FlagPartialFatalsOnKnownOmitted(t *testing.T) {
	t.Setenv(envEnabledPlugins, "container,vm")
	t.Setenv(envDisabledPlugins, "")

	out, err := runRegistryModeBoot(t, registryModeFlagPartial)
	require.Error(t, err, "a known plugin absent from a linked registry must refuse startup: %s", out)
	assert.NotEmpty(t,
		lineContainingAll(out,
			"level=fatal", "vm", "not compiled into this build", "rosocp plugins"),
		"the fatal must name the omitted plugin, the condition, and the inspection command: %s", out)
}

func TestRegistryBoot_FlagPartialFatalNamesEveryOmitted(t *testing.T) {
	t.Setenv(envEnabledPlugins, "container,vm,pvc,slox")
	t.Setenv(envDisabledPlugins, "")

	out, err := runRegistryModeBoot(t, registryModeFlagPartial)
	require.Error(t, err, "known omitted names must refuse startup: %s", out)
	fatal := lineContainingAll(out,
		"level=fatal", "vm", "pvc", "not compiled into this build", "rosocp plugins")
	assert.NotEmpty(t, fatal, "every known-but-omitted offender must be named: %s", out)
	assert.NotContains(t, fatal, "slox",
		"an unknown typo is not a known-but-omitted plugin: %s", fatal)
}

func TestRegistryBoot_FlagPartialUnknownStillWarns(t *testing.T) {
	t.Setenv(envEnabledPlugins, "container,slox")
	t.Setenv(envDisabledPlugins, "")

	out, err := runRegistryModeBoot(t, registryModeFlagPartial)
	require.NoError(t, err, "an unknown non-catalog name must warn, not fatal: %s", out)
	assert.NotEmpty(t,
		lineContainingAll(out,
			"level=warning", "ROS_ENABLED_PLUGINS", "slox",
			"no registered plugin has that name"),
		"the typo contract must survive the omitted gate: %s", out)
	assert.Contains(t, out, "ENABLED_PLUGIN=container")
	assert.NotContains(t, out, "not compiled into this build")
}

func TestRegistryBoot_FlagPartialDenylistOmittedStaysBenign(t *testing.T) {
	t.Setenv(envEnabledPlugins, "")
	t.Setenv(envDisabledPlugins, "vm,pvc")

	out, err := runRegistryModeBoot(t, registryModeFlagPartial)
	require.NoError(t, err, "known-but-omitted names in the denylist must stay benign: %s", out)
	assert.Contains(t, out, "ENABLED_PLUGIN=container")
	assert.NotContains(t, out, "not compiled into this build",
		"the omitted gate is allowlist-only: %s", out)
	assert.Empty(t, lineContainingAll(out, "level=fatal"), "%s", out)
}

func TestRegistryBoot_RetiredFatalPrecedesOmitted(t *testing.T) {
	t.Setenv(envEnabledPlugins, "container,slo,vm")
	t.Setenv(envDisabledPlugins, "")

	out, err := runRegistryModeBoot(t, registryModeFlagPartial)
	require.Error(t, err, "the retired slo name must refuse startup: %s", out)
	assert.NotEmpty(t,
		lineContainingAll(out, "level=fatal", "slo", "retired"),
		"the retired-name fatal must win before the omitted gate: %s", out)
	assert.NotContains(t, out, "not compiled into this build",
		"the omitted gate must not run before the retired-name fatal: %s", out)
}

func TestRegistryBoot_FullCatalogNeverFatals(t *testing.T) {
	t.Setenv(envEnabledPlugins, "container,vm")
	t.Setenv(envDisabledPlugins, "")

	out, err := runRegistryModeBoot(t, registryModeFull)
	require.NoError(t, err, "a full linked registry must not trigger the omitted fatal: %s", out)
	assert.Contains(t, out, "ENABLED_PLUGIN=container")
	assert.Contains(t, out, "ENABLED_PLUGIN=vm")
	assert.NotContains(t, out, "not compiled into this build")
}
