package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1107: a robne tag whose publish run was cancelled or failed exists with no
// release object. Release notes now start at the previous *published* release
// (scripts/robne-release-notes.sh), so that tag's commits ride the next
// release in one merged range instead of falling out of the release history,
// and a cut after an unpublished tag is refused (scripts/robne-release-guard.sh).
//
// These tests drive the real scripts against a fixture repository with a fake
// `gh` on PATH: every state (published, missing, in flight, hard query error)
// is reachable deterministically, and the published-previous-tag case is
// compared byte-for-byte with the #910 shape the workflow produced before.

const phaseBranch = "pgarciaq-rosocp-superpowers-phase17"

type releaseFixture struct {
	t     *testing.T
	repo  string
	ghDir string
	path  string
}

func newReleaseFixture(t *testing.T) *releaseFixture {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...) //nolint:gosec // G204: fixture repository
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
			"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
		)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	git("init", "-q")
	git("checkout", "-q", "-b", phaseBranch)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "fixture.txt"), []byte("fixture\n"), 0o600))
	git("add", ".")

	ghDir := t.TempDir()
	stub := filepath.Join(ghDir, "gh")
	stubScript := `#!/usr/bin/env bash
set -euo pipefail
dir="${FAKE_GH_DIR:?}"
case "$1" in
  release)
    tag="$3"
    if [[ -f "$dir/release-error-$tag" ]]; then
      cat "$dir/release-error-$tag" >&2
      exit 1
    fi
    if [[ -f "$dir/published-$tag" ]]; then
      printf '{"tagName":"%s"}\n' "$tag"
      exit 0
    fi
    echo "release not found" >&2
    exit 1
    ;;
  api)
    sha="$(printf '%s' "$2" | sed -E 's/.*head_sha=([0-9a-f]+).*/\1/')"
    if [[ -f "$dir/runs-$sha" ]]; then
      cat "$dir/runs-$sha"
    fi
    ;;
  *)
    echo "fake gh: unsupported: $*" >&2
    exit 2
    ;;
esac
`
	// The fake gh must be executable; nothing else about it is a file-permission contract.
	require.NoError(t, os.WriteFile(stub, []byte(stubScript), 0o700)) //nolint:gosec // G306: test stub must be executable

	return &releaseFixture{t: t, repo: repo, ghDir: ghDir, path: ghDir + string(os.PathListSeparator) + os.Getenv("PATH")}
}

func (f *releaseFixture) commit(subject string) string {
	f.t.Helper()
	cmd := exec.Command("git", "commit", "-q", "--allow-empty", "-m", subject) //nolint:gosec // G204: fixture repository
	cmd.Dir = f.repo
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "git commit: %s", out)
	return f.git("rev-parse", "HEAD")
}

func (f *releaseFixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // G204: fixture repository
	cmd.Dir = f.repo
	out, err := cmd.CombinedOutput()
	require.NoError(f.t, err, "git %v: %s", args, out)
	return strings.TrimSpace(string(out))
}

func (f *releaseFixture) tag(name, sha string) {
	f.t.Helper()
	f.git("tag", name, sha)
}

func (f *releaseFixture) publish(tag string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(f.ghDir, "published-"+tag), nil, 0o600))
}

func (f *releaseFixture) failRun(sha, state string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(f.ghDir, "runs-"+sha), []byte(state), 0o600))
}

func (f *releaseFixture) queryError(tag, msg string) {
	f.t.Helper()
	require.NoError(f.t, os.WriteFile(filepath.Join(f.ghDir, "release-error-"+tag), []byte(msg), 0o600))
}

