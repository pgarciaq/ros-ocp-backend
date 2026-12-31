package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// docsDefaultPages are the operator-facing tables that state a default for a
// variable. Each row is `| \`NAME\` | \`default\` | …`.
var docsDefaultPages = []string{
	"docs/operations/configuration.md",
	"docs-site/configuration.md",
	"docs-site/operations/configuration.md",
}

// docsDefaultRow captures the name and the raw default cell of a table row.
//
// The name pattern accepts mixed case on purpose (#1173, V21-LEG1-S28-03): the
// table that still advertised UnleashClientAccessToken/UnleashHostname/
// UnleashPort/UnleashScheme after the Config fields were deleted spelled the
// viper keys in camel case, and the uppercase-only pattern skipped every row.
var docsDefaultRow = regexp.MustCompile("^\\|\\s*`([A-Z][A-Za-z0-9_]*)`\\s*\\|([^|]*)\\|")

// docsHeading captures a Markdown heading so the guard can tell whose default a
// table column states.
var docsHeading = regexp.MustCompile(`^(#{1,6})\s+(.*\S)\s*$`)

// docsBacktick captures the first backticked literal in a cell.
var docsBacktick = regexp.MustCompile("`([^`]+)`")

// docsViperKeyRow matches a table row whose name is a viper key rather than an
// environment variable. Operator-facing env names are upper snake case; a name
// carrying a lower-case letter is the mapstructure spelling of a Config field
// (LogFormater, RBACHost, …).
var docsViperKeyRow = regexp.MustCompile(`[a-z]`)

// configViperKeys is the set of keys Config exposes: the mapstructure tag when
// one is set, the Go field name otherwise. Neither is registered in
// envDefaultValues, so a doc row can name a real field and still have no
// comparable default — which is exactly how the deleted Unleash fields stayed
// published (#1173, V21-LEG1-S28-03).
func configViperKeys() map[string]bool {
	keys := make(map[string]bool)
	t := reflect.TypeOf(Config{})
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if tag, ok := field.Tag.Lookup("mapstructure"); ok {
			name := strings.Split(tag, ",")[0]
			if name != "" && name != "-" {
				keys[strings.ToLower(name)] = true
			}
			continue
		}
		keys[strings.ToLower(field.Name)] = true
	}
	return keys
}

// docsProseDefault captures a prose default claim of the shape the reference
// pages use: `NAME` (default 90, …). Only a claim whose value starts with a
// digit is comparable; "default on/off" and prose descriptions are skipped. The
// max-lookback sentence that published 14 instead of 90 (#1057) is this shape,
// and a table-only guard would have missed it.
var docsProseDefault = regexp.MustCompile("`([A-Z][A-Z0-9_]+)`\\s*\\(\\s*default\\s+`?([0-9]+)")

// docsEffectiveDefaults are defaults with no viper registration of their own,
// only a documented effective value computed from another setting. The
// statement timeout is the case that matters: ROS_API_STATEMENT_TIMEOUT_MS is
// optional and, when unset, the API uses ROS_DB_STATEMENT_TIMEOUT × 1000 — 25 s
// at the delivered default, under the ~30 s gateway budget. The reference page
// published 30000 because nothing compared it with the fallback (#1057).
var docsEffectiveDefaults = map[string]func() (string, bool){
	"ROS_API_STATEMENT_TIMEOUT_MS": func() (string, bool) {
		secs, ok := envDefaultValues["ROS_DB_STATEMENT_TIMEOUT"].(int)
		if !ok {
			return "", false
		}
		return strconv.Itoa(secs * 1000), true
	},
}

