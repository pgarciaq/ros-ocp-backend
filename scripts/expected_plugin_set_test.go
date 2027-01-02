package scripts_test

// #1239 Task 3: the build-tag contract is shared by the Makefile, the image
// smoke build, and the quay publisher. These tests execute the real helper so
// a silent drift in tag semantics fails in the ordinary Go suite, not only on
// a release path.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pluginSetJSON struct {
	CompiledIn  []string `json:"compiled_in"`
	Unavailable []string `json:"unavailable"`
}

func runExpectedPluginSet(t *testing.T, args ...string) (pluginSetJSON, string, error) {
	t.Helper()
	cmd := exec.Command("./scripts/expected_plugin_set.sh", args...) //nolint:gosec // G204: fixed helper; args are the cases under test.
	cmd.Dir = ".."
	cmd.Env = os.Environ()
	stdout, err := cmd.Output()
	var stderr string
	if exitErr, ok := err.(*exec.ExitError); ok {
		stderr = string(exitErr.Stderr)
	}
	var got pluginSetJSON
	if err == nil {
		require.NoError(t, json.Unmarshal(stdout, &got), "helper stdout must be JSON: %s", stdout)
	}
	return got, stderr, err
}

func runMakePluginTags(t *testing.T, variable, value string) (string, string, error) {
	t.Helper()
	cmd := exec.Command("make", "--no-print-directory", "-s", "plugin-tags", variable+"="+value) //nolint:gosec // G204: fixed target; variable/value are the cases under test.
	cmd.Dir = ".."
	cmd.Env = os.Environ()
	stdout, err := cmd.Output()
	var stderr string
	if exitErr, ok := err.(*exec.ExitError); ok {
		stderr = string(exitErr.Stderr)
	}
	return strings.TrimSpace(string(stdout)), stderr, err
}

var (
	allPluginNames = []string{
		"cluster-quota", "container", "gpu", "hcp", "namespace",
		"node", "pvc", "quota", "snapshot", "vm",
	}
	minimalPluginNames = []string{"container", "namespace"}
)

func withoutPlugins(all, remove []string) []string {
	removeSet := make(map[string]bool, len(remove))
	for _, name := range remove {
		removeSet[name] = true
	}
	out := make([]string, 0, len(all))
	for _, name := range all {
		if !removeSet[name] {
			out = append(out, name)
		}
	}
	return out
}

func TestExpectedPluginSet_EmptyTagsMeansFullCatalog(t *testing.T) {
	got, stderr, err := runExpectedPluginSet(t, "")
	require.NoError(t, err, stderr)
	assert.Equal(t, allPluginNames, got.CompiledIn)
	assert.Empty(t, got.Unavailable)
}

func TestExpectedPluginSet_MinimalMeansOnlyUnconditionalImports(t *testing.T) {
	got, stderr, err := runExpectedPluginSet(t, "ros_plugins_minimal")
	require.NoError(t, err, stderr)
	assert.Equal(t, minimalPluginNames, got.CompiledIn)
	assert.Equal(t, withoutPlugins(allPluginNames, minimalPluginNames), got.Unavailable)
}

func TestExpectedPluginSet_MinimalPlusAdditions(t *testing.T) {
	got, stderr, err := runExpectedPluginSet(t, "ros_plugins_minimal,ros_plugin_vm ros_plugin_gpu")
	require.NoError(t, err, stderr)
	want := []string{"container", "gpu", "namespace", "vm"}
	assert.Equal(t, want, got.CompiledIn)
	assert.Equal(t, withoutPlugins(allPluginNames, want), got.Unavailable)
}

// container and namespace are in every minimal build, but their name→tag
// spelling is still valid: PLUGINS=<name> is a mechanical normalization for
// every catalog member, and these two tags are harmless no-ops for their
// unconditional import files.
func TestExpectedPluginSet_MinimalAcceptsUnconditionalNameTags(t *testing.T) {
	got, stderr, err := runExpectedPluginSet(t,
		"ros_plugins_minimal ros_plugin_container ros_plugin_namespace")
	require.NoError(t, err, stderr)
	assert.Equal(t, minimalPluginNames, got.CompiledIn)
	assert.Equal(t, withoutPlugins(allPluginNames, minimalPluginNames), got.Unavailable)
}

// Design-point-6 footgun: every conditional import file's constraint is
// `ros_plugin_<name> || !ros_plugins_minimal`, so a per-plugin tag without the
// minimal base leaves every default file in the build.
func TestExpectedPluginSet_PerPluginTagWithoutMinimalBaseMeansFullCatalog(t *testing.T) {
	got, stderr, err := runExpectedPluginSet(t, "ros_plugin_vm")
	require.NoError(t, err, stderr)
	assert.Equal(t, allPluginNames, got.CompiledIn)
	assert.Empty(t, got.Unavailable)
}

