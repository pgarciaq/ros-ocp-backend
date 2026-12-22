package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRobneCLIDocEnvelopeVersionMatchesCode is the #1058 envelope-version guard.
// The CLI page states the stdout envelope rule in prose, and the rule grew a
// producer when hcp_advisories shipped (#721): the constant moved to 13 while
// the page still stopped at 12. A reader pinning the documented maximum would
// reject a valid envelope.
func TestRobneCLIDocEnvelopeVersionMatchesCode(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs-site", "features", "robne-cli.md")) //nolint:gosec // G304: fixed docs tree
	if err != nil {
		t.Fatalf("read robne-cli.md: %v", err)
	}
	doc := string(raw)

	// The page must name the advisory producer at its current constant.
	want := fmt.Sprintf("%d when `hcp_advisories` are emitted", recommendJSONVersionWithHCPAdvisories)
	if !strings.Contains(doc, want) {
		t.Fatalf("docs-site/features/robne-cli.md must state the current envelope rule %q; "+
			"recommendJSONVersionWithHCPAdvisories is %d and the page's prose went stale once already",
			want, recommendJSONVersionWithHCPAdvisories)
	}
	// The business-hours and hcp bumps are part of the same sentence; keep them
	// anchored so a rewrite cannot silently drop a rung. #1177 added the 11
	// node/gpu/vm rung, which the summaries had skipped.
	for _, anchor := range []string{
		fmt.Sprintf("%d when business hours is on", recommendJSONVersionWithBusinessHours),
		fmt.Sprintf("%d when node, gpu, or vm is also on", recommendJSONVersionWithBusinessHoursPlugins),
		fmt.Sprintf("%d when hcp is on", recommendJSONVersionWithHCPCapacity),
	} {
		if !strings.Contains(doc, anchor) {
			t.Fatalf("docs-site/features/robne-cli.md must state the envelope rule %q", anchor)
		}
	}
}
