package scripts_test

// #1082: two CI facts were hand-kept copies of something the tree owns, and
// each drifted silently because nothing compared them to the thing they
// describe. These tests are that comparison.

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	adrReminderWorkflow = "../.github/workflows/adr-reminder.yml"
	docsDriftWorkflow   = "../.github/workflows/docs-drift.yml"
)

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

// #1182: check-docs-drift.sh reads migrations/ to reject a Draft/Planned
// reservation whose number a migration has taken, but a migration-only change
// could not start the workflow. Both the PR gate and the post-push/direct-push
// gate must include the directory the check reads.
func TestDocsDriftTriggersOnMigrationsOnly(t *testing.T) {
	for _, event := range []string{"pull_request", "push"} {
		t.Run(event, func(t *testing.T) {
			paths := workflowTriggerPaths(t, docsDriftWorkflow, event)
			assert.Contains(t, paths.positive, "migrations/**",
				"a migration-only %s must run the docs drift check", event)
		})
	}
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

// #1138: the image workflows decided "did this commit change the image?" from
// hand-kept lists that disagreed with each other and with what the build
// actually consumes, so an `internal/api/*_test.go`-only push built and pushed a
// fresh multi-arch (amd64+arm64 via QEMU) image — 14m08s for a commit that
// provably cannot alter the binary.
//
// The list is now derived from the thing that defines it: `.dockerignore`
// decides the build context and `go build rosocp.go` is the only compile step.
// These tests are that derivation, so a new build input cannot be added without
// a trigger, and an exclusion cannot quietly become a lie.

const (
	publishWorkflow = "../.github/workflows/publish-quay.yml"
	smokeWorkflow   = "../.github/workflows/image-smoke.yml"
	dockerIgnore    = "../.dockerignore"
)

type workflowPaths struct {
	// ordered holds the `paths` entries exactly as written, negations included.
	ordered  []string
	positive []string
	negative []string
}

// workflowTriggerPaths returns the `paths` filter for one event of one workflow.
func workflowTriggerPaths(t *testing.T, path, event string) workflowPaths {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &doc), "parse %s", path)

	on, ok := doc["on"].(map[string]any)
	require.True(t, ok, "%s must declare triggers under `on`", path)
	trigger, ok := on[event].(map[string]any)
	require.True(t, ok, "%s must declare an `%s` trigger", path, event)
	require.NotContains(t, trigger, "paths-ignore",
		"%s: `paths` and `paths-ignore` cannot be combined on one event, and an ignore list "+
			"cannot express \"this path cannot change the image\" (#1138)", path)

	entries, ok := trigger["paths"].([]any)
	require.True(t, ok, "%s must filter `%s` by `paths`", path, event)

	var got workflowPaths
	for _, entry := range entries {
		pattern, ok := entry.(string)
		require.True(t, ok, "%s: non-string paths entry %v", path, entry)
		got.ordered = append(got.ordered, pattern)
		if strings.HasPrefix(pattern, "!") {
			got.negative = append(got.negative, strings.TrimPrefix(pattern, "!"))
			continue
		}
		got.positive = append(got.positive, pattern)
	}
	require.NotEmpty(t, got.positive, "%s: an empty paths list would never trigger", path)
	return got
}

// dockerBuildInputs returns the top-level paths the image build consumes,
// derived from `.dockerignore`'s allowlist. That file starts from "ignore
// everything" and re-allows each input, so its `!/...` lines ARE the answer —
// plus the two files the build reads to decide the context at all.
func dockerBuildInputs(t *testing.T) (dirs, files []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(dockerIgnore))
	require.NoError(t, err)
	require.Contains(t, string(raw), "\n*\n",
		"%s must still start from \"ignore everything\"; this derivation assumes the allowlist "+
			"is the complete input set (#1138)", dockerIgnore)

	entries, err := os.ReadDir("..")
	require.NoError(t, err)
	top := make(map[string]fs.DirEntry, len(entries))
	for _, entry := range entries {
		top[entry.Name()] = entry
	}

	files = []string{"Dockerfile", ".dockerignore"}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "!/") {
			continue
		}
		entry := strings.TrimPrefix(line, "!/")
		require.NotContains(t, entry, "*",
			"wildcards in the %s allowlist are not derivable, got %q", dockerIgnore, entry)
		found, ok := top[entry]
		require.True(t, ok, "%s allows %q, which is not a top-level path in the repository",
			dockerIgnore, entry)
		if found.IsDir() {
			dirs = append(dirs, entry)
		} else {
			files = append(files, entry)
		}
	}
	require.NotEmpty(t, dirs, "%s must allow at least one directory", dockerIgnore)
	return dirs, files
}

