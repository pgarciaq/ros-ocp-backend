package docsgen

import (
	"fmt"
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

// TestApplyBlockIsIdempotentFromNewlineFreeRegion starts with a multi-line
// renderer in a one-line region. Pre-fix, the first pass chose inline form from
// the old content and the second chose block form, so -check reported the page
// it had just written as stale.
func TestApplyBlockIsIdempotentFromNewlineFreeRegion(t *testing.T) {
	text := "intro <!-- docsgen:begin term-windows:vm -->old<!-- docsgen:end term-windows:vm --> outro"
	rendered := "| Term | Window |\n|------|--------|\n| short | 7 days |\n"
	want := "intro <!-- docsgen:begin term-windows:vm -->\n" +
		"| Term | Window |\n|------|--------|\n| short | 7 days |\n" +
		"<!-- docsgen:end term-windows:vm --> outro"

	once, err := applyBlock("page.md", text, "term-windows:vm", rendered)
	require.NoError(t, err)
	assert.Equal(t, want, once, "rendered shape, not the old region, must select block form")

	twice, err := applyBlock("page.md", once, "term-windows:vm", rendered)
	require.NoError(t, err)
	assert.Equal(t, once, twice, "a second pass must be byte-identical")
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

// TestDiscoverMarkerPagesReadsUnregisteredPage proves the discovery walk opens
// pages the registry does not name. Pre-fix, Generate built its read list from
// blockRegistry, so the orphan page was never read and -check stayed green.
func TestDiscoverMarkerPagesReadsUnregisteredPage(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs-site"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o750))

	orphan := "<!-- docsgen:begin plugin-notification-codes:probe -->\n" +
		"| stale |\n<!-- docsgen:end plugin-notification-codes:probe -->\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs-site", "orphan.md"), []byte(orphan), 0o600))

	// Marker-looking text in fenced and inline code is documentation, not a
	// live generated region; discovery must not report it.
	examples := "```markdown\n<!-- docsgen:begin fenced:example -->\n```\n\n" +
		"`<!-- docsgen:begin inline:example -->`\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs-site", "examples.md"), []byte(examples), 0o600))

	pages, scanned, err := discoverMarkerPages(root)
	require.NoError(t, err)
	assert.Equal(t, 2, scanned, "both Markdown pages must be read; a green check on an unread page is the bug")
	require.Len(t, pages, 1, "only the live marker is a generated region; fenced and inline examples are prose")
	assert.Equal(t, "docs-site/orphan.md", pages[0].path)
	assert.Equal(t, []string{"plugin-notification-codes:probe"}, pages[0].slugs)
}

