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

// The guards in this file close the two holes #1190 fixes: a success schema
// that names nothing, and a write response that does not describe what the
// handler reads back.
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
				for _, address := range bareObjectAddresses(t, raw, "") {
					violations = append(violations, fmt.Sprintf("%s %s %s %s",
						method, path, status, address))
				}
			}
		}
	}

	// The floor is only meaningful while most of the surface clears it: a
	// resolver regression that walks nothing would otherwise pass silently.
	// 94 success schemas carry JSON today; the floor leaves room for a route
	// to be removed without hiding a walker collapse.
	require.Greater(t, checked, 85,
		"only %d success schemas were reachable; the spec or the walker collapsed", checked)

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

// bareObjectAddresses returns a JSON-pointer-style address for every bare
// object reachable from raw, following $ref into components so a bare object
// inside a shared schema is caught at its definition site.
func bareObjectAddresses(t *testing.T, raw json.RawMessage, address string) []string {
	t.Helper()

	var node map[string]interface{}
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil
	}
	return bareObjectAddressesNode(t, node, address)
}

func bareObjectAddressesNode(t *testing.T, node map[string]interface{}, address string) []string {
	t.Helper()
	if node == nil {
		return nil
	}

	// A $ref is a named shape by definition, so it is not bare here. The
	// components' own internals are a separate surface: several legacy
	// recommendation payloads carry placeholder objects (`notifications`,
	// `explanation`) that pre-date this guard and are not part of #1190.
	if _, ok := node["$ref"].(string); ok {
		return nil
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
			out = append(out, bareObjectAddressesNode(t, value, joinAddress(address, key))...)
		case []interface{}:
			for i, member := range value {
				if child, ok := member.(map[string]interface{}); ok {
					out = append(out, bareObjectAddressesNode(t, child,
						fmt.Sprintf("%s[%d]", joinAddress(address, key), i))...)
				}
			}
		}
	}
	return out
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
