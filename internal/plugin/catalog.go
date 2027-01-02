package plugin

import "sort"

// KnownPlugins is the sorted catalog of plugin names this source tree can
// compile into a binary. It is the build-time universe; the process registry
// ([All]) is the run-time set. A catalog name absent from the registry is
// "known but not compiled into this build" — the condition the allowlist
// startup gate and `rosocp plugins` report.
//
// The registry/env spelling is used here (cluster-quota, not the
// ros_plugin_cluster_quota build-tag spelling). Keep this list sorted and in
// lockstep with internal/plugins/import_*.go.
var KnownPlugins = []string{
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

// knownPlugin reports whether name is in the compile-time catalog.
func knownPlugin(name string) bool {
	i := sort.SearchStrings(KnownPlugins, name)
	return i < len(KnownPlugins) && KnownPlugins[i] == name
}

// aggregatorLinkedFlag is set only by MarkAggregatorLinked. It is deliberately
// not derived from registry contents: test binaries that register stubs or
// import leaf plugins directly must keep the legacy env-only behavior.
var aggregatorLinkedFlag bool

// MarkAggregatorLinked records that the production aggregator package is
// linked into this process. The aggregator's import files are the only
// production registration path and call this from their init(); every
// registry-aware behavior (EnabledFor's compiled-presence arm and the
// known-but-omitted allowlist fatal) is gated on it.
func MarkAggregatorLinked() {
	aggregatorLinkedFlag = true
}

// aggregatorLinked reports whether MarkAggregatorLinked has run.
func aggregatorLinked() bool {
	return aggregatorLinkedFlag
}