// TestGenerateRejectsUnregisteredMarkerPage is the end-to-end guard: the same
// orphan page must make Generate (and therefore cmd/docsgen -check) fail.
func TestGenerateRejectsUnregisteredMarkerPage(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs-site"), 0o750))
	orphan := "<!-- docsgen:begin plugin-notification-codes:probe -->stale<!-- docsgen:end plugin-notification-codes:probe -->"
	require.NoError(t, os.WriteFile(filepath.Join(root, "docs-site", "orphan.md"), []byte(orphan), 0o600))

	_, err := Generate(root, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "docs-site/orphan.md")
	assert.Contains(t, err.Error(), "plugin-notification-codes:probe")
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

// TestFeatureNotificationTablesMatchCatalog covers the hand-written code
// tables outside plugin-reference. Discovery is table-driven, so a new page
// is checked automatically; the minimum inventory below makes a parser or
// glob regression fail instead of silently checking nothing.
func TestFeatureNotificationTablesMatchCatalog(t *testing.T) {
	dir := filepath.Join(repoRoot, "docs-site", "features")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	// A page/table is listed when it is part of today's documented surface.
	// Counts are floors, not snapshots: adding a code never requires a test
	// edit, but deleting a table or row does.
	minTables := map[string]int{
		"cluster-resource-quota.md":    1,
		"idle-detection.md":            1,
		"namespace-recommendations.md": 1,
		"pvc-rightsizing.md":           1,
		"quota-recommendations.md":     1,
		"snapshot-staleness.md":        1,
		"virtual-machines.md":          4,
	}
	minRows := map[string]int{
		"cluster-resource-quota.md":    4,
		"idle-detection.md":            3,
		"namespace-recommendations.md": 5,
		"pvc-rightsizing.md":           4,
		"quota-recommendations.md":     3,
		"snapshot-staleness.md":        5,
		"virtual-machines.md":          44,
	}
	tablesSeen := map[string]int{}
	rowsSeen := map[string]int{}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		raw, err := os.ReadFile(path) //nolint:gosec // G304: feature page inside the repo
		require.NoError(t, err)
		lines := strings.Split(string(raw), "\n")

		for i := 0; i < len(lines); i++ {
			header := splitMarkdownRow(lines[i])
			if len(header) == 0 || header[0] != "Code" {
				continue
			}
			if i+1 >= len(lines) || !isMarkdownSeparator(lines[i+1]) {
				continue
			}
			tablesSeen[entry.Name()]++

			j := i + 2
			for ; j < len(lines); j++ {
				cells := splitMarkdownRow(lines[j])
				if len(cells) == 0 {
					break
				}
				if len(cells) != len(header) {
					t.Errorf("%s:%d: code table has %d cells, header has %d", entry.Name(), j+1, len(cells), len(header))
					continue
				}
				code, ok := featureCodeCell(cells[0])
				if !ok {
					t.Errorf("%s:%d: code cell %q is not a numeric notification code", entry.Name(), j+1, cells[0])
					continue
				}
				def, defined := notifications.Definitions[code]
				if !defined {
					t.Errorf("%s:%d: notification code %d has no Definitions entry", entry.Name(), j+1, code)
					continue
				}
				rowsSeen[entry.Name()]++

				for col, heading := range header {
					switch heading {
					case "Name":
						want := notifications.CodeNames[code]
						if got := unquoteCell(cells[col]); got != want {
							t.Errorf("%s:%d: code %d name is %q, want %q from notifications.CodeNames",
								entry.Name(), j+1, code, got, want)
						}
					case "Severity", "Type":
						if got := unquoteCell(cells[col]); !strings.EqualFold(got, def.Severity) {
							t.Errorf("%s:%d: code %d %s is %q, want %q from notifications.Definitions",
								entry.Name(), j+1, code, strings.ToLower(heading), got, def.Severity)
						}
					}
				}
			}
			i = j - 1
		}
	}

	for page, want := range minTables {
		if got := tablesSeen[page]; got < want {
			t.Errorf("%s: discovered %d notification code tables, want at least %d; the feature-table scan is incomplete",
				page, got, want)
		}
	}
	for page, want := range minRows {
		if got := rowsSeen[page]; got < want {
			t.Errorf("%s: validated %d notification code rows, want at least %d; the feature-table scan is incomplete",
				page, got, want)
		}
	}
}

func splitMarkdownRow(line string) []string {
	line = strings.TrimSpace(line)
	if len(line) < 2 || !strings.HasPrefix(line, "|") || !strings.HasSuffix(line, "|") {
		return nil
	}
	parts := strings.Split(line[1:len(line)-1], "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func isMarkdownSeparator(line string) bool {
	cells := splitMarkdownRow(line)
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		if strings.Trim(cell, "-:") != "" {
			return false
		}
	}
	return true
}

func featureCodeCell(cell string) (int16, bool) {
	text := strings.Trim(strings.TrimSpace(cell), "`*")
	code, err := strconv.ParseInt(text, 10, 16)
	if err != nil {
		return 0, false
	}
	return int16(code), true
}

func unquoteCell(cell string) string {
	return strings.Trim(strings.TrimSpace(cell), "`*")
}

// TestFeatureCodeCellForms pins the three notation styles the feature tables
// use: bare, bold, and code-formatted numeric cells.
func TestFeatureCodeCellForms(t *testing.T) {
	for _, tc := range []struct {
		cell string
		want int16
	}{
		{cell: "5", want: 5},
		{cell: "**70**", want: 70},
		{cell: "`26`", want: 26},
	} {
		got, ok := featureCodeCell(tc.cell)
		require.True(t, ok, "code cell %q", tc.cell)
		assert.Equal(t, tc.want, got)
	}
}

// TestLoadCatalogRejectsAreaOutsidePlugins is the S39-05 regression: an
// overlay area names an emitting surface, so naming a plugin that the code's
// pluginCatalogCodes set does not contain must fail generation.
func TestLoadCatalogRejectsAreaOutsidePlugins(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs", "docsgen"), 0o750))
	guidance := "codes:\n" +
		"  80:\n" +
		"    area: \"Node (container detail `business_hours`)\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, GuidancePath), []byte(guidance), 0o600))

	_, err := LoadCatalog(root)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "80")
	assert.Contains(t, err.Error(), "area")
	assert.Contains(t, err.Error(), "Node")
	assert.Contains(t, err.Error(), "gpu")
}

