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

// docsSweepToken matches a published config name this service could read.
var docsSweepToken = regexp.MustCompile(`\b(?:ROS|DUAL|KRUIZE)_[A-Z0-9_]{2,}\b`)

// docsStrikeThrough matches a removed setting the page deliberately crosses out.
// A struck name is how removal is documented; the page is not claiming the
// spelling works.
var docsStrikeThrough = regexp.MustCompile(`~~[^~]*~~`)

// docsSweepNotOurVariable is the declared exception list: names on operator
// surfaces that this service does not read, each with the reason. An entry here
// is a statement about ownership, not a blanket amnesty — the name must still be
// published on a page that says who reads it.
var docsSweepNotOurVariable = map[string]string{ //nolint:gosec // G101: env *names* that belong to Koku, not credentials
	"ROS_API_HOST":              "Koku-side callback host (docs-site/configuration.md, architecture/cost-integration.md)",
	"ROS_API_PORT":              "Koku-side callback port, paired with ROS_API_HOST",
	"ROS_OCP_BACKEND_URL":       "Koku-side callback base URL (cost-onprem chart sets it on Koku workers)",
	"ROS_SERVICE_TOKEN":         "Koku-side bearer token for the recalculate-savings call",
	"ROS_SA_TOKEN_PATH":         "Koku-side projected service-account token path (koku/settings.py)",
	"ROS_TAGS_SA_TOKEN_PATH":    "Koku-side token path fallback for tag sync (koku/settings.py)",
	"ROS_EXTRA_PATTERNS":        "Koku pipeline option that forwards operator CSVs (internal/utils comment)",
	"ROS_RECOMMENDATION_ENGINE": "Negative claim: the page states this variable does not exist",
	"ROS_SAMPLE_RETENTION_DAYS": "Removed in migration 000172; live pages describe the removal",
}

// docsSweepSourceEnv matches a literal env name read directly by Go code, e.g.
// os.Getenv("ROS_SECURITY_ENFORCE") — such names never reach the viper struct,
// so BoundEnvNames cannot see them.
var docsSweepSourceEnv = regexp.MustCompile(`(?:Getenv|LookupEnv|EnvString|GetString|GetInt64|GetInt|GetBool|GetFloat64|GetDuration)\(\s*"([A-Z][A-Z0-9_]{2,})"`)

// docsSweepScriptEnv matches a ${ROS_...} reference in a shell script; the
// migration linter's ROS_MIGRATION_LARGE_TABLES is a script knob, not a service
// setting.
var docsSweepScriptEnv = regexp.MustCompile(`\$\{((?:ROS|DUAL|KRUIZE)_[A-Z0-9_]+)`)

// docsSweepRoots are the operator-facing surfaces (#1057). Design and record
// documents are excluded on purpose: requirements.md and test-plan.md propose
// settings that were never implemented, historical/ and planned-features/
// describe other releases, and docs/adr + docs/audit record decisions. Failing
// them would mean either implementing every proposal or falsifying the record.
var docsSweepRoots = []string{
	"docs-site/*.md",
	"docs-site/operations/*.md",
	"docs-site/features/*.md",
	"docs-site/plugin-reference/*.md",
	"docs-site/testing/*.md",
	"docs-site/api-reference/*.md",
	"docs/operations/*.md",
	"docs/features/*.md",
}

// docsSweepSingles are live reference pages that sit under an otherwise-record
// tree (architecture/ holds both the knob reference and the design documents).
var docsSweepSingles = []string{
	"docs-site/architecture/configurability.md",
}

// docsSweepExcluded are pages matched by a root glob that are records rather
// than instructions, with the reason they are exempt.
var docsSweepExcluded = map[string]string{
	"docs-site/changelog.md":                      "generated release record: names settings as they were in that release",
	"docs/features/machineset-recommendations.md": "Tier 2 design spec: names settings for an unshipped feature",
}

