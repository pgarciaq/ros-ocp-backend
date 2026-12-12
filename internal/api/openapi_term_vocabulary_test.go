package api

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// This file guards the two halves of #1191:
//
//   - one term vocabulary. queryparams.NormalizeRecommendationTermFilter strips
//     the `_term` suffix and lowercases, so every route that reads a term
//     accepts all six spellings. The authored document must not describe a
//     narrower set on some operations and no set at all on others: a client
//     generated from it would reject values the server answers 200 for, and
//     would have no vocabulary on eight operations.
//   - a served enum that matches the live validator. /settings/terms validates
//     recommendation_type against plugin.ByTrait[plugin.TermProvider](), so a
//     disabled plugin is a 400. The served copy narrows the authored enum to
//     the same set through x-plugin-enum (#1191), and a generated client then
//     offers only names that answer 200.

// termVocab is one documented term parameter. Both spellings the server accepts
// are represented: the bracket filter most list routes document and the flat
// `term` the hourly and history routes document.
type termVocabRow struct {
	method string
	path   string
	param  string
}

// termVocabRows is the census: every documented term parameter, both spellings.
// #1193 restored the flat `term` compatibility spelling next to the canonical
// `filter[term]`, so most operations appear twice on purpose; dropping either
// half is a document change that must also edit this list.
//
// A new route that reads a term without documenting it, or an operation that
// stops documenting one it reads, fails TestOpenAPITermVocabularyCensus in both
// directions. The list is the second source next to queryvocab's `term` rows.
var termVocabRows = []termVocabRow{
	{method: "GET", path: "/openshift/namespace/recommendations", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift", param: "term"},
	{method: "GET", path: "/recommendations/openshift/cluster-quota", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/cluster-quota/detail", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/clusters", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/clusters/{cluster}", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/container", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/container", param: "term"},
	{method: "GET", path: "/recommendations/openshift/fleet-heatmap", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/gpu/mig", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/gpu/timeslicing", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/gpu/timeslicing", param: "term"},
	{method: "GET", path: "/recommendations/openshift/gpu/timeslicing/history", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/gpu/timeslicing/history", param: "term"},
	{method: "GET", path: "/recommendations/openshift/gpu/timeslicing/{node}", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/gpu/timeslicing/{node}", param: "term"},
	{method: "GET", path: "/recommendations/openshift/hcp", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/hcp", param: "term"},
	{method: "GET", path: "/recommendations/openshift/hcp/{recommendation-id}", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/history", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/history", param: "term"},
	{method: "GET", path: "/recommendations/openshift/machinesets", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/namespace", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/namespace/{recommendation-id}", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/namespaces", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/namespaces/{recommendation-id}", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/namespaces/{recommendation-id}/history", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/node/{node-id}/hourly-utilization", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/node/{node-id}/hourly-utilization", param: "term"},
	{method: "GET", path: "/recommendations/openshift/nodes", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/nodes", param: "term"},
	{method: "GET", path: "/recommendations/openshift/nodes/utilization", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/nodes/utilization", param: "term"},
	{method: "GET", path: "/recommendations/openshift/nodes/{node}", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/nodes/{node}", param: "term"},
	{method: "GET", path: "/recommendations/openshift/pvcs", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quality", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quality/containers", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quality/gpu", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quality/pvcs", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quality/snapshots", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quality/vms", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quota", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/quota/detail", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/savings-summary", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/snapshots", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/snapshots/summary", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/vm", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/vm/detail", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/vm/hourly-activity", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/vm/hourly-activity", param: "term"},
	{method: "GET", path: "/recommendations/openshift/vms/{vm_name}/history", param: "filter[term]"},
	{method: "GET", path: "/recommendations/openshift/vms/{vm_name}/history", param: "term"},
	{method: "GET", path: "/recommendations/openshift/{recommendation-id}", param: "filter[term]"},
}

// termVocabSpellings is what the shared normaliser accepts on every route above:
// ProjectForQuery normalisation strips `_term` and lowercases, so both
// spellings name the same three windows. The authored enum must list all six
// everywhere, because no route rejects either spelling.
var termVocabSpellings = []string{"short", "medium", "long", "short_term", "medium_term", "long_term"}

func termParamNames() map[string]bool {
	return map[string]bool{"filter[term]": true, "term": true}
}

// documentedTermParams walks the authored document and returns every term
// parameter it documents, keyed "METHOD path param".
func documentedTermParams(spec map[string]interface{}) map[string]termVocabRow {
	out := map[string]termVocabRow{}
	paths, _ := spec["paths"].(map[string]interface{})
	for path, methodsRaw := range paths {
		methods, ok := methodsRaw.(map[string]interface{})
		if !ok {
			continue
		}
		for method, opRaw := range methods {
			op, ok := opRaw.(map[string]interface{})
			if !ok {
				continue
			}
			method = strings.ToUpper(method)
			if method != "GET" && method != "PUT" && method != "POST" && method != "DELETE" && method != "PATCH" {
				continue
			}
			params, _ := op["parameters"].([]interface{})
			for _, paramRaw := range params {
				param, ok := paramRaw.(map[string]interface{})
				if !ok {
					continue
				}
				name, _ := param["name"].(string)
				if !termParamNames()[name] {
					continue
				}
				row := termVocabRow{method: method, path: path, param: name}
				out[termRowKey(row)] = row
			}
		}
	}
	return out
}

func termRowKey(row termVocabRow) string {
	return row.method + " " + row.path + " " + row.param
}

// findOperationParameter returns the authored parameter object for a documented
// operation, or nil when the operation or parameter is absent.
func findOperationParameter(spec map[string]interface{}, path, method, param string) map[string]interface{} {
	paths, _ := spec["paths"].(map[string]interface{})
	methods, _ := paths[path].(map[string]interface{})
	op, _ := methods[strings.ToLower(method)].(map[string]interface{})
	params, _ := op["parameters"].([]interface{})
	for _, paramRaw := range params {
		candidate, ok := paramRaw.(map[string]interface{})
		if !ok {
			continue
		}
		if candidate["name"] == param {
			return candidate
		}
	}
	return nil
}

func enumOf(t *testing.T, param map[string]interface{}, label string) []string {
	t.Helper()
	schema, ok := param["schema"].(map[string]interface{})
	require.True(t, ok, "%s has no schema", label)
	raw, ok := schema["enum"].([]interface{})
	require.True(t, ok, "%s has no enum", label)
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		text, ok := value.(string)
		require.True(t, ok, "%s has a non-string enum value %v", label, value)
		out = append(out, text)
	}
	return out
}

// TestOpenAPITermVocabularyCensus pins the documented term surface to one
// vocabulary: the census matches the spec in both directions, every documented
// term parameter carries exactly the six accepted spellings in the shared
// order, and each row is a term its route declares in queryvocab.
//
// The defect this catches (#1191): four operations documented three bare
// values, two documented three `_term` values, and eight documented none — all
// of them answer 200 for all six, so the document taught clients to avoid
// values the server accepts and left eight operations without a vocabulary.
func TestOpenAPITermVocabularyCensus(t *testing.T) {
	spec := loadSpecDocument(t)
	documented := documentedTermParams(spec)

	want := map[string]termVocabRow{}
	for _, row := range termVocabRows {
		key := termRowKey(row)
		_, duplicate := want[key]
		require.False(t, duplicate, "duplicate census row %s", key)
		want[key] = row
	}

	var missing, extra []string
	for key := range want {
		if _, ok := documented[key]; !ok {
			missing = append(missing, key)
		}
	}
	for key := range documented {
		if _, ok := want[key]; !ok {
			extra = append(extra, key)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	require.Empty(t, missing, "the census lists term parameters the spec does not document")
	require.Empty(t, extra, "the spec documents term parameters missing from the census — add the row (and its six-value enum)")

	for _, row := range termVocabRows {
		label := termRowKey(row)
		param := findOperationParameter(spec, row.path, row.method, row.param)
		require.NotNil(t, param, "%s documents no %q", label, row.param)

		assert.Equal(t, termVocabSpellings, enumOf(t, param, label),
			"%s documents %v; NormalizeRecommendationTermFilter accepts %v on every route that reads a term",
			label, enumOf(t, param, label), termVocabSpellings)

		assert.NotContains(t, param, "x-plugin-enum",
			"%s is a term filter, not a plugin-name enum; the marker belongs only on parameters that list plugins", label)

		rule, ok := vocabRuleByShape(row.method, row.path)
		require.True(t, ok, "%s has no queryvocab rule", label)
		// Both spellings are the same request: the filter resolvers read
		// ?term= exactly like filter[term], and the vocabulary records the
		// canonical bracket form (the flat one is its compatibility alias,
		// #1193). A row that lists `term` in Params still passes.
		require.True(t, rule.AcceptsFilter("term") || rule.AcceptsParam("term"),
			"%s documents a term parameter but its queryvocab rule reads no term", label)
	}
}

// TestOpenAPITermVocabularyDescriptionsAgreeWithTheEnum keeps the prose on the
// two spellings the enum adds. A route that documents six values but tells the
// reader only about `short_term` still misleads the reader, and prose is the
// part a census over enums cannot see (#1191).
func TestOpenAPITermVocabularyDescriptionsAgreeWithTheEnum(t *testing.T) {
	spec := loadSpecDocument(t)

	for _, row := range termVocabRows {
		label := termRowKey(row)
		param := findOperationParameter(spec, row.path, row.method, row.param)
		require.NotNil(t, param, "%s documents no %q", label, row.param)
		description, _ := param["description"].(string)
		if !strings.Contains(description, "short_term") && !strings.Contains(description, "`short`") {
			continue
		}
		mentionsBare := strings.Contains(description, "`short`") ||
			strings.Contains(description, "short,") ||
			strings.Contains(description, "short/")
		assert.True(t, mentionsBare,
			"%s documents six spellings but its description names only the _term spelling: %q", label, description)
	}
}

// termProviderNames returns the names the /settings/terms validator accepts:
// the registered plugins implementing plugin.TermProvider, in phase order.
func termProviderNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, p := range plugin.All() {
		if _, ok := p.(plugin.TermProvider); ok {
			names = append(names, p.Name())
		}
	}
	sort.Strings(names)
	require.NotEmpty(t, names, "no registered plugin implements plugin.TermProvider")
	return names
}

// TestOpenAPITermProviderEnumMatchesRegistry pins the authored
// recommendation_type enum to the trait the handler validates against. A plugin
// that ships a DefaultTerms implementation without joining this enum would be a
// value the enum denies and the route answers, which is exactly the drift #1191
// closes for vm.
func TestOpenAPITermProviderEnumMatchesRegistry(t *testing.T) {
	spec := loadSpecDocument(t)
	want := termProviderNames(t)

	marked := 0
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		param := findOperationParameter(spec, "/recommendations/openshift/settings/terms", method, "recommendation_type")
		require.NotNil(t, param, "%s /settings/terms documents no recommendation_type", method)

		got := enumOf(t, param, method+" /settings/terms recommendation_type")
		sorted := append([]string(nil), got...)
		sort.Strings(sorted)
		assert.Equal(t, want, sorted,
			"%s /settings/terms documents %v; isValidTermPlugin accepts the registered TermProvider plugins %v",
			method, got, want)

		assert.Equal(t, pluginEnumTermProvider, param["x-plugin-enum"],
			"%s /settings/terms recommendation_type must carry x-plugin-enum: %q so the served copy narrows it",
			method, pluginEnumTermProvider)
		marked++
	}

	// The marker is a promise about the enum's meaning; every other parameter in
	// the document must be free of it, so a copy-paste cannot narrow an unrelated
	// enum to plugin names.
	paths, _ := spec["paths"].(map[string]interface{})
	for path, methodsRaw := range paths {
		methods, _ := methodsRaw.(map[string]interface{})
		for _, opRaw := range methods {
			op, ok := opRaw.(map[string]interface{})
			if !ok {
				continue
			}
			params, _ := op["parameters"].([]interface{})
			for _, paramRaw := range params {
				param, ok := paramRaw.(map[string]interface{})
				if !ok {
					continue
				}
				if _, ok := param["x-plugin-enum"]; !ok {
					continue
				}
				assert.Equal(t, "/recommendations/openshift/settings/terms", path,
					"only /settings/terms may carry x-plugin-enum today; a new marker needs a token in enabledPluginNames and a test here")
			}
		}
	}
	require.Equal(t, 3, marked)
}

// servedTermProviderEnum reads the recommendation_type enum out of the served
// document, failing when /settings/terms is absent.
func servedTermProviderEnum(t *testing.T, spec map[string]interface{}) []string {
	t.Helper()
	param := findOperationParameter(spec, "/recommendations/openshift/settings/terms", "GET", "recommendation_type")
	require.NotNil(t, param, "the served copy dropped /settings/terms recommendation_type")
	return enumOf(t, param, "served /settings/terms recommendation_type")
}

// TestServeFilterNarrowsPluginEnums drives the real serve filter through each
// plugin state and requires the served enum to be the authored set minus the
// disabled plugin — and nothing else. The cached authored document must come out
// byte-identical every time: an in-place narrow would leave the first request's
// plugin state in the process-wide cache.
func TestServeFilterNarrowsPluginEnums(t *testing.T) {
	spec := loadSpecDocument(t)
	before, err := json.Marshal(spec)
	require.NoError(t, err)
	authored := termProviderNames(t)

	// All enabled: the served copy keeps the authored enum, so an operator with
	// no plugin overrides gets the full vocabulary.
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()
	served := filterSpecByPlugins(spec)
	assert.ElementsMatch(t, authored, servedTermProviderEnum(t, served),
		"with every plugin enabled the served enum must equal the authored set")

	for _, disabledName := range authored {
		t.Run("disabled/"+disabledName, func(t *testing.T) {
			t.Setenv("ROS_ENABLED_PLUGINS", "")
			t.Setenv("ROS_DISABLED_PLUGINS", disabledName)
			config.ResetForTest()
			_ = config.GetConfig()

			served := filterSpecByPlugins(spec)
			got := servedTermProviderEnum(t, served)

			var want []string
			for _, name := range authored {
				if name != disabledName {
					want = append(want, name)
				}
			}
			sort.Strings(got)
			assert.Equal(t, want, got,
				"with %s disabled the served enum must be exactly the enabled TermProvider plugins — "+
					"a name left in is an enum value that answers 400", disabledName)

			// A second request under the same state, then the authored document
			// checked against its own pre-filter bytes: the filter must copy what
			// it changes and never write through to the cached spec.
			servedAgain := filterSpecByPlugins(spec)
			assert.Equal(t, got, sortedCopy(servedTermProviderEnum(t, servedAgain)))

			after, err := json.Marshal(spec)
			require.NoError(t, err)
			assert.JSONEq(t, string(before), string(after),
				"filtering for a disabled plugin must not mutate the authored document")
			authoredParam := findOperationParameter(spec, "/recommendations/openshift/settings/terms", "GET", "recommendation_type")
			require.NotNil(t, authoredParam)
			assert.Equal(t, authored, sortedCopy(enumOf(t, authoredParam, "authored recommendation_type")),
				"the authored enum must keep every registered TermProvider name after serving a narrowed copy")
		})
	}
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
