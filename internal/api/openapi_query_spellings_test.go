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

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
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

// spellingParameter is the part of one documented parameter the guards read.
type spellingParameter struct {
	Name        string   `json:"name"`
	In          string   `json:"in"`
	Ref         string   `json:"$ref"`
	Description string   `json:"description"`
	FlatAliases []string `json:"x-flat-aliases"`
	Schema      struct {
		Enum []string `json:"enum"`
	} `json:"schema"`
}

// spellingSpec is the part of openapi.json these tests read: every operation's
// parameters (a parameter may be a $ref to components.parameters) and the shared
// entries those refs point at.
type spellingSpec struct {
	Paths map[string]map[string]struct {
		Parameters []spellingParameter `json:"parameters"`
	} `json:"paths"`
	Components struct {
		Parameters map[string]spellingParameter `json:"parameters"`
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

// TestOpenAPI_DocumentedSpellingsMatchVocabulary is #1193's guard A: the bracket
// spellings an operation documents are exactly the ones the route vocabulary
// says the route accepts.
//
// It replaces #1136's guard, which compared the document with the document. That
// guard could only fail when a flat spelling appeared, so 160 filter keys a
// handler read and the gate accepted were absent from the document and nothing
// reported it (#1193). The route vocabulary is the second source here: it is the
// table the gate enforces at runtime, so a key it lists and the document omits
// is a contract a client cannot discover, and a key the document lists and it
// does not is a documented filter that answers 400.
//
// Mutation: delete a `filter[...]` entry from an operation — the vocabulary still
// lists it and this names the operation and the key. Add a parameter the route
// does not accept — the reverse comparison names it.
func TestOpenAPI_DocumentedSpellingsMatchVocabulary(t *testing.T) {
	spec := loadSpellingSpec(t)

	checked := 0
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
				continue // outside the gated vocabulary; the coverage test is what catches that
			}
			checked++
			op := methodUpper(method) + " " + specPath

			// One row per spelling: a set comparison cannot see a parameter
			// documented twice, and a duplicated row is how a sweep that both
			// restores a flat row and keeps an old one hides.
			names := spec.queryParameterNames(t, method, specPath)
			seenNames := map[string]bool{}
			var documentedFilters, documentedGroupBy, documentedExcludes []string
			for _, name := range names {
				if seenNames[name] {
					violations = append(violations, fmt.Sprintf(
						"%s documents %q twice; an operation teaches each parameter once", op, name))
					continue
				}
				seenNames[name] = true
				switch {
				case strings.HasPrefix(name, "filter["):
					documentedFilters = append(documentedFilters, bracketField(name))
				case strings.HasPrefix(name, "group_by["):
					documentedGroupBy = append(documentedGroupBy, bracketField(name))
				case strings.HasPrefix(name, "exclude["):
					documentedExcludes = append(documentedExcludes, bracketField(name))
				}
			}

			violations = append(violations, requireCanonicalSpelling(op, "filter", documentedFilters, rule.Filters)...)
			violations = append(violations, requireCanonicalSpelling(op, "group_by", documentedGroupBy, rule.GroupBy)...)
			if rule.Tags && !slices.Contains(documentedFilters, tagFamilyField) {
				violations = append(violations, op+" accepts filter[tag:<key>] but documents no tag filter example")
			}
			acceptsFilter := func(field string) bool {
				return field == tagFamilyField && rule.Tags || rule.AcceptsFilter(field)
			}
			violations = append(violations, rejectUnacceptedSpellings(op, "filter", documentedFilters, acceptsFilter)...)
			violations = append(violations, rejectUnacceptedSpellings(op, "group_by", documentedGroupBy, rule.AcceptsGroupBy)...)
			violations = append(violations, rejectUnacceptedSpellings(op, "exclude", documentedExcludes, rule.AcceptsFilter)...)
		}
	}

	// An empty or vocabulary-less walk must not read as a clean document.
	if checked < 40 {
		t.Fatalf("checked only %d documented operations against the route vocabulary; the join collapsed", checked)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("the document and the route vocabulary disagree on %d spelling(s):\n  %s\n\n"+
			"The gate rejects a bracket key the vocabulary does not list (400) and a client cannot "+
			"discover a key the document omits. Teach the key in openapi.json and, if the handler "+
			"does not read it, drop it from internal/api/queryvocab/vocab.go (#1193).",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// TestOpenAPI_VocabularyFormatIsDocumented is the reverse of the
// document-to-vocabulary joins above. The gate accepts `format` wherever the
// route vocabulary lists it, so a route may not omit it from the published
// contract: a spec-driven client cannot discover the CSV export.
//
// Mutation: remove the `format` parameter from any listed operation — the
// failure names that operation.
func TestOpenAPI_VocabularyFormatIsDocumented(t *testing.T) {
	spec := loadSpellingSpec(t)

	// Index documented operations by the same normalized route shape the
	// vocabulary join uses. Iterating queryvocab.Keys() below is what makes the
	// implication vocabulary => document rather than document => vocabulary.
	specByShape := make(map[string]string, len(spec.Paths))
	for specPath, item := range spec.Paths {
		for method := range item {
			switch method {
			case "get", "put", "post", "delete":
			default:
				continue
			}
			key := methodUpper(method) + " " + routeShape("/api/cost-management/v1"+specPath)
			if previous, exists := specByShape[key]; exists {
				t.Fatalf("spec operations %s and %s %s share route shape %q",
					previous, methodUpper(method), specPath, key)
			}
			specByShape[key] = specPath
		}
	}

	accepting := 0
	var violations []string
	for _, key := range queryvocab.Keys() {
		method, routePath := splitRouteKey(t, key)
		rule := queryvocab.Routes[key]
		if method != "GET" || !rule.AcceptsParam("format") {
			continue
		}
		accepting++

		specPath, ok := specByShape[method+" "+routeShape(routePath)]
		if !ok {
			violations = append(violations, fmt.Sprintf(
				"%s %s accepts format in queryvocab but openapi.json has no such operation",
				method, routePath))
			continue
		}
		if !slices.Contains(spec.queryParameterNames(t, "get", specPath), "format") {
			violations = append(violations, fmt.Sprintf(
				"%s %s accepts format in queryvocab but openapi.json does not document the query parameter",
				method, specPath))
		}
	}

	// The 27 is the current vocabulary census. A floor keeps a route-shape or
	// vocabulary regression from passing by inspecting almost nothing.
	if accepting < 27 {
		t.Fatalf("only %d vocabulary routes accept format; the reverse census collapsed", accepting)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("the vocabulary and document disagree on %d format parameter(s):\n  %s\n\n"+
			"Every route whose vocabulary lists format must document json/csv so a spec-driven client can discover the export (#1223).",
			len(violations), strings.Join(violations, "\n  "))
	}
}

const csvWindowFormatDescription = "Response format. `csv` streams the whole filtered set up to RECORD_LIMIT_CSV and ignores `offset`."

// TestOpenAPI_CSVFormatParametersCarryWindowContract pins the shared CSV
// contract on the eleven operations whose format parameter was missing. The
// generic census above deliberately checks presence only; this slice checks the
// details acceptance requires without re-documenting older format parameters
// whose prose predates the CSV window contract.
func TestOpenAPI_CSVFormatParametersCarryWindowContract(t *testing.T) {
	spec := loadSpellingSpec(t)

	for _, specPath := range []string{
		"/openshift/namespace/recommendations",
		"/recommendations/openshift/cluster-quota",
		"/recommendations/openshift/gpu/mig",
		"/recommendations/openshift/gpu/timeslicing",
		"/recommendations/openshift/machinesets",
		"/recommendations/openshift/namespace",
		"/recommendations/openshift/pvcs",
		"/recommendations/openshift/quota",
		"/recommendations/openshift/savings-summary",
		"/recommendations/openshift/snapshots",
		"/recommendations/openshift/vms/{vm_name}/history",
	} {
		t.Run(specPath, func(t *testing.T) {
			matches := 0
			for _, parameter := range spec.Paths[specPath]["get"].Parameters {
				if parameter.Name != "format" {
					continue
				}
				matches++
				if parameter.In != "query" {
					t.Errorf("format has in=%q; want query", parameter.In)
				}
				if !slices.Equal(parameter.Schema.Enum, []string{"json", "csv"}) {
					t.Errorf("format enum = %v; want [json csv]", parameter.Schema.Enum)
				}
				if parameter.Description != csvWindowFormatDescription {
					t.Errorf("format description = %q; want %q", parameter.Description, csvWindowFormatDescription)
				}
			}
			if matches != 1 {
				t.Errorf("GET %s documents %d format parameters; want exactly one", specPath, matches)
			}
		})
	}
}

// tagFamilyField is how a tag filter appears in both tables: the document names
// a concrete key (filter[tag:environment]) because an example is what a reader
// can copy, while the vocabulary names the family once.
const tagFamilyField = "tag:*"

// bracketField returns the field a bracket parameter names, folding a concrete
// tag key onto the tag family.
func bracketField(name string) string {
	_, inner, ok := strings.Cut(name, "[")
	if !ok {
		return name
	}
	field := strings.TrimSuffix(inner, "]")
	if strings.HasPrefix(field, "tag:") {
		return tagFamilyField
	}
	if rest, isExact := strings.CutPrefix(field, exactPrefix); isExact {
		return rest
	}
	return field
}

// exactPrefix is the `filter[exact:<name>]` spelling: the vocabulary models a
// filter family, and the exact form is one of the four spellings it accepts.
const exactPrefix = "exact:"

// requireCanonicalSpelling reports each accepted field whose canonical spelling
// the document does not teach. A field may also be documented under an alias
// (filter[namespace] for project) — that is the compatibility surface and is
// allowed — but the canonical spelling has to be there, or a client reading the
// document cannot discover the filter the gate enforces.
func requireCanonicalSpelling(op, family string, documented, accepted []string) []string {
	var out []string
	for _, field := range accepted {
		if !slices.Contains(documented, field) {
			out = append(out, fmt.Sprintf("%s accepts %s[%s] but does not document it", op, family, field))
		}
	}
	return out
}

// rejectUnacceptedSpellings reports documented bracket keys the route does not
// accept, after folding the `exact:` prefix (an accepted spelling of the same
// family) and aliases. A documented filter that answers 400 is a worse contract
// than a missing one.
func rejectUnacceptedSpellings(op, family string, documented []string, accepted func(string) bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, field := range documented {
		if seen[field] {
			continue
		}
		seen[field] = true
		if !accepted(field) {
			out = append(out, fmt.Sprintf("%s documents %s[%s], which the route does not accept", op, family, field))
		}
	}
	return out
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

// documentedParameter is one query parameter an operation documents, with any
// $ref resolved, so the guards below read the description and the extensions
// the shared entry carries.
type documentedParameter struct {
	name        string
	description string
	flatAliases []string
}

// documentedQueryParameters resolves an operation's documented query
// parameters, following $refs into components.parameters. An unresolvable ref
// fails the test rather than vanishing from the walk.
func (spec spellingSpec) documentedQueryParameters(t *testing.T, method, specPath string) []documentedParameter {
	t.Helper()
	const prefix = "#/components/parameters/"
	var out []documentedParameter
	for _, p := range spec.Paths[specPath][method].Parameters {
		param := documentedParameter{name: p.Name, description: p.Description, flatAliases: p.FlatAliases}
		if p.Ref != "" {
			shared, ok := spec.Components.Parameters[strings.TrimPrefix(p.Ref, prefix)]
			if !ok {
				t.Fatalf("%s %s documents an unresolvable $ref %q", methodUpper(method), specPath, p.Ref)
			}
			param = documentedParameter{name: shared.Name, description: shared.Description, flatAliases: shared.FlatAliases}
		}
		if in := spec.parameterIn(p); in != "" && in != "query" {
			continue
		}
		out = append(out, param)
	}
	return out
}

// parameterIn returns the `in` of a documented parameter after $ref
// resolution.
func (spec spellingSpec) parameterIn(p spellingParameter) string {
	if p.Ref == "" {
		return p.In
	}
	shared, ok := spec.Components.Parameters[strings.TrimPrefix(p.Ref, "#/components/parameters/")]
	if !ok {
		return ""
	}
	return shared.In
}

// flatCompatibilityPrefix opens the description of a compatibility flat row:
// "Compatibility spelling of `filter[container]` for clients written against
// the pre-bracket API; ...".
const flatCompatibilityPrefix = "Compatibility spelling of `"

// flatCompatibilityField reads the bracket parameter a flat row claims to
// spell. A flat row that does not carry the sentence is not a compatibility
// spelling (pagination, ordering, units, format, detail coordinates) and is
// skipped by the guard.
func flatCompatibilityField(description string) (string, bool) {
	start := strings.Index(description, flatCompatibilityPrefix)
	if start < 0 {
		return "", false
	}
	rest := description[start+len(flatCompatibilityPrefix):]
	end := strings.Index(rest, "`")
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// bracketInner returns the field `filter[x]` names, or "" for a parameter that
// is not a filter.
func bracketInner(name string) string {
	inner, ok := strings.CutPrefix(name, "filter[")
	if !ok {
		return ""
	}
	return strings.TrimSuffix(inner, "]")
}

// TestOpenAPI_FlatAliasesMatchDocumentedFlatParameters is the flat half of
// #1193's spelling guard (decision 3c: the flat rows #1136 deleted are back, and
// the bracket entry declares the legacy words whose spelling differs).
//
// Two kinds of documentation describe the same accepted spellings, and each can
// be wrong on its own:
//
//   - the flat row ("Compatibility spelling of `filter[cluster]` ...") is what a
//     client reading the operation can copy;
//   - x-flat-aliases on the bracket entry is what a client reading the filter
//     learns: `filter[cluster]` also answers to `cluster` and `cluster_uuid`.
//
// The guard joins both to the runtime resolver (queryparams.FilterParamNames),
// which is the source that decides what actually works. Declaring a word the
// resolver does not bind promises a spelling that answers 404-in-effect (the key
// is simply ignored), so the declaration is checked against it rather than
// against itself. The three rules:
//
//  1. every declared alias is bound by the resolver for that field, and the
//     field's own word is declared only where the operation documents its flat
//     row — a declaration cannot outlive the row it describes;
//  2. a flat row whose word differs from the field (`namespace` for `project`)
//     must be declared on the bracket entry, and a filter family with legacy
//     words must declare the full set the resolver binds — half a set teaches
//     one alias and hides the other;
//  3. the bracket half exists on the same operation, so deleting one half
//     cannot leave the other standing alone.
//
// The pinned spellings golden catches a removed flat row as a whole-document
// diff; this guard says which two rows disagree and why, which is the part a
// reader can act on.
//
// Mutation: delete `x-flat-aliases` from an entry that declares `namespace` —
// rule 2 names the operation and the missing alias. Rename a flat row to a word
// the resolver does not bind — rule 1 names it. Delete a flat row whose word is
// the field itself while the entry still declares it — rule 1 names it.
func TestOpenAPI_FlatAliasesMatchDocumentedFlatParameters(t *testing.T) {
	spec := loadSpellingSpec(t)

	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var violations []string
	flatRows, declarations := 0, 0
	for _, specPath := range paths {
		for _, method := range []string{"get", "put", "post", "delete"} {
			if _, ok := spec.Paths[specPath][method]; !ok {
				continue
			}
			op := methodUpper(method) + " " + specPath

			params := spec.documentedQueryParameters(t, method, specPath)
			documentedFilters := map[string]bool{}
			flatField := map[string]string{}        // flat word -> claimed bracket parameter
			bracketAliases := map[string][]string{} // bracket parameter -> declared aliases
			for _, param := range params {
				if strings.HasPrefix(param.name, "filter[") {
					documentedFilters[param.name] = true
					if len(param.flatAliases) > 0 {
						bracketAliases[param.name] = param.flatAliases
					}
				}
				field, ok := flatCompatibilityField(param.description)
				if !ok {
					continue
				}
				if previous, repeated := flatField[param.name]; repeated && previous != field {
					violations = append(violations, fmt.Sprintf(
						"%s documents flat %q as the compatibility spelling of both %s and %s",
						op, param.name, previous, field))
					continue
				}
				flatField[param.name] = field
			}

			// Rule 1: a declaration is a promise about the resolver.
			brackets := make([]string, 0, len(bracketAliases))
			for bracket := range bracketAliases {
				brackets = append(brackets, bracket)
			}
			sort.Strings(brackets)
			for _, bracket := range brackets {
				field := resolverField(bracketInner(bracket))
				bound := queryparams.FilterParamNames(field)
				declared := map[string]bool{}
				for _, alias := range bracketAliases[bracket] {
					declarations++
					if declared[alias] {
						violations = append(violations, fmt.Sprintf(
							"%s declares x-flat-aliases %q twice on %s", op, alias, bracket))
						continue
					}
					declared[alias] = true
					if !slices.Contains(bound, alias) {
						violations = append(violations, fmt.Sprintf(
							"%s declares x-flat-aliases %q on %s, but the resolver binds only %v for that field",
							op, alias, bracket, bound))
					}
				}
				// The declaration is the family's accepted set, so half a set
				// is a wrong set.
				if !sameStringSet(bracketAliases[bracket], bound) {
					violations = append(violations, fmt.Sprintf(
						"%s declares x-flat-aliases %v on %s, but the resolver binds %v",
						op, bracketAliases[bracket], bracket, bound))
				}
				// A flat row for the field's own word claims this bracket
				// parameter; the declaration cannot point at a different one.
				if claimed, ok := flatField[field]; ok && claimed != bracket {
					violations = append(violations, fmt.Sprintf(
						"%s declares x-flat-aliases on %s, but its flat %q row claims to spell %s",
						op, bracket, field, claimed))
				}
			}

			// Rule 2 and 3: every flat row is declared, and its bracket half is there.
			flats := make([]string, 0, len(flatField))
			for flat := range flatField {
				flats = append(flats, flat)
			}
			sort.Strings(flats)
			for _, flat := range flats {
				flatRows++
				bracket := flatField[flat]
				field := resolverField(bracketInner(bracket))
				bound := queryparams.FilterParamNames(field)

				if !documentedFilters[bracket] {
					violations = append(violations, fmt.Sprintf(
						"%s documents flat %q as the compatibility spelling of %s, which the operation does not document",
						op, flat, bracket))
					continue
				}
				if flat != field && !slices.Contains(bracketAliases[bracket], flat) {
					violations = append(violations, fmt.Sprintf(
						"%s documents flat %q as the compatibility spelling of %s, but that entry does not declare it in x-flat-aliases",
						op, flat, bracket))
				}
				// Documenting the flat row is what makes the family visible to
				// a reader, so the entry has to carry the whole alias set: the
				// legacy word is learned from the declaration, not from a row.
				if len(bound) > 1 && !sameStringSet(bracketAliases[bracket], bound) {
					violations = append(violations, fmt.Sprintf(
						"%s documents flat %q for %s, whose resolver also binds %v, but the entry declares %v",
						op, flat, bracket, bound, bracketAliases[bracket]))
				}
			}
		}
	}

	// A collapsed walk must not read as a clean document.
	if flatRows < 70 {
		t.Fatalf("found only %d flat compatibility rows; the restored set is 76 and the walk collapsed", flatRows)
	}
	if declarations < 40 {
		t.Fatalf("found only %d x-flat-aliases declarations; the legacy-word families need them and the walk collapsed", declarations)
	}
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("the document's flat spellings disagree with the resolver on %d row(s):\n  %s\n\n"+
			"A flat row, a declared alias and the resolver have to name the same spellings: a word the "+
			"resolver does not bind does nothing, and a declared word without its row is a promise the "+
			"document does not keep. Fix the rows in openapi.json (#1193).",
			len(violations), strings.Join(violations, "\n  "))
	}
}

// resolverField returns the logical filter name for a bracket field: the
// `exact:` spelling names the same family, so it resolves to the same aliases.
func resolverField(field string) string {
	return strings.TrimPrefix(field, exactPrefix)
}

// sameStringSet reports whether got names exactly the members of want, in any
// order. A repeated member fails: the declaration is a set.
func sameStringSet(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]int{}
	for _, item := range got {
		seen[item]++
	}
	for _, item := range want {
		seen[item]--
	}
	for _, count := range seen {
		if count != 0 {
			return false
		}
	}
	return true
}
