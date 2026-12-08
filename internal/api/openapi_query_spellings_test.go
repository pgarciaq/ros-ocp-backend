package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The spelling rule (#1136).
//
// openapi.json teaches one spelling per logical parameter. Filters are taught by
// their bracket spelling (`filter[cluster]`, `filter[term]`); the flat spellings
// the API still answers (`cluster`, `cluster_uuid`, `namespace`, `term`) are
// compatibility aliases and stay out of the document, except where a route reads
// the parameter as a top-level value rather than a filter (pagination, ordering,
// units, `format`, and the object coordinate a detail route keys on).
//
// Before #1136 the document did both: 23 operations listed a flat alias beside
// the bracket spelling of the same filter (some flat entries were even described
// as "Legacy flat alias for `filter[term]`"), and 49 more taught only the flat
// form. The rule and the pinned set below are what keep the two from drifting
// apart again.

// spellingSpec is the part of openapi.json these tests read: every operation's
// parameters (a parameter may be a $ref to components.parameters) and the shared
// entries those refs point at.
type spellingSpec struct {
	Paths map[string]map[string]struct {
		Parameters []struct {
			Name string `json:"name"`
			In   string `json:"in"`
			Ref  string `json:"$ref"`
		} `json:"parameters"`
	} `json:"paths"`
	Components struct {
		Parameters map[string]struct {
			Name string `json:"name"`
			In   string `json:"in"`
		} `json:"parameters"`
	} `json:"components"`
}

func loadSpellingSpec(t *testing.T) spellingSpec {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi.json"))
	if err != nil {
		t.Fatalf("read openapi.json: %v", err)
	}
	var spec spellingSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse openapi.json: %v", err)
	}
	if len(spec.Paths) == 0 {
		t.Fatal("openapi.json has no paths")
	}
	return spec
}

