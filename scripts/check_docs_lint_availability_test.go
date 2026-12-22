package scripts_test

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// #1236: docs-lint runs on pull requests that can add hostile directory
// entries or tiny Markdown inputs. These fixtures pin the availability
// boundary: bounded regular-file snapshots and linear work on the demonstrated
// inputs. The runner always owns a process group so a regression cannot leave a
// scanner blocked on a FIFO or spinning in a regex after the test returns.

const (
	docsLintAvailabilityBudget = 5 * time.Second
	docsLintValidPageBudget    = 10 * time.Second
	docsLintMaxFixtureBytes    = 1024 * 1024
)

type docsLintRunOptions struct {
	addressSpaceKB int
	pythonPath     string
	timeout        time.Duration
	args           []string
	extraEnv       map[string]string
}

type docsLintRunResult struct {
	output     string
	err        error
	timedOut   bool
	elapsed    time.Duration
	budget     time.Duration
	userTime   time.Duration
	systemTime time.Duration
}

func writeDocsLintFixture(t *testing.T, tree string, files map[string]string) {
	t.Helper()
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "check-docs-lint.sh")
	if override := os.Getenv("DOCS_LINT_TEST_SCRIPT"); override != "" {
		script = override
	}

	treeScript := filepath.Join(tree, "scripts", "check-docs-lint.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(treeScript), 0o750)) //nolint:gosec // fixture tree
	content, err := os.ReadFile(script)                              //nolint:gosec // repo gate or explicit mutation fixture
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(treeScript, content, 0o750)) //nolint:gosec // must stay executable

	for name, body := range files {
		path := filepath.Join(tree, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))  //nolint:gosec // fixture tree
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600)) //nolint:gosec // fixture file
	}
}

func docsLintEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			out = append(out, entry)
		}
	}
	return append(out, prefix+value)
}

func docsLintPython312(t *testing.T, tree string) string {
	t.Helper()
	bin := filepath.Join(tree, "test-bin")
	require.NoError(t, os.MkdirAll(bin, 0o750)) //nolint:gosec // fixture tree
	python, err := exec.LookPath("python3.12")
	if err != nil {
		python, err = exec.LookPath("python3")
		require.NoError(t, err)
		t.Logf("python3.12 unavailable; availability fixtures use %s", python)
	}
	link := filepath.Join(bin, "python3")
	if target, readErr := os.Readlink(link); readErr == nil {
		if target == python {
			return bin
		}
		require.NoError(t, os.Remove(link))
	} else {
		_, statErr := os.Lstat(link)
		require.True(t, os.IsNotExist(statErr),
			"test-bin/python3 must be absent or a symlink to the selected interpreter")
	}
	require.NoError(t, os.Symlink(python, link))
	return bin
}

func docsLintPythonExecutable(t *testing.T, tree string) string {
	t.Helper()
	return filepath.Join(docsLintPython312(t, tree), "python3")
}

