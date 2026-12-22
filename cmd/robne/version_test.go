package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersion_DefaultDevel(t *testing.T) {
	assert.Equal(t, "devel", version)

	root := newRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"version"})
	require.NoError(t, root.Execute())

	out := buf.String()
	assert.Contains(t, out, "robne devel")
	assert.Contains(t, out, fmt.Sprintf("json_envelope_max %d", jsonEnvelopeMax()))
	for _, row := range envelopeCapability() {
		assert.Regexp(t, fmt.Sprintf(`(?m)^%s\s+%d$`, row.name, row.v), out)
	}
}

func TestVersion_NoDashDashVersionFlag(t *testing.T) {
	root := newRootCmd()
	root.SetArgs([]string{"--version"})
	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown flag")
}

func TestEnvelopeCapability_CoversStdoutPluginsAndBH(t *testing.T) {
	names := map[string]int{}
	for _, row := range envelopeCapability() {
		names[row.name] = row.v
	}
	for _, p := range stdoutEntityPlugins {
		_, ok := names[p]
		assert.True(t, ok, "missing capability row for plugin %s", p)
	}
	assert.Equal(t, recommendJSONVersionWithBusinessHours, names["business_hours"])
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, names["business_hours_plugins"])
	assert.Equal(t, recommendJSONVersionWithHCPCapacity, names["hcp"])
	_, timeslicing := names["gpu_timeslicing"]
	assert.False(t, timeslicing, "timeslicing is a GPU sibling, not a separate envelope bump")
	assert.Equal(t, recommendJSONVersionWithHCPCapacity, jsonEnvelopeMax())
}

func TestEnvelopeVersion_ContainerOnlyStaysOne(t *testing.T) {
	assert.Equal(t, recommendJSONVersion, envelopeVersion([]string{"container"}, false))
	assert.Equal(t, recommendJSONVersionWithBusinessHours, envelopeVersion([]string{"container"}, true))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, envelopeVersion([]string{"node"}, true))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, envelopeVersion([]string{"gpu"}, true))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, envelopeVersion([]string{"vm"}, true))
	assert.Greater(t, jsonEnvelopeMax(), envelopeVersion([]string{"container"}, false))
}

func TestRecommendHelp_MentionsPerRunVersion(t *testing.T) {
	root := newRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SetArgs([]string{"recommend", "--help"})
	require.NoError(t, root.Execute())
	out := buf.String()
	assert.True(t, strings.Contains(out, "per-run"), out)
	assert.True(t, strings.Contains(out, "robne version"), out)
	envelope11 := fmt.Sprintf("%d when node, gpu, or vm is also on", recommendJSONVersionWithBusinessHoursPlugins)
	assert.True(t, strings.Contains(out, envelope11),
		"recommend --help must state the business-hours plugin envelope rung %q; help was:\n%s", envelope11, out)
}

func TestBinaryVersion_EmptyIsDevel(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	version = "  "
	assert.Equal(t, "devel", binaryVersion())
	version = "abc123-dirty"
	assert.Equal(t, "abc123-dirty", binaryVersion())
}

// Envelope v12 + the fall-through ladder (#700 Task 3). The ladder has
// no early returns: entity ladder → BH assigns v10/v11 → capacity
// assigns v12 last (round-8 C1 option 2). Plain-BH envelopes keep
// v10/v11 byte-identical.
func TestEnvelopeVersion_CapacityOnly(t *testing.T) {
	assert.Equal(t, recommendJSONVersionWithHCPCapacity, envelopeVersion([]string{"hcp"}, false))
}

func TestEnvelopeVersion_BHAndCapacity(t *testing.T) {
	assert.Equal(t, recommendJSONVersionWithHCPCapacity, envelopeVersion([]string{"hcp"}, true))
	assert.Equal(t, recommendJSONVersionWithHCPCapacity, envelopeVersion([]string{"hcp", "node"}, true))
	assert.Equal(t, recommendJSONVersionWithHCPCapacity, envelopeVersion([]string{"container", "hcp"}, true))
}

func TestEnvelopeVersion_PlainBHUnchanged(t *testing.T) {
	assert.Equal(t, recommendJSONVersionWithBusinessHours, envelopeVersion([]string{"container"}, true))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, envelopeVersion([]string{"node"}, true))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, envelopeVersion([]string{"gpu", "vm"}, true))
}
