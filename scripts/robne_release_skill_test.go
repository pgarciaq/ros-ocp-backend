package scripts_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// #1143: the release procedure used to live only in a scheduled prompt, which
// nothing could check — it still told the runner to "stop: #877 not implemented
// yet" long after the target existed. The skill that replaces it is checked the
// same way #1140 pins documentation URLs and #1138 pins CI trigger lists: every
// command it names must exist, and the rules the scripts own must not be
// restated in it.

func readSkill(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	path := filepath.Join(root, ".opencode", "skills", "cut-robne-cli-release", "SKILL.md")
	body, err := os.ReadFile(path) //nolint:gosec // G304: the repo's own skill file
	require.NoError(t, err, "the release skill is the procedure; it must exist at %s", path)
	return string(body)
}

func TestCutRobneReleaseSkill_NamesOnlyExistingMakeTargets(t *testing.T) {
	body := readSkill(t)
	root, err := filepath.Abs("..")
	require.NoError(t, err)
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile")) //nolint:gosec // G304: the repo's own Makefile
	require.NoError(t, err)

	targets := regexp.MustCompile("`make ([a-z0-9-]+)").FindAllStringSubmatch(body, -1)
	require.NotEmpty(t, targets, "the skill must name the preflight and verify targets")
	for _, m := range targets {
		target := m[1]
		require.Regexp(t, regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(target)+`:`), string(makefile),
			"the skill names `make %s`, which the Makefile does not define", target)
	}
}

func TestCutRobneReleaseSkill_NamesOnlyExistingScripts(t *testing.T) {
	body := readSkill(t)
	root, err := filepath.Abs("..")
	require.NoError(t, err)

	scripts := regexp.MustCompile(`scripts/([a-z0-9-]+\.sh)`).FindAllStringSubmatch(body, -1)
	require.NotEmpty(t, scripts, "the skill must point at the scripts it drives, not restate them")
	for _, m := range scripts {
		_, statErr := os.Stat(filepath.Join(root, "scripts", m[1]))
		require.NoError(t, statErr, "the skill names scripts/%s, which does not exist", m[1])
	}
}

func TestCutRobneReleaseSkill_DoesNotRestateRulesTheScriptsOwn(t *testing.T) {
	body := readSkill(t)
	for _, rule := range []struct {
		pattern string
		why     string
	}{
		{`YYYYMMDD`, "the version stamp format lives in robne-release-version.sh"},
		{`pgarciaq-rosocp-superpowers-phase`, "the accepted branch shape lives in robne-release-version.sh"},
		{`docs-site/\*\*`, "the docs-only path set lives in robne-release-check.sh"},
	} {
		require.NotContains(t, body, rule.pattern, "the skill must not restate a rule: %s", rule.why)
	}
	require.Contains(t, body, "description:", "the skill needs a description so OpenCode can advertise it")
}