func docsLintRunEnv(t *testing.T, tree string, opts docsLintRunOptions) []string {
	t.Helper()
	env := os.Environ()
	pythonBin := docsLintPython312(t, tree)
	env = docsLintEnv(env, "PATH", pythonBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if opts.pythonPath != "" {
		env = docsLintEnv(env, "PYTHONPATH", opts.pythonPath)
	}
	for key, value := range opts.extraEnv {
		env = docsLintEnv(env, key, value)
	}
	return env
}

func runDocsLintFixture(t *testing.T, tree string, opts docsLintRunOptions) docsLintRunResult {
	t.Helper()
	treeScript := filepath.Join(tree, "scripts", "check-docs-lint.sh")
	timeout := opts.timeout
	if timeout == 0 {
		timeout = docsLintAvailabilityBudget
	}

	command := treeScript
	args := append([]string(nil), opts.args...)
	if opts.addressSpaceKB > 0 {
		// Apply the ceiling to the scanner itself. A bash launcher that runs
		// `ulimit -v` first can already exceed the new ceiling because its
		// locale-archive mapping is larger than the test budget; its next
		// allocation then fails before exec. prlimit execs the scanner directly.
		prlimit, err := exec.LookPath("prlimit")
		require.NoError(t, err, "prlimit is required for address-space-limited fixtures")
		limitBytes := strconv.FormatInt(int64(opts.addressSpaceKB)*1024, 10)
		command = prlimit
		args = append([]string{
			"--as=" + limitBytes + ":" + limitBytes,
			"--",
			treeScript,
		}, opts.args...)
	}
	cmd := exec.Command(command, args...) //nolint:gosec // fixture copy of the repo's own gate
	cmd.Dir = tree
	cmd.Env = docsLintRunEnv(t, tree, opts)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output

	start := time.Now()
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	result := docsLintRunResult{budget: timeout}
	select {
	case err := <-done:
		result.err = err
	case <-timer.C:
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		result.err = <-done
		result.timedOut = true
	}
	result.output = output.String()
	result.elapsed = time.Since(start)
	result.userTime = cmd.ProcessState.UserTime()
	result.systemTime = cmd.ProcessState.SystemTime()
	return result
}

func runDocsLintAvailability(t *testing.T, files map[string]string) docsLintRunResult {
	t.Helper()
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	return runDocsLintFixture(t, tree, docsLintRunOptions{})
}

func requireDocsLintCompleted(t *testing.T, result docsLintRunResult) {
	t.Helper()
	budget := result.budget
	if budget == 0 {
		budget = docsLintAvailabilityBudget
	}
	require.False(t, result.timedOut,
		"scanner exceeded the %s availability budget; output:\n%s", budget, result.output)
	require.Less(t, result.elapsed, budget,
		"scanner did not leave headroom under the budget; output:\n%s", result.output)
}

func requireDocsLintCPU(t *testing.T, result docsLintRunResult) {
	t.Helper()
	used := result.userTime + result.systemTime
	require.Less(t, used, docsLintValidPageBudget,
		"scanner CPU %s exceeded %s (wall %s); output:\n%s",
		used, docsLintValidPageBudget, result.elapsed, result.output)
}

func runDocsLintResourceControl(t *testing.T, files map[string]string) docsLintRunResult {
	t.Helper()
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	return runDocsLintFixture(t, tree, docsLintRunOptions{
		addressSpaceKB: 100 * 1024,
		timeout:        docsLintValidPageBudget,
	})
}

func requireNoPythonTraceback(t *testing.T, output string) {
	t.Helper()
	require.NotContains(t, output, "Traceback (most recent call last)")
	require.NotContains(t, output, "MemoryError")
}

func unsafeMarkdownCount(t *testing.T, output string) int {
	t.Helper()
	match := regexp.MustCompile(`(?i)unsafe Markdown inputs:\s+(\d+)`).FindStringSubmatch(output)
	require.NotNil(t, match, "scanner must report the unsafe-input count; output:\n%s", output)
	count, err := strconv.Atoi(match[1])
	require.NoError(t, err)
	return count
}

func requireUnsafeFinding(t *testing.T, result docsLintRunResult, fragments ...string) {
	t.Helper()
	requireDocsLintCompleted(t, result)
	require.Error(t, result.err, "unsafe input must fail closed; output:\n%s", result.output)
	requireNoPythonTraceback(t, result.output)
	require.Positive(t, unsafeMarkdownCount(t, result.output), "output:\n%s", result.output)
	for _, fragment := range fragments {
		require.Contains(t, result.output, fragment, "output:\n%s", result.output)
	}
}

func TestCheckDocsLint_ZeroDeviceSymlinkFailsClosedUnderAddressSpaceLimit(t *testing.T) {
	files := docsLintCleanFiles()
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	require.NoError(t, os.Symlink("/dev/zero", filepath.Join(tree, "docs-site", "zero.md")))

	result := runDocsLintFixture(t, tree, docsLintRunOptions{addressSpaceKB: 100 * 1024})
	requireUnsafeFinding(t, result, "docs-site/zero.md", "symbolic link")
}

func TestCheckDocsLint_SymlinkedDocsSiteRootFailsClosed(t *testing.T) {
	// Discovery used to start at Path.rglob(), which follows a symlinked root.
	// The per-file reader cannot bound a tree whose location was chosen by the
	// link, so the root itself must be part of the regular-directory boundary.
	for _, tc := range []struct {
		name     string
		absolute bool
	}{
		{name: "relative fixture directory"},
		{name: "absolute fixture directory", absolute: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			tree := t.TempDir()
			writeDocsLintFixture(t, tree, files)
			target := filepath.Join(tree, "docs-site-real")
			require.NoError(t, os.Rename(filepath.Join(tree, "docs-site"), target))
			if !tc.absolute {
				target = "docs-site-real"
			}
			require.NoError(t, os.Symlink(target, filepath.Join(tree, "docs-site")))

			result := runDocsLintFixture(t, tree, docsLintRunOptions{})
			requireUnsafeFinding(t, result, "docs-site", "symbolic link")
		})
	}
}

func TestCheckDocsLint_SymlinkDirectoryLinkTargetsFailClosed(t *testing.T) {
	// A symlinked directory is not walked by discovery. If a link then names it
	// as a page, anchor validation must not silently skip the target: the old
	// path-based resolver followed the link and validated the real page.
	for _, tc := range []struct {
		name   string
		target string
		link   string
	}{
		{
			name:   "directory index target",
			target: "docs-site/real-guide/index.md",
			link:   "guide#missing",
		},
		{
			name:   "symlinked ancestor of a page",
			target: "docs-site/real-guide/page.md",
			link:   "guide/page.md#missing",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files[tc.target] = "# Present\n"
			files["docs-site/source.md"] = "# Source\n\n[target](" + tc.link + ")\n"
			tree := t.TempDir()
			writeDocsLintFixture(t, tree, files)
			require.NoError(t, os.Symlink(
				"real-guide", filepath.Join(tree, "docs-site", "guide"),
			))

			result := runDocsLintFixture(t, tree, docsLintRunOptions{})
			requireUnsafeFinding(t, result, "docs-site/guide", "symbolic link")
		})
	}
}

