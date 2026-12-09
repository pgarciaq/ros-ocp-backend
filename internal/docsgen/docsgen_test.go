package docsgen

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/notifications"
)

const repoRoot = "../.."

// TestGeneratedBlocksMatchCommittedPages is the acceptance guard: the committed
// pages must equal what the code renders. Removing a code from
// internal/notifications, adding a plugin, or adding an ADR changes the
// rendered text, so this fails until the page is regenerated — which is the
// whole point of #1116 (nothing regenerated, so every table drifted).
func TestGeneratedBlocksMatchCommittedPages(t *testing.T) {
	changes, err := Generate(repoRoot, false)
	require.NoError(t, err)
	for _, c := range changes {
		t.Errorf("%s has a stale generated block (%s) — run 'make docs-generate' and commit the result",
			c.Path, strings.Join(c.Slugs, ", "))
	}
}

// TestCatalogRowSetIsTheCodeCatalog pins the row set to Definitions: a code
// present there must appear (with its name, severity and message), and the
// pages cannot carry a code Definitions lacks.
func TestCatalogRowSetIsTheCodeCatalog(t *testing.T) {
	cat, err := LoadCatalog(repoRoot)
	require.NoError(t, err)

	require.Len(t, cat.Codes, len(notifications.Definitions))
	seen := map[int16]Code{}
	for _, c := range cat.Codes {
		seen[c.Num] = c
	}
	for num, def := range notifications.Definitions {
		c, ok := seen[num]
		require.True(t, ok, "code %d is in Definitions but no generated row exists", num)
		assert.Equal(t, notifications.CodeNames[num], c.Name)
		assert.Equal(t, def.Severity, c.Severity)
		assert.Equal(t, def.Message, c.Message)
	}
}

// TestGuidanceForRemovedCodeIsRejected covers the half a row-set assertion
// cannot: the curated overlay is keyed by code, so a deletion leaves an entry
// behind unless generation refuses it.
func TestGuidanceForRemovedCodeIsRejected(t *testing.T) {
	defs := map[int16]struct{}{1: {}, 2: {}}
	guide := map[int16]guideEntry{
		1: {What: "keep me"},
		3: {What: "orphan"},
	}
	ov := &overlay{Codes: guide}
	err := validateGuidance(defs, map[string][]int16{"container": {1}}, map[int16][]string{1: {"container"}}, ov)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer defines")
	assert.Contains(t, err.Error(), GuidancePath)
	assert.Contains(t, err.Error(), "3")
}

// TestPluginCodeWithoutDefinitionIsRejected keeps the filter map and the
// catalog in step: a filter code with no Definitions row would serve an entry
// with no name.
func TestPluginCodeWithoutDefinitionIsRejected(t *testing.T) {
	defs := map[int16]struct{}{1: {}}
	ov := &overlay{Codes: map[int16]guideEntry{}}
	err := validateGuidance(defs, map[string][]int16{"node": {9}}, map[int16][]string{9: {"node"}}, ov)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pluginCatalogCodes")
	assert.Contains(t, err.Error(), "9")
}

// TestPluginGuidanceForUnknownPluginIsRejected keeps the overlay keyed to a
// filter the endpoint actually serves: text filed under a plugin name nobody
// can filter by would never render.
func TestPluginGuidanceForUnknownPluginIsRejected(t *testing.T) {
	ov := &overlay{
		Codes:   map[int16]guideEntry{},
		Plugins: map[string]map[int16]string{"no-such-plugin": {1: "text"}},
	}
	err := validateGuidance(map[int16]struct{}{1: {}}, map[string][]int16{"container": {1}}, nil, ov)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no-such-plugin")
	assert.Contains(t, err.Error(), "pluginCatalogCodes")
}

// TestPluginGuidanceOutsidePluginSetIsRejected covers the subtle half: a code
// can exist in Definitions and still not belong to the plugin's filter set, so
// its trigger text would be silently dropped from the generated table.
func TestPluginGuidanceOutsidePluginSetIsRejected(t *testing.T) {
	ov := &overlay{
		Codes:   map[int16]guideEntry{},
		Plugins: map[string]map[int16]string{"pvc": {3: "OOM text filed under pvc"}},
	}
	err := validateGuidance(map[int16]struct{}{1: {}, 3: {}}, map[string][]int16{"pvc": {1}}, map[int16][]string{1: {"pvc"}, 3: {"container"}}, ov)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "plugins.pvc")
	assert.Contains(t, err.Error(), "does not return")
	assert.Contains(t, err.Error(), "3")
}

