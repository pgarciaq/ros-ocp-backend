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

// The V20 gate must read every comment on an issue, not the last one that
// mentions a claim. `load_sources` used to key a dict by issue number, so each
// later comment on the same issue overwrote the earlier one: V20-LEG1-S03-02 was
// recorded in comments on #1020 and #995 on 2026-11-30 and reported MISSING as
// soon as either issue got another comment, even though both records were still
// there. One claim lost is a red gate for a filing that is complete.
func TestCoverage_SeesEveryCommentOnAnIssue(t *testing.T) {
	root := reviewRoot(t)
	dir := t.TempDir()
	merge := filepath.Join(dir, "merge.md")
	require.NoError(t, os.WriteFile(merge, []byte(
		"| id | slice | sev | loc | legs | claim |\n"+
			"| V20-LEG1-S09-01 | S09 | P3 | `internal/x.go:1` | 1 (glm-5-3) | fixture claim |\n"), 0o600))
	issues := filepath.Join(dir, "issues.json")
	require.NoError(t, os.WriteFile(issues, []byte(
		`[{"number":1000,"title":"filed","labels":[],"body":""}]`), 0o600))
	// The claim is named in the FIRST comment; the second is a later status note
	// on the same issue that does not repeat it.
	comments := filepath.Join(dir, "comments.json")
	require.NoError(t, os.WriteFile(comments, []byte(
		`[{"issue_url":"https://api.github.com/repos/o/r/issues/1000","body":"filed as V20-LEG1-S09-01"},`+
			`{"issue_url":"https://api.github.com/repos/o/r/issues/1000","body":"V20 wave 2 status note"}]`), 0o600))

	cmd := exec.Command("python3", filepath.Join(root, "scripts", "review", "coverage.py"), //nolint:gosec // G204: the repo's own gate on fixtures
		"--merge", merge, "--issues-json", issues, "--comments-json", comments)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.NoError(t, err,
		"a claim recorded in an earlier comment on an issue must count, the later "+
			"comment must not hide it: %s", out)
	require.Contains(t, string(out), "missing 0", "output: %s", out)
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

// The V20 report is the artifact a reader reaches for, and — unlike every
// earlier adversarial review in docs/audit/ — it carried no per-finding list
// inside it: the 250 findings lived in merge.md, coverage.md and the tracker,
// so the document read as if its P1 table were the whole set. Appendix A
// projects all 89 issues and their claim ids from those two artifacts, and
// these tests keep the projection from drifting: an edit inside the block, a
// claim that moves between issues, or a new merge row all fail here. The check
// is offline by design, so CI runs it without a token.
func TestReportAppendix_MatchesTheArtifacts(t *testing.T) {
	root := reviewRoot(t)
	cmd := exec.Command("python3", filepath.Join(root, "scripts", "review", "report_appendix.py")) //nolint:gosec // G204: the repo's own generator, check mode
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "the report's appendix is stale: %s", out)
	require.Contains(t, string(out), "250 claims, 89 issues")
}

// A hand edit inside the block is the failure mode the generator exists to
// prevent: the appendix must not become a second, silently stale table.
func TestReportAppendix_FailsWhenAClaimIsDroppedFromTheReport(t *testing.T) {
	root := reviewRoot(t)
	report := filepath.Join(t.TempDir(), "report.md")
	text, err := os.ReadFile(filepath.Join(root, "docs", "audit", "adversarial-review-v20-2026-11-30.md")) //nolint:gosec // G304: repo artifact under test
	require.NoError(t, err)
	// S13-05 is the last claim in the #996 row, so the comma precedes it: dropping
	// this keeps the row well-formed and leaves the omission as the only defect.
	const dropped = ", `V20-LEG1-S13-05`"
	require.Contains(t, string(text), dropped, "fixture assumption: the claim is in the appendix")
	mutated := strings.Replace(string(text), dropped, "", 1)
	require.NoError(t, os.WriteFile(report, []byte(mutated), 0o600)) //nolint:gosec // G306: fixture in the test's own temp dir

	out, err := runAppendixCheck(t, root, report)
	require.Error(t, err, "a claim missing from the report must fail the check: %s", out)
	require.Contains(t, out, "MISSING FROM REPORT V20-LEG1-S13-05")
	require.Contains(t, out, "report_appendix.py --write")
}

// The same rule applies to prose: a row whose claim set is right but whose text
// was edited by hand still diverges from coverage.md, and must be reported.
func TestReportAppendix_FailsWhenARowIsEdited(t *testing.T) {
	root := reviewRoot(t)
	report := filepath.Join(t.TempDir(), "report.md")
	text, err := os.ReadFile(filepath.Join(root, "docs", "audit", "adversarial-review-v20-2026-11-30.md")) //nolint:gosec // G304: repo artifact under test
	require.NoError(t, err)
	const title = "| Container/namespace list: variation sorts drop rows the count still keeps |"
	require.Contains(t, string(text), title, "fixture assumption: the #996 row is in the appendix")
	mutated := strings.Replace(string(text), title, "| An edited title |", 1)
	require.NoError(t, os.WriteFile(report, []byte(mutated), 0o600)) //nolint:gosec // G306: fixture in the test's own temp dir

	out, err := runAppendixCheck(t, root, report)
	require.Error(t, err, "an edited row must fail the check: %s", out)
	require.Contains(t, out, "every id is named the right number of times")
}

