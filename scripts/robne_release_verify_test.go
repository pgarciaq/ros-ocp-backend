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

// #1143: verification is the part of an unattended release that goes wrong
// silently — "tag pushed" is not "release published". These tests drive a fake
// `gh` so each failure the verifier must catch is exercised without the network:
// a failed run, a missing run, a draft release, and an asset that SHA256SUMS
// promises but the release does not carry.

const fakeGH = `#!/usr/bin/env bash
set -euo pipefail
cmd="$1"; shift
expr=""; dir=""; args=()
while [[ $# -gt 0 ]]; do
	case "$1" in
		--jq) expr="$2"; shift 2 ;;
		--dir) dir="$2"; shift 2 ;;
		--repo | --pattern | --json) shift 2 ;;
		*) args+=("$1"); shift ;;
	esac
done
case "$cmd" in
	api) jq -r "$expr" "${FAKE_GH_RUNS}" ;;
	release)
		sub="${args[0]:-}"
		case "$sub" in
			view)
				if [[ -n "$expr" ]]; then jq -r "$expr" "${FAKE_GH_RELEASE}"; else cat "${FAKE_GH_RELEASE}"; fi
				;;
			download) cp "${FAKE_GH_SUMS}" "${dir}/SHA256SUMS" ;;
			*) echo "fake gh: unexpected release subcommand '$sub'" >&2; exit 1 ;;
		esac
		;;
	*) echo "fake gh: unexpected command '$cmd'" >&2; exit 1 ;;
esac
`

type verifyFixture struct {
	Repo    string
	Tag     string
	Version string
	FakeDir string
	Runs    string
	Release string
	Sums    string
}

func newVerifyFixture(t *testing.T) verifyFixture {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		require.FailNow(t, "jq is required by the fake gh in these tests")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "work")
	require.NoError(t, os.Mkdir(repo, 0o700))
	gitRun(t, repo, "init", "-q", "-b", "pgarciaq-rosocp-superpowers-phase17")
	writeRepoFile(t, repo, "fixture.txt", "fixture\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "fixture commit")
	sha := gitRun(t, repo, "rev-parse", "HEAD")
	version := "0.17.20261118-0215-" + sha[:7]
	tag := "robne-" + version
	gitRun(t, repo, "tag", tag)

	fakeDir := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(fakeDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(fakeDir, "gh"), []byte(fakeGH), 0o700)) //nolint:gosec // G306: the fake gh must be executable

	assets := []string{
		"robne-" + version + "-linux-amd64.tar.gz",
		"robne-" + version + "-linux-arm64.tar.gz",
		"robne-" + version + "-darwin-arm64.tar.gz",
		"robne-" + version + "-windows-amd64.zip",
	}
	sums := ""
	for _, a := range assets {
		sums += strings.Repeat("a", 64) + "  " + a + "\n"
	}

	f := verifyFixture{
		Repo:    repo,
		Tag:     tag,
		Version: version,
		FakeDir: fakeDir,
		Runs:    `{"workflow_runs":[{"path":".github/workflows/release-robne.yml","status":"completed","conclusion":"success","html_url":"https://example.test/run/1","created_at":"2026-12-08T10:00:00Z"}]}`,
		Release: `{"isDraft":false,"isPrerelease":false,"assets":[` +
			`{"name":"` + assets[0] + `"},{"name":"` + assets[1] + `"},{"name":"` + assets[2] + `"},{"name":"` + assets[3] + `"},{"name":"SHA256SUMS"}]}`,
		Sums: sums,
	}
	return f
}