func TestCheckDocsLint_UnsafeMarkdownDirectoryEntriesFailClosed(t *testing.T) {
	t.Run("symlink to regular file", func(t *testing.T) {
		files := docsLintCleanFiles()
		files["outside-target.md"] = "# regular target\n"
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		require.NoError(t, os.Symlink(
			filepath.Join("..", "outside-target.md"),
			filepath.Join(tree, "docs-site", "alias.md"),
		))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{})
		requireUnsafeFinding(t, result, "docs-site/alias.md", "symbolic link")
	})

	t.Run("symlinked directory entry", func(t *testing.T) {
		files := docsLintCleanFiles()
		files["docs-site/real-guide/index.md"] = "# Guide Home\n"
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		require.NoError(t, os.Symlink(
			"real-guide", filepath.Join(tree, "docs-site", "guide"),
		))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{})
		requireUnsafeFinding(t, result, "docs-site/guide", "symbolic link")
	})

	t.Run("oversized sparse regular file", func(t *testing.T) {
		files := docsLintCleanFiles()
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		huge := filepath.Join(tree, "docs-site", "huge.md")
		require.NoError(t, os.WriteFile(huge, nil, 0o600))
		require.NoError(t, os.Truncate(huge, 8*docsLintMaxFixtureBytes))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{})
		requireUnsafeFinding(t, result, "docs-site/huge.md", "too large")
	})

	t.Run("direct FIFO", func(t *testing.T) {
		files := docsLintCleanFiles()
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		require.NoError(t, syscall.Mkfifo(filepath.Join(tree, "docs-site", "pipe.md"), 0o600))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{})
		requireUnsafeFinding(t, result, "docs-site/pipe.md", "not a regular file")
	})

	t.Run("direct Unix socket", func(t *testing.T) {
		files := docsLintCleanFiles()
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		socket := filepath.Join(tree, "docs-site", "socket.md")
		listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
		require.NoError(t, err)
		listener.SetUnlinkOnClose(false)
		require.NoError(t, listener.Close())
		_, err = os.Lstat(socket)
		require.NoError(t, err, "the socket directory entry must survive the listener")

		result := runDocsLintFixture(t, tree, docsLintRunOptions{})
		requireUnsafeFinding(t, result, "docs-site/socket.md", "not a regular file")
	})

	t.Run("directory named markdown", func(t *testing.T) {
		files := docsLintCleanFiles()
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		require.NoError(t, os.Mkdir(filepath.Join(tree, "docs-site", "directory.md"), 0o750))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{})
		requireUnsafeFinding(t, result, "docs-site/directory.md", "not a regular file")
	})
}

