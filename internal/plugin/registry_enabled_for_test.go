package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// enabledForSink keeps benchmark/allocation calls observable so the compiler
// cannot delete them.
var enabledForSink bool

func withAggregatorLinked(t testing.TB, linked bool) {
	t.Helper()
	prev := aggregatorLinkedFlag
	aggregatorLinkedFlag = linked
	t.Cleanup(func() { aggregatorLinkedFlag = prev })
}

// #1239 review killer case: a stub named like a catalog plugin must not make
// the process registry-aware. The linkage flag is the only switch; with it
// unset, EnabledFor keeps today's env-only behavior even when a registered
// name is in the catalog.
func TestEnabledFor_FlagUnsetKeepsEnvOnlySemanticsWithCatalogNamedStubs(t *testing.T) {
	resetRegistry(t)
	withAggregatorLinked(t, false)
	t.Setenv(envEnabledPlugins, "container,gpu")
	t.Setenv(envDisabledPlugins, "")

	Register(&stubPlugin{name: "container"})
	Register(&stubPlugin{name: "vm"})

	assert.True(t, EnabledFor("container"))
	assert.True(t, EnabledFor("gpu"),
		"flag unset: an allowlisted catalog name absent from the registry must stay env-enabled; "+
			"a stub named container must not trigger registry-awareness")
	assert.False(t, EnabledFor("node"),
		"flag unset: names outside the allowlist keep today's env semantics")
	assert.False(t, EnabledFor("slox"),
		"flag unset: a name outside a non-empty allowlist keeps env semantics")
}

func TestEnabledFor_FlagSetKnownOmittedIsFalseRegardlessOfEnv(t *testing.T) {
	resetRegistry(t)
	withAggregatorLinked(t, true)
	t.Setenv(envEnabledPlugins, "")
	t.Setenv(envDisabledPlugins, "")

	Register(&stubPlugin{name: "container"})

	assert.True(t, EnabledFor("container"))
	for _, name := range []string{"vm", "gpu", "cluster-quota"} {
		assert.False(t, EnabledFor(name),
			"flag set: known catalog name %q absent from registration must be false even with an empty allowlist", name)
	}
}

func TestEnabledFor_FlagSetRegisteredNamesKeepEnvSemantics(t *testing.T) {
	cases := []struct {
		name   string
		allow  string
		deny   string
		plugin string
		want   bool
	}{
		{name: "allowlist enables registered", allow: "container", plugin: "container", want: true},
		{name: "allowlist excludes registered", allow: "vm", plugin: "container", want: false},
		{name: "denylist disables registered", deny: "container", plugin: "container", want: false},
		{name: "allowlist beats denylist", allow: "container", deny: "container", plugin: "container", want: true},
		{name: "omitted known name stays false despite allowlist", allow: "vm", plugin: "vm", want: false},
		{name: "non-catalog name keeps env semantics", allow: "slox", plugin: "slox", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetRegistry(t)
			withAggregatorLinked(t, true)
			t.Setenv(envEnabledPlugins, tc.allow)
			t.Setenv(envDisabledPlugins, tc.deny)
			Register(&stubPlugin{name: "container"})

			assert.Equal(t, tc.want, EnabledFor(tc.plugin))
		})
	}
}

// Full registration is the #1 regression invariant: with every catalog name
// present, flipping the linkage flag must not change any EnabledFor answer.
func TestEnabledFor_FlagSetFullRegistrationMatchesEnvOnly(t *testing.T) {
	envCases := []struct {
		allow string
		deny  string
	}{
		{allow: "", deny: ""},
		{allow: "container,vm", deny: "gpu"},
		{allow: "cluster-quota,hcp", deny: "vm"},
		{allow: "", deny: "vm"},
	}
	names := append(append([]string{}, KnownPlugins...), "slox")

	for _, env := range envCases {
		t.Run(env.allow+"|"+env.deny, func(t *testing.T) {
			resetRegistry(t)
			t.Setenv(envEnabledPlugins, env.allow)
			t.Setenv(envDisabledPlugins, env.deny)
			for _, name := range KnownPlugins {
				Register(&stubPlugin{name: name})
			}

			withAggregatorLinked(t, false)
			want := make(map[string]bool, len(names))
			for _, name := range names {
				want[name] = EnabledFor(name)
			}

			aggregatorLinkedFlag = true
			for _, name := range names {
				assert.Equal(t, want[name], EnabledFor(name),
					"full registration must be env-identical for %q", name)
			}
		})
	}
}

// The registry-aware arm runs on the openapi per-operation path. It must not
// copy All() (or otherwise allocate) on the post-Boot parsed-set path.
func TestEnabledFor_RegistryAwareArmIsAllocationFree(t *testing.T) {
	resetRegistry(t)
	withAggregatorLinked(t, true)
	for _, name := range KnownPlugins {
		if name == "vm" {
			continue // the known-omitted lookup below
		}
		Register(&stubPlugin{name: name})
	}

	oldAllow, oldDeny := parsedAllowSet, parsedDenySet
	parsedAllowSet, parsedDenySet = map[string]bool{}, map[string]bool{}
	t.Cleanup(func() { parsedAllowSet, parsedDenySet = oldAllow, oldDeny })

	allocs := testing.AllocsPerRun(1000, func() {
		enabledForSink = EnabledFor("vm")
	})
	assert.Zero(t, allocs, "the registry-aware arm must be allocation-free")
	assert.False(t, enabledForSink)
}

// preserveRegistry restores the exact registry contents after a test/benchmark
// that replaces them. It uses the public registration seams so cleanup also
// covers direct registry mutations.
func preserveRegistry(t testing.TB) {
	t.Helper()
	saved := All()
	t.Cleanup(func() {
		for _, p := range All() {
			Unregister(p)
		}
		for _, p := range saved {
			Register(p)
		}
	})
}

// BenchmarkEnabledFor_RegistryAware measures the openapi per-operation lookup
// for a registered plugin and a catalog name compiled out of the registry.
//
// Sample (linux/amd64, Intel Core Ultra 7 165H, 2027-01-02):
//
//	registered:    29.63 ns/op, 0 B/op, 0 allocs/op
//	known_omitted: 42.52 ns/op, 0 B/op, 0 allocs/op
//
// Reproduce:
//
//	go test ./internal/plugin/ -run '^$' -bench BenchmarkEnabledFor_RegistryAware -benchmem -count=1
func BenchmarkEnabledFor_RegistryAware(b *testing.B) {
	preserveRegistry(b)
	oldAllow, oldDeny := parsedAllowSet, parsedDenySet
	parsedAllowSet, parsedDenySet = map[string]bool{}, map[string]bool{}
	oldLinked := aggregatorLinkedFlag
	aggregatorLinkedFlag = true
	b.Cleanup(func() {
		parsedAllowSet, parsedDenySet = oldAllow, oldDeny
		aggregatorLinkedFlag = oldLinked
	})

	b.ReportAllocs()
	for _, bc := range []struct {
		name   string
		names  []string
		lookup string
	}{
		{
			name:   "registered",
			names:  KnownPlugins,
			lookup: "vm",
		},
		{
			name:   "known_omitted",
			names:  []string{"cluster-quota", "container", "gpu", "hcp", "namespace", "node", "pvc", "quota", "snapshot"},
			lookup: "vm",
		},
	} {
		b.Run(bc.name, func(b *testing.B) {
			regMu.Lock()
			registry = nil
			for _, name := range bc.names {
				registry = append(registry, &stubPlugin{name: name})
			}
			regMu.Unlock()

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				enabledForSink = EnabledFor(bc.lookup)
			}
		})
	}
}
