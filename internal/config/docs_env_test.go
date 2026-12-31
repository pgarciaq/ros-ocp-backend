package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// runtimeEnvNames are environment variables a manifest may set that the config
// layer deliberately does not read: they are consumed by the Go runtime or the
// container image, not by viper.
var runtimeEnvNames = map[string]bool{
	"GOMEMLIMIT":  true,
	"GODEBUG":     true,
	"GOTRACEBACK": true,
}

// docsEnvToken matches a published env name this package owns. INGRESS_* and
// other services' variables are excluded on purpose: koku reads those, so a
// guard here would be checking someone else's contract.
var docsEnvToken = regexp.MustCompile(`\b(?:ROS|DISABLE|DB)_[A-Z0-9_]+\b`)

// manifestEnvName matches a Kubernetes env entry (`- name: VAR`) in a fenced
// YAML block.
var manifestEnvName = regexp.MustCompile(`(?m)^\s*-\s*name:\s*([A-Z][A-Z0-9_]*)\s*$`)

// TestDocsQuickstartEnvNamesAreBound is the #1050 guard: the quickstart's `.env`
// block and troubleshooting table may only publish env names the config layer
// reads. It shipped DISABLE_NAMESPACE_RECOMMENDATION, removed as dead code, so
// following the troubleshooting answer waited on a control that did nothing.
func TestDocsQuickstartEnvNamesAreBound(t *testing.T) {
	bound := boundEnvNamesForDocs(t)
	raw := readDocsFile(t, "quickstart.md")
	// Floor: the page's `.env` block, the plugin allowlist note and the
	// troubleshooting row carry at least this many ROS_/DB_ names. A page
	// whose sections moved must fail here, not pass with one stray token.
	// #65 phase 2: the poller skip notes (two ROS_ENABLED_PLUGINS tokens)
	// went with the recommendation-poller deployment; the floor follows.
	checkEnvTokens(t, "docs-site/quickstart.md", string(raw), bound, 4)
}

// TestDocsPerfscaleManifestEnvNamesAreBound is the #1049 guard: every env name
// in the scale-test runbook's manifests must be bound, because a viper key that
// nothing reads fails silently — the processor dialled localhost:15432 while the
// manifest named postgresql.cost-onprem.svc.
func TestDocsPerfscaleManifestEnvNamesAreBound(t *testing.T) {
	bound := boundEnvNamesForDocs(t)
	path := "scale-test-plan-perfscale.md"
	raw := readDocsFile(t, path)

	matches := manifestEnvName.FindAllStringSubmatchIndex(string(raw), -1)
	if len(matches) < 8 {
		t.Fatalf("found %d env entries in docs-site/operations/%s; the manifest block moved and the guard is not reading it", len(matches), path)
	}
	var violations []string
	seen := map[string]bool{}
	for _, m := range matches {
		name := string(raw[m[2]:m[3]])
		seen[name] = true
		if bound[name] || runtimeEnvNames[name] {
			continue
		}
		line := 1 + strings.Count(string(raw[:m[2]]), "\n")
		violations = append(violations, fmt.Sprintf("docs-site/operations/%s:%d  %s is not bound by internal/config (viper would ignore it)", path, line, name))
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d published env name(s) nothing reads:\n  %s\n\nUse a name from config.BoundEnvNames (the mapstructure keys and BindEnv aliases), or add the binding first.",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("checked %d env entries in the scale-test manifests", len(seen))
}

// TestLegacyNamespaceRecommendationEnvHasNoConsumer pins #1177 C: the legacy
// deployment name is not a supported switch. Making it functional must be a
// deliberate contract change, not an unnoticed Viper default or direct read.
func TestLegacyNamespaceRecommendationEnvHasNoConsumer(t *testing.T) {
	const name = "DISABLE_NAMESPACE_RECOMMENDATION"
	const revisit = "making it functional requires revisiting docs-site/known-issues.md and the phase-18 ClowdApp cleanup tracked in #944/#1118"

	if boundEnvNamesForDocs(t)[name] {
		t.Fatalf("%s is bound by internal/config; %s", name, revisit)
	}
	if directEnvReads(t)[name] {
		t.Fatalf("%s is read directly by production Go; %s", name, revisit)
	}
}

// boundEnvNamesForDocs returns the bound set after initializing viper, which is
// where the BindEnv aliases (DB_HOST and friends) are recorded.
func boundEnvNamesForDocs(t *testing.T) map[string]bool {
	t.Helper()
	ResetForTest()
	_ = GetConfig()
	bound := BoundEnvNames()
	if len(bound) < 100 {
		t.Fatalf("BoundEnvNames() returned %d names; the struct key probe or the alias registry is broken, so this guard would pass vacuously", len(bound))
	}
	return bound
}

func readDocsFile(t *testing.T, rel string) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "docs-site", "operations", rel)
	if rel == "quickstart.md" {
		path = filepath.Join("..", "..", "docs-site", rel)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed docs tree inside the repo
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

// checkEnvTokens fails when a published env name is neither bound nor a
// deliberate placeholder. Tokens carrying a wildcard or a placeholder are
// families, not spellings, and are skipped.
func checkEnvTokens(t *testing.T, where string, body string, bound map[string]bool, minTokens int) {
	t.Helper()
	var violations []string
	checked := 0
	for i, line := range strings.Split(body, "\n") {
		for _, token := range docsEnvToken.FindAllString(line, -1) {
			if strings.ContainsAny(token, "*<{") {
				continue
			}
			checked++
			if bound[token] || runtimeEnvNames[token] {
				continue
			}
			violations = append(violations, fmt.Sprintf("%s:%d  %s is not bound by internal/config (viper would ignore it)", where, i+1, token))
		}
	}
	if checked < minTokens {
		t.Fatalf("%s: found %d env token(s), expected at least %d — the guard is not reading the section it thinks it is", where, checked, minTokens)
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d published env name(s) nothing reads:\n  %s\n\nUse a name from config.BoundEnvNames, or add the binding first.",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("%s: checked %d env name(s) against %d bound names", where, checked, len(bound))
}
