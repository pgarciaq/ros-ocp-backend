package scripts_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeExecutableFixture(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))  //nolint:gosec // fixture tree
	require.NoError(t, os.WriteFile(path, []byte(body), 0o750)) //nolint:gosec // executable fixture
}

func copyFixtureFile(t *testing.T, source, destination string, mode os.FileMode) {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean(source))
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(destination), 0o750)) //nolint:gosec // fixture tree
	require.NoError(t, os.WriteFile(destination, body, mode))         //nolint:gosec // fixture copy
}

func writeDocsRendererFixture(t *testing.T, files map[string]string) (tree, fakeBin, marker string) {
	t.Helper()
	tree = t.TempDir()
	copyFixtureFile(t, "../Makefile", filepath.Join(tree, "Makefile"), 0o600)
	writeDocsLintFixture(t, tree, files)
	writeExecutableFixture(t, filepath.Join(tree, "scripts", ".env"), "")

	fakeBin = filepath.Join(tree, "test-bin")
	marker = filepath.Join(tree, "render-marker")
	writeExecutableFixture(t, filepath.Join(fakeBin, "mkdocs"), `#!/usr/bin/env bash
printf 'mkdocs %s\n' "$*" >> "$DOCS_RENDER_MARKER"
`)
	writeExecutableFixture(t, filepath.Join(tree, "scripts", "generate-librobne-docs.sh"), `#!/usr/bin/env bash
printf 'generate-librobne-docs.sh %s\n' "$*" >> "$DOCS_RENDER_MARKER"
`)
	return tree, fakeBin, marker
}