func TestExpectedPluginSet_UnknownTagFailsAndNamesIt(t *testing.T) {
	_, stderr, err := runExpectedPluginSet(t, "ros_plugins_minimal ros_plugin_typo")
	require.Error(t, err)
	assert.Contains(t, stderr, "ros_plugin_typo")
	assert.Contains(t, stderr, "unknown")
}

func TestMakefilePluginTags_NormalizesRegistryNames(t *testing.T) {
	got, stderr, err := runMakePluginTags(t, "PLUGINS", "cluster-quota,vm")
	require.NoError(t, err, stderr)
	assert.Equal(t, "ros_plugins_minimal ros_plugin_cluster_quota ros_plugin_vm", got)

	got, stderr, err = runMakePluginTags(t, "PLUGINS", "vm,cluster-quota,vm")
	require.NoError(t, err, stderr)
	assert.Equal(t, "ros_plugins_minimal ros_plugin_vm ros_plugin_cluster_quota", got,
		"normalization is mechanical, request-ordered, and duplicate-free")

	got, stderr, err = runMakePluginTags(t, "PLUGINS", "container")
	require.NoError(t, err, stderr)
	assert.Equal(t, "ros_plugins_minimal ros_plugin_container", got,
		"every registry name maps mechanically to its underscore tag; the unconditional tag is a no-op")
}

func TestMakefilePluginTags_EmptyPluginsLeavesFullBuild(t *testing.T) {
	got, stderr, err := runMakePluginTags(t, "PLUGINS", "")
	require.NoError(t, err, stderr)
	assert.Empty(t, got)
}

func TestMakefilePluginTags_RawTagsValidatedAndCanonicalized(t *testing.T) {
	got, stderr, err := runMakePluginTags(t, "PLUGIN_TAGS", "ros_plugins_minimal,ros_plugin_vm")
	require.NoError(t, err, stderr)
	assert.Equal(t, "ros_plugins_minimal ros_plugin_vm", got)

	_, stderr, err = runMakePluginTags(t, "PLUGIN_TAGS", "ros_plugin_typo")
	require.Error(t, err)
	assert.Contains(t, stderr, "ros_plugin_typo")
}

func TestMakefilePluginTags_RejectsUnknownAndGoSpecialNames(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "typo after valid plugin", value: "vm,typo", wantErr: "unknown plugin"},
		{name: "GOOS suffix", value: "foo-linux", wantErr: "Go-special"},
		{name: "GOARCH suffix", value: "foo-amd64", wantErr: "Go-special"},
		{name: "test suffix", value: "foo_test", wantErr: "Go-special"},
		{name: "wildcard test suffix", value: "*_test", wantErr: "Go-special"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr, err := runMakePluginTags(t, "PLUGINS", tc.value)
			require.Error(t, err, "PLUGINS=%s must fail", tc.value)
			assert.Contains(t, stderr, tc.wantErr)
			assert.Contains(t, stderr, strings.Split(tc.value, ",")[len(strings.Split(tc.value, ","))-1],
				"the error must name the offending PLUGINS entry: %s", stderr)
		})
	}
}

// The production build/docker-build recipes must consume the same validated
// resolution path as plugin-tags, not a copy of its logic. These tests stub
// the compiler/container runtime and pin the recipe entry points: an unknown
// PLUGINS entry must fail before either tool is invoked, and a valid one must
// reach them with the exact resolved tag string.
func writeStubExecutable(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, //nolint:gosec // G306: test stub must be executable.
		[]byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$STUB_LOG\"\n"), 0o755))
}

// writeGoBuildStub intercepts only `go build` (the compiler call under test)
// and delegates everything else to the real toolchain, because the shared
// helper legitimately uses `go run` and `go tool dist list`.
func writeGoBuildStub(t *testing.T, path string) {
	t.Helper()
	realGo, err := exec.LookPath("go")
	require.NoError(t, err)
	quotedGo := "'" + strings.ReplaceAll(realGo, "'", "'\\''") + "'"
	body := "#!/bin/sh\n" +
		"if [ \"$1\" = build ]; then\n" +
		"  printf '%s\\n' \"$*\" >> \"$STUB_LOG\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exec " + quotedGo + " \"$@\"\n"
	require.NoError(t, os.WriteFile(path, []byte(body), 0o755)) //nolint:gosec // G306: test stub must be executable.
}

