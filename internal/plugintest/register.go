// Package plugintest provides test-only registration helpers.
//
// It exists as its own package (rather than a method on internal/plugin) so
// production binaries do not link the testing package: importing "testing"
// from a non-test file of internal/plugin pulled testing/flag/pprof symbols
// into rosocp and robne for a helper only cross-package tests use (#1078).
// The production-deps guard test in internal/plugin pins that boundary.
package plugintest

import (
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// Register adds p to the global registry and removes it when the test
// finishes. Cleanup runs even when the test fails or calls t.Fatal.
func Register(tb testing.TB, p plugin.Plugin) {
	tb.Helper()
	plugin.Register(p)
	tb.Cleanup(func() { plugin.Unregister(p) })
}
