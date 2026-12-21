# Docs Page Budget and Linear Inline-HTML Scanner Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Enforce an actionable 1 MiB ceiling per Markdown page before parsing or rendering, remove the demonstrated quadratic inline-HTML, renderer-slug, and lexical-path costs without changing their semantics, and stop oversized pages before HTML/PDF generation.

**Architecture:** Keep one bounded, no-follow snapshot reader as the only size authority. Add a hard `--page-budget-only` mode to the existing scanner, then call it from every renderer entry point. Replace the inline-HTML regex with an exact linear scanner, protect pymdownx's renderer-equivalent tag stripping with linear sentinel preprocessing, and optimize only the two lexical path helpers needed by the dense-link control. Prove each semantic equivalence independently before measuring the resource controls.

**Tech Stack:** Bash, embedded Python stdlib (3.12 in CI), Go (version in `go.mod`) tests with testify, Make, GitHub Actions, MkDocs Material, mkdocs-to-pdf/WeasyPrint.

**Status:** Draft

**Spec:** `docs/superpowers/specs/2026-12-21-docs-page-budget-1237-design.md`

## Global Constraints

- Maximum Markdown page size is **1 MiB = 1,048,576 bytes, inclusive**. Exactly 1,048,576 bytes is accepted; 1,048,577 bytes is rejected before content parsing.
- Resource fixtures run in their own process group with a **100 MiB address-space limit**. Valid accepted pages use a **10-second wall budget** and a **10-second user+system CPU assertion**.
- Oversize diagnostics name the path, comma-formatted actual bytes, comma-formatted limit, and say exactly **“split this page into smaller pages”**.
- `--page-budget-only` reuses `read_markdown_snapshot()`; it performs no link, anchor, table, ADR, or Class A parsing and exits hard even with `DOCS_LINT_SOFT=1`.
- No new runtime dependency, workflow permission, production code path, parser replacement, or line/heading storage rewrite. Dense-link work is limited to semantics-preserving lexical/path and per-page source optimizations; link validity and per-occurrence race checks stay unchanged.
- The pre-fix mutation control is `/tmp/opencode/1237-prefix-check-docs-lint.sh`, SHA-256 `016a361c0ac49a4b79da6daa05601a44d0d46aea8d6c39ecb82a61d496f55cb8`.
- Work on `pgarciaq-rosocp-superpowers-phase17`. Push only to the `pgarciaq/ros-ocp-backend` fork. Never push upstream.
- **Approval gate:** this plan authorizes implementation only after review. Commits, pushes, issue comments, and issue closure each require separate explicit authorization. Do not post the prepared completion report until that authorization exists.
- Report only commands that ran. CI, IQE, SNO, browser, deployment, and release outcomes are not claimed.

## Review Focus

These are the five input/failure classes most likely to bite despite the main fixtures. Each has a named test added below.

1. **`DOCS_LINT_SOFT=1` cannot weaken a renderer gate.** `TestCheckDocsLint_PageBudgetOnlySoftEnvironmentStillFails` (Task 1).
2. **A lying `st_size` cannot bypass budget-only mode.** Extend `TestCheckDocsLint_ReadRacesAndShortStatFailClosed` with a `--page-budget-only` run (Task 1).
3. **The contract is bytes, not Unicode characters.** Exact-limit and limit-plus-one multibyte cases in `TestCheckDocsLint_PageBudgetBoundary` (Task 1).
4. **A generated page that crosses 1 MiB stops PDF rendering.** `TestDocsPDFChecksGeneratedPagesBeforeRenderer` (Task 3).
5. **`docs-pdf.sh all` checks once, not once per book.** `TestDocsPDFAllChecksPageBudgetOnce` (Task 3).

## File Structure

- `scripts/check-docs-lint.sh` — owns the single byte ceiling, bounded reader, page-budget-only mode, and linear inline-HTML scanner.
- `scripts/check_docs_lint_availability_test.go` — owns the process-group/RLIMIT harness, CPU accounting, and max-size resource controls.
- `scripts/check_docs_lint_page_budget_test.go` — new; owns byte-boundary, hard-mode, reader-reuse, and inline-HTML semantic tests.
- `scripts/docs_renderer_gate_test.go` — new; owns behavioral Make/PDF renderer gates and workflow wiring assertions.
- `Makefile` — adds `docs-page-budget`; makes `docs-build` and `docs-serve` depend on it.
- `scripts/docs-pdf.sh` — runs the budget after generation, including `SKIP_GENERATE=1`, and once for `all`.
- `.github/workflows/docs.yml`, `.github/workflows/docs-pdf.yml` — run the gate before renderers and trigger on scanner changes.
- `CONTRIBUTING.md`, `CHANGELOG.md` — document the final contract. `docs-site/contributing.md` and `docs-site/changelog.md` are regenerated, never hand-edited.
- `/tmp/opencode/1237-*` — temporary mutation, differential, and `/usr/bin/time -v` evidence only; not committed.

---

### Task 1: One Inclusive 1 MiB Budget and Hard Page-Budget Mode

**Files:**
- Modify: `scripts/check-docs-lint.sh:37-76` (arguments and constant), `:371-442` (reader), insert the budget-only entry immediately after the reader.
- Create: `scripts/check_docs_lint_page_budget_test.go`
- Modify: `scripts/check_docs_lint_availability_test.go:26-189` (harness), `:424-466` (short-stat budget-mode mutation)
- Test: `scripts/check_docs_lint_page_budget_test.go`, `scripts/check_docs_lint_availability_test.go`

**Interfaces:**
- Produces: `read_markdown_snapshot(path: Path, decode_contents: bool = True) -> str | None`. With `decode_contents=False`, a valid file returns `""`; an unsafe file returns `None`; no UTF-8 decode or universal-newline allocation occurs.
- Produces: `run_page_budget_only() -> None`, called only when `--page-budget-only` is present. It prints `unsafe Markdown inputs:       N`, one line per finding, and exits 1 on any finding.
- Produces: `--page-budget-only` shell mode, passed to Python as `sys.argv[2] == "1"`.
- Produces: Go harness fields `docsLintRunOptions.args []string`, `docsLintRunOptions.extraEnv map[string]string`, `docsLintRunResult.userTime`, and `docsLintRunResult.systemTime`.
- Produces: `docsLintRunEnv(t, tree, opts) []string`, the one environment builder used by scanner runs and expected-ID helpers.

- [ ] **Step 1: Extend the process harness before writing the tests**

Add these exact fields and a helper with this signature:

```go
func requireDocsLintCPU(t *testing.T, result docsLintRunResult) {
	t.Helper()
	used := result.userTime + result.systemTime
	require.Less(t, used, docsLintValidPageBudget,
		"scanner CPU %s exceeded %s (wall %s); output:\n%s",
		used, docsLintValidPageBudget, result.elapsed, result.output)
}
```

Factor environment construction into `docsLintRunEnv(t, tree, opts)`. It must use the same `python3.12`-first PATH as the scanner, apply `opts.pythonPath` when present, then apply every `opts.extraEnv` through `docsLintEnv`. `runDocsLintFixture` must use this helper, pass `opts.args` to the script, and fill `userTime`/`systemTime` from `cmd.ProcessState.UserTime()` and `SystemTime()` on both the completed and killed paths. Preserve `Setpgid: true` and process-group `SIGKILL`.