// TestReservedWithoutIntentIsRejected keeps the generated reserved table
// complete: every reserved code gets a row from this flag, so a missing intent
// would render an empty cell.
func TestReservedWithoutIntentIsRejected(t *testing.T) {
	ov := &overlay{Codes: map[int16]guideEntry{75: {Reserved: true}}}
	err := validateGuidance(map[int16]struct{}{75: {}}, map[string][]int16{"node": {75}}, map[int16][]string{75: {"node"}}, ov)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no intent")
	assert.Contains(t, err.Error(), "75")
}

// TestIntentWithoutReservedIsRejected catches the reverse: intent text on a
// code that is not reserved never appears in the reserved table.
func TestIntentWithoutReservedIsRejected(t *testing.T) {
	ov := &overlay{Codes: map[int16]guideEntry{1: {Intent: "left behind"}}}
	err := validateGuidance(map[int16]struct{}{1: {}}, map[string][]int16{"container": {1}}, map[int16][]string{1: {"container"}}, ov)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not marked reserved")
	assert.Contains(t, err.Error(), "1")
}

func TestFormatRuns(t *testing.T) {
	assert.Equal(t, "**1**", formatRuns([]int16{1}))
	assert.Equal(t, "**1–3**", formatRuns([]int16{1, 2, 3}))
	assert.Equal(t, "**1–2**, **4**", formatRuns([]int16{1, 2, 4}))
	assert.Equal(t, "**1**, **3–4**", formatRuns([]int16{1, 3, 4}))
	assert.Equal(t, "none", formatRuns(nil))
}

func TestApplyBlockBlockAndInline(t *testing.T) {
	blockText := "pre\n<!-- docsgen:begin adr-count -->\nold\n<!-- docsgen:end adr-count -->\npost\n"
	got, err := applyBlock("page.md", blockText, "adr-count", "352")
	require.NoError(t, err)
	assert.Equal(t, "pre\n<!-- docsgen:begin adr-count -->\n352\n<!-- docsgen:end adr-count -->\npost\n", got)

	inlineText := "maintains **<!-- docsgen:begin adr-count -->352<!-- docsgen:end adr-count --> ADRs**"
	got, err = applyBlock("page.md", inlineText, "adr-count", "353")
	require.NoError(t, err)
	assert.Equal(t, "maintains **<!-- docsgen:begin adr-count -->353<!-- docsgen:end adr-count --> ADRs**", got)
}

func TestApplyBlockMissingEndFails(t *testing.T) {
	_, err := applyBlock("page.md", "<!-- docsgen:begin adr-count -->\n352\n", "adr-count", "352")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing")
}

