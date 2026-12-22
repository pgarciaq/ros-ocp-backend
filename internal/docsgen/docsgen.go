// Package docsgen renders the reference tables that restate facts owned by Go
// code — the notification catalog, the plugin registry and the ADR count — into
// marker blocks inside the hand-maintained docs pages (#1116).
//
// The pages stay hand-written: only the text between
// <!-- docsgen:begin <slug> --> and <!-- docsgen:end <slug> --> is rewritten.
// Everything the code cannot say (operator remediation, whether a code is
// reserved, the scope nuance of a nested business-hours code) lives in
// docs/docsgen/notification-guidance.yaml, which is keyed by notification code
// so a removed code fails generation instead of leaving stale guidance behind.
package docsgen

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/redhatinsights/ros-ocp-backend/internal/notifications"
)

// GuidancePath is the curated overlay for the generated notification tables.
const GuidancePath = "docs/docsgen/notification-guidance.yaml"

// Code is one generated notification-catalog row.
type Code struct {
	Num      int16
	Name     string
	Severity string
	// Message is the API/DB description (notification_code_definitions.description).
	Message string
	// Plugins are the filter[plugin] keys that select this code, sorted.
	Plugins []string
	// Area is the display form of Plugins, overridable in the guidance overlay.
	Area string
	// What is the curated operator remediation; empty for unannotated codes.
	What string
	// Reserved marks a code with no emitter today. The code owns no such flag,
	// so the overlay carries it.
	Reserved bool
	// Intent is why a reserved code exists (the planned surface it belongs to).
	Intent string
}

// AreaDisplay renders the area cell, marking reserved codes.
func (c Code) AreaDisplay() string {
	if c.Reserved {
		return c.Area + " (reserved)"
	}
	return c.Area
}

// Catalog is the notification catalog as the docs pages render it.
type Catalog struct {
	Codes []Code
	// PluginCodes maps a filter[plugin] key to the codes it selects.
	PluginCodes map[string][]int16
	// PluginGuidance maps a plugin and code to the curated trigger text that
	// explains when that plugin emits the code. The code cannot say this: the
	// same code fires for different reasons in different plugins (code 1 is
	// "below threshold" for PVC, "less than 4 days of data" for containers).
	PluginGuidance map[string]map[int16]string
}

// guideEntry is one code's curated overlay.
type guideEntry struct {
	Area string `yaml:"area"`
	What string `yaml:"what"`
	// Reserved marks a code with no emitter today; the catalog has no such
	// flag, so the overlay carries it and the generated tables render it.
	Reserved bool `yaml:"reserved"`
	// Intent is why a reserved code exists (the planned surface it belongs to).
	// Required for every reserved code so the internal reserved table cannot
	// be a hand list that forgets a newly reserved code.
	Intent string `yaml:"intent"`
}

// overlay is the whole curated file.
type overlay struct {
	Codes map[int16]guideEntry `yaml:"codes"`
	// Plugins holds per-plugin trigger text, keyed plugin → code.
	Plugins map[string]map[int16]string `yaml:"plugins"`
}

var pluginDisplayName = map[string]string{
	"cluster-quota": "Cluster quota",
	"container":     "Container",
	"gpu":           "GPU",
	"hcp":           "HCP",
	"kruize":        "Kruize",
	"namespace":     "Namespace",
	"node":          "Node",
	"pvc":           "PVC",
	"quota":         "Quota",
	"slo":           "SLO",
	"snapshot":      "Snapshot",
	"vm":            "VM",
}