// TestDocsEnvSweepIsBound is the #1057 guard. It is the wide version of the
// #1049/#1050 checks: every ROS_/DUAL_/KRUIZE_ spelling on an operator-facing
// page must be a name the config layer honors (struct key, BindEnv alias,
// defaulted key under AutomaticEnv, a direct os.Getenv read, or a script knob),
// unless the page says who owns it. Dead knobs are how an operator tunes a value
// and sees no effect.
func TestDocsEnvSweepIsBound(t *testing.T) {
	bound := boundEnvNamesForDocs(t)
	for name := range directEnvReads(t) {
		bound[name] = true
	}

	files := docsSweepFiles(t)
	var violations []string
	checked := 0
	for _, path := range files {
		raw, err := os.ReadFile(filepath.Join("..", "..", path)) //nolint:gosec // G304: fixed docs tree inside the repo
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			line = docsStrikeThrough.ReplaceAllString(line, "")
			for _, token := range docsSweepToken.FindAllString(line, -1) {
				// A trailing underscore is a family prefix (ROS_TERMS_…), and
				// ROS_TERMS_* spellings are covered by
				// internal/engine/term_env_docs_test.go with the validator's
				// own field list.
				if strings.HasSuffix(token, "_") || strings.Contains(token, "TERMS_") {
					continue
				}
				checked++
				if bound[token] {
					continue
				}
				if _, declared := docsSweepNotOurVariable[token]; declared {
					continue
				}
				// Exact page-and-token exception (#65 phase 2): the plugin
				// reference page for the (still-registered, P2-scope) kruize
				// plugin advertises its legacy endpoint. The page goes with
				// the plugin in P2, and the exception goes with the page —
				// a KRUIZE_URL mention anywhere else still fails here.
				if token == "KRUIZE_URL" && strings.HasSuffix(path, "plugin-reference/kruize.md") { //nolint:gosec // G101: env *name*, not a credential
					continue
				}
				violations = append(violations, fmt.Sprintf("%s:%d  %s is not read by this service (viper would ignore it)", path, i+1, token))
			}
		}
	}
	if len(files) < 100 || checked < 300 {
		t.Fatalf("scanned %d file(s) and %d token(s); the guard is not reading the operator surfaces it thinks it is", len(files), checked)
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("%d published config name(s) nothing reads:\n  %s\n\n"+
			"Fix the spelling (BoundEnvNames is the source of truth), delete the knob, "+
			"or — only when the variable belongs to another service — add it to "+
			"docsSweepNotOurVariable with the owner named.",
			len(violations), strings.Join(violations, "\n  "))
	}
	t.Logf("checked %d config name(s) across %d operator file(s) against %d bound names", checked, len(files), len(bound))
}

// directEnvReads scans production Go for literal env names read without viper's
// struct path, plus shell scripts for ROS_ knobs. The guard must see these or a
// correct page would fail.
func directEnvReads(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	roots := []string{filepath.Join("..", "..", "internal"), filepath.Join("..", "..", "cmd"), filepath.Join("..", "..", "librobne")}
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed source tree
			if readErr != nil {
				return readErr
			}
			for _, m := range docsSweepSourceEnv.FindAllSubmatch(raw, -1) {
				out[string(m[1])] = true
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	scripts, globErr := filepath.Glob(filepath.Join("..", "..", "scripts", "*.sh"))
	if globErr != nil {
		t.Fatalf("glob scripts: %v", globErr)
	}
	for _, path := range scripts {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed script tree
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, m := range docsSweepScriptEnv.FindAllSubmatch(raw, -1) {
			out[string(m[1])] = true
		}
	}
	if len(out) < 5 {
		t.Fatalf("found only %d direct env read(s); the source scan is broken and this guard would fail correct pages", len(out))
	}
	return out
}

// docsSweepFiles expands the roots, applies the record-page exclusions and
// returns repo-relative paths.
func docsSweepFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join("..", "..")
	var files []string
	seen := map[string]bool{}
	add := func(path string) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatalf("rel %s: %v", path, err)
		}
		rel = filepath.ToSlash(rel)
		if reason, excluded := docsSweepExcluded[rel]; excluded {
			t.Logf("excluded %s (%s)", rel, reason)
			return
		}
		if seen[rel] {
			return
		}
		seen[rel] = true
		files = append(files, rel)
	}
	for _, pattern := range docsSweepRoots {
		matches, err := filepath.Glob(root + "/" + pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		for _, m := range matches {
			add(m)
		}
	}
	for _, single := range docsSweepSingles {
		add(filepath.Join(root, single))
	}
	if len(files) == 0 {
		t.Fatal("no operator docs matched the sweep roots")
	}
	sort.Strings(files)
	return files
}
