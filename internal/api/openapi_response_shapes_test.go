package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The guards in this file close the holes #1190 and #1195 fix: a success
// schema that names nothing, a write response that does not describe what the
// handler reads back, and a component that hides a bare object below a $ref.
//
// The pre-existing floor, TestOpenAPI_GETResponsesAreDocumented, walks GET
// only (`openapi_contract_test.go`: "all contract checks use GET"). Every one
// of the twelve bare schemas #1190 fixed was on a PUT, and the two that nested
// a bare object sat below the top-level schema, so neither form was reachable
// from that test.

// documentedMethods is every method the spec documents an operation for. The
// list is explicit so a new verb in openAPIPathItem does not silently escape
// the guards below.
var documentedMethods = []string{
	http.MethodGet,
	http.MethodPut,
	http.MethodPost,
	http.MethodDelete,
}

// TestOpenAPI_NoBareSuccessSchema fails when a 2xx JSON schema, or any schema
// it resolves to, is `{"type": "object"}` with no properties, no
// additionalProperties, and no combinator.
//
// Such a schema says "some object": it accepts anything, so a validator cannot
// reject a wrong body and a generated client decodes it as an empty type. That
// is the defect class #1190 fixed on four settings paths (six bare 200s, then
// twelve PUTs once the sweep covered every verb) and twice below the top level
// (VM settings subsections, snapshot row notifications).
func TestOpenAPI_NoBareSuccessSchema(t *testing.T) {
	spec := loadOpenAPISpec(t)
	walker := openAPISchemaWalker{
		t:          t,
		schemas:    spec.Components.Schemas,
		visitedRef: make(map[string]bool),
	}

	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	var violations []string
	checked := 0
	for _, path := range paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(spec.Paths[path], &item))
		for _, method := range documentedMethods {
			op := item.operation(method)
			if op == nil {
				continue
			}
			for _, status := range []string{"200", "201", "202"} {
				response, ok := op.Responses[status]
				if !ok {
					continue
				}
				raw, hasJSON := response.jsonResponseSchema()
				if !hasJSON || len(raw) == 0 {
					continue
				}
				checked++
				for _, address := range walker.bareObjectAddresses(raw, "") {
					violations = append(violations, fmt.Sprintf("%s %s %s %s",
						method, path, status, address))
				}
			}
		}
	}

	// The floors are only meaningful while most of the surface clears them: a
	// resolver regression that walks nothing would otherwise pass silently.
	// 94 success schemas carry JSON today; the floor leaves room for a route
	// to be removed without hiding a walker collapse.
	require.Greater(t, checked, 85,
		"only %d success schemas were reachable; the spec or the walker collapsed", checked)
	// The operation schemas resolve to 165 components through $ref today. Keep
	// this floor near that closure so an early `$ref` return cannot silently
	// shrink the surface back to operation-local objects (#1195).
	require.Greater(t, len(walker.visitedRef), 150,
		"only %d referenced components were reachable; the $ref walker collapsed", len(walker.visitedRef))

	// Canary for the nested half: the VM settings subsections and the snapshot
	// row's notification map were bare objects below the top level, where the
	// pre-existing GET-only floor could not see them. Assert the shape itself,
	// so a walker that stopped following $ref cannot pass this test.
	var vmSettings map[string]interface{}
	require.NoError(t, json.Unmarshal(spec.Components.Schemas["VMSettings"], &vmSettings))
	require.Equal(t, "#/components/schemas/VMStabilitySettings",
		vmSettings["properties"].(map[string]interface{})["stability"].(map[string]interface{})["$ref"],
		"VMSettings.stability must resolve to its component, not be an opaque object")

	sort.Strings(violations)
	require.Empty(t, violations,
		"success responses whose schema cannot describe a body (%d):\n  %s\n\n"+
			"Point the response at a component with properties or additionalProperties, "+
			"or use a combinator — `{\"type\": \"object\"}` accepts anything and documents nothing.",
		len(violations), strings.Join(violations, "\n  "))
}

// openAPISchemaWalker resolves local schema references while walking a
// response. visitedRef is both the cycle guard and the reachable-component
// census: a component is inspected once, at its canonical definition address.
type openAPISchemaWalker struct {
	t          *testing.T
	schemas    map[string]json.RawMessage
	visitedRef map[string]bool
}

