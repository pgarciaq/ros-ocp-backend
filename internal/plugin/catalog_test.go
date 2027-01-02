package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// #1239: the catalog is the build-time universe of plugin names. It must stay
// the exact sorted set of production plugins; import-file consistency is
// pinned separately (T2), but the literal is pinned here so a rename/add/drop
// cannot silently change the meaning of "known but not compiled in".
func TestKnownPlugins_ExactSortedCatalog(t *testing.T) {
	want := []string{
		"cluster-quota",
		"container",
		"gpu",
		"hcp",
		"namespace",
		"node",
		"pvc",
		"quota",
		"snapshot",
		"vm",
	}
	assert.Equal(t, want, KnownPlugins)
}

func TestKnownPlugin(t *testing.T) {
	for _, name := range KnownPlugins {
		assert.True(t, knownPlugin(name), "%q is in the catalog", name)
	}
	for _, name := range []string{
		"",
		"slo",           // retired by the #1240 fusion; not a buildable plugin
		"cluster_quota", // tag spelling, not the registry/env spelling
		"Container",     // case-sensitive
		"vm ",           // whitespace is not trimmed here
		"unknown",
	} {
		assert.False(t, knownPlugin(name), "%q is not in the catalog", name)
	}
}

// The linkage flag is opt-in: a test binary that registers stubs or imports
// leaf plugin packages must never become registry-aware by accident.
func TestAggregatorLinked_DefaultsFalse(t *testing.T) {
	assert.False(t, aggregatorLinked(),
		"registry-aware behavior must be off until MarkAggregatorLinked is called")
}

func TestMarkAggregatorLinked_FlipsFlag(t *testing.T) {
	prev := aggregatorLinkedFlag
	aggregatorLinkedFlag = false
	t.Cleanup(func() { aggregatorLinkedFlag = prev })

	MarkAggregatorLinked()
	assert.True(t, aggregatorLinked())
}
