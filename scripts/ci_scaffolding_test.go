package scripts_test

// #1082: two CI facts were hand-kept copies of something the tree owns, and
// each drifted silently because nothing compared them to the thing they
// describe. These tests are that comparison.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const adrReminderWorkflow = "../.github/workflows/adr-reminder.yml"

type workflowFile struct {
	Jobs map[string]struct {
		Steps []struct {
			Name string `yaml:"name"`
			Run  string `yaml:"run"`
			With struct {
				Filters string `yaml:"filters"`
			} `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func parseWorkflow(t *testing.T, path string) workflowFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	var wf workflowFile
	require.NoError(t, yaml.Unmarshal(raw, &wf), "parse %s", path)
	return wf
}

// filterPatternsExist fails for a paths-filter entry the repository does not
// have. `internal/db/migrations/**` matched nothing for as long as it lived in
// the ADR reminder, so a migrations-only PR never got the ADR-review comment —
// the filter looked healthy and could never fire.
func TestADRReminderFilterPathsExist(t *testing.T) {
	wf := parseWorkflow(t, adrReminderWorkflow)

	var filters string
	for _, job := range wf.Jobs {
		for _, step := range job.Steps {
			if step.With.Filters != "" {
				filters = step.With.Filters
			}
		}
	}
	require.NotEmpty(t, filters, "the ADR reminder must filter changes")

	var parsed struct {
		Architectural []string `yaml:"architectural"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(filters), &parsed))
	require.NotEmpty(t, parsed.Architectural)

	for _, pattern := range parsed.Architectural {
		path := filepath.Join("..", strings.TrimSuffix(pattern, "/**"))
		if strings.ContainsAny(path, "*?[") {
			matches, err := filepath.Glob(path)
			require.NoError(t, err, "pattern %q", pattern)
			assert.NotEmpty(t, matches,
				"the ADR reminder watches %q, which matches nothing — the filter can never fire", pattern)
			continue
		}
		_, err := os.Stat(path)
		assert.NoError(t, err,
			"the ADR reminder watches %q, which does not exist — the filter can never fire", pattern)
	}
}

// A migrations-only change must reach the ADR reminder: the filter has to match
// the directory the repository actually keeps migrations in.
func TestADRReminderMatchesMigrations(t *testing.T) {
	wf := parseWorkflow(t, adrReminderWorkflow)
	var filters string
	for _, job := range wf.Jobs {
		for _, step := range job.Steps {
			filters += step.With.Filters
		}
	}
	var parsed struct {
		Architectural []string `yaml:"architectural"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(filters), &parsed))

	matches := func(pattern, changed string) bool {
		prefix := strings.TrimSuffix(pattern, "**")
		return strings.HasPrefix(changed, prefix)
	}
	found := false
	for _, pattern := range parsed.Architectural {
		if matches(pattern, "migrations/20261201000000_add_column.up.sql") {
			found = true
		}
	}
	assert.True(t, found, "a migrations-only PR must be classified architectural: %v", parsed.Architectural)
}

// The docs-lint header and its workflow must agree about which mode CI runs.
// The header claimed soft mode was the CI default while the workflow runs the
// script with no --soft, so a contributor was told a finding was non-blocking
// and CI blocked the PR.
func TestDocsLintHeaderMatchesWorkflow(t *testing.T) {
	wf := parseWorkflow(t, "../.github/workflows/docs-lint.yml")
	var runs []string
	for _, job := range wf.Jobs {
		for _, step := range job.Steps {
			if strings.Contains(step.Run, "check-docs-lint.sh") {
				runs = append(runs, step.Run)
			}
		}
	}
	require.Len(t, runs, 1, "the docs-lint workflow must invoke check-docs-lint.sh once")
	require.NotContains(t, runs[0], "--soft")
	require.NotContains(t, runs[0], "DOCS_LINT_SOFT")

	header, err := os.ReadFile(filepath.Clean("../scripts/check-docs-lint.sh"))
	require.NoError(t, err)
	doc := string(header)
	if idx := strings.Index(doc, "\nset -euo pipefail"); idx >= 0 {
		doc = doc[:idx]
	}
	assert.NotContains(t, doc, "Soft mode (CI default)",
		"the header claims soft is the CI default while the workflow runs the hard mode (#1082)")
	assert.Contains(t, doc, "Hard mode (CI",
		"the header must name the mode CI actually runs (#1082)")
}