// bareObjectAddresses returns a JSON-pointer-style address for every bare
// object reachable from raw, following $ref into components so a bare object
// inside a shared schema is caught at its definition site (#1195).
func (w *openAPISchemaWalker) bareObjectAddresses(raw json.RawMessage, address string) []string {
	w.t.Helper()

	var node map[string]interface{}
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil
	}
	return w.bareObjectAddressesNode(node, address)
}

func (w *openAPISchemaWalker) bareObjectAddressesNode(node map[string]interface{}, address string) []string {
	w.t.Helper()
	if node == nil {
		return nil
	}

	if ref, ok := node["$ref"].(string); ok {
		return w.bareObjectAddressesRef(ref)
	}

	var out []string
	isObject := node["type"] == "object"
	if isObject {
		_, hasProps := node["properties"]
		_, hasAdditional := node["additionalProperties"]
		hasCombinator := node["oneOf"] != nil || node["allOf"] != nil || node["anyOf"] != nil
		if !hasProps && !hasAdditional && !hasCombinator {
			out = append(out, addressOrRoot(address))
		}
	}
	for _, key := range sortedKeys(node) {
		switch value := node[key].(type) {
		case map[string]interface{}:
			out = append(out, w.bareObjectAddressesNode(value, joinAddress(address, key))...)
		case []interface{}:
			for i, member := range value {
				if child, ok := member.(map[string]interface{}); ok {
					out = append(out, w.bareObjectAddressesNode(child,
						fmt.Sprintf("%s[%d]", joinAddress(address, key), i))...)
				}
			}
		}
	}
	return out
}

func (w *openAPISchemaWalker) bareObjectAddressesRef(ref string) []string {
	w.t.Helper()

	const prefix = "#/components/schemas/"
	if !strings.HasPrefix(ref, prefix) || w.visitedRef[ref] {
		return nil
	}
	// Mark before descending: a component that references itself is a cycle,
	// not a reason to recurse forever.
	w.visitedRef[ref] = true

	name := strings.TrimPrefix(ref, prefix)
	raw, ok := w.schemas[name]
	require.True(w.t, ok, "%s is referenced but not defined", ref)

	var node map[string]interface{}
	require.NoError(w.t, json.Unmarshal(raw, &node), "decode %s", ref)
	return w.bareObjectAddressesNode(node, "#/components/schemas/"+name)
}

func TestOpenAPI_SchemaWalkerStopsAtReferenceCycles(t *testing.T) {
	walker := openAPISchemaWalker{
		t: t,
		schemas: map[string]json.RawMessage{
			"CycleA": json.RawMessage(`{"type":"object","properties":{"b":{"$ref":"#/components/schemas/CycleB"}}}`),
			"CycleB": json.RawMessage(`{"type":"object","properties":{"a":{"$ref":"#/components/schemas/CycleA"}}}`),
		},
		visitedRef: make(map[string]bool),
	}

	require.Empty(t,
		walker.bareObjectAddresses(json.RawMessage(`{"$ref":"#/components/schemas/CycleA"}`), ""))
	require.Len(t, walker.visitedRef, 2, "both cycle members must be inspected exactly once")
}