Make `docsLintPython312` idempotent: the new short-stat test executes the same fixture tree twice, and the expected-ID helper also resolves the environment after a scanner fixture exists. Reuse the existing `test-bin/python3` symlink when it already names the selected interpreter instead of failing with `EEXIST`.

The RLIMIT wrapper must become:

```go
args = []string{
	"-c", `ulimit -v "$1"; shift; exec "$@"`, "docs-lint-limit",
	strconv.Itoa(opts.addressSpaceKB), treeScript,
}
args = append(args, opts.args...)
```

- [ ] **Step 2: Write the failing boundary and hard-mode tests**

Create `scripts/check_docs_lint_page_budget_test.go` in `package scripts_test`. In `scripts/check_docs_lint_availability_test.go`, change `docsLintMaxFixtureBytes` to `1024 * 1024` now, in this task, and add `docsLintValidPageBudget = 10 * time.Second`, so every new test and every existing max-size control uses the approved ceilings. Do not create a second literal budget constant.

Add `TestCheckDocsLint_PageBudgetBoundary` with these subtests and assertions:

```go
// ExactLimitFullLint: valid plain text, exactly 1,048,576 bytes.
files := docsLintCleanFiles()
files["docs-site/boundary.md"] = strings.Repeat("a\n", docsLintMaxFixtureBytes/2)
tree := t.TempDir()
writeDocsLintFixture(t, tree, files)
result := runDocsLintFixture(t, tree, docsLintRunOptions{
	addressSpaceKB: 100 * 1024, timeout: 10 * time.Second,
})
requireDocsLintCompleted(t, result)
requireDocsLintCPU(t, result)
require.NoError(t, result.err)
require.Contains(t, result.output, "docs-lint: all checks passed")

// OneByteOverFullLint: valid plain text, exactly 1,048,577 bytes. Build and
// materialize a fresh fixture; runDocsLintFixture executes a tree, not a map.
files = docsLintCleanFiles()
files["docs-site/boundary.md"] = strings.Repeat("a\n", docsLintMaxFixtureBytes/2) + "b"
tree = t.TempDir()
writeDocsLintFixture(t, tree, files)
result = runDocsLintFixture(t, tree, docsLintRunOptions{
	addressSpaceKB: 100 * 1024, timeout: 10 * time.Second,
})
requireUnsafeFinding(t, result,
	"docs-site/boundary.md: too large (1,048,577 bytes; limit 1,048,576 bytes); split this page into smaller pages")

// ExactLimitBudgetOnly: only docs-site/boundary.md exists; no Class A pages.
files = map[string]string{
	"docs-site/boundary.md": strings.Repeat("a\n", docsLintMaxFixtureBytes/2),
}
tree = t.TempDir()
writeDocsLintFixture(t, tree, files)
result = runDocsLintFixture(t, tree, docsLintRunOptions{
	addressSpaceKB: 100 * 1024, timeout: 10 * time.Second,
	args: []string{"--page-budget-only"},
})
requireDocsLintCompleted(t, result)
require.NoError(t, result.err)
require.Contains(t, result.output, "docs-lint: page budget passed")
require.NotContains(t, result.output, "Class A")
require.NotContains(t, result.output, "relative links")

// MultibyteExact and MultibyteOver: strings.Repeat("é", 1<<19) is exactly
// 1,048,576 bytes; appending "a" makes 1,048,577 bytes. Each subtest builds
// and materializes its own tree, runs --page-budget-only, and the over case
// uses requireUnsafeFinding with the full comma/split diagnostic.
```

Add `TestCheckDocsLint_PageBudgetOnlySoftEnvironmentStillFails`: a minimal tree with a 1,048,577-byte `docs-site/over.md`, materialized once, and `extraEnv: map[string]string{"DOCS_LINT_SOFT": "1"}`. Run subtests with `args` set to `[]string{"--page-budget-only"}`, `[]string{"--page-budget-only", "--soft"}`, and `[]string{"--soft", "--page-budget-only"}`. Every ordering must call `requireUnsafeFinding` with the comma/split diagnostic; this pins parsing of all arguments, not only `$1`, and rules out a timeout being mistaken for a hard rejection.

Add `TestCheckDocsLint_OversizePageIsNotParsed`: an exactly 1,048,577-byte page beginning `| orphan |\n[x](#missing)\n`. Full lint must report one unsafe input but `malformed table blocks:       0` and `broken in-page anchors:       0`; neither sentinel may appear as a parsed finding.

Add `TestCheckDocsLint_PageBudgetOnlyRejectsSymlink`: a valid minimal page plus `docs-site/zero.md -> /dev/zero`, budget-only mode, 100 MiB. Require a normal `symbolic link` finding, not a timeout or traceback.

- [ ] **Step 3: Add the short-stat mutation in budget-only mode**

In `TestCheckDocsLint_ReadRacesAndShortStatFailClosed`, after the existing full-lint assertion in `short st_size cannot bypass the read bound`, rerun the same fixture with:

```go
budget := runDocsLintFixture(t, tree, docsLintRunOptions{
	addressSpaceKB: 100 * 1024,
	pythonPath:     faults,
	args:           []string{"--page-budget-only"},
})
requireUnsafeFinding(t, budget,
	"docs-site/liar.md", "read bound", "actual size is greater than 1,048,576 bytes")
```

This must use the same reader; do not add a path-based size check.

- [ ] **Step 4: Run the new tests to verify RED**

Run:

```bash
cd /home/pgarciaq/dev/koku/ros-ocp-backend
go test ./scripts -run 'TestCheckDocsLint_(PageBudgetBoundary|PageBudgetOnlySoftEnvironmentStillFails|OversizePageIsNotParsed|PageBudgetOnlyRejectsSymlink)$' -count=1
```

Expected: FAIL. The 1,048,577-byte page is accepted by the old 2 MiB ceiling, `--page-budget-only` does not exist, and comma/split diagnostics are absent.

- [ ] **Step 5: Implement the budget and mode**

Make these exact changes in `scripts/check-docs-lint.sh`:

1. Change `MAX_MARKDOWN_BYTES` to `1024 * 1024` and update its comment to the approved headroom rationale. The Go fixture constant was already changed in Step 2.
2. Parse all arguments, not just `$1`, so `--page-budget-only` wins regardless of ordering. Set `PAGE_BUDGET_ONLY=1` for that flag and `SOFT=1` for `--soft`; afterward, force `SOFT=0` when page-budget mode is active, otherwise honor `DOCS_LINT_SOFT=1`. Pass `"$SOFT"` and `"$PAGE_BUDGET_ONLY"` as `sys.argv[1]` and `sys.argv[2]`.
3. Change the reader signature to `read_markdown_snapshot(path: Path, decode_contents: bool = True) -> str | None`. With `False`, drain through the same bounded loop and return `""` on success without decoding/replacing newlines.
4. Use one helper for both stat-based oversize diagnostics:

```text
too large (<actual> bytes; limit <limit> bytes); split this page into smaller pages
```

Both integers use Python's `:,` format.

5. Keep the short-stat signature as `exceeds the 1,048,576-byte read bound`, and append `(actual size is greater than 1,048,576 bytes); split this page into smaller pages`.
6. Add `run_page_budget_only()` after the reader and call it before any slugger import or lint pass. It discovers `docs-site/` recursively, calls `read_markdown_snapshot(page, decode_contents=False)` for every page, then:
   - always prints `  unsafe Markdown inputs:       N`;
   - prints each finding on its own line;
   - on findings, prints `docs-lint: page budget failed` to stderr and exits 1;
   - on success, prints `docs-lint: page budget passed` and exits 0.
   It must not call any later lint pass, and its success line must not claim that full lint ran.
