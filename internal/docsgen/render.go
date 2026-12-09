package docsgen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins" // register production plugins
)

// PluginRow is one generated plugin-registry row.
type PluginRow struct {
	Name          string
	CSVIngestor   bool
	IngestHook    bool
	APIProvider   bool
	APIEnricher   bool
	Retention     bool
	Terms         []string
	MaxWindowDays int
	// TermWindows is the plugin's default table, in order, from the same
	// TermProvider the engines resolve through (ADR-0346). The docs render it
	// rather than restating it (#1154).
	TermWindows []TermWindowRow
}

// TermWindowRow is one term of a plugin's default table.
type TermWindowRow struct {
	Name               string
	WindowDays         int
	MinDataDays        int
	DecayHalfLifeHours float64
}

// PluginRows returns the registered production plugins, sorted by name.
func PluginRows() ([]PluginRow, error) {
	all := plugin.All()
	if len(all) == 0 {
		return nil, fmt.Errorf("no plugins registered; the blank imports in internal/plugins are missing")
	}
	rows := make([]PluginRow, 0, len(all))
	for _, p := range all {
		row := PluginRow{Name: p.Name()}
		_, row.CSVIngestor = p.(plugin.CSVIngestor)
		_, row.IngestHook = p.(plugin.IngestHook)
		_, row.APIProvider = p.(plugin.APIProvider)
		_, row.APIEnricher = p.(plugin.APIEnricher)
		_, row.Retention = p.(plugin.RetentionProvider)
		if terms, ok := p.(plugin.TermProvider); ok {
			for _, term := range terms.DefaultTerms() {
				row.Terms = append(row.Terms, term.Name)
				row.TermWindows = append(row.TermWindows, TermWindowRow{
					Name:               term.Name,
					WindowDays:         term.WindowDays,
					MinDataDays:        term.MinDataDays,
					DecayHalfLifeHours: term.DecayHalfLifeHours,
				})
			}
			row.MaxWindowDays = terms.MaxWindowDays()
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows, nil
}

// RenderNotificationTable renders the operator-facing catalog table: every row
// the code defines, with the curated remediation from the overlay.
func RenderNotificationTable(cat *Catalog, _ []PluginRow) (string, error) {
	var b strings.Builder
	b.WriteString("| Code | Severity | Area | Summary | What to do |\n")
	b.WriteString("|------|----------|------|---------|------------|\n")
	for _, c := range cat.Codes {
		fmt.Fprintf(&b, "| %d | %s | %s | %s | %s |\n",
			c.Num, mdCell(c.Severity), mdCell(c.AreaDisplay()), mdCell(c.Message), mdCell(orDash(c.What)))
	}
	return b.String(), nil
}

// RenderInternalTable renders the developer-facing master table. Emitters and
// trigger conditions stay in the per-code detail sections below it.
func RenderInternalTable(cat *Catalog, _ []PluginRow) (string, error) {
	var b strings.Builder
	b.WriteString("| Code | DB name | Severity | Plugin | Emitted? |\n")
	b.WriteString("|------|---------|----------|--------|----------|\n")
	for _, c := range cat.Codes {
		emitted := "Yes"
		if c.Reserved {
			emitted = "**No**"
		}
		fmt.Fprintf(&b, "| %d | `%s` | %s | %s | %s |\n",
			c.Num, c.Name, mdCell(c.Severity), mdCell(c.AreaDisplay()), emitted)
	}
	return b.String(), nil
}

// RenderPluginCodes renders one plugin page's notification-code section: the
// code set `filter[plugin]=<name>` returns, then one row per code. Code, name,
// severity and the reserved marker are code facts; the Meaning cell is the
// curated trigger text for that plugin from
// docs/docsgen/notification-guidance.yaml when it has one, otherwise the
// catalog message.
func RenderPluginCodes(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return func(cat *Catalog, _ []PluginRow) (string, error) {
		want := cat.PluginCodes[pluginName]
		if len(want) == 0 {
			return "", fmt.Errorf("plugin %q has no catalog codes", pluginName)
		}
		selected := make(map[int16]struct{}, len(want))
		for _, code := range want {
			selected[code] = struct{}{}
		}
		curated := cat.PluginGuidance[pluginName]
		var codes []string
		var b strings.Builder
		b.WriteString("| Code | Name | Severity | Meaning |\n")
		b.WriteString("|------|------|----------|---------|\n")
		for _, c := range cat.Codes {
			if _, ok := selected[c.Num]; !ok {
				continue
			}
			codes = append(codes, fmt.Sprintf("%d", c.Num))
			meaning := curated[c.Num]
			if meaning == "" {
				meaning = c.Message
			}
			if c.Reserved {
				meaning = "*Reserved — not emitted today.* " + meaning
			}
			fmt.Fprintf(&b, "| %d | `%s` | %s | %s |\n", c.Num, c.Name, mdCell(c.Severity), mdCell(meaning))
		}
		return fmt.Sprintf("`filter[plugin]=%s` returns codes **%s**.\n\n%s",
			pluginName, strings.Join(codes, ", "), b.String()), nil
	}
}

// RenderCatalogExample renders a real API response example (count and rows from
// the catalog) for one filter value, so the documented `meta.count` cannot
// disagree with the service.
func RenderCatalogExample(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return func(cat *Catalog, _ []PluginRow) (string, error) {
		want := cat.PluginCodes[pluginName]
		if len(want) == 0 {
			return "", fmt.Errorf("plugin %q has no catalog codes", pluginName)
		}
		selected := make(map[int16]struct{}, len(want))
		for _, code := range want {
			selected[code] = struct{}{}
		}
		type entry struct {
			Code        int16  `json:"code"`
			Name        string `json:"name"`
			Severity    string `json:"severity"`
			Description string `json:"description"`
		}
		type response struct {
			Meta struct {
				Count int `json:"count"`
			} `json:"meta"`
			Data []entry `json:"data"`
		}
		var resp response
		for _, c := range cat.Codes {
			if _, ok := selected[c.Num]; !ok {
				continue
			}
			resp.Data = append(resp.Data, entry{
				Code:        c.Num,
				Name:        c.Name,
				Severity:    c.Severity,
				Description: c.Message,
			})
		}
		resp.Meta.Count = len(resp.Data)
		encoded, err := json.MarshalIndent(resp, "", "  ")
		if err != nil {
			return "", err
		}
		return "```json\n" + string(encoded) + "\n```", nil
	}
}

// RenderPluginFilterList renders the filter[plugin] value enum from the same
// map the endpoint keys on.
func RenderPluginFilterList(cat *Catalog, _ []PluginRow) (string, error) {
	names := make([]string, 0, len(cat.PluginCodes))
	for name := range cat.PluginCodes {
		names = append(names, name)
	}
	sort.Strings(names)
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, "`"+name+"`")
	}
	return strings.Join(quoted, ", "), nil
}