// TestOpenAPI_NestedComponentShapesMatchServedGoShapes is the #1195 contract.
// It pins the four new components to the Go structs the handlers serve and the
// ten open/map fields to their actual value shapes. A bare object must not be
// replaced by another guess.
func TestOpenAPI_NestedComponentShapesMatchServedGoShapes(t *testing.T) {
	spec := loadOpenAPISpec(t)

	t.Run("node metrics", func(t *testing.T) {
		metrics := requireComponent(t, spec, "NodeUtilizationMetrics")
		want := []string{"cpu_util_p50", "cpu_util_p95", "mem_util_p50", "mem_util_p95"}
		require.Equal(t, want, schemaPropertyNames(metrics))
		require.Equal(t, want, requiredPropertyNames(metrics))
		for _, name := range want {
			property := requireProperty(t, metrics, name)
			require.Equal(t, "number", property["type"], name)
			require.Equal(t, "float", property["format"], name)
		}
		require.Equal(t, "#/components/schemas/NodeUtilizationMetrics",
			requireProperty(t, requireComponent(t, spec, "NodeUtilizationDetailRec"), "metrics")["$ref"])
	})

	t.Run("node daily digests", func(t *testing.T) {
		digest := requireComponent(t, spec, "NodeDailyDigestItem")
		want := []string{
			"bucket_date",
			"cpu_usage_max_mc",
			"cpu_usage_p50_mc",
			"cpu_usage_p95_mc",
			"max_cpu_allocatable_mc",
			"max_cpu_requests_mc",
			"max_mem_allocatable_kib",
			"max_mem_requests_kib",
			"mem_usage_max_kib",
			"mem_usage_p50_kib",
			"mem_usage_p95_kib",
		}
		require.Equal(t, want, schemaPropertyNames(digest))
		require.Equal(t, []string{
			"bucket_date",
			"cpu_usage_p50_mc",
			"cpu_usage_p95_mc",
			"max_cpu_allocatable_mc",
			"max_cpu_requests_mc",
			"max_mem_allocatable_kib",
			"max_mem_requests_kib",
			"mem_usage_p50_kib",
			"mem_usage_p95_kib",
		}, requiredPropertyNames(digest),
			"only the two *int64 maxima have omitempty in NodeDailyDigestItem")

		bucket := requireProperty(t, digest, "bucket_date")
		require.Equal(t, "string", bucket["type"])
		require.Equal(t, "date", bucket["format"])
		for _, name := range want[1:] {
			property := requireProperty(t, digest, name)
			require.Equal(t, "integer", property["type"], name)
			require.Equal(t, "int64", property["format"], name)
		}
		for _, name := range []string{"cpu_usage_max_mc", "mem_usage_max_kib"} {
			require.Equal(t, true, requireProperty(t, digest, name)["nullable"], name)
		}

		detail := requireComponent(t, spec, "NodeUtilizationDetailRec")
		for _, name := range []string{"daily_digests", "daily_digests_business_hours"} {
			items := requireProperty(t, detail, name)["items"]
			require.Equal(t, "#/components/schemas/NodeDailyDigestItem",
				items.(map[string]interface{})["$ref"], name)
		}
	})

	t.Run("notification maps", func(t *testing.T) {
		for _, component := range []string{
			"NodeUtilizationDetailRec",
			"QuotaRecommendationDetail",
			"ClusterQuotaRecommendationDetail",
			"ClusterQuotaRecommendation",
			"QuotaRecommendation",
			"NamespaceCostRecommendation",
			"NamespacePerformanceRecommendation",
		} {
			property := requireProperty(t, requireComponent(t, spec, component), "notifications")
			require.Equal(t, "object", property["type"], component)
			additional, ok := property["additionalProperties"].(map[string]interface{})
			require.True(t, ok, "%s notifications must be a code-keyed map", component)
			require.Equal(t, "#/components/schemas/NotificationEntry", additional["$ref"], component)
		}
	})

	t.Run("quota explanations", func(t *testing.T) {
		quota := requireComponent(t, spec, "QuotaExplanationAPI")
		require.Equal(t, []string{
			"container_cpu_sum_millicores",
			"container_mem_sum_bytes",
			"headroom_basis_points",
			"max_utilization_basis_points",
			"recommendation_reason",
			"risk_level",
			"signal_c_cpu_used_millicores",
		}, schemaPropertyNames(quota))
		requireNoRequiredList(t, quota)
		requireNullableProperties(t, quota, map[string][2]string{
			"container_cpu_sum_millicores": {"integer", "int64"},
			"container_mem_sum_bytes":      {"integer", "int64"},
			"headroom_basis_points":        {"integer", "int32"},
			"max_utilization_basis_points": {"integer", "int32"},
			"recommendation_reason":        {"string", ""},
			"risk_level":                   {"string", ""},
			"signal_c_cpu_used_millicores": {"integer", "int64"},
		})

		cluster := requireComponent(t, spec, "ClusterQuotaExplanationAPI")
		require.Equal(t, []string{
			"base_cpu_millicores",
			"headroom_basis_points",
			"max_utilization_basis_points",
			"ns_quota_cpu_sum_millicores",
			"ns_quota_mem_sum_bytes",
			"recommendation_reason",
		}, schemaPropertyNames(cluster))
		requireNoRequiredList(t, cluster)
		requireNullableProperties(t, cluster, map[string][2]string{
			"base_cpu_millicores":          {"integer", "int64"},
			"headroom_basis_points":        {"integer", "int32"},
			"max_utilization_basis_points": {"integer", "int32"},
			"ns_quota_cpu_sum_millicores":  {"integer", "int64"},
			"ns_quota_mem_sum_bytes":       {"integer", "int64"},
			"recommendation_reason":        {"string", ""},
		})

		require.Equal(t, "#/components/schemas/QuotaExplanationAPI",
			requireProperty(t, requireComponent(t, spec, "QuotaRecommendationDetail"), "explanation")["$ref"])
		require.Equal(t, "#/components/schemas/ClusterQuotaExplanationAPI",
			requireProperty(t, requireComponent(t, spec, "ClusterQuotaRecommendationDetail"), "explanation")["$ref"])
	})

	t.Run("HCP advisory details stay open", func(t *testing.T) {
		details := requireProperty(t, requireComponent(t, spec, "HCPAdvisory"), "details")
		require.Equal(t, "object", details["type"])
		require.Equal(t, true, details["additionalProperties"])
		description, _ := details["description"].(string)
		require.Contains(t, strings.ToLower(description), "free-form")
	})
}

