package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

// stubRuntime writes a fake podman binary into a fresh PATH and returns the
// directory (prepend it yourself with t.Setenv).
func stubRuntime(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	rt := filepath.Join(dir, "podman")
	require.NoError(t, os.WriteFile(rt, []byte("#!/bin/sh\n"+body), 0o755)) //nolint:gosec // G306: an executable stub is the point
	return dir
}

// fullInspectJSON: compiled_in {container, gpu, namespace, vm}; unavailable
// {cluster-quota, hcp, node, pvc, quota, snapshot} — a minimal+vm+gpu build.
const fullInspectJSON = `{"compiled_in":["container","gpu","namespace","vm"],"unavailable":["cluster-quota","hcp","node","pvc","quota","snapshot"]}`

// universeJSON: a FULL build — compiled_in is the whole catalog, unavailable
// is [].
const universeJSON = `{"compiled_in":["cluster-quota","container","gpu","hcp","namespace","node","pvc","quota","snapshot","vm"],"unavailable":[]}`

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

	// Empty unavailable prints the full-build marker.
	emptyStub := stubExecutable(t, `printf '{"compiled_in":["container","namespace"],"unavailable":[]}'`)
	out, _, err = runPluginsCmd(t, "--binary", emptyStub)
	require.NoError(t, err)
	assert.Contains(t, out, "(none — full build)")
}

func TestPlugins_JsonFormatIsByteExactPassthrough(t *testing.T) {
	// Exactly the server's stdout, unmodified — including its trailing
	// newline, its absence, or its excess.
	cases := []struct {
		name string
		out  string
	}{
		{"one newline", fullInspectJSON + "\n"},
		{"no trailing newline", fullInspectJSON},
		{"excess newlines", fullInspectJSON + "\n\n\n"},
	}
	for _, tc := range cases {
		stub := stubExecutable(t, "printf '%s' '"+tc.out+"'")
		out, _, err := runPluginsCmd(t, "--binary", stub, "--format", "json")
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.out, out, tc.name)
	}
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

func TestPlugins_ExpectTagsSemantics(t *testing.T) {
	// The universe oracle for these stubs is compiled_in ∪ unavailable =
	// the 10-name catalog.
	// A minimal+vm build: compiled_in {container, namespace, vm}.
	minVmStub := stubExecutable(t, `printf '{"compiled_in":["container","namespace","vm"],"unavailable":["cluster-quota","gpu","hcp","node","pvc","quota","snapshot"]}'`)
	// A bare-minimal build: compiled_in {container, namespace}.
	minStub := stubExecutable(t, `printf '{"compiled_in":["container","namespace"],"unavailable":["cluster-quota","gpu","hcp","node","pvc","quota","snapshot","vm"]}'`)

	// Minimal base + vm against the minimal+vm build: passes.
	_, _, err := runPluginsCmd(t, "--binary", minVmStub,
		"--expect-tags", "ros_plugins_minimal,ros_plugin_vm")
	require.NoError(t, err)

	// Minimal base + additions beyond what the build compiled in: mismatch.
	_, _, err = runPluginsCmd(t, "--binary", minVmStub,
		"--expect-tags", "ros_plugins_minimal,ros_plugin_vm,ros_plugin_gpu")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--expect-tags mismatch")

	// Explicitly empty --expect-tags on a full build: passes.
	universeStub := stubExecutable(t, "printf '%s\\n' '"+universeJSON+"'")
	_, _, err = runPluginsCmd(t, "--binary", universeStub, "--expect-tags", "")
	require.NoError(t, err)

	// Explicitly empty --expect-tags on a MINIMAL build: fails (expected
	// the full universe, got the minimal set).
	_, _, err = runPluginsCmd(t, "--binary", minStub, "--expect-tags", "")
	require.Error(t, err)

	// Per-plugin tags WITHOUT the minimal base = full build (the #1239
	// design-point-6 footgun, asserted): passes on full, fails on minimal.
	_, _, err = runPluginsCmd(t, "--binary", universeStub,
		"--expect-tags", "ros_plugin_vm")
	require.NoError(t, err)
	_, _, err = runPluginsCmd(t, "--binary", minStub,
		"--expect-tags", "ros_plugin_vm")
	require.Error(t, err)

	// Unknown tag shape: actionably rejected.
	_, _, err = runPluginsCmd(t, "--binary", universeStub,
		"--expect-tags", "turbo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown build tag")

	// A tag naming a plugin outside the inspected universe: rejected by
	// the accept-list (no alias guessing).
	_, _, err = runPluginsCmd(t, "--binary", minStub,
		"--expect-tags", "ros_plugin_turbo")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown build tag")

	// A hyphenated tag form is NOT an alias for the underscore spelling —
	// grammar parity with scripts/expected_plugin_set.sh, which derives
	// exact underscore forms and knows no hyphen form.
	_, _, err = runPluginsCmd(t, "--binary", universeStub,
		"--expect-tags", "ros_plugin_cluster-quota")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown build tag")
	assert.Contains(t, err.Error(), "underscore spelling")

	// Tab- and newline-separated tags parse like the shell's IFS
	// word-splitting.
	_, _, err = runPluginsCmd(t, "--binary", minVmStub,
		"--expect-tags", "ros_plugins_minimal\tros_plugin_vm")
	require.NoError(t, err)
	_, _, err = runPluginsCmd(t, "--binary", minVmStub,
		"--expect-tags", "ros_plugins_minimal\nros_plugin_vm")
	require.NoError(t, err)

	// Duplicate tags collapse.
	_, _, err = runPluginsCmd(t, "--binary", minVmStub,
		"--expect-tags", "ros_plugins_minimal,ros_plugin_vm, ros_plugin_vm")
	require.NoError(t, err)
}