7. Update the script header to document the mode and its hard behavior.

- [ ] **Step 6: Run the targeted tests to verify GREEN**

Run:

```bash
go test ./scripts -run 'TestCheckDocsLint_(PageBudgetBoundary|PageBudgetOnlySoftEnvironmentStillFails|OversizePageIsNotParsed|PageBudgetOnlyRejectsSymlink|ReadRacesAndShortStatFailClosed)$' -count=1
```

Expected: PASS, including the short-stat budget-only mutation.

- [ ] **Step 7: Commit checkpoint (only after explicit commit authorization)**

```bash
git add scripts/check-docs-lint.sh scripts/check_docs_lint_page_budget_test.go scripts/check_docs_lint_availability_test.go
git commit -m "fix(docs-lint): enforce the 1 MiB Markdown page budget (#1237)"
```

---

### Task 2: Replace the Inline-HTML Regex Without Changing Its Language

**Files:**
- Modify: `scripts/check-docs-lint.sh:454-455` and `:547-551`
- Modify: `scripts/check_docs_lint_page_budget_test.go`
- Modify: `scripts/check_docs_lint_availability_test.go`
- Test: `scripts/check_docs_lint_page_budget_test.go`, `scripts/check_docs_lint_availability_test.go`

**Interfaces:**
- Produces: `strip_inline_html(text: str) -> str`, self-contained (no module-global dependency), returning exactly `re.compile(r"</?[^>]+>").sub("", text)`.
- Produces: `referenceHeadingIDs(t, tree, headings) []string` and `inlineHTMLCorpusFiles(t, tree) map[string]string`. The expected-ID helper runs through `docsLintRunEnv`, so it uses the scanner's `python3.12`-first PATH and the same `PYTHONPATH`, not the Go test process's ambient `python3`.
- Consumes: `rendered_heading(raw: str) -> str`, changed to call `strip_inline_html`.

- [ ] **Step 1: Write the independent semantic differential test**

Add a package-level `inlineHTMLTargetedCases = []string{...}` containing exactly:

```go
"", "<>", "</>", "<<>>", "<<>", "<>>", "<", ">", "<<", "<a", "<a>",
"<a><b>", "a<>b</>c", "<a href='x>y'>z", "<a\nhref='x'>y</a>",
"</a x>", "<!-- c -->", "<!-->", "<!---->", "<![CDATA[x]]>",
"<a >", "<a\n>", "x < y > z", "<a><b></a></b>",
```

Add `TestCheckDocsLint_StripInlineHTMLMatchesRegex`. It marshals that slice to the Python process's stdin, runs `python3 -c <payload> <scanner-path>`, extracts the heredoc with `ast.parse`, selects only the `strip_inline_html` function node, and compares it to the reference regex. Do not import or execute the scanner's top-level lint pass.

The Python payload must be:

```python
import ast
import itertools
import json
import random
import re
import sys

targeted = json.load(sys.stdin)
source = open(sys.argv[1], encoding="utf-8").read()
embedded = source.split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
tree = ast.parse(embedded)
fn = next(n for n in tree.body
          if isinstance(n, ast.FunctionDef) and n.name == "strip_inline_html")
ns = {}
exec(compile(ast.Module(body=[fn], type_ignores=[]), sys.argv[1], "exec"), ns)
strip = ns["strip_inline_html"]
reference = lambda s: re.sub(r"</?[^>]+>", "", s)

cases = list(targeted)
cases += ["".join(p) for n in range(9)
          for p in itertools.product("<>/ab", repeat=n)]
rng = random.Random(1237)
alphabet = "<>/ab !-'\"\n"
for _ in range(5000):
    cases.append("".join(rng.choice(alphabet) for _ in range(rng.randrange(81))))
bad = []
for s in cases:
    want = reference(s)
    got = strip(s)
    if got != want:
        bad.append({"input": s, "want": want, "got": got})
print(json.dumps(bad[:10]))
sys.exit(1 if bad else 0)
```

The Go test requires exit 0 and `strings.TrimSpace(stdout) == "[]"`. Reusing the same Go slice in Step 2 prevents the direct differential and renderer corpus from drifting. This pins immediate-`<>`, slash-backtracking, nested-`<`, unmatched-tail, quoted-`>`, and newline cases, not just slug-visible differences.

- [ ] **Step 2: Write the renderer-path semantic corpus test**

Add `referenceHeadingIDs(t, tree, headings)`. It marshals all headings to one Python process's stdin and invokes `python3 -c <payload>` with `cmd.Dir = tree` and `cmd.Env = docsLintRunEnv(t, tree, docsLintRunOptions{})`. Resolving `python3` through that PATH is load-bearing: the Go test process may resolve a different interpreter/slugger (in this workspace, `python3` is 3.15 without pymdownx while the scanner gets `python3.12` with pymdownx). The payload must:

- apply the **reference regex** `re.sub(r"</?[^>]+>", "", heading)`;
- use the scanner's same import test: `from pymdownx.slugs import slugify`, then `slugify(case="lower")(stripped, "-")`;
- otherwise apply exactly `re.sub(r"[^\w\- ]", "", stripped.strip()).lower().replace(" ", "-")`;
- emit a JSON array of ids and require exit 0 / valid JSON in Go.

Add `inlineHTMLCorpusFiles(t, tree)`. It starts with `docsLintCleanFiles()` so the full-lint control has its required Class A pages. For every `raw` in `inlineHTMLTargetedCases` that contains neither `\n` nor `\r`:

- build `heading := fmt.Sprintf("case%02d %s", index, raw)`;
- add `files[fmt.Sprintf("docs-site/case-%02d.md", index)] = "# " + heading + "\n"`;
- after one `referenceHeadingIDs` call for all headings, add `files[fmt.Sprintf("docs-site/link-%02d.md", index)] = "[x](case-NN.md#" + expectedID + ")\n"` with the same index.

Add `TestCheckDocsLint_InlineHTMLHeadingCorpus`: create a tree, call `inlineHTMLCorpusFiles(t, tree)`, materialize it with `writeDocsLintFixture`, run full lint, and require `docs-lint: all checks passed` and zero broken anchors. The unique `caseNN` prefix keeps the id non-empty even when stripping removes the whole raw fragment. This proves the scanner feeds the renderer's heading path correctly, independently of the direct string differential.

- [ ] **Step 3: Write the 1 MiB unmatched-`<` availability regression**

Add `TestCheckDocsLint_InlineHTMLUnmatchedAngleBracketsStayWithinBudget` to the availability test file:

```go
files := docsLintCleanFiles()
link := "\n\n[x](#x)\n"
body := "# " + strings.Repeat("<", docsLintMaxFixtureBytes-len("# ")-len("x")-len(link)) + "x" + link
require.Len(t, []byte(body), docsLintMaxFixtureBytes)
files["docs-site/large.md"] = body

tree := t.TempDir()
writeDocsLintFixture(t, tree, files)
result := runDocsLintFixture(t, tree, docsLintRunOptions{
	addressSpaceKB: 100 * 1024,
	timeout:        10 * time.Second,
})
requireDocsLintCompleted(t, result)
requireDocsLintCPU(t, result)
requireNoPythonTraceback(t, result.output)
require.NoError(t, result.err, result.output)
require.Contains(t, result.output, "docs-lint: all checks passed")
```

