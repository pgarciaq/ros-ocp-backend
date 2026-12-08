package docsgen

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