// areaPluginKeys reads the leading display-name list of an overlay area.
// Only that prefix is a plugin claim; parenthetical prose such as
// "GPU (container detail ...)" describes a response location and must not
// make container a second emitter. Multiple leading names are accepted in
// the same comma/slash form areaFor renders.
func areaPluginKeys(area string) ([]string, error) {
	head := strings.TrimSpace(area)
	if i := strings.Index(head, " ("); i >= 0 {
		head = strings.TrimSpace(head[:i])
	}
	if head == "" {
		return nil, fmt.Errorf("area is empty")
	}
	parts := strings.FieldsFunc(head, func(r rune) bool { return r == ',' || r == '/' })
	keys := make([]string, 0, len(parts))
	for _, part := range parts {
		display := strings.TrimSpace(part)
		key := ""
		for candidate, name := range pluginDisplayName {
			if name == display {
				key = candidate
				break
			}
		}
		if key == "" {
			return nil, fmt.Errorf("leading plugin name %q is not a known plugin display name", display)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// LoadCatalog builds the catalog from internal/notifications and applies the
// curated guidance overlay at root/docs/docsgen/notification-guidance.yaml.
func LoadCatalog(root string) (*Catalog, error) {
	ov, err := loadGuidance(filepath.Join(root, GuidancePath))
	if err != nil {
		return nil, err
	}
	guide := ov.Codes

	pluginCodes := notifications.PluginCatalogCodes()
	pluginsOf := map[int16][]string{}
	for plugin, codes := range pluginCodes {
		for _, code := range codes {
			pluginsOf[code] = append(pluginsOf[code], plugin)
		}
	}

	defs := make(map[int16]struct{}, len(notifications.Definitions))
	for code := range notifications.Definitions {
		defs[code] = struct{}{}
	}
	if err := validateGuidance(defs, pluginCodes, pluginsOf, ov); err != nil {
		return nil, err
	}

	codes := make([]Code, 0, len(notifications.Definitions))
	for num, def := range notifications.Definitions {
		name := notifications.CodeNames[num]
		if name == "" {
			return nil, fmt.Errorf("notification code %d has a Definitions entry but no CodeNames entry", num)
		}
		plugins := append([]string(nil), pluginsOf[num]...)
		sort.Strings(plugins)

		g := guide[num]
		area := g.Area
		if area == "" {
			area = areaFor(plugins)
		}
		what := g.What
		if what == "" && g.Reserved {
			what = "*Not emitted today*"
		}

		codes = append(codes, Code{
			Num:      num,
			Name:     name,
			Severity: def.Severity,
			Message:  def.Message,
			Plugins:  plugins,
			Area:     area,
			What:     what,
			Reserved: g.Reserved,
			Intent:   g.Intent,
		})
	}
	sort.Slice(codes, func(i, j int) bool { return codes[i].Num < codes[j].Num })

	return &Catalog{Codes: codes, PluginCodes: pluginCodes, PluginGuidance: ov.Plugins}, nil
}

// validateGuidance rejects the drift shapes the overlay could hide: guidance
// for a code the catalog no longer has (a removal left its row's text behind),
// a plugin code the catalog does not define, and per-plugin text whose plugin
// key or code does not belong to that plugin's set.
func validateGuidance(defs map[int16]struct{}, pluginCodes map[string][]int16, pluginsOf map[int16][]string, ov *overlay) error {
	var orphans []string
	for num := range ov.Codes {
		if _, ok := defs[num]; !ok {
			orphans = append(orphans, fmt.Sprintf("%d", num))
		}
	}
	if len(orphans) > 0 {
		sort.Strings(orphans)
		return fmt.Errorf("%s: guidance names notification code(s) %s that internal/notifications.Definitions no longer defines — delete the row from the overlay",
			GuidancePath, strings.Join(orphans, ", "))
	}
	var noIntent, intentNotReserved []string
	for num, g := range ov.Codes {
		switch {
		case g.Reserved && strings.TrimSpace(g.Intent) == "":
			noIntent = append(noIntent, fmt.Sprintf("%d", num))
		case !g.Reserved && strings.TrimSpace(g.Intent) != "":
			intentNotReserved = append(intentNotReserved, fmt.Sprintf("%d", num))
		}
	}
	if len(noIntent) > 0 {
		sort.Strings(noIntent)
		return fmt.Errorf("%s: reserved code(s) %s have no intent — the reserved table is generated from this flag, so state the planned surface",
			GuidancePath, strings.Join(noIntent, ", "))
	}
	if len(intentNotReserved) > 0 {
		sort.Strings(intentNotReserved)
		return fmt.Errorf("%s: code(s) %s carry an intent but are not marked reserved — the reserved table would never show them",
			GuidancePath, strings.Join(intentNotReserved, ", "))
	}

	var unknown []string
	for code := range pluginsOf {
		if _, ok := defs[code]; !ok {
			unknown = append(unknown, fmt.Sprintf("%d", code))
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("internal/notifications pluginCatalogCodes lists code(s) %s that Definitions does not define — the filter would serve a row without a name",
			strings.Join(unknown, ", "))
	}

	// area names the emitting surface. A leading display name outside the
	// code's plugin set is a stale hand-written claim, even when the rest of
	// the row still renders. Parenthetical response-location prose is ignored
	// by areaPluginKeys (for example GPU's container-detail nest).
	var areaProblems []string
	for num, g := range ov.Codes {
		if strings.TrimSpace(g.Area) == "" {
			continue
		}
		keys, err := areaPluginKeys(g.Area)
		if err != nil {
			areaProblems = append(areaProblems, fmt.Sprintf("code %d area %q: %v", num, g.Area, err))
			continue
		}
		allowed := make(map[string]bool, len(pluginsOf[num]))
		for _, plugin := range pluginsOf[num] {
			allowed[plugin] = true
		}
		for _, key := range keys {
			if allowed[key] {
				continue
			}
			actual := append([]string(nil), pluginsOf[num]...)
			sort.Strings(actual)
			areaProblems = append(areaProblems, fmt.Sprintf(
				"code %d area %q names plugin %q, but its filter[plugin] set is [%s]",
				num, g.Area, key, strings.Join(actual, ", ")))
		}
	}
	if len(areaProblems) > 0 {
		sort.Strings(areaProblems)
		return fmt.Errorf("%s: area names a plugin outside the code's emitting set: %s",
			GuidancePath, strings.Join(areaProblems, "; "))
	}

	pluginNames := make([]string, 0, len(ov.Plugins))
	for plugin := range ov.Plugins {
		pluginNames = append(pluginNames, plugin)
	}
	sort.Strings(pluginNames)
	for _, plugin := range pluginNames {
		codes, ok := pluginCodes[plugin]
		if !ok {
			return fmt.Errorf("%s: plugins.%s has trigger text but internal/notifications pluginCatalogCodes has no %q filter — remove the section or add the plugin",
				GuidancePath, plugin, plugin)
		}
		allowed := make(map[int16]struct{}, len(codes))
		for _, code := range codes {
			allowed[code] = struct{}{}
		}
		var notInSet []string
		for code := range ov.Plugins[plugin] {
			if _, ok := allowed[code]; !ok {
				notInSet = append(notInSet, fmt.Sprintf("%d", code))
			}
		}
		if len(notInSet) > 0 {
			sort.Strings(notInSet)
			return fmt.Errorf("%s: plugins.%s carries text for code(s) %s that filter[plugin]=%s does not return — the generated table would never render it",
				GuidancePath, plugin, strings.Join(notInSet, ", "), plugin)
		}
	}
	return nil
}

func loadGuidance(path string) (*overlay, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed path inside the repo
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", GuidancePath, err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	var ov overlay
	if err := dec.Decode(&ov); err != nil {
		return nil, fmt.Errorf("parse %s: %w", GuidancePath, err)
	}
	if ov.Codes == nil {
		return nil, fmt.Errorf("%s: no codes section — the overlay must key remediation by notification code", GuidancePath)
	}
	return &ov, nil
}

func areaFor(plugins []string) string {
	if len(plugins) == 0 {
		return "—"
	}
	names := make([]string, 0, len(plugins))
	for _, p := range plugins {
		if display, ok := pluginDisplayName[p]; ok {
			names = append(names, display)
			continue
		}
		names = append(names, p)
	}
	return strings.Join(names, ", ")
}