func TestUnknownMarkerIsRejected(t *testing.T) {
	text := "<!-- docsgen:begin not-a-block -->x<!-- docsgen:end not-a-block -->"
	err := checkMarkers("page.md", text, map[string]bool{"adr-count": true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not-a-block")
	assert.Contains(t, err.Error(), "no renderer")
}

func TestDuplicateMarkerIsRejected(t *testing.T) {
	text := "<!-- docsgen:begin adr-count -->1<!-- docsgen:end adr-count -->" +
		"<!-- docsgen:begin adr-count -->2<!-- docsgen:end adr-count -->"
	err := checkMarkers("page.md", text, map[string]bool{"adr-count": true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "appears 2 times")
}

var termRowRe = regexp.MustCompile(`^\| TermProvider \| (.*) \|$`)

var codeRowRe = regexp.MustCompile(`^\| \*{0,2}[0-9]+`)

// TestConfigurabilityTermDefaultsAreGenerated is the #1154 guard for the one
// settings page that documents a term default per row: every row that names
// `terms[].<field>` must take that default from a generated cell, so a new
// hand-typed value fails here instead of shipping. Rows in the "Suggested
// value" recipe tables are not defaults and are out of scope — they carry no
// `terms[].` field and choose a value for a workload.
//
// Mutation: replace one generated cell with a literal (e.g. container medium
// window 10) — this test names the row and the missing marker, and
// TestGeneratedBlocksMatchCommittedPages reports the page.
func TestConfigurabilityTermDefaultsAreGenerated(t *testing.T) {
	const page = "docs-site/architecture/configurability.md"
	raw, err := os.ReadFile(filepath.Join(repoRoot, page)) //nolint:gosec // G304: fixed page inside the repo
	require.NoError(t, err)

	envarRe := regexp.MustCompile(`ROS_TERMS_([A-Z]+)_(SHORT|MEDIUM|LONG)_(WINDOW_DAYS|MIN_DATA_DAYS|DECAY_HALFLIFE_HOURS)`)
	fieldOf := map[string]string{
		"WINDOW_DAYS":          TermFieldWindow,
		"MIN_DATA_DAYS":        TermFieldMinData,
		"DECAY_HALFLIFE_HOURS": TermFieldDecay,
	}
	termOf := map[string]string{"SHORT": "short", "MEDIUM": "medium", "LONG": "long"}

	checked := 0
	for i, line := range strings.Split(string(raw), "\n") {
		if !strings.Contains(line, "terms[].") {
			continue
		}
		m := envarRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		checked++
		family := strings.ToLower(m[1])
		field, term := fieldOf[m[3]], termOf[m[2]]
		// A row may take its default from a per-cell block, or from the joined
		// block a family uses when one row documents all three windows (VM).
		joined := map[string]string{
			TermFieldWindow:  "term-window-days:" + family,
			TermFieldMinData: "term-min-data:" + family,
			TermFieldDecay:   "term-decay:" + family,
		}
		slugs := []string{"term:" + family + ":" + field + ":" + term, joined[field]}
		generated := false
		for _, slug := range slugs {
			if strings.Contains(line, "<!-- docsgen:begin "+slug+" -->") {
				generated = true
				break
			}
		}
		if !generated {
			t.Errorf("%s:%d documents the default of %s for %s without a generated cell — use <!-- docsgen:begin %s --> so the value cannot drift from DefaultTerms()",
				page, i+1, m[0], family, slugs[0])
		}
	}
	if checked < 40 {
		t.Fatalf("only %d term-default rows matched; the page format changed and this guard is now vacuous", checked)
	}
}

// TestPluginReferenceCodeTablesAreGenerated keeps "all sites" honest: a plugin
// page that states its `filter[plugin]` set and then lists codes is a copy of
// the catalog, so it must carry a docsgen marker. A new hand-written table
// fails here instead of drifting silently.
func TestPluginReferenceCodeTablesAreGenerated(t *testing.T) {
	dir := filepath.Join(repoRoot, "docs-site", "plugin-reference")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed page inside the repo
		require.NoError(t, err)
		text := string(raw)
		if !strings.Contains(text, "filter[plugin]") {
			continue
		}
		hasCodeTable := false
		for _, line := range strings.Split(text, "\n") {
			if codeRowRe.MatchString(line) {
				hasCodeTable = true
				break
			}
		}
		if !hasCodeTable {
			continue
		}
		if !strings.Contains(text, "<!-- docsgen:begin plugin-notification-codes:") {
			t.Errorf("%s lists notification codes next to filter[plugin] but has no docsgen marker — the row set is a copy of the catalog; wrap it in a generated block or drop the filter claim", entry.Name())
		}
	}
}

// TestPluginPageTermRowsMatchRegistry checks the one trait statement the pages
// still hand-write per plugin: the TermProvider row. The matrix row is
// generated, but each page keeps a curated reason for a "No", so these rows
// cannot be rendered — they are tested instead (the issue's "test what cannot
// be generated").
func TestPluginPageTermRowsMatchRegistry(t *testing.T) {
	rows, err := PluginRows()
	require.NoError(t, err)
	byName := map[string]PluginRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}

	pages := map[string]string{
		"container": "container.md",
		"gpu":       "gpu.md",
		"hcp":       "hcp.md",
		"namespace": "namespace.md",
		"node":      "node.md",
		"pvc":       "pvc.md",
		"slo":       "slo.md",
		"snapshot":  "snapshot.md",
		"vm":        "vm.md",
	}
	for name, file := range pages {
		row, ok := byName[name]
		require.True(t, ok, "%s has a plugin-reference page but is not registered", name)

		raw, err := os.ReadFile(filepath.Join(repoRoot, "docs-site", "plugin-reference", file)) //nolint:gosec // G304: fixed page inside the repo
		require.NoError(t, err)

		line := ""
		for _, l := range strings.Split(string(raw), "\n") {
			if m := termRowRe.FindStringSubmatch(l); m != nil {
				line = m[1]
				break
			}
		}
		require.NotEmpty(t, line, "%s has no '| TermProvider |' row; the page's trait table must state it", file)

		if len(row.Terms) == 0 {
			assert.True(t, strings.HasPrefix(line, "No"),
				"%s: %s does not implement TermProvider but its page says %q", file, name, line)
			continue
		}
		// VM names its terms short_term/medium_term/long_term and documents the
		// suffix convention separately; the trait row uses the short spelling.
		terms := make([]string, 0, len(row.Terms))
		for _, term := range row.Terms {
			terms = append(terms, strings.TrimSuffix(term, "_term"))
		}
		want := "Yes — " + strings.Join(terms, "/") + " (max " + strconv.Itoa(row.MaxWindowDays) + " days)"
		assert.True(t, strings.HasPrefix(line, want),
			"%s: registry renders %q (terms %v, max %d days) but the page says %q",
			file, want, row.Terms, row.MaxWindowDays, line)
	}
}
