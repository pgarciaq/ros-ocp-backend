package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1187: the Makefile's install guard used to be "the binary exists". A stale
// local golangci-lint therefore silently changed the gate away from CI's.
// Exercise the real make target with a fake installer so the test fails when
// the version check is absent, not merely when the version literal moves.
func TestMakefileGolangciLintRefreshesStaleBinary(t *testing.T) {
	toolBin, fakePath, curlLog := fakeGolangciLintInstaller(t)
	binary := filepath.Join(toolBin, "golangci-lint")
	writeExecutable(t, binary, `#!/bin/sh
echo "golangci-lint has version 2.15.0 built with go1.27.0"
`)

	output := runGolangciLintTarget(t, toolBin, fakePath, curlLog)
	assert.Contains(t, output, "Downloading golangci-lint v2.16.0 (found 2.15.0)",
		"the target must explain why it refreshes a stale binary")
	assert.Contains(t, output, "Using golangci-lint 2.16.0",
		"the target must print the version it will use")
	assert.FileExists(t, binary)

	versionOutput, err := exec.Command(binary, "--version").CombinedOutput() //nolint:gosec // G204: binary is a fake linter in t.TempDir().
	require.NoError(t, err)
	assert.Contains(t, string(versionOutput), "version 2.16.0",
		"the stale 2.15.0 binary must be refreshed to the pin")

	// Acceptance: the fresh run reports the same pin and must not download
	// again. The curl log is the observable download count.
	freshOutput := runGolangciLintTarget(t, toolBin, fakePath, curlLog)
	assert.Contains(t, freshOutput, "Using golangci-lint 2.16.0")
	assert.NotContains(t, freshOutput, "Downloading", "a pinned binary must be reused")
	assert.Equal(t, "called\n", readInstallerLog(t, curlLog),
		"the fresh run must not invoke the installer")
}

func TestMakefileGolangciLintInstallsIntoCleanCheckout(t *testing.T) {
	toolBin, fakePath, curlLog := fakeGolangciLintInstaller(t)

	output := runGolangciLintTarget(t, toolBin, fakePath, curlLog)
	assert.Contains(t, output, "Downloading golangci-lint v2.16.0 (found none)")
	assert.Contains(t, output, "Using golangci-lint 2.16.0")
	assert.Equal(t, "called\n", readInstallerLog(t, curlLog))
}

func fakeGolangciLintInstaller(t *testing.T) (toolBin, fakePath, curlLog string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Makefile target uses a POSIX shell")
	}

	toolBin = t.TempDir()
	fakePath = t.TempDir()
	curlLog = filepath.Join(t.TempDir(), "curl-calls")

	// The fake curl emits the installer that the Makefile pipes to sh. The
	// installer derives the reported version from the make target's argument,
	// so this test also fails if GOLANGCI_VERSION remains "latest".
	fakeCurl := `#!/bin/sh
echo called >> "$GOLANGCI_TEST_CURL_LOG"
cat <<'INSTALLER'
#!/bin/sh
dest=
version=
while [ "$#" -gt 0 ]; do
    if [ "$1" = "-b" ]; then
        dest=$2
        shift 2
        continue
    fi
    version=$1
    shift
done
version=${version#v}
cat > "$dest/golangci-lint" <<BIN
#!/bin/sh
echo "golangci-lint has version $version built with go1.27.0"
BIN
chmod +x "$dest/golangci-lint"
INSTALLER
`
	writeExecutable(t, filepath.Join(fakePath, "curl"), fakeCurl)
	return toolBin, fakePath, curlLog
}

func runGolangciLintTarget(t *testing.T, toolBin, fakePath, curlLog string) string {
	t.Helper()
	cmd := exec.Command("make", "--no-print-directory", "golangci-lint", "LOCALBIN="+toolBin) //nolint:gosec // G204: fixed target and test-controlled temporary paths.
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(),
		"PATH="+fakePath+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GOLANGCI_TEST_CURL_LOG="+curlLog,
	)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "make golangci-lint failed:\n%s", output)
	return string(output)
}

func readInstallerLog(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	return string(raw)
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o755)) //nolint:gosec // G306: test doubles must be executable.
}