// A build input with no trigger ships a stale image: the change lands, no
// workflow runs, and every cluster keeps pulling the previous binary. That is
// the failure direction that matters, so the test asserts coverage rather than
// equality with a copy of the list.
func TestImageWorkflowsWatchEveryDockerBuildInput(t *testing.T) {
	dirs, files := dockerBuildInputs(t)

	for _, target := range []struct {
		name     string
		workflow string
		events   []string
	}{
		{"publish", publishWorkflow, []string{"push"}},
		{"smoke", smokeWorkflow, []string{"push", "pull_request"}},
	} {
		for _, event := range target.events {
			paths := workflowTriggerPaths(t, target.workflow, event)
			watched := make(map[string]struct{}, len(paths.positive))
			for _, pattern := range paths.positive {
				watched[pattern] = struct{}{}
			}
			for _, dir := range dirs {
				_, ok := watched[dir+"/**"]
				assert.True(t, ok,
					"%s does not trigger on `%s/**` for %s, but the image build consumes `%s` (%s) — "+
						"a change there would ship a stale image (#1138)",
					target.workflow, dir, event, dir, dockerIgnore)
			}
			for _, file := range files {
				_, ok := watched[file]
				assert.True(t, ok,
					"%s does not trigger on `%s` for %s, but that file decides the image content (#1138)",
					target.workflow, file, event)
			}
		}
	}
}

// The other direction: a trigger on a path that cannot change the image buys a
// multi-arch QEMU build for nothing. The exclusions must be the same everywhere,
// must come after every positive (GitHub applies them in order), and must be
// exactly the set the language guarantees is safe.
func TestImageWorkflowsExcludePathsThatCannotChangeTheImage(t *testing.T) {
	want := []string{"**/*_test.go", "internal/testutil/**", "**/testdata/**"}

	for _, target := range []struct{ workflow, event string }{
		{publishWorkflow, "push"},
		{smokeWorkflow, "push"},
		{smokeWorkflow, "pull_request"},
	} {
		paths := workflowTriggerPaths(t, target.workflow, target.event)
		assert.ElementsMatch(t, want, paths.negative,
			"%s (%s) exclusions drifted; the safe set is %v — `_test.go` is never compiled, "+
				"`testdata/` is read by tests only, and `internal/testutil` has no production "+
				"importer (see TestInternalTestutilHasNoProductionImporter) (#1138)",
			target.workflow, target.event, want)

		lastPositive := -1
		for i, pattern := range paths.ordered {
			if !strings.HasPrefix(pattern, "!") {
				lastPositive = i
			}
		}
		firstNegative := slices.IndexFunc(paths.ordered, func(p string) bool {
			return strings.HasPrefix(p, "!")
		})
		if firstNegative >= 0 {
			assert.Greater(t, firstNegative, lastPositive,
				"%s (%s): a negation appears before a positive pattern, so GitHub applies it in the "+
					"wrong order and the allow can never win (#1138)", target.workflow, target.event)
		}
	}
}

// Both workflows answer the same question ("does this commit change the image?")
// and must not answer it differently. Each names itself, which is the only
// legitimate difference; anything else means one was fixed and the other was not.
func TestImageWorkflowsAgreeOnWhatChangesTheImage(t *testing.T) {
	normalize := func(positive []string, self string) []string {
		out := make([]string, 0, len(positive))
		for _, pattern := range positive {
			if pattern == ".github/workflows/"+self {
				continue
			}
			out = append(out, pattern)
		}
		return out
	}

	publishPush := workflowTriggerPaths(t, publishWorkflow, "push")
	smokePush := workflowTriggerPaths(t, smokeWorkflow, "push")
	smokePR := workflowTriggerPaths(t, smokeWorkflow, "pull_request")

	assert.ElementsMatch(t, normalize(publishPush.positive, "publish-quay.yml"),
		normalize(smokePush.positive, "image-smoke.yml"),
		"the publish and smoke workflows trigger on different paths (#1138)")
	assert.ElementsMatch(t, smokePush.ordered, smokePR.ordered,
		"the smoke workflow triggers on different paths for push and pull_request (#1138)")
}