The trailing `x` gives the heading a real `#x` id, so the link forces `page_ids()` to evaluate the 1 MiB heading rather than passing because the page was skipped.

- [ ] **Step 4: Run the semantic tests to verify RED**

Run the direct semantic test and the renderer-path characterization separately:

```bash
go test ./scripts -run '^TestCheckDocsLint_StripInlineHTMLMatchesRegex$' -count=1
DOCS_LINT_TEST_SCRIPT=/tmp/opencode/1237-prefix-check-docs-lint.sh \
  go test ./scripts -run '^TestCheckDocsLint_InlineHTMLHeadingCorpus$' -count=1
```

Expected:

- `StripInlineHTMLMatchesRegex`: **FAIL** because `strip_inline_html` does not exist. That is the true RED.
- `InlineHTMLHeadingCorpus`: **PASS** on the pre-fix scanner. Its expected ids come from the reference regex plus the active renderer slugger, which is exactly what the old `INLINE_HTML_RE` path already implements; it is a characterization/control, not a defect-RED test.

Do not "fix" a red renderer-path control by changing valid reference semantics. Do not run the 1 MiB mutation against the old regex yet; its expected 10-second timeout is recorded in Task 4.

- [ ] **Step 5: Implement the linear scanner**

Delete `INLINE_HTML_RE`. Add:

```python
def strip_inline_html(text: str) -> str:
    ...  # exact implementation below
```

Use this algorithm, with no regular-expression substitution:

- `cursor` is the first character not yet copied; `search` is the next position to inspect.
- Find the next `<` at or after `search` using `str.find`.
- If none exists, append `text[cursor:]` and return.
- If `<` is the final character or the next character is `>`, this is not a match. Resume searching at the following character; do not search a suffix for `>`.
- Otherwise find the first `>` after `< + 1`. If none exists, append `text[cursor:]` unchanged and return.
- Append `text[cursor:start]`, skip through that `>`, set both `cursor` and `search` to `end + 1`, and continue.

Here “character” means one Python string index; the byte budget is enforced only by the snapshot reader.

Why it preserves this regex: in `</?[^>]+>`, the optional slash can be absent and `/` can instead be consumed by `[^>]+`; match existence therefore depends only on a `<`, at least one non-`>` character, and a later `>`. Skipped spans are disjoint, and an unmatched final `<` causes one final suffix scan, so the total work is linear.

Change `rendered_heading()` to `return strip_inline_html(text)`.

- [ ] **Step 6: Run the semantic tests to verify GREEN**

Run:

```bash
go test ./scripts -run 'TestCheckDocsLint_(StripInlineHTMLMatchesRegex|InlineHTMLHeadingCorpus|InlineHTMLUnmatchedAngleBracketsStayWithinBudget)$' -count=1
```

Expected: PASS, with the 1 MiB heading under 100 MiB and both wall/CPU under 10 seconds.

- [ ] **Step 7: Commit checkpoint (only after explicit commit authorization)**

```bash
git add scripts/check-docs-lint.sh scripts/check_docs_lint_page_budget_test.go scripts/check_docs_lint_availability_test.go
git commit -m "fix(docs-lint): make inline HTML stripping linear (#1237)"
```

---

### Task 3: Stop HTML and PDF Renderers Before They Start

**Files:**
- Modify: `Makefile:292-356`
- Modify: `scripts/docs-pdf.sh:443-503`
- Modify: `.github/workflows/docs.yml:6-22,50-60`
- Modify: `.github/workflows/docs-pdf.yml:14-24,135-139`
- Create: `scripts/docs_renderer_gate_test.go`
- Test: `scripts/docs_renderer_gate_test.go`

**Interfaces:**
- Consumes: `scripts/check-docs-lint.sh --page-budget-only` from Task 1.
- Produces: Make target `docs-page-budget`; `docs-build` and `docs-serve` both depend on it.
- Produces: Bash function `check_page_budget()` in `docs-pdf.sh`; `build_section SECTION [SKIP_GEN] [SKIP_BUDGET]` checks unless its third argument is `1`; `build_all` passes `1` after checking once.

- [ ] **Step 1: Write the behavioral Make gate tests**

Create `scripts/docs_renderer_gate_test.go` in `package scripts_test`.

Add helper `writeDocsRendererFixture(t, files) (tree, fakeBin, marker string)` that:

- copies `../Makefile` to the fixture root;
- calls `writeDocsLintFixture(t, tree, files)`;
- writes an empty `scripts/.env` (the Makefile includes it);
- writes executable `test-bin/mkdocs` that appends `mkdocs $*` to `$DOCS_RENDER_MARKER`;
- writes executable `scripts/generate-librobne-docs.sh` that appends `generate-librobne-docs.sh $*` to the same marker;
- returns a PATH prefix and marker path.

Add `TestDocsBuildStopsBeforeRendererOnOversizePage`:

```go
files := map[string]string{
	"docs-site/over.md": strings.Repeat("a", docsLintMaxFixtureBytes) + "b",
}
tree, fakeBin, marker := writeDocsRendererFixture(t, files)
cmd := exec.Command("make", "--no-print-directory", "docs-build")
cmd.Dir = tree
cmd.Env = append(os.Environ(), "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"),
	"DOCS_RENDER_MARKER="+marker)
out, err := cmd.CombinedOutput()
require.Error(t, err)
require.Contains(t, string(out), "split this page into smaller pages")
require.NoFileExists(t, marker, "mkdocs/librobne renderer ran before the budget gate")
```

Add `TestDocsServeStopsBeforeRendererOnOversizePage` with the same fixture and `make docs-serve`; require the diagnostic and no marker.

Add `TestDocsBuildValidPageReachesRenderer`: replace the page with exactly 1,048,576 valid bytes, run `make docs-build`, require exit 0 and a marker containing both `mkdocs build` and `generate-librobne-docs.sh`. This is the control that proves the fake renderer and Make wiring can actually run.

- [ ] **Step 2: Write the behavioral PDF gate tests**

Add `writeDocsPDFFixture(t, files) (tree string, env []string, marker string)`. It creates `tree := t.TempDir()`, copies `../scripts/docs-pdf.sh` to an executable `scripts/docs-pdf.sh`, adds a placeholder `scripts/docs_pdf_nav.py` to the fixture file set (the fake dispatcher intercepts it), calls `writeDocsLintFixture(t, tree, files)` so the real checker and fixture files are present, then calls `writeFakePDFTools(t, tree)`.

Add `writeFakePDFTools(t, tree) (env []string, marker string)`. Resolve the real `python3` with `exec.LookPath` **before** prepending the fake directory to PATH. The fake `test-bin/python3` must be a dispatcher, not a blanket `exit 0`:

```sh
# test-bin/python3 — REAL_PYTHON and NAV_PY are shell-quoted absolute paths
# substituted by the Go helper.
if [ "${1:-}" = "NAV_PY" ]; then
  case "${2:-list}" in
    list)  printf 'operations Operations\nfeatures Features\n' ;;
    title) printf 'Features\n' ;;
    pages) printf 'index.md\n' ;;
    nav)   printf '  - index.md\n' ;;
    *)     printf 'unexpected nav command: %s\n' "${2:-}" >&2; exit 64 ;;
  esac
  exit 0
fi
if [ "${1:-}" = "-c" ]; then
  case "${2:-}" in
    "import mkdocs"|"import mkdocs_to_pdf"|"import material"|"import mkdocs_macros")
      exit 0
      ;;
  esac
fi
exec REAL_PYTHON "$@"
```

