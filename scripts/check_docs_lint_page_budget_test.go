package scripts_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const docsLintSplitGuidance = "split this page into smaller pages"

var inlineHTMLTargetedCases = []string{
	"", "<>", "</>", "<<>>", "<<>", "<>>", "<", ">", "<<", "<a", "<a>",
	"<a><b>", "a<>b</>c", "<a href='x>y'>z", "<a\nhref='x'>y</a>",
	"</a x>", "<!-- c -->", "<!-->", "<!---->", "<![CDATA[x]]>",
	"<a >", "<a\n>", "x < y > z", "<a><b></a></b>",
}

func TestCheckDocsLint_PageBudgetBoundary(t *testing.T) {
	overDiagnostic := "docs-site/boundary.md: too large (1,048,577 bytes; limit 1,048,576 bytes); " + docsLintSplitGuidance

	t.Run("ExactLimitFullLint", func(t *testing.T) {
		files := docsLintCleanFiles()
		files["docs-site/boundary.md"] = strings.Repeat("a", docsLintMaxFixtureBytes)
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		result := runDocsLintFixture(t, tree, docsLintRunOptions{
			addressSpaceKB: 100 * 1024,
			timeout:        docsLintValidPageBudget,
		})
		requireDocsLintCompleted(t, result)
		requireDocsLintCPU(t, result)
		require.NoError(t, result.err, result.output)
		require.Contains(t, result.output, "docs-lint: all checks passed")
	})

	t.Run("OneByteOverFullLint", func(t *testing.T) {
		files := docsLintCleanFiles()
		files["docs-site/boundary.md"] = strings.Repeat("a", docsLintMaxFixtureBytes) + "b"
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		result := runDocsLintFixture(t, tree, docsLintRunOptions{
			addressSpaceKB: 100 * 1024,
			timeout:        docsLintValidPageBudget,
		})
		requireUnsafeFinding(t, result, overDiagnostic)
	})

	t.Run("ExactLimitBudgetOnly", func(t *testing.T) {
		files := map[string]string{
			"docs-site/boundary.md": strings.Repeat("a", docsLintMaxFixtureBytes),
		}
		tree := t.TempDir()
		writeDocsLintFixture(t, tree, files)
		result := runDocsLintFixture(t, tree, docsLintRunOptions{
			addressSpaceKB: 100 * 1024,
			timeout:        docsLintValidPageBudget,
			args:           []string{"--page-budget-only"},
		})
		requireDocsLintCompleted(t, result)
		require.NoError(t, result.err, result.output)
		require.Contains(t, result.output, "docs-lint: page budget passed")
		require.NotContains(t, result.output, "Class A")
		require.NotContains(t, result.output, "relative links")
	})

	for _, tc := range []struct {
		name string
		body string
		over bool
	}{
		{name: "MultibyteExact", body: strings.Repeat("é", 1<<19)},
		{name: "MultibyteOver", body: strings.Repeat("é", 1<<19) + "a", over: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Len(t, []byte(tc.body), docsLintMaxFixtureBytes+map[bool]int{false: 0, true: 1}[tc.over])
			tree := t.TempDir()
			writeDocsLintFixture(t, tree, map[string]string{"docs-site/boundary.md": tc.body})
			result := runDocsLintFixture(t, tree, docsLintRunOptions{
				addressSpaceKB: 100 * 1024,
				timeout:        docsLintValidPageBudget,
				args:           []string{"--page-budget-only"},
			})
			if tc.over {
				requireUnsafeFinding(t, result, overDiagnostic)
				return
			}
			requireDocsLintCompleted(t, result)
			require.NoError(t, result.err, result.output)
		})
	}
}

func TestCheckDocsLint_PageBudgetOnlySoftEnvironmentStillFails(t *testing.T) {
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, map[string]string{
		"docs-site/over.md": strings.Repeat("a", docsLintMaxFixtureBytes) + "b",
	})
	diagnostic := "docs-site/over.md: too large (1,048,577 bytes; limit 1,048,576 bytes); " + docsLintSplitGuidance
	for _, args := range [][]string{
		{"--page-budget-only"},
		{"--page-budget-only", "--soft"},
		{"--soft", "--page-budget-only"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			result := runDocsLintFixture(t, tree, docsLintRunOptions{
				addressSpaceKB: 100 * 1024,
				timeout:        docsLintValidPageBudget,
				args:           args,
				extraEnv:       map[string]string{"DOCS_LINT_SOFT": "1"},
			})
			requireUnsafeFinding(t, result, diagnostic)
		})
	}
}