func TestCheckDocsLint_ReadRacesAndShortStatFailClosed(t *testing.T) {
	t.Run("file disappears after discovery", func(t *testing.T) {
		files := docsLintCleanFiles()
		files["docs-site/vanish.md"] = "# present at discovery\n"
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		faults := filepath.Join(tree, "faults")
		require.NoError(t, os.MkdirAll(faults, 0o750)) //nolint:gosec // fixture tree
		require.NoError(t, os.WriteFile(filepath.Join(faults, "sitecustomize.py"), []byte(`import io
import os
_real_open = os.open
_real_io_open = io.open
_target = os.path.join(os.getcwd(), "docs-site", "vanish.md")
def _candidate(path, dir_fd):
    if dir_fd is not None:
        try:
            base = os.readlink("/proc/self/fd/%d" % dir_fd)
        except OSError:
            return None
        return os.path.abspath(os.path.join(base, os.fspath(path)))
    return os.path.abspath(os.fspath(path))
def _vanish(path, dir_fd):
    if _candidate(path, dir_fd) == _target:
        try:
            os.unlink(_target)
        except FileNotFoundError:
            pass
def _open_and_vanish(path, flags, *args, **kwargs):
    _vanish(path, kwargs.get("dir_fd"))
    return _real_open(path, flags, *args, **kwargs)
def _io_open_and_vanish(path, *args, **kwargs):
    _vanish(path, kwargs.get("dir_fd"))
    return _real_io_open(path, *args, **kwargs)
os.open = _open_and_vanish
io.open = _io_open_and_vanish
`), 0o600))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{pythonPath: faults})
		requireUnsafeFinding(t, result, "docs-site/vanish.md", "cannot read")
		require.Contains(t, strings.ToLower(result.output), "no such file")
	})

	t.Run("file becomes unreadable after discovery", func(t *testing.T) {
		files := docsLintCleanFiles()
		files["docs-site/unreadable.md"] = "# readable at discovery\n"
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		faults := filepath.Join(tree, "faults")
		require.NoError(t, os.MkdirAll(faults, 0o750)) //nolint:gosec // fixture tree
		require.NoError(t, os.WriteFile(filepath.Join(faults, "sitecustomize.py"), []byte(`import io
import os
_real_open = os.open
_real_io_open = io.open
_target = os.path.join(os.getcwd(), "docs-site", "unreadable.md")
def _candidate(path, dir_fd):
    if dir_fd is not None:
        try:
            base = os.readlink("/proc/self/fd/%d" % dir_fd)
        except OSError:
            return None
        return os.path.abspath(os.path.join(base, os.fspath(path)))
    return os.path.abspath(os.fspath(path))
def _deny(path, dir_fd):
    if _candidate(path, dir_fd) == _target:
        os.chmod(_target, 0)
        if hasattr(os, "geteuid") and os.geteuid() == 0:
            raise PermissionError(13, "Permission denied", _target)
def _open_after_chmod(path, flags, *args, **kwargs):
    _deny(path, kwargs.get("dir_fd"))
    return _real_open(path, flags, *args, **kwargs)
def _io_open_after_chmod(path, *args, **kwargs):
    _deny(path, kwargs.get("dir_fd"))
    return _real_io_open(path, *args, **kwargs)
os.open = _open_after_chmod
io.open = _io_open_after_chmod
`), 0o600))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{pythonPath: faults})
		requireUnsafeFinding(t, result, "docs-site/unreadable.md", "cannot read")
		require.Contains(t, strings.ToLower(result.output), "permission denied")
	})

	t.Run("short st_size cannot bypass the read bound", func(t *testing.T) {
		files := docsLintCleanFiles()
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		liar := filepath.Join(tree, "docs-site", "liar.md")
		require.NoError(t, os.WriteFile(liar, nil, 0o600))
		require.NoError(t, os.Truncate(liar, 8*docsLintMaxFixtureBytes))
		faults := filepath.Join(tree, "faults")
		require.NoError(t, os.MkdirAll(faults, 0o750)) //nolint:gosec // fixture tree
		require.NoError(t, os.WriteFile(filepath.Join(faults, "sitecustomize.py"), []byte(`import os
_real_fstat = os.fstat
_real_stat = os.stat
_target = os.path.join(os.getcwd(), "docs-site", "liar.md")
def _short_stat(result):
    fields = list(result)
    fields[6] = 4096
    return os.stat_result(fields)
def _short_st_size(fd):
    result = _real_fstat(fd)
    try:
        path = os.readlink("/proc/self/fd/%d" % fd)
    except OSError:
        return result
    return _short_stat(result) if path == _target else result
def _stat_short(path, *args, **kwargs):
    result = _real_stat(path, *args, **kwargs)
    dir_fd = kwargs.get("dir_fd")
    if dir_fd is not None:
        try:
            base = os.readlink("/proc/self/fd/%d" % dir_fd)
        except OSError:
            return result
        path = os.path.join(base, os.fspath(path))
    if os.path.abspath(os.fspath(path)) == _target:
        return _short_stat(result)
    return result
os.fstat = _short_st_size
os.stat = _stat_short
`), 0o600))

		result := runDocsLintFixture(t, tree, docsLintRunOptions{pythonPath: faults})
		requireUnsafeFinding(t, result, "docs-site/liar.md", "read bound")

		budget := runDocsLintFixture(t, tree, docsLintRunOptions{
			addressSpaceKB: 100 * 1024,
			pythonPath:     faults,
			args:           []string{"--page-budget-only"},
		})
		requireUnsafeFinding(t, budget,
			"docs-site/liar.md", "read bound",
			"actual size is greater than 1,048,576 bytes")
	})
}