func (f *releaseFixture) runScript(name string, args ...string) (string, string, error) {
	f.t.Helper()
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(f.t, err)
	cmd := exec.Command(filepath.Join(root, "scripts", name), args...) //nolint:gosec // G204: test harness runs the repo's own release scripts on a fixture repo
	cmd.Dir = f.repo
	cmd.Env = append(os.Environ(), "PATH="+f.path, "FAKE_GH_DIR="+f.ghDir)
	var out, errb strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

// noteBody is what the workflow passes to gh release create: the command
// substitution strips the script's trailing newline.
func noteBody(out string) string {
	return strings.TrimSuffix(out, "\n")
}

func (f *releaseFixture) notes(version, sha string, extra ...string) (string, string, error) {
	f.t.Helper()
	args := append([]string{"--version", version, "--sha", sha, "--repo", "fixture/repo"}, extra...)
	return f.runScript("robne-release-notes.sh", args...)
}

// todaysNotes reproduces the #910 shape the workflow produced before #1107 —
// the reference for "byte-for-byte for the same range".
func (f *releaseFixture) todaysNotes(sha, boundary, subject string) string {
	f.t.Helper()
	// Every fixture branch is phase 17, the current phase.
	notes := "This is a **robne CLI** release: the standalone offline/batch recommendations binary — not the ros-ocp-backend service or its container image.\n\n"
	notes += "Built from commit " + sha + " on the phase 17 branch.\n\n"
	if boundary != "" {
		notes += "This release carries:\n\n"
		notes += strings.TrimSuffix(f.git("log", "--format=- %s", boundary+"..HEAD"), "\n")
		notes += "\n\n"
	}
	return notes + subject
}

func TestRobneReleaseNotes_PublishedPreviousTagKeepsTodaysShape(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("fix: first")
	prev := f.commit("feat: second")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", prev)
	head := f.commit("chore: third")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", head)
	f.publish("robne-0.17.20260101-0100-aaaaaaa")

	out, errOut, err := f.notes("0.17.20260102-0100-"+head[:7], head,
		"--exclude-tag", "robne-0.17.20260102-0100-bbbbbbb")
	require.NoError(t, err, "stderr: %s", errOut)

	want := f.todaysNotes(head, "robne-0.17.20260101-0100-aaaaaaa", "chore: third")
	assert.Equal(t, want, noteBody(out))
}

func TestRobneReleaseNotes_SkippedPublishMergesBothRanges(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("one: oldest, already released")
	released := f.commit("two: before the hole")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", released)
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	skipped := f.commit("three: in the skipped tag")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", skipped)
	f.failRun(skipped, "completed|failure|https://github.com/fixture/repo/actions/runs/1")
	f.commit("four: after the hole")
	head := f.commit("five: this release")
	f.tag("robne-0.17.20260103-0100-ccccccc", head)

	out, errOut, err := f.notes("0.17.20260103-0100-"+head[:7], head,
		"--exclude-tag", "robne-0.17.20260103-0100-ccccccc")
	require.NoError(t, err, "stderr: %s", errOut)

	want := f.todaysNotes(head, "robne-0.17.20260101-0100-aaaaaaa", "five: this release")
	assert.Equal(t, want, noteBody(out), "the skipped tag's commits must ride the next release")

	// Reverse chronological, ending with this release's own subject.
	bullets := []string{"- five: this release", "- four: after the hole", "- three: in the skipped tag"}
	last := -1
	for _, bullet := range bullets {
		idx := strings.Index(out, bullet)
		require.NotEqual(t, -1, idx, "missing bullet %q in:\n%s", bullet, out)
		assert.Greater(t, idx, last, "bullet %q out of reverse-chronological order", bullet)
		last = idx
	}
	assert.NotContains(t, out, "already released", "commits before the published release stay out of the range")
	assert.NotContains(t, out, "two: before the hole", "commits already in the published release stay out of the range")
	assert.True(t, strings.HasSuffix(out, "\nfive: this release\n"), "notes must end with this release's subject")
}

func TestRobneReleaseNotes_LatestSkippedTagAbsorbedEvenIfOlderOnesPublished(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("one: released")
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	first := "robne-0.17.20260101-0100-aaaaaaa"
	f.tag(first, f.git("rev-parse", "HEAD"))
	skipped := f.commit("two: in the skipped tag")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", skipped)
	f.failRun(skipped, "completed|cancelled|https://github.com/fixture/repo/actions/runs/2")
	head := f.commit("three: this release")
	f.tag("robne-0.17.20260103-0100-ccccccc", head)

	out, errOut, err := f.notes("0.17.20260103-0100-"+head[:7], head,
		"--exclude-tag", "robne-0.17.20260103-0100-ccccccc")
	require.NoError(t, err, "stderr: %s", errOut)

	assert.Equal(t, f.todaysNotes(head, first, "three: this release"), noteBody(out))
}

func TestRobneReleaseNotes_InFlightPreviousPublishMergesRatherThanDrops(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("one: released")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", f.git("rev-parse", "HEAD"))
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	inFlight := f.commit("two: publishing right now")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", inFlight)
	f.failRun(inFlight, "in_progress||https://github.com/fixture/repo/actions/runs/3")
	head := f.commit("three: this release")
	f.tag("robne-0.17.20260103-0100-ccccccc", head)

	out, errOut, err := f.notes("0.17.20260103-0100-"+head[:7], head,
		"--exclude-tag", "robne-0.17.20260103-0100-ccccccc")
	require.NoError(t, err, "stderr: %s", errOut)

	assert.Equal(t, f.todaysNotes(head, "robne-0.17.20260101-0100-aaaaaaa", "three: this release"), noteBody(out),
		"an in-flight publish is not a boundary: merging may duplicate, but never drops, its commits")
}

func TestRobneReleaseNotes_FirstReleaseEver(t *testing.T) {
	f := newReleaseFixture(t)
	head := f.commit("feat: first release")

	out, errOut, err := f.notes("0.17.20260101-0100-"+head[:7], head)
	require.NoError(t, err, "stderr: %s", errOut)

	assert.Equal(t, f.todaysNotes(head, "", "feat: first release"), noteBody(out))
}

func TestRobneReleaseNotes_HardQueryErrorFailsTheJob(t *testing.T) {
	f := newReleaseFixture(t)
	prev := f.commit("one: released")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", prev)
	f.queryError("robne-0.17.20260101-0100-aaaaaaa", "HTTP 401: Bad credentials")
	head := f.commit("two: this release")

	out, errOut, err := f.notes("0.17.20260102-0100-"+head[:7], head)
	require.Error(t, err, "an unqueryable release history must not produce notes")
	assert.Empty(t, out)
	assert.Contains(t, errOut, "cannot query the release")
	assert.Contains(t, errOut, "Bad credentials")
}

func TestRobneReleaseGuard_RefusesPreviousTagWithoutRelease(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("one: released")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", f.git("rev-parse", "HEAD"))
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	skipped := f.commit("two: skipped publish")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", skipped)
	f.failRun(skipped, "completed|failure|https://github.com/fixture/repo/actions/runs/46874398860")

	_, errOut, err := f.runScript("robne-release-guard.sh", "--repo", "fixture/repo")
	require.Error(t, err)
	assert.Contains(t, errOut, "robne-0.17.20260102-0100-bbbbbbb", "the message names the tag")
	assert.Contains(t, errOut, "https://github.com/fixture/repo/actions/runs/46874398860", "the message names the run that failed")
	assert.Contains(t, errOut, "concluded failure")
}

func TestRobneReleaseGuard_AllowsPublishedPreviousTag(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("one: released")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", f.git("rev-parse", "HEAD"))
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	f.commit("two: next release")

	out, errOut, err := f.runScript("robne-release-guard.sh", "--repo", "fixture/repo")
	require.NoError(t, err, "stderr: %s", errOut)
	assert.Empty(t, out)
}

func TestRobneReleaseGuard_AllowsFirstReleaseEver(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("feat: first release")

	_, errOut, err := f.runScript("robne-release-guard.sh", "--repo", "fixture/repo")
	require.NoError(t, err, "stderr: %s", errOut)
}

func TestRobneReleaseGuard_AllowsInFlightPublish(t *testing.T) {
	f := newReleaseFixture(t)
	prev := f.commit("one: release publishing")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", prev)
	f.failRun(prev, "queued||https://github.com/fixture/repo/actions/runs/4")
	f.commit("two: next release")

	_, errOut, err := f.runScript("robne-release-guard.sh", "--repo", "fixture/repo")
	require.NoError(t, err, "a publish still running is not a hole yet; stderr: %s", errOut)
}

func TestRobneReleaseGuard_HardQueryErrorStopsTheCut(t *testing.T) {
	f := newReleaseFixture(t)
	prev := f.commit("one: released")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", prev)
	f.queryError("robne-0.17.20260101-0100-aaaaaaa", "HTTP 502: Bad Gateway")

	_, errOut, err := f.runScript("robne-release-guard.sh", "--repo", "fixture/repo")
	require.Error(t, err, "a failed query must not read as 'no hole'")
	assert.Contains(t, errOut, "cannot query the release")
}

func TestRobneReleaseState_StopsAtFirstPublishedTag(t *testing.T) {
	f := newReleaseFixture(t)
	first := f.commit("one")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", first)
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	second := f.commit("two")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", second)
	f.publish("robne-0.17.20260102-0100-bbbbbbb")

	out, errOut, err := f.runScript("robne-release-state.sh", "--repo", "fixture/repo")
	require.NoError(t, err, "stderr: %s", errOut)
	assert.Equal(t, "published robne-0.17.20260102-0100-bbbbbbb\n", out)
}

func TestRobneReleaseState_SkipsExcludedTag(t *testing.T) {
	f := newReleaseFixture(t)
	first := f.commit("one")
	f.tag("robne-0.17.20260101-0100-aaaaaaa", first)
	f.publish("robne-0.17.20260101-0100-aaaaaaa")
	second := f.commit("two")
	f.tag("robne-0.17.20260102-0100-bbbbbbb", second)
	f.publish("robne-0.17.20260102-0100-bbbbbbb")

	out, errOut, err := f.runScript("robne-release-state.sh", "--repo", "fixture/repo",
		"--exclude-tag", "robne-0.17.20260102-0100-bbbbbbb")
	require.NoError(t, err, "stderr: %s", errOut)
	assert.Equal(t, "published robne-0.17.20260101-0100-aaaaaaa\n", out)
}

func TestRobneReleaseState_NoTagsPrintsNothing(t *testing.T) {
	f := newReleaseFixture(t)
	f.commit("one")

	out, errOut, err := f.runScript("robne-release-state.sh", "--repo", "fixture/repo")
	require.NoError(t, err, "stderr: %s", errOut)
	assert.Empty(t, out)
}

// The scripts only fix #1107 if the release job and the cut actually call them.
// These pin the wiring: the workflow's notes step delegates the range to
// robne-release-notes.sh (not an inline `git tag -l` boundary), and
// make robne-release runs the guard before it creates the tag.
func TestReleaseRobneWorkflow_DelegatesNotesToPublishedReleaseBoundary(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean("../.github/workflows/release-robne.yml"))
	require.NoError(t, err)

	workflow := string(raw)
	assert.Contains(t, workflow, "scripts/robne-release-notes.sh",
		"the release job must compute notes from the published-release script (#1107)")
	assert.NotContains(t, workflow, `git tag -l 'robne-*' | sort -V | grep -v`,
		"an inline tag-based boundary drops the commits of a tag that never published (#1107)")
}

func TestMakefile_RobneReleaseRunsGuardBeforeTagging(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean("../Makefile"))
	require.NoError(t, err)

	makefile := string(raw)
	start := strings.Index(makefile, "robne-release: ##")
	require.NotEqual(t, -1, start, "robne-release target not found")
	end := strings.Index(makefile[start:], "\n\n")
	require.NotEqual(t, -1, end)
	recipe := makefile[start : start+end]

	guard := strings.Index(recipe, "./scripts/robne-release-guard.sh")
	tag := strings.Index(recipe, `git tag `)
	require.NotEqual(t, -1, guard, "the cut must run the unpublished-previous-tag guard (#1107)")
	require.NotEqual(t, -1, tag)
	assert.Less(t, guard, tag, "the guard must refuse before the tag exists")
}