This distinction is load-bearing: `check_python_pkgs` uses the intercepted `python3 -c 'import …'` probes, and `load_sections` uses the intercepted `docs_pdf_nav.py list`, but `check-docs-lint.sh` invokes `python3 - "$SOFT" "$PAGE_BUDGET_ONLY"` and must reach the **real** interpreter. A blanket fake would make the budget checker silently pass and invalidate every oversized-PDF fixture.

Also create these fake tools:

```sh
# test-bin/mmdc
if [ "${1:-}" != "--version" ]; then
  echo "mmdc $*" >> "$DOCS_RENDER_MARKER"
fi
exit 0
```

```sh
# test-bin/mkdocs
echo "mkdocs $*" >> "$DOCS_RENDER_MARKER"
if [ "${DOCS_FAKE_MKDOCS_FAIL:-0}" = "1" ]; then
  exit 1
fi
if [ "${1:-}" = "build" ]; then
  mkdir -p site/pdf
  printf '%%PDF-1.4\nfake\n' > "site/pdf/${PWD##*/}.pdf"
fi
exit 0
```

```sh
# test-bin/pdfinfo
printf 'Pages: 2\n'
```

```sh
# test-bin/pdftotext
printf 'Features\nOperations\n'
```

```sh
# test-bin/pdffonts
exit 0
```

Return an environment containing the fake-first `PATH` and `DOCS_RENDER_MARKER`. Add `TestDocsPDFFakePythonDispatchesRealChecker`: with the fake PATH, run a stdin Python program that prints a sentinel and require the real interpreter's output; run `python3 -c 'import mkdocs'` and require success; run `python3 <fixture>/scripts/docs_pdf_nav.py list` and require exactly `operations Operations\nfeatures Features\n`. The dispatcher's `NAV_PY` is the fixture's `scripts/docs_pdf_nav.py`.

Add `TestDocsPDFSkipGenerateStillChecksPageBudget`:

- use `writeDocsPDFFixture` with a 1,048,577-byte `docs-site/over.md`;
- run `SKIP_GENERATE=1 ./scripts/docs-pdf.sh features`;
- require non-zero exit, the comma/split diagnostic, no renderer marker, and no `.docs-pdf-work` directory.

Add `TestDocsPDFChecksGeneratedPagesBeforeRenderer`:

- use `writeDocsPDFFixture` with a valid `docs-site/index.md`;
- write executable `scripts/generate-docs.sh` that appends `called` to `$DOCS_GENERATE_LOG` and runs `truncate -s 1048577 docs-site/generated.md`;
- set `DOCS_GENERATE_LOG`, do **not** set `SKIP_GENERATE`, and run `./scripts/docs-pdf.sh features`;
- require the generate log to exist, the split diagnostic, and no renderer marker. This proves the check is after generation, not merely against stale pre-generation content.

Add `TestDocsPDFAllChecksPageBudgetOnce`:

- use `writeDocsPDFFixture` with `docs-site/index.md` and a valid `macros.py`;
- replace the fixture checker with an executable that appends one line to `$DOCS_PAGE_BUDGET_LOG` and exits 0;
- set `DOCS_PAGE_BUDGET_LOG` and `DOCS_FAKE_MKDOCS_FAIL=1`, then run `SKIP_GENERATE=1 ./scripts/docs-pdf.sh all` with the fake two-section nav. `operations` is deliberately first so the first section reaches the fake renderer; `features` needs a Mermaid fixture and is irrelevant to this assertion;
- require the overall command to fail, require the marker to contain `mkdocs build` (proving the explicit fake-renderer failure was reached), and require the budget log to contain **exactly one line**. A check inside `build_section` would run twice. Do not make this test depend on incidental shell `errexit` behavior.

Add `TestDocsPDFValidPageReachesRenderer`, the pass-through control:

- use `writeDocsPDFFixture` with `macros.py` and an exactly 1,048,576-byte `docs-site/index.md` whose first line is `# Operations` and whose remaining bytes are plain text;
- run `SKIP_GENERATE=1 ./scripts/docs-pdf.sh operations`;
- require exit 0, a renderer marker containing `mkdocs build`, and `dist/pdf/operations.pdf` to exist. This proves the fake toolchain and the real script can complete when the page is accepted; the over-budget tests cannot pass merely because the PDF path always fails.

- [ ] **Step 3: Write the workflow wiring test**

Add `TestDocsRendererWorkflowsGatePageBudget`:

```go
for _, path := range []string{
	"../.github/workflows/docs.yml",
	"../.github/workflows/docs-pdf.yml",
} {
	paths := workflowTriggerPaths(t, path, "push")
	require.Contains(t, paths.positive, "scripts/check-docs-lint.sh")
}
```

Read both workflow files and assert with ordered `strings.Index` checks:

- HTML: `run: ./scripts/check-generated-docs.sh` < `run: make docs-page-budget` < `run: mkdocs build`.
- PDF: `run: ./scripts/generate-docs.sh` < `run: make docs-page-budget` < `run: SKIP_GENERATE=1 ./scripts/docs-pdf.sh`.

Also read `../Makefile` and assert it contains `docs-build: docs-page-budget` and `docs-serve: docs-page-budget`.

- [ ] **Step 4: Run the renderer tests to verify RED**

Run:

```bash
go test ./scripts -run 'TestDocs(Build|Serve|PDF|Renderer)' -count=1
```

Expected: FAIL. `docs-page-budget` does not exist, `docs-pdf.sh` never calls the checker, and neither workflow has the gate/path filter.

- [ ] **Step 5: Wire Make and the PDF script**

In `Makefile` add:

```make
.PHONY: docs-page-budget
docs-page-budget: ## Reject Markdown pages over 1 MiB before a renderer starts (#1237)
	./scripts/check-docs-lint.sh --page-budget-only
```

Make both `docs-build` and `docs-serve` depend on `docs-page-budget`. Keep their renderer commands unchanged.

In `scripts/docs-pdf.sh` add:

```bash
check_page_budget() {
  "$ROOT_DIR/scripts/check-docs-lint.sh" --page-budget-only
}
```

Give `build_section` a third optional argument, `skip_budget`, and keep generation and budget suppression independent:

```bash
build_section() {
  local section="$1"
  local skip_gen="${2:-0}"
  local skip_budget="${3:-0}"

  require_cmd mmdc
  require_cmd python3
  check_python_pkgs

  if [[ "$skip_gen" != "1" ]]; then
    maybe_generate_docs
  fi
  if [[ "$skip_budget" != "1" ]]; then
    check_page_budget
  fi

  init_work_dir "$section"
  # ...existing prepare/render/verify steps unchanged...
}
```

A normal single-section call passes neither optional argument, so it runs `maybe_generate_docs` (a no-op under `SKIP_GENERATE=1`) and then always runs the budget check before `init_work_dir`. `build_all` calls `maybe_generate_docs` and `check_page_budget` once, then invokes `build_section "$section" 1 1` for each book. This is the only arrangement that satisfies both `SKIP_GENERATE=1` and exactly-once `all` behavior.

- [ ] **Step 6: Wire both workflows**

Add `scripts/check-docs-lint.sh` to both `push.paths` lists.

In `docs.yml`, insert after the generated-docs check and before `mkdocs build`:

```yaml
- name: Enforce Markdown page budget
  run: make docs-page-budget
```

In `docs-pdf.yml`, insert after `Refresh generated docs-site pages` and before the book build:

```yaml
- name: Enforce Markdown page budget
  run: make docs-page-budget
```

The script-level check remains necessary even though the PDF workflow has its own step: it protects direct local calls and `SKIP_GENERATE=1`.

This means a PDF **matrix section intentionally checks twice**: once in the explicit workflow gate, then once in `docs-pdf.sh`. The workflow gate is the visible CI contract; the script check is the mandatory direct-entry guard, including `SKIP_GENERATE=1`. Do not describe this as one check per matrix section. A local `docs-pdf.sh <section>` checks once, and `docs-pdf.sh all` checks once total. The bounded 9 MB corpus read is small relative to a PDF build; Task 4 must record the measured gate cost rather than claim the duplicate is free.

- [ ] **Step 7: Run the renderer tests to verify GREEN**

Run:

```bash
go test ./scripts -run 'TestDocs(Build|Serve|PDF|Renderer)' -count=1
```

Expected: PASS. The over-budget fixtures stop before the fake renderers; the valid control reaches both fake renderers; `all` logs one budget invocation.

- [ ] **Step 8: Commit checkpoint (only after explicit commit authorization)**

```bash
git add Makefile scripts/docs-pdf.sh .github/workflows/docs.yml .github/workflows/docs-pdf.yml scripts/docs_renderer_gate_test.go
git commit -m "fix(docs): gate HTML and PDF builds on the page budget (#1237)"
```

---

### Task 4: Resource Controls, Mutation Proof, Differential Evidence, and Measurements

**Files:**
- Modify: `scripts/check_docs_lint_availability_test.go:26-29,686-789`
- Create (temporary): `/tmp/opencode/1237-measure.py`, `/tmp/opencode/1237-before.jsonl`, `/tmp/opencode/1237-after.jsonl`, `/tmp/opencode/1237-differential.log`, `/tmp/opencode/1237-resource-summary.md`
- Test: all tests in `scripts/check_docs_lint_availability_test.go`

**Interfaces:**
- Consumes: the pinned pre-fix scanner and the final scanner through `DOCS_LINT_TEST_SCRIPT`.
- Produces: measured old/new CPU/RSS evidence for the final fixtures and live corpus.

- [ ] **Step 1: Move the existing resource controls to the approved budget**

`docsLintMaxFixtureBytes` and `docsLintValidPageBudget` were already changed in Task 1; keep one constant for each.

Add a helper:

```go
func runDocsLintResourceControl(t *testing.T, files map[string]string) docsLintRunResult {
	t.Helper()
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	return runDocsLintFixture(t, tree, docsLintRunOptions{
		addressSpaceKB: 100 * 1024,
		timeout:        docsLintValidPageBudget,
	})
}
```

Use it for the single-page max-size joined-delimiter, dense-code-span, many-column, blank-line, and many-row controls. Each must call `requireDocsLintCPU(t, result)`. Keep the multi-file corpus test's distinct 80 MiB/30-second corpus-retention purpose; update its comment from 64 MiB to 32 MiB of input.

- [ ] **Step 2: Add the three issue resource controls**

Add these exact tests:

```go
func TestCheckDocsLint_MaxLengthDecodedLinesStayWithinBudget(t *testing.T) {
	files := docsLintCleanFiles()
	files["docs-site/large.md"] = strings.Repeat("a\n", docsLintMaxFixtureBytes/2)
	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	require.NoError(t, result.err, result.output)
}

func TestCheckDocsLint_MaxLengthHeadingIDsStayWithinBudget(t *testing.T) {
	files := docsLintCleanFiles()
	suffix := "\n[x](#a)\n"
	unit := "# a\n"
	count := (docsLintMaxFixtureBytes - len(suffix)) / len(unit)
	body := strings.Repeat(unit, count) + suffix
	body += strings.Repeat(" ", docsLintMaxFixtureBytes-len(body))
	require.Len(t, []byte(body), docsLintMaxFixtureBytes)
	files["docs-site/large.md"] = body
	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	require.NoError(t, result.err, result.output)
}

func TestCheckDocsLint_MaxLengthDenseFragmentLinksStayWithinBudget(t *testing.T) {
	files := docsLintCleanFiles()
	files["docs-site/target.md"] = "# x\n"
	unit := "[a](target.md#x)"
	body := "# " + strings.Repeat(unit, (docsLintMaxFixtureBytes-2)/len(unit))
	body += strings.Repeat(" ", docsLintMaxFixtureBytes-len(body))
	require.Len(t, []byte(body), docsLintMaxFixtureBytes)
	files["docs-site/large.md"] = body
	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	require.NoError(t, result.err, result.output)
}
```

Also call `requireNoPythonTraceback` in each. These are valid resource controls, not claimed pre-fix failures.

- [ ] **Step 3: Run the full docs-lint test set**

Run:

```bash
go test ./scripts -run 'TestCheckDocsLint' -count=1
```

Expected: PASS. The inline unmatched-`<` regression completes; all max-size valid controls stay below 100 MiB and 10 seconds CPU/wall.

- [ ] **Step 4: Prove the new tests fail on the pinned pre-fix scanner for the right reason**

Run each command and save output under `/tmp/opencode`:

```bash
# Must fail by process-group timeout: the old regex is quadratic.
DOCS_LINT_TEST_SCRIPT=/tmp/opencode/1237-prefix-check-docs-lint.sh \
  go test ./scripts -run '^TestCheckDocsLint_InlineHTMLUnmatchedAngleBracketsStayWithinBudget$' -count=1 \
  > /tmp/opencode/1237-mutation-inline.log 2>&1; test $? -ne 0
grep -E 'availability budget|exceeded' /tmp/opencode/1237-mutation-inline.log

# Must fail because the old 2 MiB ceiling accepts 1,048,577 bytes.
DOCS_LINT_TEST_SCRIPT=/tmp/opencode/1237-prefix-check-docs-lint.sh \
  go test ./scripts -run '^TestCheckDocsLint_PageBudgetBoundary/OneByteOverFullLint$' -count=1 \
  > /tmp/opencode/1237-mutation-boundary.log 2>&1; test $? -ne 0
grep -E 'unsafe input must fail closed|Error' /tmp/opencode/1237-mutation-boundary.log
```

The dense-link control is a measured pre-fix regression too, not a both-version valid control: the old scanner times out and the linear implementation completes. Run it separately with the expected timeout, then run the exact-limit, decoded-lines, heading-ID, and existing max-size controls against the pre-fix scanner. Every one must PASS. Investigate any other failure rather than relabeling it as a regression:

```bash
# Must fail by process-group timeout: the old lexical path resolves the same
# target repeatedly across the dense link line.
DOCS_LINT_TEST_SCRIPT=/tmp/opencode/1237-prefix-check-docs-lint.sh \
  go test ./scripts -run '^TestCheckDocsLint_MaxLengthDenseFragmentLinksStayWithinBudget$' -count=1 \
  > /tmp/opencode/1237-mutation-dense-links.log 2>&1; test $? -ne 0
grep -E 'availability budget|exceeded' /tmp/opencode/1237-mutation-dense-links.log

for test in \
  '^TestCheckDocsLint_PageBudgetBoundary/ExactLimitFullLint$' \
  '^TestCheckDocsLint_MaxLengthDecodedLinesStayWithinBudget$' \
  '^TestCheckDocsLint_MaxLengthHeadingIDsStayWithinBudget$' \
  '^TestCheckDocsLint_MaxLengthJoinedDelimiterLineStaysWithinMemoryBudget$' \
  '^TestCheckDocsLint_MaxLengthDenseCodeSpansStayWithinMemoryBudget$' \
  '^TestCheckDocsLint_MaxLengthManyColumnTableStaysWithinMemoryBudget$' \
  '^TestCheckDocsLint_MaxLengthManyBlankLinesStayWithinMemoryBudget$' \
  '^TestCheckDocsLint_MaxLengthManyRowTableStaysWithinMemoryBudget$' \
  '^TestCheckDocsLint_MultipleMaxSizeFilesStayWithinMemoryBudget$'
do
  DOCS_LINT_TEST_SCRIPT=/tmp/opencode/1237-prefix-check-docs-lint.sh \
    go test ./scripts -run "$test" -count=1 || exit 1
done
```

- [ ] **Step 5: Compare old/new full-lint output on the live corpus**

Create a temporary directory from `git ls-files` so both scanners see the same regular files and no symlinked `docs-site`. Copy the pinned old scanner into `scripts/check-docs-lint.sh`, run it, then overwrite with the new scanner and run again. Save both outputs and exit codes; `diff -u` must be empty.

Use this exact sequence, with the temporary root retained in the log name:

```bash
tmp="$(mktemp -d /tmp/opencode/1237-live-diff.XXXXXX)"
git ls-files -z | tar --null --files-from=- -cf - | tar -xf - -C "$tmp"
cp /tmp/opencode/1237-prefix-check-docs-lint.sh "$tmp/scripts/check-docs-lint.sh"
(cd "$tmp" && ./scripts/check-docs-lint.sh) > /tmp/opencode/1237-live-old.out 2>&1; echo $? > /tmp/opencode/1237-live-old.rc
cp scripts/check-docs-lint.sh "$tmp/scripts/check-docs-lint.sh"
(cd "$tmp" && ./scripts/check-docs-lint.sh) > /tmp/opencode/1237-live-new.out 2>&1; echo $? > /tmp/opencode/1237-live-new.rc
diff -u /tmp/opencode/1237-live-old.out /tmp/opencode/1237-live-new.out | tee /tmp/opencode/1237-differential.log
test "$(cat /tmp/opencode/1237-live-old.rc)" = "$(cat /tmp/opencode/1237-live-new.rc)"
```

Expected: both exit 0 and no diff.

- [ ] **Step 6: Compare old/new on a synthetic valid inline-HTML corpus**

Reuse Task 2's `inlineHTMLCorpusFiles(t, tree)`, not a second ad hoc slug implementation. A temporary Go test gated by `DOCS_LINT_CORPUS_OUT` writes that helper's map into the requested corpus tree. This is required so expected ids come from `docsLintRunEnv` — the scanner's `python3.12`-first PATH and the same `PYTHONPATH` — rather than the Go test process's ambient `python3`.

Create the corpus tree, copy it into old/new scanner trees in the Step 5 shape, and run both full lints with the same `python3.12`-first PATH used by `docsLintPython312`. Both must exit 0 and `diff -u` must be empty. Append the command and empty diff to `/tmp/opencode/1237-differential.log`.

- [ ] **Step 7: Capture `/usr/bin/time -v` before/after measurements**

Create `/tmp/opencode/1237-measure.py`. It accepts `--scanner PATH --output PATH`, uses the exact fixture constructions in this plan, and writes JSON Lines with `label`, `measurement`, `scanner_sha256`, `bytes`, `rc`, `timed_out`, `wall_s`, `user_s`, `system_s`, `maxrss_kb`, `traceback`, and `memory_error`.

For every fixture it must:

- copy the selected scanner into an isolated fixture tree, extract its single embedded heredoc to `scanner.py` with the same `<<'PY'\n` / `\nPY` delimiter logic as the semantic test, and set `measurement` to `embedded-python-direct`;
- resolve `python3.12` first (falling back to `python3` exactly as `docsLintPython312` does), place that interpreter as `test-bin/python3` in the fixture PATH, and preserve the caller's `PYTHONPATH`. This keeps the measured slugger identical to the scanner test environment;
- run the embedded Python as the **direct timed child**:

  ```bash
  /usr/bin/time -v -o <time-file> setsid bash -c \
    'echo $$ > "$1"; shift; exec "$@"' budget-measure \
    <pgid-file> python3 <fixture>/scanner.py 0 0
  ```

  The final `0 0` are the full-lint `soft` and `page_budget_only` arguments for the new scanner; the old scanner reads the first and ignores the extra one;
- use `start_new_session=True` for the `time` process. Single-page resource fixtures use `RLIMIT_AS = 100 * 1024 * 1024` and a 10-second timeout; `multi-file-corpus` uses its test's distinct 80 MiB / 30-second envelope. Send `SIGKILL` to the **scanner's** process group read from `<pgid-file>`. The wrapper gives the scanner its own group and lets `time` survive to write the report;
- parse `User time (seconds)`, `System time (seconds)`, and `Maximum resident set size (kbytes)` from the time file. A killed child's `time` exit status is expected; `timed_out` is recorded separately.

The direct-`exec` shape is load-bearing. Timing `bash check-docs-lint.sh` cannot satisfy the timeout contract: the shell starts Python as a child, so killing the scanner's process group kills Python before Bash can reap it, and GNU `time` reports only the nearly idle shell (0.00 CPU and about 4 MiB RSS in the pre-fix probe). With `exec`, Python is the direct child and the old timeout row retains real CPU/RSS evidence. The permanent Go fixtures still execute the complete shell entry point; this measurement intentionally isolates the embedded scanner work so completed and killed rows are comparable.

Labels: `exact-limit`, `one-byte-over`, `inline-html-unmatched-lt`, `decoded-lines`, `heading-ids`, `dense-fragment-links`, all five single-page max-size controls, `multi-file-corpus`, and `live-full-lint`. For `live-full-lint`, run the tracked-file temporary tree without RLIMIT_AS; retain `/usr/bin/time -v`.

Run:

```bash
python3 /tmp/opencode/1237-measure.py \
  --scanner /tmp/opencode/1237-prefix-check-docs-lint.sh \
  --output /tmp/opencode/1237-before.jsonl
python3 /tmp/opencode/1237-measure.py \
  --scanner scripts/check-docs-lint.sh \
  --output /tmp/opencode/1237-after.jsonl
```

Also measure the actual added build-gate entry point, which completes normally and therefore lets GNU `time` reap the shell's Python child:

```bash
/usr/bin/time -v -o /tmp/opencode/1237-page-budget.time \
  make docs-page-budget > /tmp/opencode/1237-page-budget.out 2>&1
```

This is an **after-only** added-cost row: the pre-fix scanner has no budget-only mode. Record its user CPU, system CPU, wall time, and max RSS, and state that a PDF matrix section invokes this check twice. Do not relabel the direct full-lint rows as build-gate cost.

Expected: the old inline and dense-link cases time out by the CPU mechanism; the new cases complete; the remaining valid controls complete on both. Any other old/new validity difference is investigated.

Write `/tmp/opencode/1237-resource-summary.md` containing one row per label with old/new user CPU, system CPU, wall time, max RSS, exit/timeout classification, and the scanner SHA-256, plus the after-only `make docs-page-budget` row. Do not claim a speedup or memory improvement the logs do not show.