// RenderTraitMatrix renders the plugin list with the traits each plugin's type
// implements — adding a plugin to internal/plugins adds its row here.
func RenderTraitMatrix(_ *Catalog, rows []PluginRow) (string, error) {
	var b strings.Builder
	b.WriteString("| Plugin | CSVIngestor | IngestHook | APIProvider | APIEnricher | RetentionProvider | TermProvider |\n")
	b.WriteString("|--------|:-----------:|:----------:|:-----------:|:-----------:|:-----------------:|:------------:|\n")
	for _, r := range rows {
		terms := ""
		if len(r.Terms) > 0 {
			terms = fmt.Sprintf("✓ (max %dd)", r.MaxWindowDays)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s |\n",
			r.Name, tick(r.CSVIngestor), tick(r.IngestHook), tick(r.APIProvider),
			tick(r.APIEnricher), tick(r.Retention), terms)
	}
	return b.String(), nil
}

// RenderTermWindows renders a plugin's default term table (window, minimum
// data, decay) from the TermProvider the engine also resolves through, so a
// docs table cannot drift from the code (#1154).
func RenderTermWindows(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return func(_ *Catalog, rows []PluginRow) (string, error) {
		row, err := pluginRow(rows, pluginName)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString("| Term | Window | Min data days | Decay half-life |\n")
		b.WriteString("|------|--------|---------------|-----------------|\n")
		for _, t := range row.TermWindows {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n",
				t.Name, dayCount(t.WindowDays), dayCount(t.MinDataDays), decayCell(t.DecayHalfLifeHours))
		}
		return b.String(), nil
	}
}