// TestDocsDefaultsMatchCode is the #1057 guard. The reference pages stated five
// wrong defaults (max lookback 14 vs 90, rate-limit burst 10 vs 30, CSV body
// 100 MiB vs 500 MiB, statement timeout 30 s vs 25 s effective, tags). An
// operator who sizes a deployment from a wrong default gets a surprise at
// runtime, so every literal default cell must equal the value the code
// registers.
func TestDocsDefaultsMatchCode(t *testing.T) {
	ResetForTest()
	_ = GetConfig()

	if _, registered := envDefaultValues["ROS_API_STATEMENT_TIMEOUT_MS"]; registered {
		t.Fatalf("ROS_API_STATEMENT_TIMEOUT_MS now has a viper default; docsEffectiveDefaults still models it as a fallback of ROS_DB_STATEMENT_TIMEOUT and would compare against the wrong value")
	}

	compared := 0
	proseCompared := 0
	var mismatches []string
	var pagesRead int
	viperKeys := configViperKeys()
	for _, rel := range docsDefaultPages {
		raw, err := os.ReadFile(filepath.Join("..", "..", rel)) //nolint:gosec // G304: fixed docs tree
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		pagesRead++
		heading := ""
		for i, line := range strings.Split(string(raw), "\n") {
			if m := docsHeading.FindStringSubmatch(line); m != nil {
				heading = m[2]
				continue
			}
			if !strings.HasPrefix(strings.TrimSpace(line), "|") {
				if m := docsProseDefault.FindStringSubmatch(line); m != nil {
					name, want := m[1], normalizeDefaultLiteral(m[2])
					got, ok := codeDefaultLiteral(name)
					if !ok {
						continue
					}
					proseCompared++
					if !strings.EqualFold(want, got) {
						mismatches = append(mismatches, fmt.Sprintf("%s:%d  %s documented `%s` but the code default is `%s`", rel, i+1, name, want, got))
					}
				}
				continue
			}
			m := docsDefaultRow.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			name, cell := m[1], strings.TrimSpace(m[2])
			// The public page carries a "Koku environment variables" table
			// whose Default column is Koku's setting (ROS_TAGS_ENABLED=false
			// there, true here); the neighbouring column says what the chart
			// wires. Comparing it with this service's default would be wrong.
			if strings.Contains(strings.ToLower(heading), "koku") {
				continue
			}
			// A viper-key row must name a Config field that still exists. The
			// table published UnleashClientAccessToken/UnleashHostname/
			// UnleashPort/UnleashScheme long after the struct block and every
			// default for them were deleted, so an operator following the page
			// configured a surface nothing reads. The name pattern is
			// deliberately mixed case: the env-var rows are already covered by
			// the other guards, and requiring uppercase here is what let these
			// rows through (#1173, V21-LEG1-S28-03).
			if docsViperKeyRow.MatchString(name) && !viperKeys[strings.ToLower(name)] {
				mismatches = append(mismatches, fmt.Sprintf("%s:%d  %s is published with a default but no Config field carries that key", rel, i+1, name))
				continue
			}
			// A cell offering two values ("`api` (chart) / `db` (binary)") is
			// saying the default depends on the deployment. There is no single
			// value to compare.
			if strings.Contains(cell, " / ") || strings.Contains(cell, "–") || strings.Contains(cell, "…") {
				continue
			}
			lit := docsBacktick.FindStringSubmatch(cell)
			if lit == nil {
				continue
			}
			want, ok := docsDefaultLiteral(lit[1])
			if !ok {
				continue
			}
			got, ok := codeDefaultLiteral(name)
			if !ok {
				continue
			}
			compared++
			if !strings.EqualFold(want, got) {
				mismatches = append(mismatches, fmt.Sprintf("%s:%d  %s documented `%s` but the code default is `%s`", rel, i+1, name, want, got))
			}
		}
	}
	if pagesRead != len(docsDefaultPages) {
		t.Fatalf("read %d of %d default tables", pagesRead, len(docsDefaultPages))
	}
	// Floor: the three reference pages carry well over 200 comparable literal
	// defaults. A parser that stops matching must fail here instead of passing
	// with nothing to check.
	// #65 phase 2: the Kruize/poller tables went with the integration; the
	// floor follows the surviving rows.
	if compared < 235 {
		t.Fatalf("compared %d documented default(s); expected at least 235 — the row parser or the pages moved", compared)
	}
	// Floor for the prose claims: the reference pages state the max lookback
	// and the quota thresholds this way. Zero would mean the prose half of the
	// guard silently stopped matching.
	if proseCompared < 5 {
		t.Fatalf("compared %d prose default claim(s); expected at least 5 — the prose parser stopped matching", proseCompared)
	}
	if len(mismatches) > 0 {
		sort.Strings(mismatches)
		t.Fatalf("%d documented default(s) disagree with the code:\n  %s\n\n"+
			"Fix the page (the registered default is the runtime value), or change the default deliberately in internal/config and update every page.",
			len(mismatches), strings.Join(mismatches, "\n  "))
	}
	t.Logf("compared %d table default(s) and %d prose claim(s) across %d pages against %d registered defaults", compared, proseCompared, pagesRead, len(envDefaultValues))
}

// codeDefaultLiteral returns the registered default formatted for comparison.
func codeDefaultLiteral(name string) (string, bool) {
	if fn, ok := docsEffectiveDefaults[name]; ok {
		return fn()
	}
	value, ok := envDefaultValues[name]
	if !ok {
		return "", false
	}
	return normalizeDefaultLiteral(fmt.Sprintf("%v", value)), true
}

// docsDefaultLiteral normalises the first backticked token of a default cell.
func docsDefaultLiteral(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "(") {
		return "", false
	}
	return normalizeDefaultLiteral(raw), true
}

// normalizeDefaultLiteral makes the two spellings comparable: Go expressions
// the docs quote, numeric formatting, and case for booleans.
func normalizeDefaultLiteral(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "math.maxint32":
		return "2147483647"
	case "math.maxint64":
		return "9223372036854775807"
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		// 'f' avoids the exponent form strconv's 'g' would print for 500 MiB.
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return s
}
