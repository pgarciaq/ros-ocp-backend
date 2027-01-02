package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubExecutable writes an executable shell script returning the given
// stdout/stderr and exit behavior, and returns its path.
func stubExecutable(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "stub")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755)) //nolint:gosec // G306: an executable stub is the point
	return path
}

const fullInspectJSON = `{"compiled_in":["container","gpu","namespace","vm"],"unavailable":["cluster-quota","hcp","node","pvc","quota","snapshot"]}`

func runPluginsCmd(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	root := newRootCmd()
	var out, errBuf bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs(append([]string{"plugins"}, args...))
	err := root.Execute()
	return out.String(), errBuf.String(), err
}

func TestPlugins_BarePrintsOwnCapabilities(t *testing.T) {
	out, _, err := runPluginsCmd(t)
	require.NoError(t, err)
	assert.Contains(t, out, "registry-independent by design")
	assert.Contains(t, out, "robne plugins --image <ref> | --binary <path>")
	for _, row := range envelopeCapability() {
		assert.Regexp(t, regexp.MustCompile(fmt.Sprintf(`(?m)^%s\s+%d$`, regexp.QuoteMeta(row.name), row.v)), out)
	}
}

func TestPlugins_BinaryInspectsAndFormats(t *testing.T) {
	stub := stubExecutable(t, "printf '%s\\n' '"+fullInspectJSON+"'")

	out, _, err := runPluginsCmd(t, "--binary", stub)
	require.NoError(t, err)
	assert.Contains(t, out, "compiled_in:")
	assert.Contains(t, out, "  container")
	assert.Contains(t, out, "unavailable:")
	assert.Contains(t, out, "  cluster-quota")
	assert.NotContains(t, out, "(none")

	jsonOut, _, err := runPluginsCmd(t, "--binary", stub, "--format", "json")
	require.NoError(t, err)
	assert.Contains(t, jsonOut, "\"compiled_in\"")
	assert.Contains(t, jsonOut, "\"unavailable\"")

	// Empty unavailable prints the full-build marker.
	emptyStub := stubExecutable(t, `printf '{"compiled_in":["container","namespace"],"unavailable":[]}'`)
	out, _, err = runPluginsCmd(t, "--binary", emptyStub)
	require.NoError(t, err)
	assert.Contains(t, out, "(none — full build)")
}

func TestPlugins_ExpectExactMatch(t *testing.T) {
	stub := stubExecutable(t, "printf '%s\\n' '"+fullInspectJSON+"'")

	// Exact match (order in --expect is irrelevant): passes.
	_, _, err := runPluginsCmd(t, "--binary", stub,
		"--expect", "vm, container,gpu ,namespace")
	require.NoError(t, err)

	// A name not compiled in: missing.
	_, _, err = runPluginsCmd(t, "--binary", stub,
		"--expect", "container,namespace,turbo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing")
	assert.Contains(t, err.Error(), "turbo")

	// Fewer than compiled_in: the rest are unexpected.
	_, _, err = runPluginsCmd(t, "--binary", stub,
		"--expect", "container,namespace")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected")
}

func TestPlugins_BinaryGarbageStdoutIsExplained(t *testing.T) {
	stub := stubExecutable(t, "echo 'not json at all'")
	_, _, err := runPluginsCmd(t, "--binary", stub)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not print the rosocp plugins JSON")
	assert.Contains(t, err.Error(), "not json at all")
}

func TestPlugins_ImageRequiresRuntime(t *testing.T) {
	// PATH with no podman/docker: the fail-clean actionable message.
	t.Setenv("PATH", t.TempDir())
	_, _, err := runPluginsCmd(t, "--image", "quay.io/example/ros:latest")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--image requires podman or docker on PATH")
	assert.Contains(t, err.Error(), "--binary")
}

func TestPlugins_ImageRunsRuntimeWithEntrypointOverride(t *testing.T) {
	rtDir := t.TempDir()
	var seenArgs string
	rt := filepath.Join(rtDir, "podman")
	script := `#!/bin/sh
echo "ARGS:$@" >> "` + filepath.Join(rtDir, "args") + `"
printf '%s\n' '` + fullInspectJSON + `'
`
	require.NoError(t, os.WriteFile(rt, []byte(script), 0o755)) //nolint:gosec // G306: an executable stub is the point
	t.Setenv("PATH", rtDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, stderr, err := runPluginsCmd(t, "--image", "quay.io/example/ros:latest")
	require.NoError(t, err)
	assert.Contains(t, out, "  container")
	assert.Contains(t, stderr, "running podman")
	assert.Contains(t, stderr, "pulling quay.io/example/ros:latest")

	raw, rerr := os.ReadFile(filepath.Join(rtDir, "args")) //nolint:gosec // G304: test-owned temp dir
	require.NoError(t, rerr)
	seenArgs = string(raw)
	assert.Contains(t, seenArgs, "run --rm --entrypoint /rosocp quay.io/example/ros:latest plugins")
}

func TestPlugins_ImageArchMismatchIsExplained(t *testing.T) {
	rtDir := t.TempDir()
	rt := filepath.Join(rtDir, "podman")
	script := `#!/bin/sh
echo 'exec /rosocp: exec format error' >&2
exit 1
`
	require.NoError(t, os.WriteFile(rt, []byte(script), 0o755)) //nolint:gosec // G306: an executable stub is the point
	t.Setenv("PATH", rtDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, _, err := runPluginsCmd(t, "--image", "quay.io/example/ros:latest")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architecture mismatch")
	assert.Contains(t, err.Error(), "arm64 image on an amd64 host")
}

func TestPlugins_BothFlagsRejected(t *testing.T) {
	_, _, err := runPluginsCmd(t, "--image", "a", "--binary", "b")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only one of --image or --binary")
}

func TestPlugins_StdoutStaysParseable(t *testing.T) {
	// The progress note (pulling...) must ride stderr; stdout carries only
	// the inspection result — the same purity contract as recommend.
	stub := stubExecutable(t, "printf '%s\\n' '"+fullInspectJSON+"'")
	out, _, err := runPluginsCmd(t, "--binary", stub, "--format", "json")
	require.NoError(t, err)
	assert.NotContains(t, out, "running")
	assert.NotContains(t, out, "pulling")
}