func TestCheckDocsLint_AncestorDirectorySwapFailsClosed(t *testing.T) {
	// O_NOFOLLOW protects only the final component. Swap an ancestor to a
	// symlink immediately before the read: a path-based reader follows it and
	// lints an outside regular file. The safe boundary must open each directory
	// component relative to an already-trusted directory descriptor.
	files := docsLintCleanFiles()
	files["docs-site/sub/file.md"] = "# safe\n"
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	outside := filepath.Join(tree, "outside")
	require.NoError(t, os.Mkdir(outside, 0o750)) //nolint:gosec // fixture tree
	require.NoError(t, os.WriteFile(filepath.Join(outside, "file.md"),
		[]byte("[outside](missing.md)\n"), 0o600))
	faults := filepath.Join(tree, "faults")
	require.NoError(t, os.MkdirAll(faults, 0o750)) //nolint:gosec // fixture tree
	require.NoError(t, os.WriteFile(filepath.Join(faults, "sitecustomize.py"), []byte(`import io
import os
_real_open = os.open
_real_io_open = io.open
_root = os.getcwd()
_sub = os.path.join(_root, "docs-site", "sub")
_target = os.path.join(_sub, "file.md")
_outside = os.path.join(_root, "outside")
_flag = os.path.join(_root, "swapped")
def _candidate(path, dir_fd):
    if dir_fd is not None:
        try:
            base = os.readlink("/proc/self/fd/%d" % dir_fd)
        except OSError:
            return None
        return os.path.abspath(os.path.join(base, os.fspath(path)))
    return os.path.abspath(os.fspath(path))
def _swap_ancestor(path, dir_fd):
    if os.path.exists(_flag):
        return
    if _candidate(path, dir_fd) == _target:
        os.rename(_sub, _sub + ".real")
        os.symlink(_outside, _sub)
        _real_io_open(_flag, "w").close()
def _open_and_swap(path, flags, *args, **kwargs):
    _swap_ancestor(path, kwargs.get("dir_fd"))
    return _real_open(path, flags, *args, **kwargs)
def _io_open_and_swap(path, *args, **kwargs):
    _swap_ancestor(path, kwargs.get("dir_fd"))
    return _real_io_open(path, *args, **kwargs)
os.open = _open_and_swap
io.open = _io_open_and_swap
`), 0o600))

	result := runDocsLintFixture(t, tree, docsLintRunOptions{pythonPath: faults})
	require.NotContains(t, result.output, "docs-site/sub/file.md: missing.md",
		"the scanner followed the swapped ancestor and linted outside content")
	requireUnsafeFinding(t, result, "docs-site/sub/file.md", "sub")
}

func TestCheckDocsLint_DeepDirectoryTreeDoesNotExhaustPythonStack(t *testing.T) {
	// Git can check out paths far deeper than Python's call-stack limit. Keep a
	// sentinel at the bottom so the test proves discovery reached the file rather
	// than passing because the deep subtree was skipped.
	files := docsLintCleanFiles()
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	deep := filepath.Join(tree, "docs-site")
	for depth := 0; depth < 1100; depth++ {
		deep = filepath.Join(deep, "d")
	}
	require.NoError(t, os.MkdirAll(deep, 0o750)) //nolint:gosec // fixture tree
	bottom := filepath.Join(deep, "bottom.md")
	require.NoError(t, os.WriteFile(bottom,
		[]byte("# Bottom\n\n[missing](#absent)\n"), 0o600)) //nolint:gosec // fixture file

	result := runDocsLintFixture(t, tree, docsLintRunOptions{})
	requireDocsLintCompleted(t, result)
	requireNoPythonTraceback(t, result.output)
	require.Error(t, result.err, "the bottom-page anchor must remain a finding")
	require.Contains(t, result.output, "broken in-page anchors:       1")
	require.Contains(t, result.output, "bottom.md: #absent")
}

func TestCheckDocsLint_SamePageAnchorDoesNotResolveOutsideDocsSite(t *testing.T) {
	// The source is a regular file when discovered. A transient ancestor swap
	// during a later path resolution must not select an outside page's headings.
	// The old scanner resolves docs-site/sub/file.md here; the outside heading
	// either suppresses the genuine finding or makes relative_to() traceback.
	for _, tc := range []struct {
		name        string
		outsideBody string
	}{
		{name: "matching outside heading", outsideBody: "# Outside\n"},
		{name: "different outside heading", outsideBody: "# Different\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/sub/file.md"] = "# Safe\n\n[broken](#outside)\n"
			tree := t.TempDir()
			writeDocsLintFixture(t, tree, files)
			outside := filepath.Join(tree, "outside")
			require.NoError(t, os.Mkdir(outside, 0o750)) //nolint:gosec // fixture tree
			require.NoError(t, os.WriteFile(filepath.Join(outside, "file.md"),
				[]byte(tc.outsideBody), 0o600)) //nolint:gosec // fixture file
			faults := filepath.Join(tree, "faults")
			require.NoError(t, os.MkdirAll(faults, 0o750)) //nolint:gosec // fixture tree
			require.NoError(t, os.WriteFile(filepath.Join(faults, "sitecustomize.py"), []byte(`import os
import pathlib
_real_resolve = pathlib.Path.resolve
_root = os.getcwd()
_sub = os.path.join(_root, "docs-site", "sub")
_outside = os.path.join(_root, "outside")
_flag = os.path.join(_root, "resolved-outside")
def _resolve(self, *args, **kwargs):
    if os.fspath(self) == os.path.join("docs-site", "sub", "file.md") and not os.path.exists(_flag):
        os.rename(_sub, _sub + ".real")
        os.symlink(_outside, _sub)
        try:
            result = _real_resolve(self, *args, **kwargs)
        finally:
            os.unlink(_sub)
            os.rename(_sub + ".real", _sub)
        with open(_flag, "w"):
            pass
        return result
    return _real_resolve(self, *args, **kwargs)
pathlib.Path.resolve = _resolve
`), 0o600))

			result := runDocsLintFixture(t, tree, docsLintRunOptions{pythonPath: faults})
			requireDocsLintCompleted(t, result)
			requireNoPythonTraceback(t, result.output)
			require.Error(t, result.err, "the safe page's broken anchor must remain a finding")
			require.Contains(t, result.output, "broken in-page anchors:       1")
			require.Contains(t, result.output,
				"docs-site/sub/file.md: #outside (no heading #outside in sub/file.md)")
		})
	}
}

