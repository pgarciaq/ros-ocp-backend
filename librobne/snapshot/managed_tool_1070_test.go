package snapshot

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1070: a snapshot can carry two managed-tool labels at once (Velero creates
// the backup, a meta-tool then manages it). Map iteration decided which tool
// was reported, so `managed_by` varied between runs for identical input.
func TestDetectManagedTool_TwoLabelsFollowDeclaredPrecedence(t *testing.T) {
	labels := map[string]string{
		"velero.io/backup-name":          "nightly",
		"triliovault.trilio.io/backup":   "nightly-import",
		"app.kubernetes.io/managed-by":   "velero",
		"kubernetes.io/createdby":        "snapshot-controller",
		"volume.kubernetes.io/createdby": "snapshot-controller",
	}

	// One answer, always. The map is re-iterated on every call, so a map-driven
	// implementation cannot produce the same value a thousand times: with two
	// matching labels it has a 50% chance per run.
	first := detectManagedTool(labels)
	for i := 0; i < 1000; i++ {
		assert.Equal(t, first, detectManagedTool(labels), "call %d disagreed", i)
	}
	assert.Equal(t, "Velero", first, "the declared precedence puts Velero first")
}

// The list is ordered on purpose and each prefix appears once: a duplicate
// would shadow the later entry, and the order is what the test above protects.
func TestManagedToolPrecedence_IsOrderedAndUnique(t *testing.T) {
	require.NotEmpty(t, managedToolPrefixes)
	assert.Equal(t, "velero.io/", managedToolPrefixes[0].prefix,
		"Velero leads the precedence; reversing the list changes managed_by")
	seen := map[string]bool{}
	for _, mt := range managedToolPrefixes {
		assert.False(t, seen[mt.prefix], "duplicate prefix %q", mt.prefix)
		seen[mt.prefix] = true
		assert.NotEmpty(t, mt.tool)
	}
}
