package scripts_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// #1143: the nightly release procedure used to live only in a scheduled task's
// prompt, so its decisions (detached HEAD, tag already at HEAD, docs-only since
// the last tag, behind/diverged fork) were prose no test could reach. The
// preflight makes each one a verdict + exit code:
//
//	cut:  <tag>      0    safe to run make robne-release
//	skip: <reason>  10    nothing to do; not a failure
//	stop: <reason>   2    needs a human
//
// These tests pin every verdict against a real fixture repository with a real
// bare "fork" remote, so the fast-forward case exercises git rather than a mock.

const checkFixtureDate = "2026-11-18T02:15:00+00:00"

type checkFixture struct {
	Repo   string
	Remote string
	Branch string
}

func gitEnv() []string {
	return append(os.Environ(),
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
		"GIT_AUTHOR_DATE="+checkFixtureDate,
		"GIT_COMMITTER_DATE="+checkFixtureDate,
	)
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: fixture repository
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func newCheckFixture(t *testing.T) checkFixture {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	require.NoError(t, os.Mkdir(remote, 0o700))
	gitRun(t, remote, "init", "--bare", "-q")

	repo := filepath.Join(dir, "work")
	require.NoError(t, os.Mkdir(repo, 0o700))
	branch := "pgarciaq-rosocp-superpowers-phase17"
	gitRun(t, repo, "init", "-q", "-b", branch)
	writeRepoFile(t, repo, "internal/fixture.go", "package fixture\n")
	writeRepoFile(t, repo, "docs/guide.md", "# guide\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "fixture commit")
	gitRun(t, repo, "remote", "add", "pgarciaq", remote)
	gitRun(t, repo, "push", "-q", "-u", "pgarciaq", branch)
	return checkFixture{Repo: repo, Remote: remote, Branch: branch}
}

func writeRepoFile(t *testing.T, repo, rel, content string) {
	t.Helper()
	path := filepath.Join(repo, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func (f checkFixture) commitFile(t *testing.T, rel, content, msg string) string {
	t.Helper()
	writeRepoFile(t, f.Repo, rel, content)
	gitRun(t, f.Repo, "add", ".")
	gitRun(t, f.Repo, "commit", "-q", "-m", msg)
	return gitRun(t, f.Repo, "rev-parse", "HEAD")
}

func (f checkFixture) tagHead(t *testing.T, tag string) {
	t.Helper()
	gitRun(t, f.Repo, "tag", tag)
}

func (f checkFixture) slugVersion(sha string) string {
	return "0.17.20261118-0215-" + sha[:7]
}

// pushFromClone writes a commit in a second checkout of the bare fork and
// pushes it, leaving the fixture's own checkout behind that commit.
func (f checkFixture) pushFromClone(t *testing.T, rel, content string) string {
	t.Helper()
	clone := t.TempDir()
	gitRun(t, clone, "clone", "-q", f.Remote, ".")
	gitRun(t, clone, "checkout", "-q", f.Branch)
	writeRepoFile(t, clone, rel, content)
	gitRun(t, clone, "add", ".")
	gitRun(t, clone, "commit", "-q", "-m", "fork commit")
	sha := gitRun(t, clone, "rev-parse", "HEAD")
	gitRun(t, clone, "push", "-q", "origin", f.Branch)
	return sha
}

func runCheck(t *testing.T, repo string) (stdout, stderr string, code int) {
	t.Helper()
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	cmd := exec.Command(filepath.Join(root, "scripts", "robne-release-check.sh")) //nolint:gosec // G204: the repo's own script on a fixture repository
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "ROBNE_RELEASE_REPO=pgarciaq/ros-ocp-backend")
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err = cmd.Run()
	code = 0
	if err != nil {
		var exitErr *exec.ExitError
		require.True(t, errors.As(err, &exitErr), "script failed to start: %v", err)
		code = exitErr.ExitCode()
	}
	return strings.TrimSpace(out.String()), errb.String(), code
}

func TestRobneReleaseCheck_CutsWhenCodeChangedSinceTag(t *testing.T) {
	f := newCheckFixture(t)
	f.tagHead(t, "robne-0.17.20261118-0215-0000000")
	sha := f.commitFile(t, "internal/fixture.go", "package fixture // changed\n", "code change")
	gitRun(t, f.Repo, "push", "-q", "pgarciaq", f.Branch)

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 0, code, "a releasable commit must exit 0; stderr: %s", stderr)
	require.Equal(t, "cut: robne-"+f.slugVersion(sha), stdout,
		"the verdict must carry the tag make robne-release will push")
}

func TestRobneReleaseCheck_SkipsDocsOnlySinceTag(t *testing.T) {
	f := newCheckFixture(t)
	tag := "robne-0.17.20261118-0215-1111111"
	f.tagHead(t, tag)
	writeRepoFile(t, f.Repo, "docs/guide.md", "# guide\nmore\n")
	writeRepoFile(t, f.Repo, "docs-site/page.md", "# page\n")
	// A documentation asset, not markdown: it cannot change the binary, so it
	// must classify as docs — the path-set branch is what decides this, since
	// the *.md rule would not catch it.
	writeRepoFile(t, f.Repo, "docs-site/assets/diagram.png", "png\n")
	writeRepoFile(t, f.Repo, "mkdocs.yml", "site_name: ros\n")
	writeRepoFile(t, f.Repo, "README.md", "# readme\n")
	gitRun(t, f.Repo, "add", ".")
	gitRun(t, f.Repo, "commit", "-q", "-m", "docs only")
	gitRun(t, f.Repo, "push", "-q", "pgarciaq", f.Branch)

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 10, code, "docs-only is a skip, not a failure; stderr: %s", stderr)
	require.Equal(t, "skip: docs-only since "+tag, stdout,
		"the skip reason must name the tag the diff starts at")
}

func TestRobneReleaseCheck_SkipsWhenHeadAlreadyReleased(t *testing.T) {
	f := newCheckFixture(t)
	tag := "robne-0.17.20261118-0215-2222222"
	f.tagHead(t, tag)

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 10, code, "an already-released HEAD is a skip; stderr: %s", stderr)
	require.Contains(t, stdout, "skip: HEAD already released")
	require.Contains(t, stdout, tag, "the skip must name the tag that released it")
}