// Term-field identifiers used by RenderTermField and the inline renderers.
const (
	TermFieldWindow  = "window"
	TermFieldMinData = "min_data"
	TermFieldDecay   = "decay"
)

// RenderTermWindowDays renders one family's window days inline, for the pages
// that quote the values inside a table cell or a sentence.
func RenderTermWindowDays(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return termFieldInline(pluginName, TermFieldWindow, "window days")
}

// RenderTermMinData renders one family's minimum data days inline.
func RenderTermMinData(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return termFieldInline(pluginName, TermFieldMinData, "minimum data days")
}

// RenderTermDecay renders one family's decay half-lives inline, in hours.
func RenderTermDecay(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return termFieldInline(pluginName, TermFieldDecay, "decay half-life")
}

// RenderTermField renders one term's one field as a single value — the shape a
// settings table needs, where each row documents one env var and its default
// (a per-cell block on the configurability page, #1154). The term is the env
// var's ordinal name (`short`), which is not the display name for every family
// (VM's are `short_term`), so the lookup strips the suffix instead of comparing
// spellings.
func RenderTermField(pluginName, field, term string) func(*Catalog, []PluginRow) (string, error) {
	return func(_ *Catalog, rows []PluginRow) (string, error) {
		row, err := pluginRow(rows, pluginName)
		if err != nil {
			return "", err
		}
		for _, t := range row.TermWindows {
			if strings.TrimSuffix(t.Name, "_term") == term {
				return termFieldValue(t, field)
			}
		}
		return "", fmt.Errorf("plugin %q carries no term %q, so it has no %s to render", pluginName, term, field)
	}
}

// RenderTermWindowMinRow renders a matrix table's "window / min data" cells for
// one plugin family, one cell per term, joined by the table's column separator.
// It exists for the verification runbook, whose expected-value row is the same
// fact as the table above it: a hand-typed copy there misleads a verification
// run when a default moves (#1154).
func RenderTermWindowMinRow(pluginName string) func(*Catalog, []PluginRow) (string, error) {
	return func(_ *Catalog, rows []PluginRow) (string, error) {
		row, err := pluginRow(rows, pluginName)
		if err != nil {
			return "", err
		}
		if len(row.TermWindows) == 0 {
			return "", fmt.Errorf("plugin %q carries no terms, so it has no window/min-data row to render", pluginName)
		}
		cells := make([]string, 0, len(row.TermWindows))
		for _, t := range row.TermWindows {
			cells = append(cells, fmt.Sprintf("%d / %d", t.WindowDays, t.MinDataDays))
		}
		return strings.Join(cells, " | "), nil
	}
}

func termFieldValue(t TermWindowRow, field string) (string, error) {
	switch field {
	case TermFieldWindow:
		return strconv.Itoa(t.WindowDays), nil
	case TermFieldMinData:
		return strconv.Itoa(t.MinDataDays), nil
	case TermFieldDecay:
		if t.DecayHalfLifeHours == 0 {
			return "0", nil
		}
		return strconv.FormatFloat(t.DecayHalfLifeHours, 'f', -1, 64), nil
	default:
		return "", fmt.Errorf("unknown term field %q", field)
	}
}

func termFieldInline(
	pluginName, field, description string,
) func(*Catalog, []PluginRow) (string, error) {
	return func(_ *Catalog, rows []PluginRow) (string, error) {
		row, err := pluginRow(rows, pluginName)
		if err != nil {
			return "", err
		}
		if len(row.TermWindows) == 0 {
			return "", fmt.Errorf("plugin %q carries no terms, so it has no %s to render", pluginName, description)
		}
		parts := make([]string, 0, len(row.TermWindows))
		for _, t := range row.TermWindows {
			v, err := termFieldValue(t, field)
			if err != nil {
				return "", err
			}
			parts = append(parts, v)
		}
		return strings.Join(parts, " / "), nil
	}
}