func runAppendixCheck(t *testing.T, root, report string) (string, error) {
	t.Helper()
	return runAppendix(t, root, "--report", report)
}

func runAppendix(t *testing.T, root string, args ...string) (string, error) {
	t.Helper()
	argv := append([]string{filepath.Join(root, "scripts", "review", "report_appendix.py")}, args...)
	cmd := exec.Command("python3", argv...) //nolint:gosec // G204: the repo's own generator, check mode
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// mutatedCopy writes a mutated copy of a repo artifact into the test's temp dir,
// so a drift check can be exercised without touching the tracked file.
func mutatedCopy(t *testing.T, src, name string, mutate func(string) string) string {
	t.Helper()
	text, err := os.ReadFile(src) //nolint:gosec // G304: repo artifact under test
	require.NoError(t, err)
	out := mutate(string(text))
	require.NotEqual(t, string(text), out, "fixture assumption: the mutation must change the artifact")
	dst := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(dst, []byte(out), 0o600)) //nolint:gosec // G306: fixture in the test's own temp dir
	return dst
}

// The pre-fix state: the report simply had no appendix, so a reader who expected
// the findings inside the document found counts and P1 prose. That is the state
// this generator must refuse to call current.
func TestReportAppendix_FailsWhenTheReportHasNoAppendix(t *testing.T) {
	root := reviewRoot(t)
	const end = "<!-- report-appendix:end -->"
	report := mutatedCopy(t, filepath.Join(root, "docs", "audit", "adversarial-review-v20-2026-11-30.md"), "report.md", func(text string) string {
		begin := strings.Index(text, "<!-- report-appendix:begin")
		finish := strings.Index(text, end)
		require.Greater(t, begin, 0, "fixture assumption: the appendix is in the report")
		require.Greater(t, finish, begin)
		return text[:begin] + text[finish+len(end):]
	})

	out, err := runAppendix(t, root, "--report", report)
	require.Error(t, err, "a report without the appendix must fail the check: %s", out)
	require.Contains(t, out, "appendix markers missing or out of order")
}

// A new merge.md row that coverage.md never mapped is the drift the appendix
// would otherwise swallow: the claim exists in the denominator but no §2 row
// points at an issue, so the issue list would silently under-report.
func TestReportAppendix_FailsWhenAMergeRowHasNoMapping(t *testing.T) {
	root := reviewRoot(t)
	const unfiled = "| V20-LEG1-S99-01 | S99 | P3 | `internal/api/x.go:1` | 1 (glm-5-3) | a claim nobody filed |"
	merge := mutatedCopy(t, filepath.Join(root, "docs", "audit", "v20", "merge.md"), "merge.md", func(text string) string {
		return text + unfiled + "\n"
	})

	out, err := runAppendix(t, root, "--merge", merge)
	require.Error(t, err, "an unmapped merge row must fail the check: %s", out)
	require.Contains(t, out, "no coverage.md §2 mapping")
	require.Contains(t, out, "V20-LEG1-S99-01")
}

// A claim that moves to another issue changes which row lists it: the claim set
// still matches, so only the rendered text differs — and the check must say so
// rather than pass on a set comparison.
func TestReportAppendix_FailsWhenAClaimMovesToAnotherIssue(t *testing.T) {
	root := reviewRoot(t)
	const from = "| `V20-LEG1-S02-01` | P1 | S02 | #997 |"
	const to = "| `V20-LEG1-S02-01` | P1 | S02 | #998 |"
	coverage := mutatedCopy(t, filepath.Join(root, "docs", "audit", "v20", "coverage.md"), "coverage.md", func(text string) string {
		require.Contains(t, text, from, "fixture assumption: #997 owns S02-01")
		return strings.Replace(text, from, to, 1)
	})

	out, err := runAppendix(t, root, "--coverage", coverage)
	require.Error(t, err, "a moved claim must fail the check: %s", out)
	require.Contains(t, out, "every id is named the right number of times")
}

// Appendix B exists so the report answers "what does this id say" on its own;
// that only holds if its claim text is the adjudicated text. A hand edit to one
// sentence leaves every id in place, so only the text comparison can catch it.
func TestReportAppendix_FailsWhenAClaimTextIsEdited(t *testing.T) {
	root := reviewRoot(t)
	const from = "render scalprum's 'Error loading component' instead of content"
	report := mutatedCopy(t, filepath.Join(root, "docs", "audit", "adversarial-review-v20-2026-11-30.md"), "report.md", func(text string) string {
		require.Contains(t, text, from, "fixture assumption: the K5-01 claim is in Appendix B")
		return strings.Replace(text, from, "render an empty panel", 1)
	})

	out, err := runAppendix(t, root, "--report", report)
	require.Error(t, err, "an edited claim must fail the check: %s", out)
	require.Contains(t, out, "every id is named the right number of times")
}