func docsRendererEnv(fakeBin, marker string) []string {
	env := os.Environ()
	env = docsLintEnv(env, "PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env = docsLintEnv(env, "DOCS_RENDER_MARKER", marker)
	return env
}

func runDocsRendererCommand(t *testing.T, tree string, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...) //nolint:gosec // fixed fixture command
	cmd.Dir = tree
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDocsBuildStopsBeforeRendererOnOversizePage(t *testing.T) {
	tree, fakeBin, marker := writeDocsRendererFixture(t, map[string]string{
		"docs-site/over.md": strings.Repeat("a", docsLintMaxFixtureBytes) + "b",
	})
	env := docsRendererEnv(fakeBin, marker)

	out, err := runDocsRendererCommand(t, tree, env, "make", "--no-print-directory", "docs-build")
	require.Error(t, err, out)
	require.Contains(t, out, docsLintSplitGuidance)
	require.NoFileExists(t, marker, "mkdocs/librobne renderer ran before the budget gate:\n%s", out)
}

func TestDocsServeStopsBeforeRendererOnOversizePage(t *testing.T) {
	tree, fakeBin, marker := writeDocsRendererFixture(t, map[string]string{
		"docs-site/over.md": strings.Repeat("a", docsLintMaxFixtureBytes) + "b",
	})
	env := docsRendererEnv(fakeBin, marker)

	out, err := runDocsRendererCommand(t, tree, env, "make", "--no-print-directory", "docs-serve")
	require.Error(t, err, out)
	require.Contains(t, out, docsLintSplitGuidance)
	require.NoFileExists(t, marker, "mkdocs serve ran before the budget gate:\n%s", out)
}

func TestDocsBuildValidPageReachesRenderer(t *testing.T) {
	tree, fakeBin, marker := writeDocsRendererFixture(t, map[string]string{
		"docs-site/boundary.md": strings.Repeat("a", docsLintMaxFixtureBytes),
	})
	env := docsRendererEnv(fakeBin, marker)

	out, err := runDocsRendererCommand(t, tree, env, "make", "--no-print-directory", "docs-build")
	require.NoError(t, err, out)
	rendered, readErr := os.ReadFile(filepath.Clean(marker))
	require.NoError(t, readErr)
	require.Contains(t, string(rendered), "mkdocs build")
	require.Contains(t, string(rendered), "generate-librobne-docs.sh")
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func writeFakePDFTools(t *testing.T, tree string) (env []string, marker string) {
	t.Helper()
	realPython, err := exec.LookPath("python3.12")
	if err != nil {
		realPython, err = exec.LookPath("python3")
		require.NoError(t, err)
	}
	fakeBin := filepath.Join(tree, "test-bin")
	marker = filepath.Join(tree, "pdf-render-marker")
	navPy := filepath.Join(tree, "scripts", "docs_pdf_nav.py")

	writeExecutableFixture(t, filepath.Join(fakeBin, "python3"), fmt.Sprintf(`#!/usr/bin/env bash
if [ "${1:-}" = %s ]; then
  case "${2:-list}" in
    list)  printf 'operations Operations\nfeatures Features\n' ;;
    title) printf 'Features\n' ;;
    pages) printf 'index.md\n' ;;
    nav)   printf '  - index.md\n' ;;
    *)     printf 'unexpected nav command: %%s\n' "${2:-}" >&2; exit 64 ;;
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
exec %s "$@"
`, shellQuote(navPy), shellQuote(realPython)))
	writeExecutableFixture(t, filepath.Join(fakeBin, "mmdc"), `#!/usr/bin/env bash
if [ "${1:-}" != "--version" ]; then
  printf 'mmdc %s\n' "$*" >> "$DOCS_RENDER_MARKER"
fi
exit 0
`)
	writeExecutableFixture(t, filepath.Join(fakeBin, "mkdocs"), `#!/usr/bin/env bash
printf 'mkdocs %s\n' "$*" >> "$DOCS_RENDER_MARKER"
if [ "${DOCS_FAKE_MKDOCS_FAIL:-0}" = "1" ]; then
  exit 1
fi
if [ "${1:-}" = "build" ]; then
  mkdir -p site/pdf
  printf '%%PDF-1.4\nfake\n' > "site/pdf/${PWD##*/}.pdf"
fi
exit 0
`)
	writeExecutableFixture(t, filepath.Join(fakeBin, "pdfinfo"), `#!/usr/bin/env bash
printf 'Pages: 2\n'
`)
	writeExecutableFixture(t, filepath.Join(fakeBin, "pdftotext"), `#!/usr/bin/env bash
printf 'Features\nOperations\n'
`)
	writeExecutableFixture(t, filepath.Join(fakeBin, "pdffonts"), `#!/usr/bin/env bash
exit 0
`)

	env = os.Environ()
	env = docsLintEnv(env, "PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	env = docsLintEnv(env, "DOCS_RENDER_MARKER", marker)
	return env, marker
}

func writeDocsPDFFixture(t *testing.T, files map[string]string) (tree string, env []string, marker string) {
	t.Helper()
	tree = t.TempDir()
	copyFixtureFile(t, "../scripts/docs-pdf.sh", filepath.Join(tree, "scripts", "docs-pdf.sh"), 0o750)
	withSupport := make(map[string]string, len(files)+2)
	for name, body := range files {
		withSupport[name] = body
	}
	withSupport["scripts/docs_pdf_nav.py"] = "# intercepted by the fake python3 dispatcher\n"
	if _, ok := withSupport["macros.py"]; !ok {
		withSupport["macros.py"] = "def define_env(env):\n    pass\n"
	}
	writeDocsLintFixture(t, tree, withSupport)
	env, marker = writeFakePDFTools(t, tree)
	return tree, env, marker
}

func TestDocsPDFFakePythonDispatchesRealChecker(t *testing.T) {
	tree, env, _ := writeDocsPDFFixture(t, map[string]string{
		"docs-site/index.md": "# Operations\n",
	})
	fakePython := filepath.Join(tree, "test-bin", "python3")

	out, err := runDocsRendererCommand(t, tree, env, fakePython, "-c", `print("real-python-sentinel")`)
	require.NoError(t, err, out)
	require.Equal(t, "real-python-sentinel", strings.TrimSpace(out))

	out, err = runDocsRendererCommand(t, tree, env, fakePython, "-c", "import mkdocs")
	require.NoError(t, err, out)

	out, err = runDocsRendererCommand(t, tree, env, fakePython, filepath.Join(tree, "scripts", "docs_pdf_nav.py"), "list")
	require.NoError(t, err, out)
	require.Equal(t, "operations Operations\nfeatures Features", strings.TrimSpace(out))
}

func TestDocsPDFSkipGenerateStillChecksPageBudget(t *testing.T) {
	tree, env, marker := writeDocsPDFFixture(t, map[string]string{
		"docs-site/over.md": strings.Repeat("a", docsLintMaxFixtureBytes) + "b",
	})
	env = docsLintEnv(env, "SKIP_GENERATE", "1")

	out, err := runDocsRendererCommand(t, tree, env, "./scripts/docs-pdf.sh", "features")
	require.Error(t, err, out)
	require.Contains(t, out, docsLintSplitGuidance)
	require.NoFileExists(t, marker, "a PDF renderer ran before the budget gate:\n%s", out)
	require.NoDirExists(t, filepath.Join(tree, ".docs-pdf-work"), "the PDF work tree was created before the budget gate")
}

func TestDocsPDFChecksGeneratedPagesBeforeRenderer(t *testing.T) {
	tree, env, marker := writeDocsPDFFixture(t, map[string]string{
		"docs-site/index.md": "# Operations\n",
	})
	generateLog := filepath.Join(tree, "generate-called")
	writeExecutableFixture(t, filepath.Join(tree, "scripts", "generate-docs.sh"), `#!/usr/bin/env bash
printf 'called\n' >> "$DOCS_GENERATE_LOG"
truncate -s 1048577 docs-site/generated.md
`)
	env = docsLintEnv(env, "DOCS_GENERATE_LOG", generateLog)
	env = docsLintEnv(env, "SKIP_GENERATE", "0")

	out, err := runDocsRendererCommand(t, tree, env, "./scripts/docs-pdf.sh", "features")
	require.Error(t, err, out)
	require.FileExists(t, generateLog)
	require.Contains(t, out, docsLintSplitGuidance)
	require.NoFileExists(t, marker, "a PDF renderer ran before the post-generation budget gate:\n%s", out)
}

func TestDocsPDFAllChecksPageBudgetOnce(t *testing.T) {
	tree, env, marker := writeDocsPDFFixture(t, map[string]string{
		"docs-site/index.md": "# Operations\n",
	})
	budgetLog := filepath.Join(tree, "page-budget-calls")
	writeExecutableFixture(t, filepath.Join(tree, "scripts", "check-docs-lint.sh"), `#!/usr/bin/env bash
printf 'called\n' >> "$DOCS_PAGE_BUDGET_LOG"
exit 0
`)
	env = docsLintEnv(env, "DOCS_PAGE_BUDGET_LOG", budgetLog)
	env = docsLintEnv(env, "DOCS_FAKE_MKDOCS_FAIL", "1")
	env = docsLintEnv(env, "SKIP_GENERATE", "1")

	out, err := runDocsRendererCommand(t, tree, env, "./scripts/docs-pdf.sh", "all")
	require.Error(t, err, out)
	rendered, readErr := os.ReadFile(filepath.Clean(marker))
	require.NoError(t, readErr, out)
	require.Contains(t, string(rendered), "mkdocs build", "the explicit fake-renderer failure was not reached:\n%s", out)
	calls, readErr := os.ReadFile(filepath.Clean(budgetLog))
	require.NoError(t, readErr, out)
	require.Len(t, strings.Split(strings.TrimSpace(string(calls)), "\n"), 1,
		"docs-pdf.sh all must check once, not once per section:\n%s", out)
}

func TestDocsPDFValidPageReachesRenderer(t *testing.T) {
	body := "# Operations\n" + strings.Repeat("a", docsLintMaxFixtureBytes-len("# Operations\n"))
	require.Len(t, []byte(body), docsLintMaxFixtureBytes)
	tree, env, marker := writeDocsPDFFixture(t, map[string]string{
		"docs-site/index.md": body,
	})
	env = docsLintEnv(env, "SKIP_GENERATE", "1")

	out, err := runDocsRendererCommand(t, tree, env, "./scripts/docs-pdf.sh", "operations")
	require.NoError(t, err, out)
	rendered, readErr := os.ReadFile(filepath.Clean(marker))
	require.NoError(t, readErr, out)
	require.Contains(t, string(rendered), "mkdocs build")
	require.FileExists(t, filepath.Join(tree, "dist", "pdf", "operations.pdf"))
}

func requireOrderedText(t *testing.T, path string, parts ...string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	position := -1
	for _, part := range parts {
		next := strings.Index(string(body), part)
		require.Greater(t, next, position, "%s: %q must follow the preceding gate\n%s", path, part, body)
		position = next
	}
}

func TestDocsRendererWorkflowsGatePageBudget(t *testing.T) {
	for _, path := range []string{
		"../.github/workflows/docs.yml",
		"../.github/workflows/docs-pdf.yml",
	} {
		paths := workflowTriggerPaths(t, path, "push")
		require.Contains(t, paths.positive, "scripts/check-docs-lint.sh")
	}

	requireOrderedText(t, "../.github/workflows/docs.yml",
		"run: ./scripts/check-generated-docs.sh",
		"run: make docs-page-budget",
		"run: mkdocs build")
	requireOrderedText(t, "../.github/workflows/docs-pdf.yml",
		"run: ./scripts/generate-docs.sh",
		"run: make docs-page-budget",
		"run: SKIP_GENERATE=1 ./scripts/docs-pdf.sh")

	makefile, err := os.ReadFile("../Makefile")
	require.NoError(t, err)
	require.Contains(t, string(makefile), "docs-build: docs-page-budget")
	require.Contains(t, string(makefile), "docs-serve: docs-page-budget")
}
