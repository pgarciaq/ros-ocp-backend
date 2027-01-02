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

// #1239 fallback-writer policy: in a production-linked process, only a
// registration that is physically absent from the binary may suppress a
// legacy per-file fallback. Env-disable is not absence.
func TestCompiledIn_FallbackWriterPresence(t *testing.T) {
	prevFlag := aggregatorLinkedFlag
	regMu.Lock()
	prevRegistry := append([]Plugin(nil), registry...)
	registry = nil
	regMu.Unlock()
	t.Cleanup(func() {
		aggregatorLinkedFlag = prevFlag
		regMu.Lock()
		registry = prevRegistry
		regMu.Unlock()
	})

	// Stub/leaf-direct test binaries keep the legacy fallback behavior.
	aggregatorLinkedFlag = false
	assert.True(t, CompiledIn("pvc"), "non-aggregator processes must keep legacy behavior")

	aggregatorLinkedFlag = true
	assert.False(t, CompiledIn("pvc"), "a catalog plugin absent from a linked registry is compiled out")
	assert.True(t, CompiledIn("not-a-catalog-plugin"),
		"non-catalog names are not build-set members; unknown-name handling stays elsewhere")

	Register(&stubPlugin{name: "pvc"})
	assert.True(t, CompiledIn("pvc"),
		"registration presence is the gate, so env-disabled full builds still write")
}

var compiledInSink bool

// BenchmarkCompiledIn_FallbackWriterPresence measures the bounded registry
// lookup used once per per-file fallback dispatch (the openapi hot path uses
// EnabledFor, not this helper).
//
// Reproduce:
//
//	go test ./internal/plugin/ -run '^$' -bench BenchmarkCompiledIn_FallbackWriterPresence -benchmem -count=1
func BenchmarkCompiledIn_FallbackWriterPresence(b *testing.B) {
	preserveRegistry(b)
	oldLinked := aggregatorLinkedFlag
	aggregatorLinkedFlag = true
	b.Cleanup(func() { aggregatorLinkedFlag = oldLinked })

	for _, bc := range []struct {
		name   string
		names  []string
		lookup string
		wantIn bool
	}{
		{
			name:   "registered",
			names:  []string{"pvc"},
			lookup: "pvc",
			wantIn: true,
		},
		{
			name:   "known_omitted",
			names:  []string{"container", "namespace"},
			lookup: "pvc",
			wantIn: false,
		},
	} {
		b.Run(bc.name, func(b *testing.B) {
			regMu.Lock()
			registry = nil
			for _, name := range bc.names {
				registry = append(registry, &stubPlugin{name: name})
			}
			regMu.Unlock()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				compiledInSink = CompiledIn(bc.lookup)
			}
			if compiledInSink != bc.wantIn {
				b.Fatalf("CompiledIn(%q) = %v, want %v", bc.lookup, compiledInSink, bc.wantIn)
			}
		})
	}
}