func TestRobneReleaseCheck_StopsOnDirtyTree(t *testing.T) {
	f := newCheckFixture(t)
	f.tagHead(t, "robne-0.17.20261118-0215-3333333")
	writeRepoFile(t, f.Repo, "internal/fixture.go", "package fixture // uncommitted\n")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 2, code, "a dirty tree needs a human; stderr: %s", stderr)
	require.Contains(t, stdout, "stop:")
	require.Contains(t, stdout, "dirty", "the stop must name the dirty tree")
}

func TestRobneReleaseCheck_StopsOnNonPhaseBranch(t *testing.T) {
	f := newCheckFixture(t)
	gitRun(t, f.Repo, "checkout", "-q", "-b", "main")
	gitRun(t, f.Repo, "push", "-q", "pgarciaq", "main")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 2, code, "a non-phase branch needs a human; stderr: %s", stderr)
	require.Contains(t, stdout, "stop:")
	require.Contains(t, stdout, "pgarciaq-rosocp-superpowers-phase",
		"the stop must name the accepted branch shape")
}

func TestRobneReleaseCheck_StopsOnDetachedHead(t *testing.T) {
	f := newCheckFixture(t)
	gitRun(t, f.Repo, "checkout", "-q", "--detach", "HEAD")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 2, code, "a detached HEAD needs a human; stderr: %s", stderr)
	require.Contains(t, stdout, "stop:")
	require.Contains(t, stdout, "detached")
}

func TestRobneReleaseCheck_FastForwardsBehindCheckoutBeforeVerdict(t *testing.T) {
	f := newCheckFixture(t)
	f.tagHead(t, "robne-0.17.20261118-0215-4444444")
	sha := f.pushFromClone(t, "internal/fixture.go", "package fixture // fork ahead\n")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 0, code, "a fast-forwardable checkout must still release; stderr: %s", stderr)
	require.Equal(t, "cut: robne-"+f.slugVersion(sha), stdout,
		"the verdict must describe the fork's HEAD, not the stale checkout")
	require.Equal(t, sha, gitRun(t, f.Repo, "rev-parse", "HEAD"),
		"the checkout must be fast-forwarded, so the tag lands on the fork's HEAD")
}

func TestRobneReleaseCheck_StopsOnDivergedBranch(t *testing.T) {
	f := newCheckFixture(t)
	f.tagHead(t, "robne-0.17.20261118-0215-5555555")
	f.commitFile(t, "docs/guide.md", "# guide\nlocal\n", "local commit")
	f.pushFromClone(t, "internal/fixture.go", "package fixture // fork commit\n")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 2, code, "divergence needs a human; stderr: %s", stderr)
	require.Contains(t, stdout, "stop:")
	require.Contains(t, stdout, "diverged")
}

func TestRobneReleaseCheck_StopsWhenLocalBranchIsAhead(t *testing.T) {
	f := newCheckFixture(t)
	f.tagHead(t, "robne-0.17.20261118-0215-6666666")
	f.commitFile(t, "internal/fixture.go", "package fixture // unpushed\n", "unpushed")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 2, code, "unpushed commits must not be released unattended; stderr: %s", stderr)
	require.Contains(t, stdout, "stop:")
	require.Contains(t, stdout, "ahead")
}

func TestRobneReleaseCheck_StopsWhenBranchIsMissingOnFork(t *testing.T) {
	f := newCheckFixture(t)
	gitRun(t, f.Repo, "checkout", "-q", "-b", "pgarciaq-rosocp-superpowers-phase18")

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 2, code, "a branch the fork does not have needs a human; stderr: %s", stderr)
	require.Contains(t, stdout, "stop:")
	require.Contains(t, stdout, "pgarciaq-rosocp-superpowers-phase18")
}

func TestRobneReleaseCheck_CutsFirstReleaseWithoutTags(t *testing.T) {
	f := newCheckFixture(t)

	stdout, stderr, code := runCheck(t, f.Repo)
	require.Equal(t, 0, code, "a repository with no release tag has everything to release; stderr: %s", stderr)
	sha := gitRun(t, f.Repo, "rev-parse", "HEAD")
	require.Equal(t, "cut: robne-"+f.slugVersion(sha), stdout)
}