func TestCheckDocsLint_OversizePageIsNotParsed(t *testing.T) {
	files := docsLintCleanFiles()
	prefix := "| orphan |\n[x](#missing)\n"
	body := prefix + strings.Repeat("a", docsLintMaxFixtureBytes+1-len(prefix))
	require.Len(t, []byte(body), docsLintMaxFixtureBytes+1)
	files["docs-site/over.md"] = body
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, files)
	result := runDocsLintFixture(t, tree, docsLintRunOptions{
		addressSpaceKB: 100 * 1024,
		timeout:        docsLintValidPageBudget,
	})
	requireUnsafeFinding(t, result,
		"docs-site/over.md: too large (1,048,577 bytes; limit 1,048,576 bytes); "+docsLintSplitGuidance)
	require.Contains(t, result.output, "malformed table blocks:       0")
	require.Contains(t, result.output, "broken in-page anchors:       0")
	require.NotContains(t, result.output, "[x](#missing)")
}

func TestCheckDocsLint_PageBudgetOnlyRejectsSymlink(t *testing.T) {
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, map[string]string{"docs-site/ok.md": "# OK\n"})
	require.NoError(t, os.Symlink("/dev/zero", filepath.Join(tree, "docs-site", "zero.md")))
	result := runDocsLintFixture(t, tree, docsLintRunOptions{
		addressSpaceKB: 100 * 1024,
		timeout:        docsLintValidPageBudget,
		args:           []string{"--page-budget-only"},
	})
	requireUnsafeFinding(t, result, "docs-site/zero.md", "symbolic link")
}

func TestCheckDocsLint_StripInlineHTMLMatchesRegex(t *testing.T) {
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	scanner := filepath.Join(root, "scripts", "check-docs-lint.sh")
	targeted, err := json.Marshal(inlineHTMLTargetedCases)
	require.NoError(t, err)
	payload := `import ast
import itertools
import json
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
rng = __import__("random").Random(1237)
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
`
	tree := t.TempDir()
	cmd := exec.Command(docsLintPythonExecutable(t, tree), "-c", payload, scanner) //nolint:gosec // fixed test payload
	cmd.Dir = tree
	cmd.Env = docsLintRunEnv(t, tree, docsLintRunOptions{})
	cmd.Stdin = strings.NewReader(string(targeted))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "semantic differential failed: %s", out)
	require.Equal(t, "[]", strings.TrimSpace(string(out)))
}

func referenceHeadingIDs(t *testing.T, tree string, headings []string) []string {
	t.Helper()
	input, err := json.Marshal(headings)
	require.NoError(t, err)
	payload := `import json
import re
import sys

headings = json.load(sys.stdin)
try:
    from pymdownx.slugs import slugify
    slug = slugify(case="lower")
except ImportError:
    slug = None
ids = []
for heading in headings:
    stripped = re.sub(r"</?[^>]+>", "", heading)
    if slug is not None:
        ids.append(slug(stripped, "-"))
    else:
        ids.append(re.sub(r"[^\w\- ]", "", stripped.strip()).lower().replace(" ", "-"))
print(json.dumps(ids))
`
	cmd := exec.Command(docsLintPythonExecutable(t, tree), "-c", payload) //nolint:gosec // fixed test payload
	cmd.Dir = tree
	cmd.Env = docsLintRunEnv(t, tree, docsLintRunOptions{})
	cmd.Stdin = strings.NewReader(string(input))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "reference slugger failed: %s", out)
	var ids []string
	require.NoError(t, json.Unmarshal(out, &ids), "invalid reference ids: %s", out)
	require.Len(t, ids, len(headings))
	return ids
}