func requireComponent(t *testing.T, spec openAPISpecDoc, name string) map[string]interface{} {
	t.Helper()
	raw, ok := spec.Components.Schemas[name]
	require.True(t, ok, "component %s is not defined", name)
	var component map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &component), "decode component %s", name)
	return component
}

func requireProperty(t *testing.T, schema map[string]interface{}, name string) map[string]interface{} {
	t.Helper()
	properties, ok := schema["properties"].(map[string]interface{})
	require.True(t, ok, "schema has no properties object")
	property, ok := properties[name].(map[string]interface{})
	require.True(t, ok, "property %q is not an object schema", name)
	return property
}

func requiredPropertyNames(schema map[string]interface{}) []string {
	raw, ok := schema["required"].([]interface{})
	if !ok {
		return nil
	}
	names := make([]string, 0, len(raw))
	for _, value := range raw {
		if name, ok := value.(string); ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func requireNoRequiredList(t *testing.T, schema map[string]interface{}) {
	t.Helper()
	_, exists := schema["required"]
	require.False(t, exists,
		"every field is *T with omitempty; a required list would document fields the handler omits")
}

// requireNullableProperties pins a pointer-field component to the Go types and
// JSON formats that encoding/json can emit. want maps property name to
// {JSON type, OpenAPI format}; an empty format means the property has none.
func requireNullableProperties(t *testing.T, schema map[string]interface{}, want map[string][2]string) {
	t.Helper()
	for name, typeAndFormat := range want {
		property := requireProperty(t, schema, name)
		require.Equal(t, typeAndFormat[0], property["type"], name)
		if typeAndFormat[1] == "" {
			_, hasFormat := property["format"]
			require.False(t, hasFormat, "%s must not invent a format", name)
		} else {
			require.Equal(t, typeAndFormat[1], property["format"], name)
		}
		require.Equal(t, true, property["nullable"], name)
	}
}

// TestOpenAPI_WriteResponsesMatchTheirRead pins the read-back contract: a PUT
// that answers 200 serves the same body its GET serves, because the handler
// reads the settings back after writing them (respondPutThresholdSettings,
// PutQuotaSettings, PutSnapshotSettings and their siblings all finish with the
// reader the GET handler calls). A PUT schema that drifts — missing the field
// the read adds, or dropping its descriptions — makes the served document
// disagree with the body the same handler just built.
func TestOpenAPI_WriteResponsesMatchTheirRead(t *testing.T) {
	spec := loadOpenAPISpec(t)

	var pairs []string
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item))
		if item.Get == nil || item.Put == nil {
			continue
		}
		getRaw, getOK := item.Get.Responses["200"].jsonResponseSchema()
		putRaw, putOK := item.Put.Responses["200"].jsonResponseSchema()
		if !getOK || !putOK || len(getRaw) == 0 || len(putRaw) == 0 {
			// A PUT that answers 202/204 has no read-back body to compare.
			continue
		}
		pairs = append(pairs, path)
		require.JSONEq(t, string(getRaw), string(putRaw),
			"%s: the PUT 200 schema and the GET 200 schema describe different bodies, but the handler reads the settings back after writing them — point both verbs at one component", path)
	}

	require.GreaterOrEqual(t, len(pairs), 10,
		"only %d path(s) documented a GET 200 and a PUT 200 to compare; the guard lost its subjects", len(pairs))
}

func sortedKeys(node map[string]interface{}) []string {
	keys := make([]string, 0, len(node))
	for key := range node {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func joinAddress(address, key string) string {
	if address == "" {
		return key
	}
	return address + "/" + key
}

func addressOrRoot(address string) string {
	if address == "" {
		return "(root)"
	}
	return address
}
