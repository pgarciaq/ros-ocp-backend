package scripts_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// docsPDFWorkflow is the books workflow. Its mmdc-log upload carries the only
// evidence of a Mermaid screenshot deadlock (#960), so that step's inputs are a
// contract rather than a preference.
const docsPDFWorkflow = "../.github/workflows/docs-pdf.yml"

// TestUploadMermaidLogsIncludesHiddenFiles pins include-hidden-files: true on
// the mmdc-log upload (#980).
//
// The retry logs live under .docs-pdf-work — a dot-prefixed directory — and
// upload-artifact drops every hidden path unless asked not to. Without the
// input the step still runs (the hashFiles gate matches the `recovered` marker)
// and still reports success, while uploading nothing. That is not hypothetical:
// it did exactly that on three real hangs before the flag was added, and the
// attempt-1 logs of all three were lost with the runners.
//
// Nothing else would catch the regression: the loss happens inside the action,
// after the step's own inputs have been accepted.
func TestUploadMermaidLogsIncludesHiddenFiles(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(docsPDFWorkflow))
	require.NoError(t, err, "read %s", docsPDFWorkflow)

	step := artifactStep(t, string(raw), "mmdc-logs-")

	assert.Contains(t, step, "include-hidden-files: true",
		"the mmdc-log upload must opt into hidden files (#980): its path root is the "+
			"dot-prefixed .docs-pdf-work, so the default drops every log while the step "+
			"reports success")
	assert.Contains(t, step, "path: .docs-pdf-work/*/mmdc-logs",
		"the upload path moved; confirm it still resolves to the per-attempt retry logs")
}

// artifactStep returns the YAML block of the step that uploads the artifact
// named namePrefix — from its "- name:" line up to the next step at the same
// indent.
func artifactStep(t *testing.T, workflow, namePrefix string) string {
	t.Helper()

	const stepIndent = "      - " // jobs.<id>.steps entries in this workflow
	lines := strings.Split(workflow, "\n")

	for i, line := range lines {
		if !strings.Contains(line, "name: "+namePrefix) {
			continue
		}
		start := i
		for start > 0 && !strings.HasPrefix(lines[start], stepIndent) {
			start--
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(lines[j], stepIndent) {
				end = j
				break
			}
		}
		return strings.Join(lines[start:end], "\n")
	}

	t.Fatalf("no step in %s declares an artifact named %q", docsPDFWorkflow, namePrefix)
	return ""
}
