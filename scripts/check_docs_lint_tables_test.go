package scripts_test

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// #1232: the published-site failures are structural. A table needs a header
// line followed by a delimiter line; rows outside that block, a joined
// header/delimiter, and a row wrapped onto a continuation line all publish as
// literal pipe text or shifted cells. These fixtures isolate those mechanisms
// from the other docs-lint checks.

func docsLintCleanFiles() map[string]string {
	files := make(map[string]string, 9)
	for _, name := range []string{
		"docs-site/configuration.md",
		"docs-site/quickstart.md",
		"docs-site/architecture/configurability.md",
		"docs-site/architecture/recommendation-engines.md",
		"docs-site/architecture/cost-integration.md",
		"docs-site/architecture/plugin-architecture.md",
		"docs-site/architecture/native-migration.md",
		"docs-site/ui-integration-guide.md",
		"docs-site/operations/upgrade-runbook.md",
	} {
		files[name] = "> **Last verified:** 2026-12-20\n"
	}
	return files
}

func tableFindingCount(t *testing.T, out string) string {
	t.Helper()
	match := regexp.MustCompile(`malformed table blocks:\s+(\d+)`).FindStringSubmatch(out)
	if match == nil {
		return "0" // pre-implementation RED state: the gate does not exist yet
	}
	return match[1]
}

func TestCheckDocsLint_TableStructureFailures(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantCount string
		want      []string
	}{
		{
			name: "ADR rows after closing prose (#1165 regression)",
			body: "See the full index for the complete table.\n" +
				"| [0357](https://example.test/0357) | Stable UTC | first |\n" +
				"| [0358](https://example.test/0358) | Liveness | second |\n" +
				"| [0359](https://example.test/0359) | Kafka offsets | third |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:2-4: rows outside a table"},
		},
		{
			name: "header and delimiter joined",
			body: "| Setting | Default | Env var (locks value) ||---------|---------|----------------------|\n" +
				"| `h_p99_threshold_s` | 0.30 | `ROS_HCP_H_P99_THRESHOLD_S` |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:1-2: header and delimiter joined on one line"},
		},
		{
			name: "right-bordered header and left-bordered delimiter joined",
			body: "A | B ||---|---|\n" +
				"| a | b |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:1-2: header and delimiter joined on one line"},
		},
		{
			name: "row split across a line break",
			body: "| Group | Path | Method | Description |\n" +
				"|-------|------|--------|-------------|\n" +
				"| Fleet | `/savings` | GET | first line\n" +
				"  second line with the closing border |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:4: row split across a line break"},
		},
		{
			// This is renderer-valid as two rows, but source-identical in shape
			// to a wrapped final cell. Pin the heuristic's deliberate limit.
			name: "ambiguous optional-border one-cell continuation",
			body: "| A | B |\n" +
				"|---|---|\n" +
				"| a | b\n" +
				"  c |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:4: row split across a line break"},
		},
		{
			name: "comment after table does not hide orphan rows",
			body: "| A | B |\n|---|---|\n| a | b |\n" +
				"<!-- docsgen:begin example -->\n" +
				"| orphan | x |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:5: rows outside a table"},
		},
		{
			name:      "prose-prefixed table is not a block table",
			body:      "prose\n| A | B |\n|---|---|\n| C | D |\n",
			wantCount: "1",
			want:      []string{"docs-site/table.md:2-4: rows outside a table"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/table.md"] = tc.body
			out, err := runDocsLintResult(t, files)
			require.Equal(t, tc.wantCount, tableFindingCount(t, out),
				"wrong finding count for %s; output:\n%s", tc.name, out)
			for _, fragment := range tc.want {
				require.Contains(t, out, fragment)
			}
			require.Error(t, err, "hard docs-lint must reject the malformed table")
		})
	}
}

func TestCheckDocsLint_TableStructureValidInputsPass(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "normal table with code-span and escaped pipes",
			body: "| Name | Value | Notes |\n" +
				"|------|-------|-------|\n" +
				"| `a|b` | x | a \\| b |\n",
		},
		{
			name: "valid delimiter on next line wins over joined-looking header",
			body: "| A || C |\n|---|---|---|\n| a | b | c |\n",
		},
		{
			name: "one-column table",
			body: "| A |\n|---|\n| a |\n",
		},
		{
			name: "left-bordered header",
			body: "| A | B\n|---|---|\n| a | b |\n",
		},
		{
			name: "right-bordered header",
			body: "A | B |\n|---|---|\na | b |\n",
		},
		{
			name: "optional-border short row narrower than the header",
			body: "| A | B | C |\n|---|---|---|\n| a | b\n  c | d |\n",
		},
		{
			name: "non-indented one-cell row is not a continuation",
			body: "| A | B | C |\n|---|---|---|\n| a | b | c\nd |\n",
		},
		{
			name: "blank delimiter cell is renderer-valid",
			body: "| H |\n| |\n| cell |\n",
		},
		{
			name: "three-space-indented table after blank line",
			body: "Text.\n\n   | A | B |\n   |---|---|\n   | a | b |\n",
		},
		{
			name: "malformed examples inside fences are quoted artifacts",
			body: "```markdown\n| orphan | x |\n| H ||---|\n| A | B |\n|---|---|\n| a | b\n  c |\n```\n" +
				"~~~markdown\n| another | orphan |\n| H ||---|\n~~~\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := docsLintCleanFiles()
			files["docs-site/valid.md"] = tc.body
			out, err := runDocsLintResult(t, files)
			require.Equal(t, "0", tableFindingCount(t, out),
				"valid control must stay quiet; output:\n%s", out)
			require.NoError(t, err, "valid control must pass hard docs-lint; output:\n%s", out)
		})
	}
}
