package scripts_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// #995 Task 0: the V20 review's output contract is machine-checked, because
// 45 slices produced by several models are otherwise incommensurable. These
// tests pin the contract itself: a valid record passes, and the three ways an
// agent can fake compliance (a line that does not exist, "reproduced" with no
// reproduction, a file that belongs to another slice) all fail.

// The V20 review's pinned ranges (scripts/review/slices.py PINS). The tests in
// this file resolve files and diffs at these revisions, so they need the
// history in which the revisions exist — both repositories, for coverage.
const (
	v20Base    = "9632aa16d75a907d003b2ed73ce0c782aa10fcc3"
	v20Head    = "1a5a9e4e8268934c87b91058e48f751906e1c39e"
	kokuUIBase = "2b167201c5e99d31708da70728e250cd7202b572"
	kokuUIHead = "a909df3f3540226393744f5cc4730efe40f2c387"

	fullHistoryFix    = "fetch full history (git fetch --unshallow, or actions/checkout fetch-depth: 0)"
	kokuUICheckoutFix = "fetch the pinned koku-ui commits into a sibling checkout (CI: build.yml's koku-ui pins step)"
)

func reviewRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(t, err)
	return root
}

// requireRevisions fails — it never skips — when a pinned revision is absent
// from dir, and names the fix. A shallow clone (git clone --depth 1,
// actions/checkout's default) or a missing sibling checkout is the usual
// cause; before this guard the tests surfaced it as a Python traceback from
// slices.py, two layers down and indistinguishable from a real finding
// (#995). The assertions themselves stay in force.
func requireRevisions(t *testing.T, dir, fix string, revs ...string) {
	t.Helper()
	for _, rev := range revs {
		cmd := exec.Command("git", "-C", dir, "cat-file", "-e", rev) //nolint:gosec // G204: fixed revision, no shell
		if err := cmd.Run(); err != nil {
			t.Fatalf("pinned revision %s is not in %s — %s: %v", rev, dir, fix, err)
		}
	}
}

func requireReviewHistory(t *testing.T) {
	t.Helper()
	requireRevisions(t, reviewRoot(t), fullHistoryFix, v20Base, v20Head)
}

func runValidator(t *testing.T, records ...map[string]any) (string, error) {
	t.Helper()
	root := reviewRoot(t)
	requireReviewHistory(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "S09.jsonl")
	f, err := os.Create(path) //nolint:gosec // G304: fixture in the test's own temp dir
	require.NoError(t, err)
	for _, rec := range records {
		blob, err := json.Marshal(rec)
		require.NoError(t, err)
		_, err = f.WriteString(string(blob) + "\n")
		require.NoError(t, err)
	}
	require.NoError(t, f.Close())

	cmd := exec.Command("python3", filepath.Join(root, "scripts", "review", "validate-findings.py"), path) //nolint:gosec // G204: runs the repo's own validator on a fixture
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func validFinding() map[string]any {
	return map[string]any{
		"id":            "V20-LEG1-S09-01",
		"slice":         "S09",
		"leg":           "leg1",
		"model":         "glm-5-3",
		"lens":          "saboteur",
		"severity":      "P2",
		"title":         "fixture",
		"file":          "internal/engine/correlate/sleep.go",
		"line_start":    1,
		"line_end":      3,
		"claim":         "When the veto sees one measured count, it reports coverage it never observed.",
		"mechanism":     "the three-count rule treats a missing count as zero rather than unknown",
		"evidence_kind": "code-path",
		"reproduction":  "",
		"verification":  "asserted",
		"supersedes":    nil,
	}
}

func TestValidateFindings_AcceptsValidRecord(t *testing.T) {
	out, err := runValidator(t, validFinding())
	require.NoError(t, err, "output: %s", out)
	require.Contains(t, out, "validated 1 findings")
}

func TestValidateFindings_RejectsLineOutsideFile(t *testing.T) {
	rec := validFinding()
	rec["line_end"] = 999999
	out, err := runValidator(t, rec)
	require.Error(t, err, "output: %s", out)
	require.Contains(t, out, "past end of")
}

func TestValidateFindings_RejectsReproducedWithoutReproduction(t *testing.T) {
	rec := validFinding()
	rec["verification"] = "reproduced"
	rec["reproduction"] = "n/a"
	out, err := runValidator(t, rec)
	require.Error(t, err, "output: %s", out)
	require.Contains(t, out, "requires a runnable reproduction")
}

func TestValidateFindings_RejectsFileFromAnotherSlice(t *testing.T) {
	rec := validFinding()
	rec["slice"] = "S13"
	rec["id"] = "V20-LEG1-S13-01"
	out, err := runValidator(t, rec)
	require.Error(t, err, "output: %s", out)
	require.Contains(t, out, "belongs to slice")
}

func TestValidateFindings_RejectsNonFalsifiableClaim(t *testing.T) {
	rec := validFinding()
	rec["claim"] = "looks suspicious"
	out, err := runValidator(t, rec)
	require.Error(t, err, "output: %s", out)
	require.Contains(t, out, "observable wrong outcome")
}

func runMerge(t *testing.T, records ...map[string]any) string {
	t.Helper()
	root := reviewRoot(t)
	dir := t.TempDir()
	for i, rec := range records {
		name := filepath.Join(dir, "f"+string(rune('a'+i))+".jsonl")
		blob, err := json.Marshal(rec)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(name, []byte(string(blob)+"\n"), 0o600)) //nolint:gosec // G306: test fixture
	}
	outPath := filepath.Join(dir, "merge.md")
	cmd := exec.Command("python3", filepath.Join(root, "scripts", "review", "merge-findings.py"), dir, "--out", outPath) //nolint:gosec // G204: runs the repo's own merger on a fixture
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "output: %s", out)
	blob, err := os.ReadFile(outPath) //nolint:gosec // G304: path built from t.TempDir
	require.NoError(t, err)
	return string(blob)
}