type workflowDispatchInput struct {
	Description string `yaml:"description"`
	Required    bool   `yaml:"required"`
	Default     any    `yaml:"default"`
	Type        string `yaml:"type"`
}

// workflowDispatchInputs returns the manually dispatchable inputs of a
// workflow. Both image workflows must expose the same build-set interface:
// a smoke run that cannot select plugin_tags while publish can would test a
// different artifact from the one it is meant to protect.
func workflowDispatchInputs(t *testing.T, path string) map[string]workflowDispatchInput {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(raw, &doc), "parse %s", path)

	on, ok := doc["on"].(map[string]any)
	require.True(t, ok, "%s must declare triggers under `on`", path)
	dispatch, ok := on["workflow_dispatch"].(map[string]any)
	require.True(t, ok, "%s must declare a workflow_dispatch trigger", path)
	inputs, ok := dispatch["inputs"].(map[string]any)
	require.True(t, ok, "%s must declare workflow_dispatch inputs", path)

	out := make(map[string]workflowDispatchInput, len(inputs))
	for name, rawInput := range inputs {
		body, err := yaml.Marshal(rawInput)
		require.NoError(t, err)
		var input workflowDispatchInput
		require.NoError(t, yaml.Unmarshal(body, &input), "%s input %s", path, name)
		out[name] = input
	}
	return out
}

func TestImageWorkflowsDispatchInputParity(t *testing.T) {
	publish := workflowDispatchInputs(t, publishWorkflow)
	smoke := workflowDispatchInputs(t, smokeWorkflow)
	assert.Equal(t, publish, smoke,
		"publish-quay and image-smoke must accept the same dispatch inputs (#1239)")
	require.Contains(t, smoke, "plugin_tags")
	assert.Equal(t, "", smoke["plugin_tags"].Default,
		"the default must preserve today's full-catalog image")
	assert.Equal(t, "string", smoke["plugin_tags"].Type)
	assert.False(t, smoke["plugin_tags"].Required)
}

// `!internal/testutil/**` is only safe while nothing the binary compiles imports
// it. If a production file ever does, the exclusion becomes a stale-image bug, so
// the exclusion's own precondition is asserted instead of assumed.
func TestInternalTestutilHasNoProductionImporter(t *testing.T) {
	const needle = "ros-ocp-backend/internal/testutil"

	// Rooted at the repository so the walk cannot reach outside it.
	root := os.DirFS("..")
	var offenders []string
	err := fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch path {
			case "vendor", ".git", "internal/testutil":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, readErr := fs.ReadFile(root, path)
		if readErr != nil {
			return readErr
		}
		if strings.Contains(string(body), needle) {
			offenders = append(offenders, path)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, offenders,
		"these non-test files import %s, so `!internal/testutil/**` no longer means "+
			"\"cannot change the image\": %v (#1138)", needle, offenders)
}

// A pattern that matches nothing is the same defect as a missing pattern, only
// quieter: the trigger looks healthy and can never fire. The ADR reminder
// watched `internal/db/migrations/**` for months while migrations lived
// elsewhere (#1082), so every positive here must resolve against the tree.
func TestImageWorkflowPathsMatchSomething(t *testing.T) {
	root := os.DirFS("..")

	for _, target := range []struct{ workflow, event string }{
		{publishWorkflow, "push"},
		{smokeWorkflow, "push"},
		{smokeWorkflow, "pull_request"},
	} {
		paths := workflowTriggerPaths(t, target.workflow, target.event)
		for _, pattern := range paths.positive {
			probe, isTree := strings.CutSuffix(pattern, "/**")
			info, err := fs.Stat(root, probe)
			require.NoError(t, err,
				"%s (%s) watches %q, which does not exist — the pattern can never fire (#1138)",
				target.workflow, target.event, pattern)
			if isTree {
				assert.True(t, info.IsDir(),
					"%s (%s) watches %q as a directory tree, but %q is a file (#1138)",
					target.workflow, target.event, pattern, probe)
				continue
			}
			assert.False(t, info.IsDir(),
				"%s (%s) watches the file %q, but it is a directory (#1138)",
				target.workflow, target.event, pattern)
		}
	}
}
