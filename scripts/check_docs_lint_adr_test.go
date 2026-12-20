package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// #1141: ADR References links are the only pointer back to the code a decision
// governs. The librobne extraction moved the engine and 157 references rotted
// with no gate to notice, so check-docs-lint.sh now resolves every in-scope ADR
// file target from docs/adr/ and from the repo root and fails on either miss.
//
// These tests copy the script into a fixture tree (the bash wrapper cds to the
// script's own repo root, so the copy makes ROOT_DIR the fixture). The fixture
// has no docs-site/, so the Class A stamp check also reports findings — the
// assertions target the ADR count line specifically, not the exit code, so a
// failure here names the ADR gate rather than an unrelated missing stamp.

func runDocsLintResult(t *testing.T, files map[string]string) (string, error) {
	t.Helper()
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "check-docs-lint.sh")

	tree := t.TempDir()
	treeScript := filepath.Join(tree, "scripts", "check-docs-lint.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(treeScript), 0o750)) //nolint:gosec // G301: fixture tree
	content, err := os.ReadFile(script)                              //nolint:gosec // G304: the repo's own gate script
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(treeScript, content, 0o750)) //nolint:gosec // G301,G302: the copy must stay executable

	for name, body := range files {
		path := filepath.Join(tree, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))  //nolint:gosec // G301: fixture tree
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600)) //nolint:gosec // G306: test fixture
	}

	cmd := exec.Command(treeScript) //nolint:gosec // G204: test harness runs the repo's own lint gate on a fixture copy
	cmd.Dir = tree
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runDocsLint(t *testing.T, files map[string]string) string {
	t.Helper()
	out, _ := runDocsLintResult(t, files) // ADR tests assert findings, not the exit code
	return out
}

func adrFindingCount(t *testing.T, out string) string {
	t.Helper()
	m := regexp.MustCompile(`dead ADR file references:\s+(\d+)`).FindStringSubmatch(out)
	require.NotNil(t, m, "the lint output must report the ADR reference count; got:\n%s", out)
	return m[1]
}

// TestCheckDocsLint_ADRDeadReferenceFails pins the RED direction: a target that
// exists neither relative to docs/adr/ nor to the repo root is a finding. Both
// spellings an ADR uses are covered; the finding names the source file and the
// unresolved target so a reader can repoint it.
func TestCheckDocsLint_ADRDeadReferenceFails(t *testing.T) {
	out := runDocsLint(t, map[string]string{
		"docs/adr/0001-mutation.md": "" +
			"# mutation\n\n" +
			"- [gone](../../internal/engine/gone.go)\n" +
			"- [gone-root](internal/engine/also_gone.go)\n",
	})

	require.Equal(t, "2", adrFindingCount(t, out), "both dead spellings must count; got:\n%s", out)
	require.Contains(t, out, "docs/adr/0001-mutation.md: ../../internal/engine/gone.go")
	require.Contains(t, out, "docs/adr/0001-mutation.md: internal/engine/also_gone.go")
}

// TestCheckDocsLint_ADRResolvesBothConventions pins the GREEN direction and the
// fenced-code exemption: `../../` (from docs/adr/) and root-relative targets
// that exist are accepted, and a dead lookalike inside a fenced snippet is
// quoted code, not a link — the non-goal from #1141.
func TestCheckDocsLint_ADRResolvesBothConventions(t *testing.T) {
	out := runDocsLint(t, map[string]string{
		"internal/engine/live.go": "package engine\n",
		"docs/adr/0001-ok.md": "" +
			"# ok\n\n" +
			"- [live](../../internal/engine/live.go)\n" +
			"- [live-root](internal/engine/live.go)\n\n" +
			"```\n- [snippet](../../internal/engine/in_fence.go)\n```\n",
	})

	require.Equal(t, "0", adrFindingCount(t, out), "live targets and fenced snippets must not count; got:\n%s", out)
}
