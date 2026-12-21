package plugins_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// docsBackticked matches a `name` token.
var docsBackticked = regexp.MustCompile("`([a-z][a-z-]*)`")

// docsAllowlistExample matches the documented ROS_ENABLED_PLUGINS assignment.
var docsAllowlistExample = regexp.MustCompile(`ROS_ENABLED_PLUGINS=([a-z][a-z,-]*)`)

// TestConfigurationPagesPluginListsMatchRegistry is the #1051/#1178 guard.
// Each page's "Disable namespace recommendations" allowlist example listed
// five names, so copying it also switched off quota, cluster-quota, vm, hcp and
// slo — an allowlist is total (registry.EnabledFor returns allow[name]). The
// "Available plugins" line was incomplete for the same reason. Check both the
// public page and its internal parallel against the registry, which is the only
// source of truth, so neither copy can silently fall behind again.
func TestConfigurationPagesPluginListsMatchRegistry(t *testing.T) {
	for _, path := range []string{
		filepath.Join("..", "..", "docs-site", "operations", "configuration.md"),
		filepath.Join("..", "..", "docs", "operations", "configuration.md"),
	} {
		t.Run(path, func(t *testing.T) {
			assertConfigurationPagePluginLists(t, path)
		})
	}
}

func assertConfigurationPagePluginLists(t *testing.T, path string) {
	t.Helper()
	registered := registeredPluginNames(t)

	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed documentation page inside the repo
	require.NoError(t, err, "read %s", path)
	body := string(raw)

	// 1. "Available plugins" must enumerate every registered plugin.
	line := findLine(t, body, "**Available plugins:**")
	available := docsBackticked.FindAllStringSubmatch(line, -1)
	require.NotEmpty(t, available, "the Available plugins line lists no `names`: %q", line)
	got := make([]string, 0, len(available))
	for _, m := range available {
		got = append(got, m[1])
	}
	assert.Equal(t, registered, sortedUnique(got),
		"%s 'Available plugins' must list the registry exactly", path)

	// 2. The allowlist example must be a namespace-only change: every registered
	// plugin except namespace, and never kruize (allowlisting it beside natives is
	// a fatal startup error the page documents two lines below).
	m := docsAllowlistExample.FindStringSubmatch(body)
	require.NotEmpty(t, m, "the page no longer shows a ROS_ENABLED_PLUGINS example; this guard must follow it")
	example := sortedUnique(strings.Split(m[1], ","))
	for _, name := range example {
		require.Contains(t, registered, name,
			"allowlist example names %q, which is not a registered plugin", name)
	}
	assert.NotContains(t, example, plugin.KruizePluginName,
		"allowlisting kruize beside native plugins is a fatal startup error; the example cannot include it")
	assert.NotContains(t, example, "namespace",
		"the example illustrates disabling namespace; it must omit it")

	want := make([]string, 0, len(registered))
	for _, name := range registered {
		if name == "namespace" || name == plugin.KruizePluginName {
			continue
		}
		want = append(want, name)
	}
	assert.Equal(t, want, example,
		"%s ROS_ENABLED_PLUGINS example must be the registry minus namespace (and kruize): "+
			"an allowlist enables only what it lists", path)
}

// registeredPluginNames returns the sorted production plugin names.
func registeredPluginNames(t *testing.T) []string {
	t.Helper()
	all := plugin.All()
	require.NotEmpty(t, all, "no plugins registered; the blank imports are missing")
	out := make([]string, 0, len(all))
	for _, p := range all {
		out = append(out, p.Name())
	}
	return sortedUnique(out)
}

func findLine(t *testing.T, body, needle string) string {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	t.Fatalf("no line containing %q", needle)
	return ""
}

func sortedUnique(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