func runMakeWithStubLog(t *testing.T, logPath string, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("make", append([]string{"--no-print-directory", "-s"}, args...)...) //nolint:gosec // G204: fixed make entry points; args are the cases under test.
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.Env = append(cmd.Env, "STUB_LOG="+logPath)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestMakefileBuild_RejectsUnknownPluginsBeforeCompiler(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "go-args.log")
	writeGoBuildStub(t, filepath.Join(stubDir, "go"))

	out, err := runMakeWithStubLog(t, logPath,
		[]string{"PATH=" + stubDir + string(os.PathListSeparator) + os.Getenv("PATH")},
		"build", "PLUGINS=vm,typo")
	require.Error(t, err, out)
	assert.Contains(t, out, "unknown plugin")
	assert.Contains(t, out, "typo")
	_, statErr := os.Stat(logPath)
	assert.True(t, os.IsNotExist(statErr),
		"the compiler must not run after PLUGINS validation fails: %s", out)
}

func TestMakefileBuild_ConsumesTestedPluginTagResolution(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "go-args.log")
	writeGoBuildStub(t, filepath.Join(stubDir, "go"))

	out, err := runMakeWithStubLog(t, logPath,
		[]string{"PATH=" + stubDir + string(os.PathListSeparator) + os.Getenv("PATH")},
		"build", "PLUGINS=cluster-quota,vm")
	require.NoError(t, err, out)
	logged, readErr := os.ReadFile(logPath) //nolint:gosec // G304: logPath is a t.TempDir() artifact created by this test.
	require.NoError(t, readErr)
	assert.Contains(t, string(logged),
		"-tags ros_plugins_minimal ros_plugin_cluster_quota ros_plugin_vm",
		"build must pass the plugin-tags result to the compiler: %s", logged)
}

// make -n must not execute the recipe. GNU Make runs recipe lines containing
// $(MAKE) even under -n, so a recursive capture here used to turn a dry run
// into a real compiler/runtime invocation. Pin the direct-helper recipes.
func TestMakefileBuild_DryRunDoesNotInvokeCompiler(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "go-args.log")
	writeGoBuildStub(t, filepath.Join(stubDir, "go"))

	out, err := runMakeWithStubLog(t, logPath,
		[]string{"PATH=" + stubDir + string(os.PathListSeparator) + os.Getenv("PATH")},
		"-n", "build", "PLUGINS=vm,gpu")
	require.NoError(t, err, out)
	assert.Contains(t, out, "go build", "the dry run must still print the build command")
	assert.Contains(t, out, "expected_plugin_set.sh --make-tags 'vm,gpu'",
		"the recipe must resolve tags through the tested helper: %s", out)
	_, statErr := os.Stat(logPath)
	assert.True(t, os.IsNotExist(statErr),
		"make -n must not invoke the compiler: %s", out)
}

func TestMakefileDockerBuild_DryRunDoesNotInvokeRuntime(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "runtime-args.log")
	runtime := filepath.Join(stubDir, "fake-container-runtime")
	writeStubExecutable(t, runtime)

	out, err := runMakeWithStubLog(t, logPath, nil,
		"-n", "docker-build", "PLUGINS=vm,gpu", "CONTAINER_RUNTIME="+runtime)
	require.NoError(t, err, out)
	assert.Contains(t, out, "build --build-arg PLUGIN_TAGS=",
		"the dry run must still print the runtime command")
	_, statErr := os.Stat(logPath)
	assert.True(t, os.IsNotExist(statErr),
		"make -n must not invoke the container runtime: %s", out)
}

func TestMakefileDockerBuild_RejectsUnknownPluginsBeforeRuntime(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "runtime-args.log")
	runtime := filepath.Join(stubDir, "fake-container-runtime")
	writeStubExecutable(t, runtime)

	out, err := runMakeWithStubLog(t, logPath, nil,
		"docker-build", "PLUGINS=vm,typo", "CONTAINER_RUNTIME="+runtime)
	require.Error(t, err, out)
	assert.Contains(t, out, "unknown plugin")
	assert.Contains(t, out, "typo")
	_, statErr := os.Stat(logPath)
	assert.True(t, os.IsNotExist(statErr),
		"the container runtime must not run after PLUGINS validation fails: %s", out)
}

func TestMakefileDockerBuild_ConsumesTestedPluginTagResolution(t *testing.T) {
	stubDir := t.TempDir()
	logPath := filepath.Join(stubDir, "runtime-args.log")
	runtime := filepath.Join(stubDir, "fake-container-runtime")
	writeStubExecutable(t, runtime)

	out, err := runMakeWithStubLog(t, logPath, nil,
		"docker-build", "PLUGINS=vm", "CONTAINER_RUNTIME="+runtime,
		"IMAGE_NAME=rosocp-test", "IMAGE_TAG=task3")
	require.NoError(t, err, out)
	logged, readErr := os.ReadFile(logPath) //nolint:gosec // G304: logPath is a t.TempDir() artifact created by this test.
	require.NoError(t, readErr)
	assert.Contains(t, string(logged),
		"build --build-arg PLUGIN_TAGS=ros_plugins_minimal ros_plugin_vm -t rosocp-test:task3 .",
		"docker-build must pass the plugin-tags result to the runtime: %s", logged)
}