func TestMergeFindings_GroupsClaimFoundByTwoLegs(t *testing.T) {
	one := validFinding()
	two := validFinding()
	two["id"] = "V20-LEG2-S09-01"
	two["leg"] = "leg2"
	two["model"] = "glm-5-3"
	two["line_start"] = 4
	two["line_end"] = 6

	merged := runMerge(t, one, two)
	multi := merged[strings.Index(merged, "## 1."):strings.Index(merged, "## 2.")]
	require.Contains(t, merged, "2 (glm-5-3)", "multi-leg group must report two legs")
	require.NotContains(t, multi, "| none |", "a converged claim must not fall through to 'none'")
}

func TestMergeFindings_MarksContestedWhenRefuted(t *testing.T) {
	finding := validFinding()
	refutation := validFinding()
	refutation["id"] = "V20-LEG3B-S09-01"
	refutation["leg"] = "leg3b"
	refutation["verification"] = "refuted"
	refutation["supersedes"] = finding["id"]

	merged := runMerge(t, finding, refutation)
	contested := merged[strings.Index(merged, "## 2."):strings.Index(merged, "## 3.")]
	require.Contains(t, contested, "V20-LEG1-S09-01")
}

func TestSlicesCoverage_EveryChangedFileResolves(t *testing.T) {
	if testing.Short() {
		t.Skip("coverage walks the pinned diff of two repositories")
	}
	root := reviewRoot(t)
	requireReviewHistory(t)
	requireRevisions(t, filepath.Join(filepath.Dir(root), "koku-ui"), kokuUICheckoutFix, kokuUIBase, kokuUIHead)
	cmd := exec.Command("python3", filepath.Join(root, "scripts", "review", "slices.py"), "coverage") //nolint:gosec // G204: the repo's own slice resolver
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "unmapped changed files: %s", out)
	require.NotContains(t, string(out), "UNMAPPED")
}

func TestSliceDiff_PinnedRangeCoversOnlyTheSlice(t *testing.T) {
	if testing.Short() {
		t.Skip("slice diff walks the pinned range")
	}
	root := reviewRoot(t)
	requireReviewHistory(t)
	script := filepath.Join(root, "scripts", "review", "slice-diff.sh")
	require.NoError(t, os.Chmod(script, 0o755)) //nolint:gosec // G302: the script must be executable

	cmd := exec.Command(script, "S12") //nolint:gosec // G204: the repo's own slice script
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "output: %s", out)
	require.Contains(t, string(out), "diff --git")
	require.Contains(t, string(out), "internal/engine/compat")
	require.NotContains(t, string(out), "+++ b/internal/api/")
}