func TestCheckDocsLint_AnchorTargetStatRaceFailsClosed(t *testing.T) {
	// fragment_page() probes the target after discovery. Make the target vanish
	// only for that probe: treating the resulting ENOENT as an ordinary missing
	// link would silently drop a real cross-page anchor finding.
	files := docsLintCleanFiles()
	files["docs-site/target.md"] = "# Present\n"
	files["docs-site/source.md"] = "# Source\n\n[cross](target.md#absent)\n"
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	faults := filepath.Join(tree, "faults")
	require.NoError(t, os.MkdirAll(faults, 0o750)) //nolint:gosec // fixture tree
	require.NoError(t, os.WriteFile(filepath.Join(faults, "sitecustomize.py"), []byte(`import inspect
import os
_real_stat = os.stat
_root = os.getcwd()
_target = os.path.join(_root, "docs-site", "target.md")
_marker = os.path.join(_root, "anchor-stat-race-fired")
def _candidate(path, dir_fd):
    if dir_fd is not None:
        try:
            base = os.readlink("/proc/self/fd/%d" % dir_fd)
        except OSError:
            return None
        return os.path.abspath(os.path.join(base, os.fspath(path)))
    return os.path.abspath(os.fspath(path))
def _in_fragment_page():
    frame = inspect.currentframe()
    while frame is not None:
        if frame.f_code.co_name == "fragment_page":
            return True
        frame = frame.f_back
    return False
def _stat(path, *args, **kwargs):
    if _in_fragment_page() and _candidate(path, kwargs.get("dir_fd")) == _target:
        os.rename(_target, _target + ".real")
        try:
            result = _real_stat(path, *args, **kwargs)
        finally:
            os.rename(_target + ".real", _target)
            with open(_marker, "a"):
                pass
        return result
    return _real_stat(path, *args, **kwargs)
os.stat = _stat
`), 0o600))

	result := runDocsLintFixture(t, tree, docsLintRunOptions{pythonPath: faults})
	requireDocsLintCompleted(t, result)
	requireNoPythonTraceback(t, result.output)
	require.FileExists(t, filepath.Join(tree, "anchor-stat-race-fired"),
		"the fault hook must exercise the anchor target probe")
	requireUnsafeFinding(t, result,
		"docs-site/target.md", "changed while checking anchors")
}

