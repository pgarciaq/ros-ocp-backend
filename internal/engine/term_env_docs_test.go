package engine_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins" // register the production term providers
)

// rosTermToken matches a concrete ROS_TERMS_* spelling. Template tokens such as
// ROS_TERMS_<PLUGIN>_<TERM>_<FIELD> and ROS_TERMS_{PLUGIN}_{TERM}_{FIELD} stop
// at the first '<' or '{', leaving the bare prefix, which reads as "any".
var rosTermToken = regexp.MustCompile(`ROS_TERMS_[A-Z0-9_*]*`)

// skipDocsTreePath reports whether a page is a record rather than an
// instruction. The changelog and the historical archive quote removed
// spellings on purpose — naming the dead form is how the fix is described —
// so they are outside this guard's scope. Everything else is read as a
// spelling a reader could copy.
func skipDocsTreePath(rel string) bool {
	rel = filepath.ToSlash(rel)
	return rel == "changelog.md" || strings.HasPrefix(rel, "historical/") || strings.HasPrefix(rel, "planned-features/")
}

// TestDocsTermEnvSpellingsAreOperative is the #1047 guard: every ROS_TERMS_*
// spelling published under docs-site/ must be one the startup validator
// accepts. The public configurability table shipped ROS_TERMS_VM_SHORT_TERM_*
// (the VM plugin's DefaultTerms display names, copied into the env column),
// which the fail-fast validator rejects — following the documentation was a
// boot failure. The valid set is engine.TermEnvTargets(), the same set
// ValidateTermEnvConfig consults, so this cannot bless a dead spelling.
func TestDocsTermEnvSpellingsAreOperative(t *testing.T) {
	targets := engine.TermEnvTargets()
	if len(targets) == 0 {
		t.Fatal("engine.TermEnvTargets() is empty — the production plugin registration " +
			"(internal/plugins blank import) is missing, so the guard would pass vacuously")
	}
	plugins := map[string]bool{}
	terms := map[string]bool{}
	fields := map[string]bool{}
	for _, tg := range targets {
		plugins[strings.ToUpper(tg.Plugin)] = true
		terms[tg.Term] = true
		fields[tg.Field] = true
	}

	type violation struct {
		where  string
		token  string
		reason string
	}
	var violations []violation
	checked := 0

	root := filepath.Join("..", "..", "docs-site")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || filepath.Ext(path) != ".md" {
			return nil
		}
		raw, readErr := os.ReadFile(path) //nolint:gosec // G304: fixed docs tree inside the repo
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			rel = path
		}
		if skipDocsTreePath(rel) {
			return nil
		}
		for i, line := range strings.Split(string(raw), "\n") {
			for _, token := range rosTermToken.FindAllString(line, -1) {
				checked++
				rest := strings.TrimPrefix(token, "ROS_TERMS_")
				if reason, ok := termSpellingAccepted(rest, plugins, terms, fields); !ok {
					violations = append(violations, violation{
						where:  fmt.Sprintf("docs-site/%s:%d", rel, i+1),
						token:  token,
						reason: reason,
					})
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk docs-site: %v", err)
	}
	if checked < 60 {
		t.Fatalf("only %d ROS_TERMS_* token(s) found under %s; the guard is not reading the docs tree it thinks it is", checked, root)
	}

	if len(violations) > 0 {
		sort.Slice(violations, func(i, j int) bool { return violations[i].where < violations[j].where })
		lines := make([]string, 0, len(violations))
		for _, v := range violations {
			lines = append(lines, fmt.Sprintf("%s  %s  %s", v.where, v.token, v.reason))
		}
		t.Fatalf("%d published ROS_TERMS_* spelling(s) would be rejected at startup:\n  %s\n\n"+
			"Term env names are the ord names short/medium/long for every plugin (see "+
			"engine.TermEnvTargets); a plugin's DefaultTerms names are API display names, not env spellings.",
			len(violations), strings.Join(lines, "\n  "))
	}
	t.Logf("checked %d ROS_TERMS_* spelling(s) across docs-site against %d operative targets", checked, len(targets))
}

// termSpellingAccepted classifies one ROS_TERMS_* token body (the part after
// ROS_TERMS_). Templates and prefix mentions are accepted; a concrete spelling
// must name a term-bearing plugin, an ord term name and a known field.
func termSpellingAccepted(rest string, plugins, terms, fields map[string]bool) (string, bool) {
	if rest == "" || rest == "*" {
		// A bare prefix mention ("ROS_TERMS_*", "ROS_TERMS_<PLUGIN>_…").
		return "", true
	}

	plugin := ""
	for p := range plugins {
		if strings.HasPrefix(rest, p+"_") && len(p) > len(plugin) {
			plugin = p
		}
	}
	if plugin == "" {
		return "targets no term-bearing plugin", false
	}
	segments := nonEmptySegments(strings.Split(strings.TrimPrefix(rest, plugin+"_"), "_"))
	if len(segments) == 0 {
		// "ROS_TERMS_VM_" — a plugin-name mention, not a spelling.
		return "", true
	}
	if segments[0] == "*" {
		// A wildcard term ("ROS_TERMS_VM_*_WINDOW_DAYS") is a family; the
		// concrete names it stands for are checked where they are listed.
		return "", true
	}

	termSegment := segments[0]
	if termSegment != "*" && !terms[strings.ToLower(termSegment)] {
		return fmt.Sprintf("term %q is not an ord name (short/medium/long)", termSegment), false
	}
	remainder := segments[1:]
	if len(remainder) == 0 {
		return "", true
	}
	if len(remainder) == 1 && remainder[0] == "*" {
		return "", true
	}
	field := strings.Join(remainder, "_")
	if !fields[field] {
		return fmt.Sprintf("term %q is followed by %q, which is not a field (WINDOW_DAYS, MIN_DATA_DAYS, DECAY_HALFLIFE_HOURS)", termSegment, field), false
	}
	return "", true
}

// nonEmptySegments splits on "_" and drops empty pieces, so a trailing
// underscore ("ROS_TERMS_VM_*_") reads as a prefix mention instead of an empty
// field name.
func nonEmptySegments(parts []string) []string {
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