// TestLoadCatalogAllowsResponseLocationAfterArea keeps the parser honest about
// the existing GPU/VM overlays: "container" in the parenthetical describes
// where the code appears, not a second emitting plugin.
func TestLoadCatalogAllowsResponseLocationAfterArea(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs", "docsgen"), 0o750))
	guidance := "codes:\n" +
		"  80:\n" +
		"    area: \"GPU (container detail `gpu.{term}.business_hours` or robne BH sibling)\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, GuidancePath), []byte(guidance), 0o600))

	_, err := LoadCatalog(root)
	require.NoError(t, err)
}

// docsgenFamilyRules maps a registry slug to the authoring-facing block
// family it belongs to. The notification-code catalog family also includes
// its supporting filter, reserved-code and response-example blocks.
var docsgenFamilyRules = []struct {
	family string
	match  func(string) bool
}{
	{family: "notification-code catalog", match: func(slug string) bool {
		switch slug {
		case "notification-catalog", "notification-catalog-internal", "reserved-codes",
			"plugin-filter-values", "catalog-response-example", "catalog-plugin-filter":
			return true
		}
		return false
	}},
	{family: "per-plugin tables", match: func(slug string) bool {
		return strings.HasPrefix(slug, "plugin-notification-codes:")
	}},
	{family: "by-feature code sentences", match: func(slug string) bool {
		return strings.HasPrefix(slug, "feature-codes:")
	}},
	{family: "plugin trait matrix", match: func(slug string) bool { return slug == "plugin-trait-matrix" }},
	{family: "ADR count", match: func(slug string) bool { return slug == "adr-count" }},
	{family: "term-window tables", match: func(slug string) bool {
		return strings.HasPrefix(slug, "term-windows:")
	}},
	{family: "per-term fields", match: func(slug string) bool {
		return strings.HasPrefix(slug, "term:")
	}},
	{family: "joined term windows", match: func(slug string) bool {
		return strings.HasPrefix(slug, "term-window-days:")
	}},
	{family: "joined minimum-data values", match: func(slug string) bool {
		return strings.HasPrefix(slug, "term-min-data:")
	}},
	{family: "joined decay values", match: func(slug string) bool {
		return strings.HasPrefix(slug, "term-decay:")
	}},
	{family: "verification term rows", match: func(slug string) bool {
		return strings.HasPrefix(slug, "term-window-min-row:")
	}},
}

func registeredDocsgenFamilies(blocks []block) (map[string]bool, error) {
	families := map[string]bool{}
	for _, b := range blocks {
		matched := false
		for _, rule := range docsgenFamilyRules {
			if rule.match(b.slug) {
				families[rule.family] = true
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("slug %q has no authoring-doc family; add it to docsgenFamilyRules and the CONTRIBUTING.md list", b.slug)
		}
	}
	return families, nil
}

// TestContributingListsGeneratedBlockFamilies is S33-01: the author-facing
// list must be exactly the set of families the registry rewrites. Deriving
// the expected set means a new renderer cannot leave the prose stale.
func TestContributingListsGeneratedBlockFamilies(t *testing.T) {
	registered, err := registeredDocsgenFamilies(blockRegistry(repoRoot))
	require.NoError(t, err)

	raw, err := os.ReadFile(filepath.Join(repoRoot, "CONTRIBUTING.md")) //nolint:gosec // G304: fixed repo file
	require.NoError(t, err)
	text := string(raw)
	start := strings.Index(text, "Runs `cmd/docsgen`")
	require.GreaterOrEqual(t, start, 0, "CONTRIBUTING.md lost the docsgen step")
	end := strings.Index(text[start:], "Does **not** overwrite")
	require.GreaterOrEqual(t, end, 0, "CONTRIBUTING.md lost the curated-tree boundary")
	section := text[start : start+end]

	documented := map[string]bool{}
	for _, rule := range docsgenFamilyRules {
		if strings.Contains(section, rule.family) {
			documented[rule.family] = true
		}
	}
	assert.Equal(t, registered, documented,
		"the generated-block families listed in CONTRIBUTING.md must match blockRegistry")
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

	// Derive the expected pages from the registry instead of maintaining a
	// second plugin list that can silently omit a page (quota and cluster-quota
	// were both absent from the old literal map). Kruize is the one explicit
	// exception: its legacy page documents migration, not the native trait
	// matrix, and the page has no TermProvider row.
	const legacyException = "kruize"
	require.Contains(t, byName, legacyException, "the explicit legacy exception must stay tied to a registered plugin")

	pages := make(map[string]string, len(rows)-1)
	for _, row := range rows {
		if row.Name == legacyException {
			continue
		}
		pages[row.Name] = row.Name + ".md"
	}
	require.NotEmpty(t, pages)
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