func inlineHTMLCorpusFiles(t *testing.T, tree string) map[string]string {
	t.Helper()
	files := docsLintCleanFiles()
	var indices []int
	var headings []string
	for index, raw := range inlineHTMLTargetedCases {
		if strings.ContainsAny(raw, "\r\n") {
			continue
		}
		indices = append(indices, index)
		headings = append(headings, fmt.Sprintf("case%02d %s", index, raw))
	}
	ids := referenceHeadingIDs(t, tree, headings)
	for at, index := range indices {
		stem := fmt.Sprintf("case-%02d", index)
		files["docs-site/"+stem+".md"] = "# " + headings[at] + "\n"
		files[fmt.Sprintf("docs-site/link-%02d.md", index)] =
			"[x](" + stem + ".md#" + ids[at] + ")\n"
	}
	return files
}

func TestCheckDocsLint_InlineHTMLHeadingCorpus(t *testing.T) {
	tree := t.TempDir()
	writeDocsLintFixture(t, tree, inlineHTMLCorpusFiles(t, tree))
	result := runDocsLintFixture(t, tree, docsLintRunOptions{
		addressSpaceKB: 100 * 1024,
		timeout:        docsLintValidPageBudget,
	})
	requireDocsLintCompleted(t, result)
	require.NoError(t, result.err, result.output)
	require.Contains(t, result.output, "broken in-page anchors:       0")
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_InlineHTMLUnmatchedAngleBracketsStayWithinBudget(t *testing.T) {
	files := docsLintCleanFiles()
	link := "\n\n[x](#x)\n"
	body := "# " + strings.Repeat("<", docsLintMaxFixtureBytes-len("# ")-len("x")-len(link)) + "x" + link
	require.Len(t, []byte(body), docsLintMaxFixtureBytes)
	files["docs-site/large.md"] = body
	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, result.output)
	require.Contains(t, result.output, "docs-lint: all checks passed")
}

func TestCheckDocsLint_MaxLengthDecodedLinesStayWithinBudget(t *testing.T) {
	files := docsLintCleanFiles()
	files["docs-site/large.md"] = strings.Repeat("a\n", docsLintMaxFixtureBytes/2)
	result := runDocsLintResourceControl(t, files)
	requireDocsLintCompleted(t, result)
	requireDocsLintCPU(t, result)
	requireNoPythonTraceback(t, result.output)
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
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, result.output)
}

func TestCheckDocsLint_MaxLengthDenseFragmentLinksStayWithinBudget(t *testing.T) {
	// Valid-page control on the final scanner and a measured pre-fix regression:
	// the old repeated lexical path work exceeds the 10-second budget, while the
	// cached equivalent completes. Link validity and per-occurrence anchor checks
	// remain enabled.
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
	requireNoPythonTraceback(t, result.output)
	require.NoError(t, result.err, result.output)
}

func TestCheckDocsLint_HasSuffixMatchesPathlib(t *testing.T) {
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	scanner := filepath.Join(root, "scripts", "check-docs-lint.sh")
	if override := os.Getenv("DOCS_LINT_TEST_SCRIPT"); override != "" {
		scanner = override
	}
	payload := `import ast
import itertools
import json
import os
import sys
from pathlib import Path

source = open(sys.argv[1], encoding="utf-8").read()
embedded = source.split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
tree = ast.parse(embedded)
fn = next(n for n in tree.body
          if isinstance(n, ast.FunctionDef) and n.name == "_has_suffix")
ns = {"os": os, "Path": Path}
exec(compile(ast.Module(body=[fn], type_ignores=[]), sys.argv[1], "exec"), ns)
has_suffix = ns["_has_suffix"]

cases = ["..md", "...md", "....x", ".hidden", "x.", "docs-site/..md"]
cases += ["".join(p) for n in range(1, 7)
          for p in itertools.product(".ax/", repeat=n)]
bad = []
for path in cases:
    want = bool(Path(path).suffix)
    got = has_suffix(path)
    if got != want:
        bad.append({"path": path, "want": want, "got": got})
print(json.dumps(bad[:10]))
sys.exit(1 if bad else 0)
`
	tree := t.TempDir()
	cmd := exec.Command(docsLintPythonExecutable(t, tree), "-c", payload, scanner) //nolint:gosec // fixed test payload
	cmd.Dir = tree
	cmd.Env = docsLintRunEnv(t, tree, docsLintRunOptions{})
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "suffix semantics differ from pathlib: %s", out)
	require.Equal(t, "[]", strings.TrimSpace(string(out)))
}