func pluginRow(rows []PluginRow, name string) (PluginRow, error) {
	for _, r := range rows {
		if r.Name == name {
			return r, nil
		}
	}
	return PluginRow{}, fmt.Errorf("plugin %q is not registered", name)
}

func dayCount(days int) string {
	if days == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", days)
}

func decayCell(hours float64) string {
	if hours == 0 {
		return "none"
	}
	if int(hours)%24 == 0 {
		return fmt.Sprintf("%.0f h (%.0f d)", hours, hours/24)
	}
	return fmt.Sprintf("%.0f h", hours)
}

// RenderADRCount renders the number of ADR files, so the page never carries a
// literal to bump by hand.
// RenderPluginCodeSentence renders the "Emitted / Reserved" sentence a feature
// section uses, unioned over the given plugins, so the prose and the generated
// tables cannot disagree about which codes a surface carries.
func RenderPluginCodeSentence(plugins ...string) func(*Catalog, []PluginRow) (string, error) {
	return func(cat *Catalog, _ []PluginRow) (string, error) {
		if len(plugins) == 0 {
			return "", fmt.Errorf("no plugin given")
		}
		set := map[int16]struct{}{}
		for _, plugin := range plugins {
			codes, ok := cat.PluginCodes[plugin]
			if !ok {
				return "", fmt.Errorf("plugin %q has no catalog codes", plugin)
			}
			for _, code := range codes {
				set[code] = struct{}{}
			}
		}
		var emitted, reserved []int16
		for _, c := range cat.Codes {
			if _, ok := set[c.Num]; !ok {
				continue
			}
			if c.Reserved {
				reserved = append(reserved, c.Num)
				continue
			}
			emitted = append(emitted, c.Num)
		}
		out := "Emitted: " + formatRuns(emitted) + "."
		if len(reserved) > 0 {
			out += " Reserved (not emitted today): " + formatRuns(reserved) + "."
		}
		return out, nil
	}
}

// RenderReservedCodes renders the defined-but-not-emitted table from the
// overlay's reserved flag and intent text.
func RenderReservedCodes(cat *Catalog, _ []PluginRow) (string, error) {
	var b strings.Builder
	b.WriteString("| Code | Name | Intended surface |\n")
	b.WriteString("|------|------|------------------|\n")
	n := 0
	for _, c := range cat.Codes {
		if !c.Reserved {
			continue
		}
		n++
		fmt.Fprintf(&b, "| %d | `%s` | %s |\n", c.Num, c.Name, mdCell(c.Intent))
	}
	if n == 0 {
		return "", fmt.Errorf("no reserved codes marked in %s", GuidancePath)
	}
	return b.String(), nil
}

func RenderADRCount(root string) func(*Catalog, []PluginRow) (string, error) {
	return func(_ *Catalog, _ []PluginRow) (string, error) {
		entries, err := os.ReadDir(filepath.Join(root, "docs", "adr"))
		if err != nil {
			return "", err
		}
		count := 0
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if len(e.Name()) < 5 {
				continue
			}
			if e.Name()[0] >= '0' && e.Name()[0] <= '9' && e.Name()[4] == '-' {
				count++
			}
		}
		if count == 0 {
			return "", fmt.Errorf("no ADR files found under docs/adr")
		}
		return fmt.Sprintf("%d", count), nil
	}
}

// formatRuns renders sorted codes as bold runs, so a long VM or node set stays
// readable ("**18–19**, **37–69**, **82**") without a hand-written range that
// could drift.
func formatRuns(codes []int16) string {
	if len(codes) == 0 {
		return "none"
	}
	var parts []string
	start := codes[0]
	prev := codes[0]
	for _, code := range codes[1:] {
		if code == prev+1 {
			prev = code
			continue
		}
		parts = append(parts, run(start, prev))
		start, prev = code, code
	}
	parts = append(parts, run(start, prev))
	return strings.Join(parts, ", ")
}

func run(start, end int16) string {
	if start == end {
		return fmt.Sprintf("**%d**", start)
	}
	return fmt.Sprintf("**%d–%d**", start, end)
}

func tick(v bool) string {
	if v {
		return "✓"
	}
	return ""
}

func mdCell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