func TestCheckDocsLint_UnmatchedBackticksStayWithinBudget(t *testing.T) {
	for _, size := range []int{1000, 2000} {
		t.Run(fmt.Sprintf("n=%d", size), func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/hostile.md"] = "|" + strings.Repeat("`", size) + "x\n|---|---|\n\n| sentinel | row |\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.Error(t, result.err, "the EOF sentinel must remain a real finding")
			require.Contains(t, result.output, "docs-site/hostile.md:4: rows outside a table")
		})
	}
}

func TestCheckDocsLint_JoinedDelimiterCandidatesStayWithinBudget(t *testing.T) {
	for _, size := range []int{4000, 8000} {
		t.Run(fmt.Sprintf("n=%d", size), func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/hostile.md"] = strings.Repeat("|", size) + "x\n\n\n| sentinel | row |\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.Error(t, result.err, "the EOF sentinel must remain a real finding")
			require.Contains(t, result.output, "docs-site/hostile.md:4: rows outside a table")
		})
	}
}

// Max-size resource controls: unlike the defect mutations above, the pinned
// old scanner also passes these table/code-span cases. They guard the
// replacement's memory behavior at the accepted size ceiling; they are not
// old-defect regressions. The separate dense-fragment-link control is a
// measured pre-fix timeout and therefore does not belong in this group.
func TestCheckDocsLint_MaxLengthJoinedDelimiterLineStaysWithinMemoryBudget(t *testing.T) {
	files := docsLintCleanFiles()
	body := "|" + strings.Repeat("a", docsLintMaxFixtureBytes-3) + "||"
	require.Len(t, []byte(body), docsLintMaxFixtureBytes)
	files["docs-site/large.md"] = body

	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
	require.Error(t, result.err, "the joined delimiter must remain a finding")
	require.Contains(t, result.output,
		"docs-site/large.md:1: header and delimiter joined on one line")
}

func TestCheckDocsLint_MaxLengthDenseCodeSpansStayWithinMemoryBudget(t *testing.T) {
	files := docsLintCleanFiles()
	prefix := "| "
	suffix := " | x |\n|---|---|\n| a | b |\n"
	units := (docsLintMaxFixtureBytes - len(prefix) - len(suffix)) / len("`a`")
	files["docs-site/large.md"] = prefix + strings.Repeat("`a`", units) + suffix

	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, "a max-size valid table must pass; output:\n%s", result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_MaxLengthManyColumnTableStaysWithinMemoryBudget(t *testing.T) {
	files := docsLintCleanFiles()
	row := strings.Repeat("|", (docsLintMaxFixtureBytes-2)/2)
	files["docs-site/large.md"] = row + "\n" + row + "\n"
	require.Len(t, []byte(files["docs-site/large.md"]), docsLintMaxFixtureBytes)

	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, "a max-size valid table must pass; output:\n%s", result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_MaxLengthManyBlankLinesStayWithinMemoryBudget(t *testing.T) {
	files := docsLintCleanFiles()
	files["docs-site/large.md"] = strings.Repeat("\n", docsLintMaxFixtureBytes)

	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, "a max-size blank document must pass; output:\n%s", result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_MaxLengthManyRowTableStaysWithinMemoryBudget(t *testing.T) {
	files := docsLintCleanFiles()
	prefix := "|a|\n|-|\n"
	rows := (docsLintMaxFixtureBytes - len(prefix)) / len("|a|\n")
	files["docs-site/large.md"] = prefix + strings.Repeat("|a|\n", rows)
	require.Len(t, []byte(files["docs-site/large.md"]), docsLintMaxFixtureBytes)

	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, "a max-size tall table must pass; output:\n%s", result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_MultipleMaxSizeFilesStayWithinMemoryBudget(t *testing.T) {
	// Resource/implementation control: the pinned old scanner passes this valid
	// corpus too. It fails an implementation that retains every decoded snapshot,
	// which would turn the per-file bound into a corpus-sized allocation. The
	// tighter 80 MiB budget keeps the control short while still exercising 32 MiB
	// of valid input. This is a memory control, not a 5-second CPU regression:
	// the larger timeout avoids load-dependent false failures.
	files := docsLintCleanFiles()
	body := strings.Repeat("a", docsLintMaxFixtureBytes)
	for index := 0; index < 32; index++ {
		files[fmt.Sprintf("docs-site/large-%02d.md", index)] = body
	}

	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	result := runDocsLintFixture(t, tree, docsLintRunOptions{
		addressSpaceKB: 80 * 1024,
		timeout:        30 * time.Second,
	})
	requireDocsLintCompleted(t, result)
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err,
		"valid max-size files must not exhaust the corpus memory budget; output:\n%s", result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_UnmatchedLinkOpenersStayWithinBudget(t *testing.T) {
	for _, size := range []int{32 * 1024, 64 * 1024} {
		t.Run(fmt.Sprintf("bytes=%d", size), func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/hostile.md"] = strings.Repeat("[", size) + "\n\n| sentinel | row |\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.Error(t, result.err, "the EOF sentinel must remain a real finding")
			require.Contains(t, result.output, "docs-site/hostile.md:3: rows outside a table")
		})
	}
}

func TestCheckDocsLint_UnmatchedLinkOpenersInHeadingStayWithinBudget(t *testing.T) {
	for _, size := range []int{32 * 1024, 64 * 1024} {
		t.Run(fmt.Sprintf("bytes=%d", size), func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/hostile.md"] = "# " + strings.Repeat("[", size) +
				"\n\n| sentinel | row |\n"
			files["docs-site/link.md"] = "[fragment](hostile.md#missing)\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.Error(t, result.err, "the EOF sentinel must remain a real finding")
			require.Contains(t, result.output, "docs-site/hostile.md:3: rows outside a table")
		})
	}
}

func TestCheckDocsLint_BangRunBeforeUnmatchedBracketInHeadingStaysWithinBudget(t *testing.T) {
	// This is an implementation-edge control for the linear inline-link
	// scanner, not a mutation of the old regex: the old pattern also handles a
	// bang run in linear time. The scanner must not rediscover the bracket from
	// every bang position.
	for _, size := range []int{32 * 1024, 64 * 1024} {
		t.Run(fmt.Sprintf("bytes=%d", size), func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/hostile.md"] = "# " + strings.Repeat("!", size) + "[\n\n" +
				"| sentinel | row |\n"
			files["docs-site/link.md"] = "[fragment](hostile.md#missing)\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.Error(t, result.err, "the EOF sentinel must remain a real finding")
			require.Contains(t, result.output, "docs-site/hostile.md:3: rows outside a table")
		})
	}
}

func TestCheckDocsLint_ValidMarkdownControlsKeepTheirSemantics(t *testing.T) {
	files := docsLintCleanFiles()
	files["docs-site/target.md"] = "# Target\n\n## Diagram ![icon](missing.png)\n"
	files["docs-site/guide/index.md"] = "# Guide Home\n"
	files["docs-site/links.md"] = "# Local Heading\n\n" +
		"[same page](#local-heading)\n\n" +
		"[ordinary](target.md)\n\n" +
		"[heading](target.md#diagram-icon)\n\n" +
		"[parent path](guide/../target.md#diagram-icon)\n\n" +
		"[directory index](guide#guide-home)\n\n" +
		"![ignored image target](missing.png)\n"
	files["docs-site/table.md"] = "" +
		"| Name | Value | Notes |\n" +
		"|------|-------|-------|\n" +
		"| `a|b` | x | a \\| b |\n"

	result := runDocsLintAvailability(t, files)
	requireDocsLintCompleted(t, result)
	require.NoError(t, result.err, "valid controls must pass; output:\n%s", result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_UniversalNewlineSnapshotsMatchReadText(t *testing.T) {
	// Path.read_text() used universal-newline mode. Keep CRLF and bare-CR
	// documents valid so the bounded byte snapshot does not change semantics.
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "CRLF", body: "# First\r\n# Second\r\n"},
		{name: "bare CR", body: "# First\r# Second\r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/target.md"] = tc.body
			files["docs-site/links.md"] = "" +
				"[first](target.md#first)\n" +
				"[second](target.md#second)\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.NoError(t, result.err,
				"universal-newline input must keep its headings; output:\n%s", result.output)
			require.Contains(t, result.output, "docs-lint: all checks passed")
		})
	}
}

func TestCheckDocsLint_DotPrefixedLinkTargetsKeepPathlibSemantics(t *testing.T) {
	// Path.suffix and os.path.splitext disagree for dot-leading names:
	// Path("..md").suffix == ".md", while splitext("..md")[1] == "".
	// Fragment lookup must therefore use pathlib's suffix decision, not a
	// lexical helper that silently turns a real target into a missing .md page.
	for _, tc := range []struct {
		name string
		link string
		page string
	}{
		{name: "dot-dot-md", link: "..md", page: "..md"},
		{name: "dot-dot-dot-md", link: "...md", page: "...md"},
		{name: "multi-dot-x", link: "....x", page: "....x"},
		{name: "hidden", link: ".hidden", page: ".hidden.md"},
		{name: "trailing-dot", link: "x.", page: "x..md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/"+tc.page] = "# Present\n"
			files["docs-site/links.md"] = "[missing](" + tc.link + "#absent)\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			require.Error(t, result.err,
				"the link must resolve to the fixture page and report its missing anchor; output:\n%s",
				result.output)
			require.Contains(t, result.output, "broken in-page anchors:       1")
			require.Contains(t, result.output, "no heading #absent in "+tc.page)
		})
	}
}

func TestCheckDocsLint_ExtensionlessAliasUsesPathlibSuffix(t *testing.T) {
	// A name with a real suffix is a concrete target, never an extensionless
	// alias. A name without one still resolves through the historical
	// "<target>.md" fallback.
	for _, tc := range []struct {
		name       string
		alias      string
		actualPage string
		wantBroken bool
	}{
		{name: "dot-dot-md", alias: "..md", actualPage: "..md.md", wantBroken: true},
		{name: "dot-dot-dot-md", alias: "...md", actualPage: "...md.md", wantBroken: true},
		{name: "multi-dot-x", alias: "....x", actualPage: "....x.md", wantBroken: true},
		{name: "hidden", alias: ".hidden", actualPage: ".hidden.md"},
		{name: "trailing-dot", alias: "x.", actualPage: "x..md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/"+tc.actualPage] = "# Present\n"
			files["docs-site/links.md"] = "[target](" + tc.alias + ")\n"
			result := runDocsLintAvailability(t, files)
			requireDocsLintCompleted(t, result)
			if !tc.wantBroken {
				require.NoError(t, result.err,
					"the historical extensionless fallback must stay valid; output:\n%s",
					result.output)
				require.Contains(t, result.output, "docs-lint: all checks passed")
				return
			}
			require.Error(t, result.err,
				"a real-suffix target must not be accepted through an alias; output:\n%s",
				result.output)
			require.Contains(t, result.output, "broken in-site targets:       1")
			require.Contains(t, result.output,
				"docs-site/links.md: "+tc.alias+" (missing docs-site/"+tc.alias+")")
		})
	}
}