// queryParameterNames resolves an operation's documented query parameter names,
// following $refs into components.parameters. An unresolvable ref fails the test:
// silently skipping it would turn the guards below into no-ops.
func (spec spellingSpec) queryParameterNames(t *testing.T, method, specPath string) []string {
	t.Helper()
	const prefix = "#/components/parameters/"
	var names []string
	for _, p := range spec.Paths[specPath][method].Parameters {
		name, in := p.Name, p.In
		if p.Ref != "" {
			shared, ok := spec.Components.Parameters[strings.TrimPrefix(p.Ref, prefix)]
			if !ok {
				t.Fatalf("%s %s documents an unresolvable $ref %q", methodUpper(method), specPath, p.Ref)
			}
			name, in = shared.Name, shared.In
		}
		if in != "" && in != "query" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// TestOpenAPI_DocumentedFiltersUseBracketSpelling is the executable half of the
// #1136 answer: canonical-only. A documented flat alias of a filter is the
// "document does both" defect — a client cannot tell whether the flat spelling
// is contract or compatibility. The route vocabulary knows which reads are
// filters (its Params/Filters split comes from the handler call graph), so the
// classification needs no per-handler grep, and the vocabulary over-approximates
// in the safe direction: a name it calls a Param is allowed flat, which can only
// make this test quieter, never wrong.
func TestOpenAPI_DocumentedFiltersUseBracketSpelling(t *testing.T) {
	spec := loadSpellingSpec(t)

	checked, topLevel := 0, 0
	var violations []string
	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	for _, specPath := range paths {
		for _, method := range []string{"get", "put", "post", "delete"} {
			if _, ok := spec.Paths[specPath][method]; !ok {
				continue
			}
			rule, ok := vocabRuleByShape(methodUpper(method), specPath)
			if !ok {
				continue // outside the gated vocabulary; TestOpenAPISpecOnlyAdvertisesAcceptedParameters still covers it
			}
			checked++
			seen := map[string]bool{}
			for _, name := range spec.queryParameterNames(t, method, specPath) {
				if seen[name] {
					violations = append(violations, fmt.Sprintf(
						"%s %s documents %q twice; an operation teaches each parameter once (#1136)",
						methodUpper(method), specPath, name))
					continue
				}
				seen[name] = true
				if rule.AcceptsParam(name) {
					topLevel++
					continue
				}
				if !rule.AcceptsFilter(name) {
					continue // not a filter this route reads; acceptance is checked by the sibling test
				}
				violations = append(violations, fmt.Sprintf(
					"%s %s documents the flat filter %q; teach it as %q (#1136)",
					methodUpper(method), specPath, name, "filter["+filterFieldName(name)+"]"))
			}
		}
	}

	// Guards: an empty or registry-less walk must not read as a clean document.
	t.Logf("checked %d operations, %d top-level parameters", checked, topLevel)
	if checked < 40 {
		t.Fatalf("checked only %d documented operations against the route vocabulary; the join collapsed", checked)
	}
	if topLevel < 10 {
		t.Fatalf("found only %d documented top-level parameters; the filter branch may be swallowing everything", topLevel)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("openapi.json still teaches flat filter spellings (%d):\n  %s\n\n"+
			"The answer on #1136 is canonical-only: a filter is documented once, in bracket form. "+
			"The flat alias keeps working at runtime but is not part of the document.",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// filterFieldName maps a flat filter spelling to the field the bracket form
// names: namespace is an alias of project, cluster_uuid of cluster, node_name of
// node (internal/api/queryparams.FilterParamNames owns the runtime aliases).
func filterFieldName(name string) string {
	switch name {
	case "namespace":
		return "project"
	case "cluster_uuid":
		return "cluster"
	case "node_name":
		return "node"
	}
	return name
}

// TestOpenAPI_DetailRoutesDocumentTheSameProjectionFilters pins the inconsistency
// that showed #1136 was undecided: /hcp/{recommendation-id} documented
// filter[term] and filter[engine], /{recommendation-id} did not, although both
// handlers fold the detail the same way (GetRecommendationSetWithFallback and
// GetHCPRecommendationSet both call enrichNativeDetail with listResponseOptions,
// which reads the term include filter and CollectEngineFilterValues).
func TestOpenAPI_DetailRoutesDocumentTheSameProjectionFilters(t *testing.T) {
	spec := loadSpellingSpec(t)

	for _, specPath := range []string{
		"/recommendations/openshift/{recommendation-id}",
		"/recommendations/openshift/hcp/{recommendation-id}",
	} {
		names := spec.queryParameterNames(t, "get", specPath)
		for _, want := range []string{"filter[engine]", "filter[term]"} {
			if !slices.Contains(names, want) {
				t.Errorf("%s does not document %q, but the handler folds the detail by it "+
					"(listResponseOptions -> IncludeTermFilterValues / CollectEngineFilterValues) (#1136); documented: %v",
					specPath, want, names)
			}
		}
	}
}

// openAPIQuerySpellingsGolden is the pinned query-parameter set per operation.
//
// The answer on #1136 is canonical-only, and a rule is only worth the mechanism
// that holds it: this pin turns every spelling change into a reviewed one. It is
// a golden, not a derivation — the vocabulary may name a key a handler ignores,
// so the document's set is authored and this file records it.
const openAPIQuerySpellingsGolden = "testdata/openapi_query_parameters.golden"

// TestOpenAPI_QueryParameterSpellingsArePinned fails when an operation's
// documented query-parameter set changes without the golden being updated.
//
// Regenerate deliberately with:
//
//	UPDATE_OPENAPI_SPELLINGS=1 go test ./internal/api/ -run TestOpenAPI_QueryParameterSpellingsArePinned
func TestOpenAPI_QueryParameterSpellingsArePinned(t *testing.T) {
	spec := loadSpellingSpec(t)

	pinned := map[string]string{}
	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, specPath := range paths {
		for _, method := range []string{"get", "put", "post", "delete"} {
			if _, ok := spec.Paths[specPath][method]; !ok {
				continue
			}
			names := spec.queryParameterNames(t, method, specPath)
			if len(names) == 0 {
				continue
			}
			pinned[methodUpper(method)+" "+specPath] = strings.Join(names, ", ")
		}
	}
	if len(pinned) < 40 {
		t.Fatalf("only %d operations document query parameters; the pin would guard almost nothing", len(pinned))
	}

	rendered := renderOpenAPIQuerySpellings(pinned)

	if os.Getenv("UPDATE_OPENAPI_SPELLINGS") == "1" {
		if err := os.WriteFile(openAPIQuerySpellingsGolden, []byte(rendered), 0o600); err != nil {
			t.Fatalf("update golden: %v", err)
		}
		t.Logf("updated %s (%d operations)", openAPIQuerySpellingsGolden, len(pinned))
		return
	}

	raw, err := os.ReadFile(openAPIQuerySpellingsGolden)
	if err != nil {
		t.Fatalf("read pinned spellings: %v\n\nCreate it with UPDATE_OPENAPI_SPELLINGS=1 go test ./internal/api/ -run TestOpenAPI_QueryParameterSpellingsArePinned",
			err)
	}
	var drift []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, ok := strings.Cut(line, " | ")
		if !ok {
			t.Fatalf("pinned line %q is not \"METHOD path | spellings\"", line)
		}
		seen[key] = true
		got, present := pinned[key]
		if !present {
			drift = append(drift, fmt.Sprintf("%s: operation gone from openapi.json", key))
			continue
		}
		if got != value {
			added, removed := diffSpellings(got, value), diffSpellings(value, got)
			if added == "" && removed == "" {
				drift = append(drift, fmt.Sprintf("%s: order or duplication changed (pinned %q, now %q)", key, value, got))
				continue
			}
			var parts []string
			if added != "" {
				parts = append(parts, "added "+added)
			}
			if removed != "" {
				parts = append(parts, "removed "+removed)
			}
			drift = append(drift, key+": "+strings.Join(parts, "; "))
		}
	}
	for key := range pinned {
		if !seen[key] {
			drift = append(drift, fmt.Sprintf("%s: new operation with spellings %q", key, pinned[key]))
		}
	}
	sort.Strings(drift)
	if len(drift) > 0 {
		t.Fatalf("the documented query-parameter spellings changed and %s is stale (%d operations):\n  %s\n\n"+
			"Filters are taught by their bracket spelling only (#1136). Review each change, then regenerate:\n"+
			"  UPDATE_OPENAPI_SPELLINGS=1 go test ./internal/api/ -run TestOpenAPI_QueryParameterSpellingsArePinned",
			openAPIQuerySpellingsGolden, len(drift), strings.Join(drift, "\n  "))
	}
}

// renderOpenAPIQuerySpellings writes the golden deterministically, one operation
// per line, so a diff names the operation that changed.
func renderOpenAPIQuerySpellings(pinned map[string]string) string {
	keys := make([]string, 0, len(pinned))
	for key := range pinned {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, key := range keys {
		b.WriteString(key)
		b.WriteString(" | ")
		b.WriteString(pinned[key])
		b.WriteString("\n")
	}
	return b.String()
}

// diffSpellings returns the names in a that are absent from b, comma-joined.
// It counts occurrences, so a second copy of a documented name is drift too.
func diffSpellings(a, b string) string {
	count := map[string]int{}
	for _, name := range strings.Split(b, ", ") {
		count[name]++
	}
	var out []string
	for _, name := range strings.Split(a, ", ") {
		if name == "" {
			continue
		}
		if count[name] > 0 {
			count[name]--
			continue
		}
		out = append(out, name)
	}
	return strings.Join(out, ", ")
}