- [ ] **Step 8: Commit checkpoint for test changes (only after explicit commit authorization)**

```bash
git add scripts/check_docs_lint_availability_test.go
git commit -m "test(docs-lint): pin the 1 MiB resource controls (#1237)"
```

---

### Task 5: Contributor Contract, Changelog, Generated Pages, and Full Verification

**Files:**
- Modify: `CONTRIBUTING.md:1285-1300`
- Modify: `CHANGELOG.md` under `[Unreleased] -> Fixed`, before the #1236 entry
- Regenerate: `docs-site/contributing.md`, `docs-site/changelog.md` via `make docs-generate`
- Modify: `scripts/check-docs-lint.sh` and test comments that still describe the accepted ceiling as 2 MiB
- Test: all repository gates below

**Interfaces:**
- Consumes: the measured summary from Task 4 and the final gate behavior from Tasks 1–3.

- [ ] **Step 1: Update the contributor contract**

In the docs-lint section, change the unsafe-input limit from 2 MiB to **1 MiB (1,048,576 bytes), inclusive**. Add a page-budget paragraph stating:

- an over-limit page is rejected before parsing with its path, actual bytes, limit, and `split this page into smaller pages`;
- `make docs-page-budget` / `check-docs-lint.sh --page-budget-only` runs the same bounded reader without full lint parsing and stays hard under `DOCS_LINT_SOFT=1`;
- `docs-build`, `docs-serve`, both renderer workflows, and `docs-pdf.sh` (including `SKIP_GENERATE=1`) run the gate before rendering; a PDF matrix section intentionally checks twice (workflow gate plus script guard), a local section checks once, and `all` checks once;
- inline-HTML stripping is linear and preserves the old match semantics.

Update the scanner's own comments and the availability-test comments from 2 MiB to the new accepted ceiling. Leave the historical #1236 changelog entry intact.

- [ ] **Step 2: Add the changelog entry**

Add a Fixed entry for #1237 that records the inclusive boundary, actionable diagnostic, linear scanner, renderer gates, and CI-tooling-only cost. Explicitly say this tightens #1236's original 2 MiB ceiling to 1 MiB so the adjacent historical entry is not read as the final contract. Do not put unmeasured numbers in the entry; the measured table belongs in the completion report.

- [ ] **Step 3: Regenerate derived pages**

Run:

```bash
make docs-generate
git status --short
```

Expected: `docs-site/contributing.md` and `docs-site/changelog.md` change. Inspect any other generated change and keep it only if the generator legitimately refreshed it. Do not hand-edit either derived page.

- [ ] **Step 4: Run targeted tests and static checks**

Run:

```bash
go test ./scripts -run 'TestCheckDocsLint|TestDocs(Build|Serve|PDF|Renderer)' -count=1
git diff --check
grep -RIn '2 MiB\|2MiB\|MAX_MARKDOWN_BYTES' scripts/check-docs-lint.sh scripts/check_docs_lint_*_test.go CONTRIBUTING.md docs-site/contributing.md | head -50
```

Expected: tests PASS, `git diff --check` silent, and no current-contract 2 MiB reference remains. Historical references outside the current scanner/test/contributor contract are reviewed, not blindly replaced.

- [ ] **Step 5: Run the repository gates**

Run each command and record its actual exit status:

```bash
make test-short
make lint
make docs-page-budget
make docs-lint
make docs-drift
make docs-sync-check
make docs-check-generated
make docs-pdf-nav-check
git diff --check
```

Expected: all PASS. A failure is diagnosed and fixed, not skipped or relabeled.

- [ ] **Step 6: Run available renderer paths**

Check whether the real renderer dependencies are installed (`mkdocs`, `mkdocs_to_pdf`, `mmdc`, Chrome). If available, run:

```bash
make docs-build
SKIP_GENERATE=1 ./scripts/docs-pdf.sh ui-integration
```

Expected: both PASS. If any dependency is missing, record the exact missing command/module and mark that renderer path **not run**; the fake-renderer behavioral tests still provide the gate proof. Never install or download a toolchain without approval.

- [ ] **Step 7: Write the completion-report draft, do not post it**

Write `/tmp/opencode/1237-completion-report.md` with:

- files and behavior delivered;
- targeted, mutation, differential, resource, and repository-gate commands with actual outcomes;
- old/new scanner SHA-256 values;
- the `/usr/bin/time -v` table from `/tmp/opencode/1237-resource-summary.md`;
- explicit **verified** versus **asserted, not verified** labels, including CI/IQE/SNO/browser/deployment/release status;
- an IQE statement: this change is docs/CI tooling only and has no gateway API, RBAC, processor-data, or UI surface, so no IQE leg is added;
- the exact remaining authorization needed for commit, push, issue comment, and closure.

- [ ] **Step 8: Final commit checkpoint (only after explicit commit authorization)**

```bash
git add Makefile scripts/check-docs-lint.sh scripts/docs-pdf.sh \
  scripts/check_docs_lint_availability_test.go \
  scripts/check_docs_lint_page_budget_test.go \
  scripts/docs_renderer_gate_test.go \
  .github/workflows/docs.yml .github/workflows/docs-pdf.yml \
  CONTRIBUTING.md CHANGELOG.md docs-site/contributing.md docs-site/changelog.md \
  docs/superpowers/specs/2026-12-21-docs-page-budget-1237-design.md \
  docs/superpowers/plans/2026-12-21-docs-page-budget-1237.md
git commit -m "docs: record the 1 MiB page budget (#1237)"
```

If earlier task commits were authorized, keep this final commit to docs/generated artifacts and the plan/spec only; do not rewrite prior commits. If the earlier checkpoints were not committed, create the Task 1–4 commits first with their own commands, then make this docs-only commit — do not fold the implementation into a `docs:` commit.

---

## Self-Review

- **Spec coverage:** the inclusive byte boundary and actionable diagnostic are Task 1; bounded no-follow reuse and no-decode mode are Task 1; hard budget-only behavior is Task 1; linear regex-equivalent stripping is Task 2; all four build entry points plus path filters are Task 3; all four issue fixtures, existing controls, mutation checks, semantic/live differentials, and `/usr/bin/time -v` evidence are Task 4; contributor/changelog/generated docs and repository gates are Task 5.
- **Deliberate non-goals preserved:** no derived line/heading rewrite, no link-semantics or race-check weakening, no table grammar change, no #1236 defect reopening, no production runtime path, and no IQE/cluster/release work. The dense-link case did require the bounded lexical/path optimizations and is recorded as a measured pre-fix timeout, not a control that passed on both scanners.
- **Type consistency:** `strip_inline_html(text: str) -> str`, `read_markdown_snapshot(path: Path, decode_contents: bool = True) -> str | None`, `run_page_budget_only()`, `docsLintValidPageBudget`, and the harness field names are used consistently above.
- **Review-focus tests:** all five are assigned to a task and have a concrete command.
- **Independent-review corrections:** the renderer-path corpus is explicitly a pre-fix characterization PASS, not a false RED; expected-id helpers and timeout measurements use the scanner's exact interpreter/environment; timeout CPU/RSS comes from the direct embedded-Python child; repeated fixture runs reuse the Python symlink; the PDF matrix's two budget passes are intentional and costed.
- **No placeholders:** the plan names exact files, test names, fixture bytes, commands, expected RED/GREEN reasons, and evidence outputs.