func TestPlugins_BinaryGarbageStdoutIsExplained(t *testing.T) {
	stub := stubExecutable(t, "echo 'not json at all'")
	_, _, err := runPluginsCmd(t, "--binary", stub)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not print the rosocp plugins JSON")
	assert.Contains(t, err.Error(), "not json at all")
}

func TestPlugins_PayloadShapeIsValidated(t *testing.T) {
	// `{}` and null arrays Unmarshal successfully but are not plugins
	// payloads — they must be rejected, never reported as a "full build".
	for _, bad := range []string{
		`{}`,
		`{"compiled_in":null,"unavailable":[]}`,
		`{"compiled_in":["container"]}`,
		`null`,
	} {
		stub := stubExecutable(t, "printf '%s\\n' '"+bad+"'")
		_, _, err := runPluginsCmd(t, "--binary", stub)
		require.Error(t, err, "payload %s must be rejected", bad)
		assert.Contains(t, err.Error(), "did not print the rosocp plugins JSON")
	}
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
	rt := filepath.Join(rtDir, "podman")
	// Exact argument vector, boundaries intact: the runtime's option
	// parsing must be terminated by "--" before the image reference.
	script := `#!/bin/sh
printf '%s\n' "$@" > "` + filepath.Join(rtDir, "args") + `"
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
	// One argument per line: exact vector, boundaries intact — the
	// runtime's option parsing must be terminated by "--" before the image
	// reference.
	assert.Equal(t, "run\n--rm\n--entrypoint\n/rosocp\n--\nquay.io/example/ros:latest\nplugins\n",
		string(raw))
}

func TestPlugins_ImageStdoutPureWithProgressOnStderr(t *testing.T) {
	// The image path emits a pull note; it must ride stderr while stdout
	// carries exactly the server JSON.
	rtDir := stubRuntime(t, "printf '%s\\n' '"+fullInspectJSON+"'")
	t.Setenv("PATH", rtDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	out, stderr, err := runPluginsCmd(t, "--image", "quay.io/example/ros:latest", "--format", "json")
	require.NoError(t, err)
	assert.Equal(t, fullInspectJSON+"\n", out)
	assert.Contains(t, stderr, "pulling")
}

func TestPlugins_ImageArchMismatchIsExplained(t *testing.T) {
	rtDir := stubRuntime(t, "echo 'exec /rosocp: exec format error' >&2\nexit 1")
	t.Setenv("PATH", rtDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, _, err := runPluginsCmd(t, "--image", "quay.io/example/ros:latest")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "architecture mismatch")
	assert.Contains(t, err.Error(), "arm64 image on an amd64 host")
}

func TestPlugins_DashPrefixedImageRefRejected(t *testing.T) {
	_, _, err := runPluginsCmd(t, "--image", "--privileged")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "starts with '-'")
}

func TestPlugins_FlagValidation(t *testing.T) {
	stub := stubExecutable(t, "printf '%s\\n' '"+fullInspectJSON+"'")

	// Unknown --format: rejected, not silently text.
	_, _, err := runPluginsCmd(t, "--binary", stub, "--format", "yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--format must be text or json")

	// Assertions without an inspection target: rejected.
	_, _, err = runPluginsCmd(t, "--expect", "container")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "require --image or --binary")
	_, _, err = runPluginsCmd(t, "--expect-tags", "ros_plugins_minimal")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "require --image or --binary")

	// Both assertion modes at once: rejected.
	_, _, err = runPluginsCmd(t, "--binary", stub,
		"--expect", "container", "--expect-tags", "ros_plugins_minimal")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only one of --expect or --expect-tags")

	// Both artifacts at once: rejected.
	_, _, err = runPluginsCmd(t, "--image", "a", "--binary", "b")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only one of --image or --binary")
}

// TestPlugins_ExpectTagsParityWithShellHelper pins grammar parity between
// the CLI's Go parser and scripts/expected_plugin_set.sh (#1261 review): the
// same vectors must agree accept-for-accept and reject-for-reject, and
// accepting vectors must produce the same expected set. The shell helper is
// the repo-side authority (it derives the plugin universe from the real
// import files); the CLI derives its universe from the inspected binary.
func TestPlugins_ExpectTagsParityWithShellHelper(t *testing.T) {
	if testing.Short() {
		t.Skip("executes the shell helper (repo context)")
	}
	script := filepath.Join("..", "..", "scripts", "expected_plugin_set.sh")

	// The synthetic inspect's universe = the helper's full catalog.
	fullJSONOut, err := exec.Command(script, "").Output() //nolint:gosec // G304: repo-relative fixed path
	require.NoError(t, err, "helper must accept empty tags")
	var universe pluginsInspect
	require.NoError(t, json.Unmarshal(fullJSONOut, &universe))
	require.NotEmpty(t, universe.CompiledIn)
	synthetic := &pluginsInspect{CompiledIn: universe.CompiledIn, Unavailable: []string{}}

	vectors := []string{
		"",
		"ros_plugins_minimal",
		"ros_plugins_minimal,ros_plugin_vm",
		"ros_plugins_minimal ros_plugin_gpu ros_plugin_vm",
		"ros_plugin_vm",            // footgun: full build
		"ros_plugin_cluster_quota", // underscore spelling accepted
		"ros_plugin_cluster-quota", // hyphen form rejected
		"ros_plugin_turbo",         // not a plugin
		"turbo",                    // not a tag
		"ros_plugins_minimal,ros_plugin_vm,ros_plugin_vm", // duplicates collapse
		"ros_plugins_minimal,,ros_plugin_vm",              // repeated commas collapse
		"ros_plugins_minimal\tros_plugin_vm",              // tab-separated
		"ros_plugins_minimal\nros_plugin_vm",              // newline-separated
		"ros_plugins_minimal\rros_plugin_vm",              // CR is NOT a separator
	}
	for _, tags := range vectors {
		shellOut, shellErr := exec.Command(script, tags).Output() //nolint:gosec // G304: repo-relative fixed path
		shellAccepted := shellErr == nil
		goSet, goErr := expectedSetFromTags(synthetic, tags)
		goAccepted := goErr == nil

		assert.Equal(t, shellAccepted, goAccepted, "vector %q: accept/reject parity", tags)
		if !shellAccepted {
			continue
		}
		var shellSet pluginsInspect
		require.NoError(t, json.Unmarshal(shellOut, &shellSet), "vector %q", tags)
		assert.Equal(t, shellSet.CompiledIn, goSet, "vector %q: expected-set parity", tags)
	}
}

func TestPlugins_StdoutStaysParseable(t *testing.T) {
	// The binary path emits no progress note; the image path's does (see
	// TestPlugins_ImageStdoutPureWithProgressOnStderr). Here: nothing at
	// all may pollute stdout on the binary path.
	stub := stubExecutable(t, "printf '%s\\n' '"+fullInspectJSON+"'")
	out, _, err := runPluginsCmd(t, "--binary", stub, "--format", "json")
	require.NoError(t, err)
	assert.NotContains(t, out, "running")
	assert.NotContains(t, out, "pulling")
}