func (f verifyFixture) run(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	dir := t.TempDir()
	runsFile := filepath.Join(dir, "runs.json")
	releaseFile := filepath.Join(dir, "release.json")
	sumsFile := filepath.Join(dir, "sums.txt")
	require.NoError(t, os.WriteFile(runsFile, []byte(f.Runs), 0o600))
	require.NoError(t, os.WriteFile(releaseFile, []byte(f.Release), 0o600))
	require.NoError(t, os.WriteFile(sumsFile, []byte(f.Sums), 0o600))

	root, err := filepath.Abs("..")
	require.NoError(t, err)
	cmd := exec.Command(filepath.Join(root, "scripts", "robne-release-verify.sh"), args...) //nolint:gosec // G204: the repo's own script
	cmd.Dir = f.Repo
	cmd.Env = append(os.Environ(),
		"PATH="+f.FakeDir+":"+os.Getenv("PATH"),
		"ROBNE_RELEASE_REPO=pgarciaq/ros-ocp-backend",
		"ROBNE_VERIFY_TIMEOUT=0",
		"ROBNE_VERIFY_INTERVAL=0",
		"FAKE_GH_RUNS="+runsFile,
		"FAKE_GH_RELEASE="+releaseFile,
		"FAKE_GH_SUMS="+sumsFile,
	)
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

func TestRobneReleaseVerify_VerifiesPublishedRelease(t *testing.T) {
	f := newVerifyFixture(t)
	stdout, stderr, code := f.run(t, f.Tag)
	require.Equal(t, 0, code, "a published release with matching assets must verify; stderr: %s", stderr)
	require.Contains(t, stdout, "verified: "+f.Tag)
	require.Contains(t, stdout, "4 assets", "the verdict must count the archives the checksums promise")
}

func TestRobneReleaseVerify_FailsOnNonSuccessRun(t *testing.T) {
	f := newVerifyFixture(t)
	f.Runs = `{"workflow_runs":[{"path":".github/workflows/release-robne.yml","status":"completed","conclusion":"failure","html_url":"https://example.test/run/2","created_at":"2026-12-08T10:00:00Z"}]}`

	stdout, _, code := f.run(t, f.Tag)
	require.Equal(t, 2, code, "a failed publish run must not verify")
	require.Contains(t, stdout, "concluded failure", "the verdict must quote the conclusion")
	require.Contains(t, stdout, "https://example.test/run/2", "the verdict must name the run")
}

func TestRobneReleaseVerify_FailsWithoutAPublishRun(t *testing.T) {
	f := newVerifyFixture(t)
	f.Runs = `{"workflow_runs":[]}`

	stdout, _, code := f.run(t, f.Tag)
	require.Equal(t, 2, code, "a tag with no publish run must not verify")
	require.Contains(t, stdout, "no release-robne run")
}

func TestRobneReleaseVerify_FailsWhileTheRunIsStillGoing(t *testing.T) {
	f := newVerifyFixture(t)
	f.Runs = `{"workflow_runs":[{"path":".github/workflows/release-robne.yml","status":"in_progress","conclusion":null,"html_url":"https://example.test/run/3","created_at":"2026-12-08T10:00:00Z"}]}`

	stdout, _, code := f.run(t, f.Tag)
	require.Equal(t, 2, code, "a run that never finished inside the timeout must not verify")
	require.Contains(t, stdout, "still in_progress", "the verdict must name the state it gave up on")
}

func TestRobneReleaseVerify_FailsOnDraftRelease(t *testing.T) {
	f := newVerifyFixture(t)
	f.Release = strings.Replace(f.Release, `"isDraft":false`, `"isDraft":true`, 1)

	stdout, _, code := f.run(t, f.Tag)
	require.Equal(t, 2, code, "a draft release is not published")
	require.Contains(t, stdout, "draft")
}

func TestRobneReleaseVerify_FailsWhenAnAssetIsMissing(t *testing.T) {
	f := newVerifyFixture(t)
	// The checksums still promise the darwin archive; the release does not carry it.
	f.Release = strings.Replace(f.Release, `{"name":"robne-`+f.Version+`-darwin-arm64.tar.gz"},`, "", 1)

	stdout, _, code := f.run(t, f.Tag)
	require.Equal(t, 2, code, "an asset promised by SHA256SUMS but absent must fail")
	require.Contains(t, stdout, "darwin-arm64", "the verdict must name the missing asset")
}

func TestRobneReleaseVerify_RejectsMalformedTag(t *testing.T) {
	f := newVerifyFixture(t)
	stdout, _, code := f.run(t, "robne-not-a-tag")
	require.Equal(t, 2, code)
	require.Contains(t, stdout, "does not match")
}
