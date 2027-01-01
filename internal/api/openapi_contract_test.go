package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/reship"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"

	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
)

const apiV1Prefix = "/api/cost-management/v1"

type openAPISpecDoc struct {
	Paths      map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas   map[string]json.RawMessage `json:"schemas"`
		Responses map[string]json.RawMessage `json:"responses"`
	} `json:"components"`
}

type openAPIPathItem struct {
	Get    *openAPIOperation `json:"get,omitempty"`
	Put    *openAPIOperation `json:"put,omitempty"`
	Post   *openAPIOperation `json:"post,omitempty"`
	Delete *openAPIOperation `json:"delete,omitempty"`
}

type openAPIOperation struct {
	Parameters      []openAPIParameter         `json:"parameters"`
	Responses       map[string]openAPIResponse `json:"responses"`
	Deprecated      bool                       `json:"deprecated"`
	XPluginRequired string                     `json:"x-plugin-required"`
}

type openAPIParameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
	Schema   struct {
		Type string   `json:"type"`
		Enum []string `json:"enum"`
	} `json:"schema"`
}

// operation returns the spec operation for an HTTP method, or nil when the
// path item does not document that method.
func (item openAPIPathItem) operation(method string) *openAPIOperation {
	switch strings.ToUpper(method) {
	case http.MethodGet:
		return item.Get
	case http.MethodPut:
		return item.Put
	case http.MethodPost:
		return item.Post
	case http.MethodDelete:
		return item.Delete
	default:
		return nil
	}
}

type openAPIResponse struct {
	Ref     string `json:"$ref"`
	Content map[string]struct {
		Schema json.RawMessage `json:"schema"`
	} `json:"content"`
}

func openapiJSONPath() string {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		panic("unable to determine openapi_contract_test.go path")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "openapi.json")
}

func loadOpenAPISpec(t *testing.T) openAPISpecDoc {
	t.Helper()
	raw, err := os.ReadFile(openapiJSONPath())
	require.NoError(t, err, "openapi.json should be readable at repo root")

	var spec openAPISpecDoc
	require.NoError(t, json.Unmarshal(raw, &spec))
	require.NotEmpty(t, spec.Paths)
	return spec
}

func TestOpenAPISettingsMutations_DocumentPermissionDenied403(t *testing.T) {
	spec := loadOpenAPISpec(t)
	e := settingsRBACApp(t, &settingsRBACEffects{})
	for path, raw := range spec.Paths {
		if !strings.Contains(path, "/settings/") {
			continue
		}
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item))
		for method, op := range map[string]*openAPIOperation{http.MethodPut: item.Put, http.MethodDelete: item.Delete} {
			if op == nil {
				continue
			}
			t.Run(method+" "+path, func(t *testing.T) {
				response, ok := op.Responses["403"]
				require.True(t, ok, "settings mutation must document the actual RBAC permission denial")
				if response.Ref != "" {
					const prefix = "#/components/responses/"
					require.True(t, strings.HasPrefix(response.Ref, prefix))
					component, found := spec.Components.Responses[strings.TrimPrefix(response.Ref, prefix)]
					require.True(t, found, "403 response reference must resolve")
					var resolved openAPIResponse
					require.NoError(t, json.Unmarshal(component, &resolved))
					response = resolved
				}
				content, ok := response.Content["application/json"]
				require.True(t, ok, "403 must describe its JSON response, not just a status label")
				schema := spec.resolveSchema(content.Schema)
				require.NotNil(t, schema)
				variants, ok := schema["oneOf"].([]any)
				require.True(t, ok, "403 documents both RBAC and environment-lock response shapes")
				var permissionSchema map[string]any
				for _, variant := range variants {
					candidate, valid := variant.(map[string]any)
					require.True(t, valid, "403 schema variant must be an object")
					props, _ := candidate["properties"].(map[string]any)
					if props["status"] != nil && props["message"] != nil {
						permissionSchema = candidate
					}
				}
				require.NotNil(t, permissionSchema, "403 schema omits permission-denied status/message")
				requestPath := apiV1Prefix + strings.ReplaceAll(strings.ReplaceAll(path, "{cluster_id}", settingsRBACCluster), "{namespace}", "rbac-ns")
				if strings.HasSuffix(path, "/settings/terms") || strings.HasSuffix(path, "/settings/thresholds") {
					requestPath += "?recommendation_type=container"
				}
				rec := settingsRBACRequest(e, "org-openapi-settings-rbac", "settings-reader", method, requestPath, "{}")
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				var body map[string]any
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
				assertObjectHasSpecProperties(t, body, permissionSchema, "permission denial")
			})
		}
	}
}

func (spec openAPISpecDoc) resolveSchema(raw json.RawMessage) map[string]interface{} {
	var node map[string]interface{}
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil
	}
	if ref, ok := node["$ref"].(string); ok {
		const prefix = "#/components/schemas/"
		if strings.HasPrefix(ref, prefix) {
			name := strings.TrimPrefix(ref, prefix)
			if schemaRaw, ok := spec.Components.Schemas[name]; ok {
				_ = json.Unmarshal(schemaRaw, &node)
				return node
			}
		}
	}
	return node
}

// jsonResponseSchema returns the schema of a response's JSON media type.
//
// openapi.json declares "application/json; charset=UTF-8" on seven paths (the
// four primary container paths among them). Reading only the bare
// "application/json" key returned no schema for those paths, so a renamed
// property there could not fail anything (#1061). A media key matches when its
// type, before any parameter, is application/json.
func (r openAPIResponse) jsonResponseSchema() (json.RawMessage, bool) {
	if schema, ok := r.Content["application/json"]; ok {
		return schema.Schema, true
	}
	for mediaType, media := range r.Content {
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(mediaType, ";", 2)[0]), "application/json") {
			return media.Schema, true
		}
	}
	return nil, false
}

func getResponseSchema(spec openAPISpecDoc, path string) map[string]interface{} {
	const status = "200"          // all contract checks assert the 200 response
	const method = http.MethodGet // all contract checks use GET
	pathRaw, ok := spec.Paths[path]
	if !ok {
		return nil
	}
	var item openAPIPathItem
	if err := json.Unmarshal(pathRaw, &item); err != nil {
		return nil
	}
	op := item.operation(method)
	if op == nil {
		return nil
	}
	resp, ok := op.Responses[status]
	if !ok {
		return nil
	}
	schema, ok := resp.jsonResponseSchema()
	if !ok {
		return nil
	}
	return spec.resolveSchema(schema)
}

func schemaPropertyNames(schema map[string]interface{}) []string {
	if schema == nil {
		return nil
	}
	props, ok := schema["properties"].(map[string]interface{})
	if !ok {
		return nil
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (spec openAPISpecDoc) componentSchema(name string) map[string]interface{} {
	raw, ok := spec.Components.Schemas[name]
	if !ok {
		return nil
	}
	return spec.resolveSchema(raw)
}

// openAPIOptionalPropertyFields lists property names that may be absent from a
// response even though the schema declares them.
//
// It is consulted only for schemas that declare no "required" array — schemas
// that cannot say which properties they need (#1135). A schema that declares
// "required" has said so explicitly, and its declaration always wins: a name on
// this list that a component lists in "required" is still checked. Before
// #1135 the list was subtracted everywhere, which silently voided 41 required
// entries across 28 components (`count` in `QuotaListMeta`, `locked_fields` in
// `ThresholdSettings`, `id` in `Recommendations`, …).
func openAPIOptionalPropertyFields() map[string]struct{} {
	return map[string]struct{}{
		"warnings":                     {},
		"settings_locked":              {},
		"locked_fields":                {},
		"gpu":                          {},
		"daily_digests":                {},
		"daily_digests_business_hours": {},
		"sm_active_avg":                {},
		"dram_active_avg":              {},
		"tensor_pipe_active_avg":       {},
		"fb_usage_max_mib":             {},
		"total_fb_mib":                 {},
		"instance_type":                {},
		"machineset_name":              {},
		"suggested_instance_type":      {},
		"instance_type_reason":         {},
		"pod_capacity":                 {},
		"pod_scheduling_headroom":      {},
		"notifications":                {},
		"estimated_savings":            {},
		"count":                        {},
		"quota_name":                   {},
		"capacity_freed":               {},
		"idle_since":                   {},
		"idle_duration_days":           {},
		"recommended_bytes":            {},
		"days_to_full":                 {},
		"growth_bytes_per_day":         {},
		"mounted_by":                   {},
		"vm_name":                      {},
		"persistentvolume":             {},
		"resize_note":                  {},
		"estimated_monthly_savings":    {},
		"usage_bytes_max":              {},
		"data_days":                    {},
		"historical_usage":             {},
		"terms":                        {},
		"has_next":                     {},
		"next_cursor":                  {},
		"currency":                     {},
		"analytics_incomplete":         {},
		"analytics_incomplete_at":      {},
		"hosted_cluster_id":            {},
		"incomplete":                   {},
		"ingest_hooks_failed":          {},
		"ingest_hooks_failed_at":       {},
		"explanation":                  {},
		"estimated_monthly_waste":      {},
		"cpu_savings":                  {},
		"memory_savings":               {},
		"category":                     {},
		"id":                           {},
		"mce_may_be_stale":             {},
		// management is a documented HCP-surface fact: the Recommendations
		// component is shared, but canonical container rows never carry it.
		"management": {},
	}
}

// specViolations reports every way obj disagrees with schema:
//
//   - a property the schema requires that the body omits;
//   - a property the body carries that the schema never declares.
//
// Presence model (#1052): when a schema declares "required", exactly those
// properties must be present and the remaining documented ones are optional.
// When it declares none, every documented property must be present — the
// contract a schema without an optionality marker implies today. The global
// openAPIOptionalPropertyFields allowlist is subtracted only in the second
// case: an explicit "required" always wins (#1135), because a required entry
// the suite then ignores is a contract the spec claims and nothing checks.
// A test pins the allowlist's exact membership so it cannot grow into a silent
// escape hatch.
//
// The second rule is what makes the suite fail when a handler starts serving a
// field nobody documented. Without it, a schema can only ever be too strict.
func specViolations(obj map[string]interface{}, schema map[string]interface{}, label string) []string {
	declared := schemaPropertyNames(schema)
	if len(declared) == 0 {
		// A 200 response described as a bare {"type":"object"} documents
		// nothing, so it can neither require nor forbid a field. That is the
		// defect #1052 exists to remove; callers assert against real schemas.
		return nil
	}

	declaredSet := make(map[string]struct{}, len(declared))
	for _, name := range declared {
		declaredSet[name] = struct{}{}
	}

	mustBePresent := declared
	// required names the properties the schema needs. A present key is
	// authoritative even when the array is empty: that is how a component says
	// "everything here is optional", which is the per-component escape hatch
	// the bare-name allowlist stands in for elsewhere.
	explicitRequired := false
	if required, ok := schema["required"].([]interface{}); ok {
		explicitRequired = true
		mustBePresent = make([]string, 0, len(required))
		for _, raw := range required {
			name, ok := raw.(string)
			if !ok {
				continue
			}
			mustBePresent = append(mustBePresent, name)
		}
		sort.Strings(mustBePresent)
	}

	optional := map[string]struct{}(nil)
	if !explicitRequired {
		optional = openAPIOptionalPropertyFields()
	}
	var out []string
	for _, name := range mustBePresent {
		if _, skip := optional[name]; skip {
			continue
		}
		if _, ok := obj[name]; !ok {
			out = append(out, fmt.Sprintf("%s missing spec-defined property %q", label, name))
		}
	}

	bodyKeys := make([]string, 0, len(obj))
	for name := range obj {
		bodyKeys = append(bodyKeys, name)
	}
	sort.Strings(bodyKeys)
	for _, name := range bodyKeys {
		if _, ok := declaredSet[name]; ok {
			continue
		}
		out = append(out, fmt.Sprintf("%s carries undeclared property %q; document it in openapi.json", label, name))
	}
	return out
}

func assertObjectHasSpecProperties(t *testing.T, obj map[string]interface{}, schema map[string]interface{}, label string) {
	t.Helper()
	require.NotNil(t, schema, "%s schema must be resolved from openapi.json", label)
	for _, violation := range specViolations(obj, schema, label) {
		assert.Fail(t, violation)
	}
}

func assertResponseHasSpecProperties(t *testing.T, body []byte, schema map[string]interface{}) {
	t.Helper()
	require.NotNil(t, schema, "response schema must be resolved from openapi.json")

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(body, &resp))

	for _, violation := range specViolations(resp, schema, "response") {
		assert.Fail(t, violation)
	}
}

// TestSpecViolations pins the presence model directly, one case per rule, so a
// regression names the rule it broke instead of only "a response test went red"
// (#1052).
func TestSpecViolations(t *testing.T) {
	withRequired := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"a": map[string]interface{}{}, "b": map[string]interface{}{}},
		"required":   []interface{}{"a"},
	}
	withoutRequired := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"a": map[string]interface{}{}, "b": map[string]interface{}{}},
	}
	bare := map[string]interface{}{"type": "object"}
	withAllowlisted := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"a": map[string]interface{}{}, "warnings": map[string]interface{}{}},
	}
	// An allowlisted name a component lists in `required`: the explicit
	// declaration wins, so its absence is a violation (#1135).
	requiredAllowlisted := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"a": map[string]interface{}{}, "warnings": map[string]interface{}{}},
		"required":   []interface{}{"a", "warnings"},
	}
	// An allowlisted name the component leaves out of `required` stays
	// optional; the declaration only narrows, it does not widen.
	optionalAllowlisted := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"a": map[string]interface{}{}, "warnings": map[string]interface{}{}},
		"required":   []interface{}{"a"},
	}
	// A present but empty `required` is a component saying nothing is needed.
	explicitlyNothingRequired := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"a": map[string]interface{}{}, "b": map[string]interface{}{}},
		"required":   []interface{}{},
	}

	cases := []struct {
		name   string
		obj    map[string]interface{}
		schema map[string]interface{}
		want   []string
	}{
		{name: "required present, optional omitted", obj: map[string]interface{}{"a": 1}, schema: withRequired},
		{name: "required and optional present", obj: map[string]interface{}{"a": 1, "b": 2}, schema: withRequired},
		{name: "required omitted", obj: map[string]interface{}{"b": 2}, schema: withRequired,
			want: []string{`response missing spec-defined property "a"`}},
		{name: "undeclared field", obj: map[string]interface{}{"a": 1, "z": 2}, schema: withRequired,
			want: []string{`response carries undeclared property "z"; document it in openapi.json`}},
		{name: "required omitted and undeclared carried", obj: map[string]interface{}{"z": 2}, schema: withRequired,
			want: []string{`response missing spec-defined property "a"`, `response carries undeclared property "z"; document it in openapi.json`}},
		{name: "without required every declared property must be present", obj: map[string]interface{}{"a": 1}, schema: withoutRequired,
			want: []string{`response missing spec-defined property "b"`}},
		{name: "bare object schema documents nothing", obj: map[string]interface{}{"anything": 1}, schema: bare},
		{name: "allowlisted property may be absent", obj: map[string]interface{}{"a": 1}, schema: withAllowlisted},
		{name: "allowlisted property named in required must be present", obj: map[string]interface{}{"a": 1}, schema: requiredAllowlisted,
			want: []string{`response missing spec-defined property "warnings"`}},
		{name: "allowlisted property outside required stays optional", obj: map[string]interface{}{"a": 1}, schema: optionalAllowlisted},
		{name: "empty required declares nothing required", obj: map[string]interface{}{}, schema: explicitlyNothingRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, specViolations(tc.obj, tc.schema, "response"))
		})
	}
}

// TestOpenAPIOptionalPropertyFields_Pinned holds the allowlist the presence
// model consults for schemas that declare no `required` array. It is keyed by
// property name alone, so a name added here stops that property being required
// in *every* such schema — the cheapest way to make a new assertion pass and
// the fastest way to rebuild a suite that cannot fail (#1052). It can no longer
// void an explicit `required` entry (#1135). Adding a name is a deliberate
// change: update this list and say why.
func TestOpenAPIOptionalPropertyFields_Pinned(t *testing.T) {
	pinned := []string{
		"analytics_incomplete", "analytics_incomplete_at", "capacity_freed", "category",
		"count", "cpu_savings", "currency", "daily_digests",
		"daily_digests_business_hours", "data_days", "days_to_full", "dram_active_avg",
		"estimated_monthly_savings", "estimated_monthly_waste", "estimated_savings", "explanation",
		"fb_usage_max_mib", "gpu", "growth_bytes_per_day", "has_next",
		"historical_usage", "hosted_cluster_id", "id", "idle_duration_days",
		"idle_since", "incomplete", "ingest_hooks_failed", "ingest_hooks_failed_at",
		"instance_type", "instance_type_reason", "locked_fields", "machineset_name",
		"management", "mce_may_be_stale", "memory_savings", "mounted_by",
		"next_cursor", "notifications", "persistentvolume", "pod_capacity",
		"pod_scheduling_headroom", "quota_name", "recommended_bytes", "resize_note",
		"settings_locked", "sm_active_avg", "suggested_instance_type", "tensor_pipe_active_avg",
		"terms", "total_fb_mib", "usage_bytes_max", "vm_name",
		"warnings",
	}
	got := make([]string, 0, len(pinned))
	for name := range openAPIOptionalPropertyFields() {
		got = append(got, name)
	}
	sort.Strings(got)
	assert.Equal(t, pinned, got, "the optional-field allowlist weakened or grew; a name here exempts that property from every schema that declares no required array")
}

// TestOpenAPIOptionalPropertyFields_NeverVoidsRequired is the #1135 regression.
// It walks every component in openapi.json and proves that each name in its
// `required` array is actually checked: build a body carrying every other
// required name, omit one, and the presence model must report it. A required
// entry the model skips is a contract the spec claims and nothing verifies —
// before #1135 the bare-name allowlist did exactly that to 41 entries across 28
// components.
func TestOpenAPIOptionalPropertyFields_NeverVoidsRequired(t *testing.T) {
	spec := loadOpenAPISpec(t)

	components := make([]string, 0, len(spec.Components.Schemas))
	for name := range spec.Components.Schemas {
		components = append(components, name)
	}
	sort.Strings(components)

	checked := 0
	for _, name := range components {
		schema := spec.componentSchema(name)
		required, _ := schema["required"].([]interface{})
		for index, raw := range required {
			field, ok := raw.(string)
			if !ok {
				continue
			}

			// Every other required property present, this one omitted. Values
			// are irrelevant: the presence model compares keys only.
			body := make(map[string]interface{}, len(required))
			for otherIndex, otherRaw := range required {
				if otherIndex == index {
					continue
				}
				other, ok := otherRaw.(string)
				if !ok {
					continue
				}
				body[other] = nil
			}

			violations := specViolations(body, schema, name)
			assert.Contains(t, violations,
				fmt.Sprintf("%s missing spec-defined property %q", name, field),
				"component %q lists %q in required, but the presence model did not check it; "+
					"a required entry the suite ignores is a fake contract (#1135)", name, field)
			checked++
		}
	}

	// Guard the guard: if the spec walk stops finding required entries, this
	// test would pass vacuously.
	assert.Greater(t, checked, 200, "the spec walk found too few required entries to be meaningful")
}

// assertListMetaHasSpecProperties validates a list response's nested meta
// object against the meta schema the list component documents. Validating only
// the envelope left meta unchecked, and meta is where 11 required entries sat
// behind the bare-name allowlist (#1135).
func assertListMetaHasSpecProperties(t *testing.T, spec openAPISpecDoc, body []byte, listSchema map[string]interface{}, label string) {
	t.Helper()
	require.NotNil(t, listSchema, "%s list schema must be resolved from openapi.json", label)

	listProps, ok := listSchema["properties"].(map[string]interface{})
	require.True(t, ok, "%s list schema must document properties", label)
	metaRaw, ok := listProps["meta"]
	require.True(t, ok, "%s list schema must document a meta object", label)

	raw, err := json.Marshal(metaRaw)
	require.NoError(t, err)
	metaSchema := spec.resolveSchema(raw)
	require.NotNil(t, metaSchema, "%s meta schema must resolve", label)

	var resp struct {
		Meta map[string]interface{} `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	require.NotNil(t, resp.Meta, "%s response must carry meta", label)

	assertObjectHasSpecProperties(t, resp.Meta, metaSchema, label+" meta")
}

func assertResponseDataItemsHaveSpecProperties(t *testing.T, body []byte, itemSchema map[string]interface{}) {
	t.Helper()
	require.NotNil(t, itemSchema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(body, &resp))
	data, ok := resp["data"].([]interface{})
	require.True(t, ok, "response must have data array")
	require.NotEmpty(t, data, "data array must have at least one item for schema validation")

	first, ok := data[0].(map[string]interface{})
	require.True(t, ok)
	assertObjectHasSpecProperties(t, first, itemSchema, "data[0]")
}

func seedOpenAPIVMRecommendation(t *testing.T, pool *pgxpool.Pool, orgID string) (clusterUUID, vmName, namespace string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID = testutil.TestClusterUUID
	vmName = "openapi-vm-01"
	namespace = "openapi-ns"

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-vm', 'src-openapi', now()) ON CONFLICT DO NOTHING`,
		clusterUUID,
	)
	require.NoError(t, err)

	clusterID := uuid.MustParse(clusterUUID)
	now := time.Now().UTC()
	rec := model.VMRecommendation{
		OrgID:                orgID,
		ClusterUUID:          clusterID,
		VMName:               vmName,
		Namespace:            namespace,
		GuestOS:              "linux",
		CurrentVCPU:          4,
		CurrentMemoryGiB:     8,
		RecommendedVCPU:      4,
		RecommendedMemoryGiB: 16,
		Confidence:           "high",
		Term:                 "short_term",
		Engine:               "cost",
		Notifications:        []byte(`[]`),
		LastRecommendedAt:    now,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	require.NoError(t, vm.PersistVMRecommendations(ctx, pool, []model.VMRecommendation{rec}, nil))

	bucket := time.Now().UTC().Truncate(24 * time.Hour)
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_vm_digests (
			org_id, cluster_uuid, vm_name, namespace, bucket_date, sample_count
		) VALUES ($1, $2, $3, $4, $5, 4)
		ON CONFLICT DO NOTHING`,
		orgID, clusterUUID, vmName, namespace, bucket,
	)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO vm_recommendation_history (
			org_id, cluster_id, vm_name, namespace, term, engine,
			recommended_vcpu, recommended_memory_gib, confidence
		) VALUES ($1, $2, $3, $4, 'short_term', 'cost', 4, 16, 'high')`,
		orgID, clusterUUID, vmName, namespace,
	)
	require.NoError(t, err)
	return clusterUUID, vmName, namespace
}

func enableAllPluginsForContractTest(t *testing.T) {
	t.Helper()
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()
	engine.InitThresholdDefaults(config.GetConfig())
}

func contractTestIdentityMiddleware(orgID string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("Identity", identity.XRHID{
				Identity: identity.Identity{OrgID: orgID},
			})
			c.Set("user.permissions", map[string][]string{"*": {}})
			return next(c)
		}
	}
}

func registerContractTestRoutes(e *echo.Echo) {
	v1 := e.Group(apiV1Prefix)
	api.RegisterV1RoutesForTest(v1, &reship.NoopTriggerer{})
	api.RegisterTestReferenceRoutes(e)
	api.RegisterTestInternalRoutes(e)
	e.GET("/status", api.GetAppStatus)
	e.GET("/healthz", api.GetHealthz)
	e.GET("/readyz", api.GetReadyz)
}

func setupContractTestEcho(t *testing.T, pool *pgxpool.Pool, orgID string) *echo.Echo {
	t.Helper()
	enableAllPluginsForContractTest(t)
	if pool != nil {
		prev := database.Pool
		database.Pool = pool
		prevGorm := database.DB
		database.DB = testutil.OpenTestGORM(pool)
		t.Cleanup(func() {
			database.Pool = prev
			database.DB = prevGorm
		})
	}

	e := echo.New()
	e.Use(contractTestIdentityMiddleware(orgID))
	registerContractTestRoutes(e)
	return e
}

func makeContractRequest(t *testing.T, e *echo.Echo, path string) *httptest.ResponseRecorder {
	const method = http.MethodGet // all contract checks use GET
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

var routeParamPattern = regexp.MustCompile(`\{[^}]+\}|:[^/]+`)

func normalizeRoutePattern(path string) string {
	path = strings.TrimSuffix(path, "/*")
	path = strings.TrimPrefix(path, apiV1Prefix)
	return routeParamPattern.ReplaceAllString(path, "{*}")
}

func collectRegisteredRoutePatterns(e *echo.Echo) map[string]struct{} {
	out := make(map[string]struct{})
	for _, route := range e.Routes() {
		if !strings.HasPrefix(route.Path, apiV1Prefix) && route.Path != "/status" && route.Path != "/healthz" && route.Path != "/readyz" {
			continue
		}
		if route.Method == http.MethodHead {
			continue
		}
		// A grouped Echo router with middleware registers a catch-all
		// RouteNotFound for its prefix. That is a 404 handler, not an endpoint;
		// counting it would report the group root as an undocumented route.
		if route.Method == echo.RouteNotFound {
			continue
		}
		key := route.Method + " " + normalizeRoutePattern(route.Path)
		out[key] = struct{}{}
	}
	return out
}

func collectOpenAPIRoutePatterns(spec openAPISpecDoc) map[string]struct{} {
	out := make(map[string]struct{})
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		if err := json.Unmarshal(raw, &item); err != nil {
			continue
		}
		if item.Get != nil {
			out[http.MethodGet+" "+normalizeRoutePattern(path)] = struct{}{}
		}
		if item.Put != nil {
			out[http.MethodPut+" "+normalizeRoutePattern(path)] = struct{}{}
		}
		if item.Post != nil {
			out[http.MethodPost+" "+normalizeRoutePattern(path)] = struct{}{}
		}
		if item.Delete != nil {
			out[http.MethodDelete+" "+normalizeRoutePattern(path)] = struct{}{}
		}
	}
	return out
}

func TestOpenAPI_SpecIsValidJSON(t *testing.T) {
	spec := loadOpenAPISpec(t)
	assert.NotEmpty(t, spec.Components.Schemas)
	assert.Greater(t, len(spec.Paths), 20)
}

// TestDuplicateJSONKeys_Detector guards the guard: the duplicate
// detector itself must catch duplicates (path-level, nested with path,
// after a string value) and must not flag same-keys in sibling array
// elements.
//
// The string-value cases are the ones that regressed silently (#1052):
// expectKey was cleared for a key and only restored by a non-string value,
// so any duplicate following `"prop": "value"` was invisible — including the
// exact #643 shape the detector exists for.
func TestDuplicateJSONKeys_Detector(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  int
		hasIn string
	}{
		{name: "clean document", raw: `{"paths": {"/a": {"get": {"x": 1}}, "/b": [1, "s", {"k": true}]}, "info": {"v": "1"}}`},
		{name: "duplicate path key", raw: `{"paths": {"/a": {"get": {}}, "/a": {"post": {}}}}`, want: 1, hasIn: "/a"},
		{name: "nested duplicate", raw: `{"a": {"plots": {"x": 1}, "other": [1, 2], "plots": {"x": 2}}}`, want: 1, hasIn: "plots"},
		{name: "same key in sibling array elements", raw: `{"a": [{"k": 1}, {"k": 2}]}`},
		{name: "duplicate after a string value", raw: `{"summary":"a","summary":"b"}`, want: 1, hasIn: "summary"},
		{name: "parameter object repeating name after in", raw: `{"parameters":[{"name":"q","in":"query","name":"r"}]}`, want: 1, hasIn: "name"},
		{name: "string then duplicate inside an array element", raw: `{"paths":{"/a":{"parameters":[{"name":"x","description":"d","name":"y"}]}}}`, want: 1, hasIn: "name"},
		{name: "two duplicates in a row after strings", raw: `{"a":"x","a":"y","b":"z","b":"w"}`, want: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found := duplicateJSONKeys(t, []byte(tc.raw))
			require.Len(t, found, tc.want, "got %v", found)
			if tc.hasIn != "" {
				assert.Contains(t, found[0], tc.hasIn)
			}
		})
	}
}

// TestOpenAPI_SpecHasNoDuplicateKeys guards the #643 bug class:
// encoding/json silently takes last-wins on duplicate object keys, so
// validity checks pass while strict parsers (Jackson, codegen) abort.
// A duplicate path or property means two definitions silently collapse
// into one — always a spec authoring error, never intended.
func TestOpenAPI_SpecHasNoDuplicateKeys(t *testing.T) {
	raw, err := os.ReadFile(openapiJSONPath())
	require.NoError(t, err)
	dups := duplicateJSONKeys(t, raw)
	assert.Empty(t, dups, "duplicate JSON keys silently collapse under last-wins parsing")
}

// TestOpenAPI_LocalRefsResolve fails when a local $ref names a component that
// does not exist. An unresolvable ref resolves to a schema with no properties,
// and every property assertion written against it then passes without checking
// anything. That hole was live while authoring the savings-summary schema: it
// was inserted into components.responses by mistake, the path's $ref dangled,
// and the entire contract suite stayed green (#1052).
func TestOpenAPI_LocalRefsResolve(t *testing.T) {
	spec := loadOpenAPISpec(t)
	raw, err := os.ReadFile(openapiJSONPath())
	require.NoError(t, err)
	var doc map[string]interface{}
	require.NoError(t, json.Unmarshal(raw, &doc))

	refs := map[string][]string{}
	collectLocalRefs(doc, "$", refs)
	require.NotEmpty(t, refs, "the spec must reference its components")

	names := make([]string, 0, len(refs))
	for ref := range refs {
		names = append(names, ref)
	}
	sort.Strings(names)

	for _, ref := range names {
		const schemaPrefix = "#/components/schemas/"
		const responsePrefix = "#/components/responses/"
		switch {
		case strings.HasPrefix(ref, schemaPrefix):
			name := strings.TrimPrefix(ref, schemaPrefix)
			if _, ok := spec.Components.Schemas[name]; !ok {
				assert.Fail(t, fmt.Sprintf(
					"%s references undefined schema (used at %s); assertions behind an unresolvable ref check nothing",
					ref, refs[ref][0]))
			}
		case strings.HasPrefix(ref, responsePrefix):
			name := strings.TrimPrefix(ref, responsePrefix)
			if _, ok := spec.Components.Responses[name]; !ok {
				assert.Fail(t, fmt.Sprintf(
					"%s references undefined response (used at %s); define it under components.responses — a dangling ref documents nothing (#1052, #1059)",
					ref, refs[ref][0]))
			}
		}
	}
}

// collectLocalRefs walks a decoded JSON document recording every local $ref
// against the first location that uses it.
func collectLocalRefs(node interface{}, where string, out map[string][]string) {
	switch value := node.(type) {
	case map[string]interface{}:
		if ref, ok := value["$ref"].(string); ok && strings.HasPrefix(ref, "#/") {
			out[ref] = append(out[ref], where)
		}
		for key, child := range value {
			collectLocalRefs(child, where+"/"+key, out)
		}
	case []interface{}:
		for i, child := range value {
			collectLocalRefs(child, fmt.Sprintf("%s[%d]", where, i), out)
		}
	}
}

// openAPIUndocumentedResponses pins the GET paths whose 200 schema is still a
// bare {"type":"object"}. The floor below fails on any bare response missing
// from this map, and fails on a mapped path once it is documented or its route
// disappears, so the list can only shrink (#1052 leg 3).
// openAPIUndocumentedResponses is the shrink-only debt ledger for GET 200
// responses that document nothing (#1052). It is empty: every GET path now
// resolves a documented shape, and a new bare 200 has to be documented rather
// than pinned. The map stays so the floor's allowlist branch keeps a fixture
// for its own test.
var openAPIUndocumentedResponses = map[string]string{}

// TestOpenAPI_GETResponsesAreDocumented is leg 3's floor: a 200 response whose
// schema resolves to nothing cannot fail a property assertion, so the suite
// reads as enforced while it is not (#1052). Bare responses that pre-date the
// floor are pinned above with the reason they are still bare.
func TestOpenAPI_GETResponsesAreDocumented(t *testing.T) {
	spec := loadOpenAPISpec(t)

	paths := make([]string, 0, len(spec.Paths))
	for path := range spec.Paths {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	documented := 0
	for _, path := range paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(spec.Paths[path], &item))
		if item.Get == nil {
			continue
		}
		response, ok := item.Get.Responses["200"]
		if !ok {
			continue
		}
		reason, pinned := openAPIUndocumentedResponses[path]
		schema, hasJSON := response.jsonResponseSchema()
		switch {
		case hasJSON && spec.describesObject(schema):
			documented++
			if pinned {
				assert.Fail(t, fmt.Sprintf(
					"%s is documented now, so its openAPIUndocumentedResponses entry is stale (was: %s)",
					path, reason))
			}
		case !pinned:
			assert.Fail(t, fmt.Sprintf(
				"%s serves a 200 response with no documented properties; document it, or pin it in openAPIUndocumentedResponses with the reason",
				path))
		}
	}

	// The floor is only meaningful if most of the surface already clears it.
	require.Greater(t, documented, 20, "expected the documented majority to resolve properties, got %d", documented)

	for path, reason := range openAPIUndocumentedResponses {
		_, ok := spec.Paths[path]
		require.True(t, ok, "openAPIUndocumentedResponses pins %s, which is not a path in openapi.json", path)
		require.NotEmpty(t, reason, "openAPIUndocumentedResponses needs a reason for %s", path)
	}
}

// describesObject reports whether a response schema documents an object: it
// resolves through $ref, allOf and oneOf/anyOf, and an array counts when its
// items resolve to a documented object. oneOf is how a response whose shape the
// query selects among components is written down; a branch that documents an
// object is a documented shape.
func (spec openAPISpecDoc) describesObject(raw json.RawMessage) bool {
	var node map[string]interface{}
	if err := json.Unmarshal(raw, &node); err != nil {
		return false
	}
	return spec.describesObjectNode(node, 0)
}

func (spec openAPISpecDoc) describesObjectNode(node map[string]interface{}, depth int) bool {
	if node == nil || depth > 8 {
		return false
	}
	if ref, ok := node["$ref"].(string); ok {
		const prefix = "#/components/schemas/"
		if !strings.HasPrefix(ref, prefix) {
			return false
		}
		component, ok := spec.Components.Schemas[strings.TrimPrefix(ref, prefix)]
		if !ok {
			return false
		}
		var target map[string]interface{}
		if err := json.Unmarshal(component, &target); err != nil {
			return false
		}
		return spec.describesObjectNode(target, depth+1)
	}
	if props, ok := node["properties"].(map[string]interface{}); ok && len(props) > 0 {
		return true
	}
	for _, combinator := range []string{"allOf", "oneOf", "anyOf"} {
		if members, ok := node[combinator].([]interface{}); ok {
			for _, member := range members {
				if object, ok := member.(map[string]interface{}); ok && spec.describesObjectNode(object, depth+1) {
					return true
				}
			}
		}
	}
	if items, ok := node["items"].(map[string]interface{}); ok {
		return spec.describesObjectNode(items, depth+1)
	}
	return false
}

// duplicateJSONKeys walks the raw document tracking keys per object
// scope and returns descriptions of any key appearing twice in one
// object (e.g. "paths./recommendations/...x" or "properties.plots").
func duplicateJSONKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	type frame struct {
		isObject  bool
		expectKey bool
		keys      map[string]bool
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	var dups []string
	var stack []frame
	var path []string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch tok := tok.(type) {
		case json.Delim:
			switch tok {
			case '{':
				stack = append(stack, frame{isObject: true, expectKey: true, keys: map[string]bool{}})
			case '[':
				stack = append(stack, frame{isObject: false})
				path = append(path, "[]")
			case '}', ']':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
				if len(path) > 0 {
					path = path[:len(path)-1]
				}
				if len(stack) > 0 && stack[len(stack)-1].isObject {
					stack[len(stack)-1].expectKey = true
				}
			}
		case string:
			if len(stack) == 0 || !stack[len(stack)-1].isObject || !stack[len(stack)-1].expectKey {
				// A string consumed as a value: commas are not tokens, so the
				// next token in this object is a key again. Leaving expectKey
				// false here made every key after a string value invisible to
				// the duplicate check (#1052) — the #643 shape is exactly
				// "summary":"a" followed by another "summary".
				if len(stack) > 0 && stack[len(stack)-1].isObject {
					stack[len(stack)-1].expectKey = true
				}
				continue // array element or object value, not a key
			}
			top := &stack[len(stack)-1]
			if top.keys[tok] {
				dups = append(dups, strings.Join(append(append([]string{}, path...), tok), "."))
			}
			top.keys[tok] = true
			path = append(path, tok)
			top.expectKey = false
		default:
			// Numbers, bools, null: a value was just consumed; the next
			// token in an enclosing object (after its comma) is a key.
			if len(stack) > 0 && stack[len(stack)-1].isObject {
				stack[len(stack)-1].expectKey = true
			}
		}
	}
	return dups
}

func TestOpenAPI_NodeBusinessHoursRecommendationSchema(t *testing.T) {
	spec := loadOpenAPISpec(t)
	bh := spec.componentSchema("NodeBusinessHoursRecommendation")
	require.NotNil(t, bh, "NodeBusinessHoursRecommendation must exist in components.schemas")
	props, ok := bh["properties"].(map[string]interface{})
	require.True(t, ok)
	for _, name := range []string{"recommended_cpu_cores", "recommended_memory_gib", "reason", "notifications"} {
		_, has := props[name]
		assert.True(t, has, "NodeBusinessHoursRecommendation missing %s", name)
	}
	detail := spec.componentSchema("NodeUtilizationDetailRec")
	require.NotNil(t, detail)
	rtProps, _ := detail["properties"].(map[string]interface{})
	require.Contains(t, rtProps, "recommendation_terms")
	rt, _ := rtProps["recommendation_terms"].(map[string]interface{})
	desc, _ := rt["description"].(string)
	assert.Contains(t, desc, "business_hours")
	assert.Contains(t, desc, "all-hours")
}

func TestOpenAPI_VMBusinessHoursRecommendationSchema(t *testing.T) {
	spec := loadOpenAPISpec(t)
	bh := spec.componentSchema("VMBusinessHoursRecommendation")
	require.NotNil(t, bh, "VMBusinessHoursRecommendation must exist in components.schemas")
	props, ok := bh["properties"].(map[string]interface{})
	require.True(t, ok)
	for _, name := range []string{"recommended_vcpu", "recommended_memory_gib", "reason", "notifications"} {
		_, has := props[name]
		assert.True(t, has, "VMBusinessHoursRecommendation missing %s", name)
	}
	desc, _ := bh["description"].(string)
	assert.Contains(t, desc, "thin")
	assert.Contains(t, desc, "82")
	assert.Contains(t, desc, "Kruize")
	assert.Contains(t, desc, "not a copy of the full VM recommendation")
	detail := getResponseSchema(spec, "/recommendations/openshift/vm/detail")
	require.NotNil(t, detail)
	detailProps, _ := detail["properties"].(map[string]interface{})
	require.Contains(t, detailProps, "business_hours")
}

func TestOpenAPI_ThresholdSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-thresholds"
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/container")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/container")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	// The deprecated alias serves whichever shape recommendation_type selects,
	// written down as oneOf. The envelope helpers resolve neither a combinator
	// nor the query parameter, so each type is asserted against the component
	// the handler's own switch returns — the same component the canonical
	// /settings/{type} route points at.
	aliasShapes := []struct{ recType, component string }{
		{"container", "ThresholdSettings"},
		{"namespace", "ThresholdSettings"},
		{"node", "NodeThresholdSettings"},
		{"gpu", "GPUThresholdSettings"},
		{"pvc", "PVCThresholdSettings"},
	}
	for _, shape := range aliasShapes {
		deprecatedRec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/thresholds?recommendation_type="+shape.recType)
		require.Equal(t, http.StatusOK, deprecatedRec.Code, "recommendation_type=%s body: %s", shape.recType, deprecatedRec.Body.String())
		assert.Equal(t, "true", deprecatedRec.Header().Get("Deprecation"), "recommendation_type=%s", shape.recType)
		assertResponseHasSpecProperties(t, deprecatedRec.Body.Bytes(), spec.componentSchema(shape.component))
	}
}

func TestOpenAPI_SavingsSummary_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-savings"
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/savings-summary")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/savings-summary")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

// seedOpenAPINodeRecommendation inserts one utilization row so a list or detail
// response has a real item to validate against its row schema.
func seedOpenAPINodeRecommendation(t *testing.T, pool *pgxpool.Pool, orgID, clusterAlias, nodeName string) {
	t.Helper()
	clusterUUID := testutil.TestClusterUUID

	_, err := pool.Exec(context.Background(), `
		INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, $2, 'src-od', now()) ON CONFLICT DO NOTHING`, clusterUUID, clusterAlias)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes,
			node_role
		) VALUES ($1, $2::uuid, $3, 'medium', 'cost',
			0.1, 0.2, 0.15, 0.25, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}', 'worker')`,
		orgID, clusterUUID, nodeName)
	require.NoError(t, err)
}

func TestOpenAPI_NodeUtilizationDetail_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-node-detail"
	e := setupContractTestEcho(t, pool, orgID)

	seedOpenAPINodeRecommendation(t, pool, orgID, "openapi-detail", "openapi-worker")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/nodes/openapi-worker")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/nodes/{node}")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_NodeRecommendations_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-nodes"
	e := setupContractTestEcho(t, pool, orgID)

	// Seed a row: an empty list would make the row assertion below vacuous.
	seedOpenAPINodeRecommendation(t, pool, orgID, "openapi-nodes", "openapi-nodes-worker")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/nodes?limit=1")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/nodes")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	rowSchema := spec.componentSchema("NodeUtilizationRec")
	require.NotNil(t, rowSchema, "node list rows are described by the NodeUtilizationRec component")
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), rowSchema)
}

func seedOpenAPINodeGPUTimeslicingRecommendation(t *testing.T, pool *pgxpool.Pool, orgID string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID := testutil.TestClusterUUID
	nodeName := "openapi-gpu-ts-node"

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-gpu-ts', 'src-openapi-gpu-ts', now()) ON CONFLICT DO NOTHING`,
		clusterUUID,
	)
	require.NoError(t, err)

	candidates := `[{"namespace":"ml","workload":"train","container":"gpu-1","sm_active_avg":0.12,"classification":"underutilized"}]`
	_, err = pool.Exec(ctx, `
		INSERT INTO node_gpu_timeslicing_recommendations (
			org_id, cluster_uuid, node_name, gpu_model, term,
			recommended_replicas, confidence, confidence_level,
			candidate_count, impacted_count,
			candidate_containers, impacted_containers,
			notification_codes, estimated_savings_cents, savings_per_gpu_cents
		) VALUES (
			$1, $2, $3, 'NVIDIA T4', 'medium',
			4, 0.75, 0.75, 1, 0,
			$4::jsonb, '[]'::jsonb,
			'{36}', 40000, 10000
		)`,
		orgID, clusterUUID, nodeName, candidates,
	)
	require.NoError(t, err)
}

func TestOpenAPI_GPUTimeslicingRecommendations_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-gpu-ts"
	seedOpenAPINodeGPUTimeslicingRecommendation(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/gpu/timeslicing?limit=10")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/gpu/timeslicing")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	rowSchema := spec.componentSchema("NodeGPURecommendation")
	require.NotNil(t, rowSchema, "timeslicing list rows are described by the NodeGPURecommendation component")
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), rowSchema)
}

func seedOpenAPINodeGPUTimeslicingHistory(t *testing.T, pool *pgxpool.Pool, orgID string) (clusterUUID, nodeName string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID = testutil.TestClusterUUID
	nodeName = "openapi-gpu-ts-hist-node"

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-gpu-ts-hist', 'src-openapi-gpu-ts-hist', now()) ON CONFLICT DO NOTHING`,
		clusterUUID,
	)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO node_gpu_timeslicing_recommendation_history (
			org_id, cluster_uuid, node_name, gpu_model, term,
			recommended_replicas, confidence, candidate_count, impacted_count,
			estimated_savings_cents
		) VALUES (
			$1, $2::uuid, $3, 'NVIDIA T4', 'medium',
			4, 0.75, 2, 1, 40000
		)`,
		orgID, clusterUUID, nodeName,
	)
	require.NoError(t, err)
	return clusterUUID, nodeName
}

func TestOpenAPI_GPUTimeslicingHistory_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-gpu-ts-hist"
	clusterUUID, nodeName := seedOpenAPINodeGPUTimeslicingHistory(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/gpu/timeslicing/history?cluster_uuid=%s&node_name=%s&limit=10&offset=0",
		apiV1Prefix, clusterUUID, nodeName))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/gpu/timeslicing/history")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("NodeGPUTimeslicingHistoryRow"))
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), listSchema, "gpu timeslicing history")
}

func TestOpenAPI_NodeHourlyUtilization_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-node-hourly"
	clusterUUID, nodeName := seedOpenAPINodeHourlyDigests(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/node/%s/hourly-utilization?cluster_uuid=%s&days=2",
		apiV1Prefix, nodeName, clusterUUID))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/node/{node-id}/hourly-utilization")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("NodeHourlyUtilizationRow"))
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), listSchema, "node hourly utilization")
}

func seedOpenAPINodeHourlyDigests(t *testing.T, pool *pgxpool.Pool, orgID string) (clusterUUID, nodeName string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID = testutil.TestClusterUUID
	nodeName = "openapi-hourly-node"

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-hourly', 'src-openapi-hourly', now()) ON CONFLICT DO NOTHING`,
		clusterUUID,
	)
	require.NoError(t, err)

	reportDate := time.Now().UTC().AddDate(0, 0, -1).Truncate(24 * time.Hour)
	testutil.EnsureMonthlyPartition(t, pool, "hourly_node_digests", reportDate)
	_, err = pool.Exec(ctx, `
		INSERT INTO hourly_node_digests (
			org_id, cluster_uuid, node_name, report_date, hour,
			cpu_usage_p95_mc, mem_usage_p95_kib, sample_count, max_pod_count
		) VALUES
			($1, $2::uuid, $3, $4, 0, 120, 3072, 6, 12),
			($1, $2::uuid, $3, $4, 1, 180, 4096, 6, 13)`,
		orgID, clusterUUID, nodeName, reportDate)
	require.NoError(t, err)
	return clusterUUID, nodeName
}

func TestOpenAPI_VMRecommendations_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-vm"
	e := setupContractTestEcho(t, pool, orgID)
	seedOpenAPIVMRecommendation(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/vm?limit=1")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/vm")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	// The envelope alone would let a list row's shape drift: data.items reuses
	// the detail component, so it needs a real row to validate against.
	rowSchema := spec.componentSchema("VMRecommendationDetail")
	require.NotNil(t, rowSchema, "vm list rows are described by the VMRecommendationDetail component")
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), rowSchema)
}

func TestOpenAPI_VMRecommendationDetail_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-vm-detail"
	e := setupContractTestEcho(t, pool, orgID)
	clusterUUID, vmName, namespace := seedOpenAPIVMRecommendation(t, pool, orgID)

	// The business_hours nest requires an enabled schedule (#541): without
	// one the handler correctly omits it, which the spec-property assertion
	// below would flag. Seed cluster scope only — the history test sharing
	// seedOpenAPIVMRecommendation stays schedule-free.
	require.NoError(t, bhschedule.UpsertSchedule(context.Background(), pool, bhschedule.Schedule{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "",
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "09:00", EndTime: "17:00", Enabled: true,
	}))

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/vm/detail?cluster_uuid=%s&vm_name=%s&namespace=%s&term=short_term&engine=cost",
		apiV1Prefix, clusterUUID, vmName, namespace))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/vm/detail")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var detail map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	digests, ok := detail["daily_digests"].([]interface{})
	assert.True(t, ok && len(digests) > 0, "detail should include daily_digests when digest data is seeded")
}

func TestOpenAPI_VMRecommendationHistory_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-vm-history"
	e := setupContractTestEcho(t, pool, orgID)
	clusterUUID, vmName, namespace := seedOpenAPIVMRecommendation(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/vms/%s/history?cluster_uuid=%s&namespace=%s&term=short_term&engine=cost&limit=10&offset=0",
		apiV1Prefix, vmName, clusterUUID, namespace))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/vms/{vm_name}/history")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("VMRecommendationHistoryRow"))
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), listSchema, "vm history")
}

func TestOpenAPI_VMSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-vm-settings"
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/vm")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/vm")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assertObjectHasSpecProperties(t, resp["thresholds"].(map[string]interface{}), spec.componentSchema("VMThresholdSettings"), "thresholds")
	assertObjectHasSpecProperties(t, resp["memory_floors"].(map[string]interface{}), spec.componentSchema("VMMemoryFloorsSettings"), "memory_floors")
	assertObjectHasSpecProperties(t, resp["stability"].(map[string]interface{}), spec.componentSchema("VMStabilitySettings"), "stability")
	assertObjectHasSpecProperties(t, resp["disk"].(map[string]interface{}), spec.componentSchema("VMDiskSettings"), "disk")
	assertObjectHasSpecProperties(t, resp["io"].(map[string]interface{}), spec.componentSchema("VMIOSettings"), "io")
	assertObjectHasSpecProperties(t, resp["gpu"].(map[string]interface{}), spec.componentSchema("VMGPUSettings"), "gpu")
	_, ok := resp["cpu_adaptive_margin_enabled"].(bool)
	assert.True(t, ok, "cpu_adaptive_margin_enabled must be a boolean")
}

func TestOpenAPI_VMTermSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-vm-terms"
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/vm/terms")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/vm/terms")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	terms, ok := resp["terms"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, terms)
	first, ok := terms[0].(map[string]interface{})
	require.True(t, ok)
	for _, prop := range []string{"name", "window_days", "min_data_days", "decay_halflife_hours", "locked", "is_default"} {
		_, exists := first[prop]
		assert.True(t, exists, "terms[0] missing property %q", prop)
	}
}

func TestOpenAPI_AllSpecPathsHaveRoutes(t *testing.T) {
	spec := loadOpenAPISpec(t)
	enableAllPluginsForContractTest(t)

	e := echo.New()
	registerContractTestRoutes(e)
	registered := collectRegisteredRoutePatterns(e)
	specRoutes := collectOpenAPIRoutePatterns(spec)

	var missing []string
	for key := range specRoutes {
		if _, ok := registered[key]; !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	assert.Empty(t, missing, "OpenAPI paths without registered routes")
}

func TestOpenAPI_AllRoutesHaveSpecPaths(t *testing.T) {
	spec := loadOpenAPISpec(t)
	enableAllPluginsForContractTest(t)

	e := echo.New()
	registerContractTestRoutes(e)
	registered := collectRegisteredRoutePatterns(e)
	specRoutes := collectOpenAPIRoutePatterns(spec)

	skipPaths := map[string]struct{}{
		"GET /status":  {},
		"GET /healthz": {},
		"GET /readyz":  {},
		// The served spec is deliberately absent from itself (#1140): a
		// generated client would gain a spec-fetch method nothing calls, and the
		// served copy is filtered per deployment, so a client bootstrapped from
		// its own output would differ with ROS_ENABLED_PLUGINS (#605). The
		// route-existence half of this contract does not whitelist it — it is
		// registered, so it needs no exemption there.
		"GET /recommendations/openshift/openapi.json": {},
		// Internal platform endpoints (no identity middleware, registered by
		// RegisterInternalRoutes): intentionally absent from the public spec.
		"POST /internal/tags/sync":                {},
		"GET /internal/tags/status":               {},
		"POST /internal/cost-groups/sync":         {},
		"POST /internal/recalculate-savings":      {},
		"POST /internal/backfill-gpu-timeslicing": {},
	}

	var missing []string
	for key := range registered {
		if _, skip := skipPaths[key]; skip {
			continue
		}
		if _, ok := specRoutes[key]; !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	assert.Empty(t, missing, "Registered routes without OpenAPI paths")
}

func seedOpenAPINamespaceRecommendation(t *testing.T, pool *pgxpool.Pool) (namespaceID string) {
	t.Helper()
	ctx := context.Background()
	namespaceName := "openapi-ns-hist"
	orgID := testutil.TestOrgID // all callers seed under the shared test org
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-ns-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	testutil.SeedNamespaceDigestSeries(t, pool, namespaceName, 7, 200, 10, 524288, 1024)
	end := testutil.BaseDate.AddDate(0, 0, 6)
	results, err := engine.RecommendAllNamespaces(ctx, pool, orgID, testutil.TestClusterUUID, testutil.BaseDate, end)
	require.NoError(t, err)
	require.NotEmpty(t, results)
	require.NoError(t, engine.WriteNamespaceRecommendations(ctx, pool, results))
	require.NoError(t, engine.WriteNamespaceRecommendationHistory(ctx, pool, results))
	// The ingest path refreshes the namespace key catalog after writing rows
	// (services/report_processor.go), and the sweep re-derives it after pruning
	// (engine/retention.go). Do the same here: since #1169 the list answers from
	// the native query alone, so a fixture without catalog rows represents no
	// reachable production state and would answer an empty page.
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, orgID))

	return model.NativeNamespaceID(testutil.TestClusterUUID, namespaceName)
}

// TestOpenAPI_ContainerListPaths_ResponseFields pins the two primary container
// list paths (#1061). Their 200 responses live under
// "application/json; charset=UTF-8", a media key getResponseSchema could not
// read, so nothing validated their payloads against the spec at all.
func TestOpenAPI_ContainerListPaths_ResponseFields(t *testing.T) {
	spec := loadOpenAPISpec(t)
	app, identityHeader, _ := setupContractTestApp(t)

	itemSchema := spec.componentSchema("Recommendations")
	require.NotNil(t, itemSchema, "container list items are described by the Recommendations component")

	for _, path := range []string{
		"/recommendations/openshift",
		"/recommendations/openshift/container",
	} {
		t.Run(path, func(t *testing.T) {
			rec := contractGETRaw(t, app, identityHeader, apiV1Prefix+path+"?limit=5")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			schema := getResponseSchema(spec, path)
			require.NotNil(t, schema, "%s must be described under a JSON media type in openapi.json", path)
			assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
			assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), itemSchema)
		})
	}
}

// canonicalDetailID returns a container id whose native rows exist, so the
// canonical detail route takes the native branch.
func canonicalDetailID(t *testing.T, ctx context.Context) string {
	t.Helper()
	var id string
	require.NoError(t, database.Pool.QueryRow(ctx,
		`SELECT container_id FROM recommendation_sets WHERE stale = false LIMIT 1`).Scan(&id))
	require.NotEmpty(t, id)
	return id
}

var detailTermComponents = map[string]string{
	"short_term":  "ShortTermRecommendation",
	"medium_term": "MediumTermRecommendation",
	"long_term":   "LongTermRecommendation",
}

// assertDetailPayloadShape walks the nested recommendations payload against the
// component that describes the serving branch: the native branch builds
// DetailRecommendations, the legacy fallback serves the stored legacy payload.
// duration_in_hours and recommendation_engines are demanded here rather than
// declared required, because the shared term component is also used by the
// list row, whose terms carry the engines only.
func assertDetailPayloadShape(t *testing.T, spec openAPISpecDoc, body map[string]interface{}, payloadComponent string) {
	t.Helper()
	payload, ok := body["recommendations"].(map[string]interface{})
	require.True(t, ok, "the detail body carries a recommendations object")
	assertObjectHasSpecProperties(t, payload, spec.componentSchema(payloadComponent), "recommendations")

	terms, ok := payload["recommendation_terms"].(map[string]interface{})
	require.True(t, ok, "recommendations carries recommendation_terms")
	for key, component := range detailTermComponents {
		raw, ok := terms[key]
		require.True(t, ok, "recommendation_terms carries %s", key)
		term, ok := raw.(map[string]interface{})
		require.True(t, ok, "%s is an object", key)
		label := "recommendations.recommendation_terms." + key
		assertObjectHasSpecProperties(t, term, spec.componentSchema(component), label)
		assert.Contains(t, term, "duration_in_hours", "%s carries the term duration", label)
		assert.Contains(t, term, "recommendation_engines", "%s carries its engine block", label)
		if plots, present := term["plots"]; present {
			plot, ok := plots.(map[string]interface{})
			require.True(t, ok, "%s.plots is an object when present", label)
			assertObjectHasSpecProperties(t, plot, spec.componentSchema("NativePlot"), label+".plots")
		}
	}
}

func detailBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

// TestOpenAPI_ContainerDetailCanonical_ResponseFields pins the canonical
// detail body: it takes the native branch, which serves currency, idle_state
// and per-term plots, and the four native-only nested fields the legacy
// fallback never carries.
func TestOpenAPI_ContainerDetailCanonical_ResponseFields(t *testing.T) {
	spec := loadOpenAPISpec(t)
	app, identityHeader, ctx := setupContractTestApp(t)
	id := canonicalDetailID(t, ctx)

	// The contract fixture leaves the digest replica facts NULL, so the replicas
	// and replica_optimization blocks are absent unless seeded. Seed them, so the
	// component is checked against blocks the handler actually serves.
	_, err := database.Pool.Exec(ctx, `UPDATE recommendation_sets
		SET pod_count_min = 2, pod_count_max = 3, pod_count_avg = 2,
		    desired_replicas = 3, available_replicas = 3,
		    recommended_replicas = 2, replica_confidence = 'high',
		    replica_explanation = 'steady load'
		WHERE container_id = $1`, id)
	require.NoError(t, err)

	rec := contractGETRaw(t, app, identityHeader, apiV1Prefix+"/recommendations/openshift/"+id)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/{recommendation-id}")
	require.NotNil(t, schema)
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	body := detailBody(t, rec)
	assert.Equal(t, id, body["id"])
	assert.Contains(t, body, "currency", "the native branch prices the row")
	assert.Contains(t, body, "idle_state", "the native branch classifies idleness")
	assertDetailPayloadShape(t, spec, body, "DetailRecommendationPayload")

	payload := body["recommendations"].(map[string]interface{})
	replicas, ok := payload["replicas"].(map[string]interface{})
	require.True(t, ok, "the seeded replica facts are served on the native branch")
	assert.EqualValues(t, 2, replicas["min"])
	assert.EqualValues(t, 3, replicas["max"])
	assert.EqualValues(t, 2, replicas["avg"])
	assert.EqualValues(t, 3, replicas["desired"])
	assert.EqualValues(t, 3, replicas["available"])
	assert.Equal(t, "kube_state_metrics", replicas["source"])
	replicaOpt, ok := payload["replica_optimization"].(map[string]interface{})
	require.True(t, ok, "the seeded replica recommendation is served on the native branch")
	assert.EqualValues(t, 2, replicaOpt["recommended_replicas"])
	assert.Equal(t, "high", replicaOpt["confidence"])
	assert.Equal(t, "steady load", replicaOpt["explanation"])

	terms := payload["recommendation_terms"].(map[string]interface{})
	for key := range detailTermComponents {
		term := terms[key].(map[string]interface{})
		_, hasPlots := term["plots"]
		assert.True(t, hasPlots, "%s carries digest plots on the native branch", key)
		_, hasStart := term["monitoring_start_time"]
		assert.False(t, hasStart, "%s is the native term shape: no monitoring_start_time", key)
	}
}

// TestOpenAPI_ContainerDetailLegacyAlias_ResponseFields pins the detail alias,
// which stays on the legacy handler in every mode: the 10 core fields, no
// currency/idle_state, notification_codes on the payload and
// monitoring_start_time on the terms instead of plots.
func TestOpenAPI_ContainerDetailLegacyAlias_ResponseFields(t *testing.T) {
	spec := loadOpenAPISpec(t)
	app, identityHeader, ctx := setupContractTestApp(t)
	id := canonicalDetailID(t, ctx)

	rec := contractGETRaw(t, app, identityHeader, apiV1Prefix+"/recommendations/openshift/container/"+id)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/container/{recommendation-id}")
	require.NotNil(t, schema)
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	body := detailBody(t, rec)
	assert.NotContains(t, body, "currency", "the alias keeps the legacy field set")
	assert.NotContains(t, body, "idle_state")
	assertDetailPayloadShape(t, spec, body, "RecommendationPayload")

	payload := body["recommendations"].(map[string]interface{})
	assert.Contains(t, payload, "notification_codes", "the legacy payload carries the deduplicated codes")
	terms := payload["recommendation_terms"].(map[string]interface{})
	for key := range detailTermComponents {
		term := terms[key].(map[string]interface{})
		_, hasStart := term["monitoring_start_time"]
		assert.True(t, hasStart, "%s carries the legacy monitoring_start_time", key)
		_, hasPlots := term["plots"]
		assert.False(t, hasPlots, "%s is the legacy term shape: no plots", key)
	}
}

// TestOpenAPI_ContainerDetailFallback_ResponseFields forces the native lookup
// to miss (stale rows) so the canonical route serves its legacy fallback. The
// same component must describe it, with the native-only fields absent.
func TestOpenAPI_ContainerDetailFallback_ResponseFields(t *testing.T) {
	spec := loadOpenAPISpec(t)
	app, identityHeader, ctx := setupContractTestApp(t)
	id := canonicalDetailID(t, ctx)

	_, err := database.Pool.Exec(ctx,
		`UPDATE recommendation_sets SET stale = true WHERE container_id = $1`, id)
	require.NoError(t, err)

	rec := contractGETRaw(t, app, identityHeader, apiV1Prefix+"/recommendations/openshift/"+id)
	require.Equal(t, http.StatusOK, rec.Code, "the fallback must still serve: %s", rec.Body.String())

	// Same declaration as the native branch: the fallback body is a subset.
	schema := getResponseSchema(spec, "/recommendations/openshift/{recommendation-id}")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	body := detailBody(t, rec)
	assert.NotContains(t, body, "currency", "the fallback does not resolve a currency")
	assert.NotContains(t, body, "idle_state")
	assertDetailPayloadShape(t, spec, body, "RecommendationPayload")

	terms := body["recommendations"].(map[string]interface{})["recommendation_terms"].(map[string]interface{})
	for key := range detailTermComponents {
		term := terms[key].(map[string]interface{})
		_, hasStart := term["monitoring_start_time"]
		assert.True(t, hasStart, "%s is the legacy term shape on the fallback", key)
	}
}

// TestOpenAPI_HCPDetail_ResponseFields pins the HCP detail: the native shape
// plus the management topology fact, and a payload that carries
// estimated_monthly_savings while current and plots can be absent.
func TestOpenAPI_HCPDetail_ResponseFields(t *testing.T) {
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID + "-openapi-hcp-detail"
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	t.Setenv("ROS_ENABLED_PLUGINS", "container,hcp")
	config.ResetForTest()
	_ = config.GetConfig()
	t.Cleanup(func() { config.ResetForTest(); _ = config.GetConfig() })

	seedManagementScopeFixtures(t, pool, orgID)
	var id string
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT container_id FROM recommendation_sets WHERE org_id = $1 AND workload = 'pl-b'`, orgID).Scan(&id))

	e := hcpTestEcho(nil)
	req := httptest.NewRequest(http.MethodGet,
		apiV1Prefix+"/recommendations/openshift/hcp/"+id+"?filter[scope]=management", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/hcp/{recommendation-id}")
	require.NotNil(t, schema)
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	body := detailBody(t, rec)
	assert.Equal(t, true, body["management"], "the management row serves the topology fact")
	assertDetailPayloadShape(t, spec, body, "DetailRecommendationPayload")
	payload := body["recommendations"].(map[string]interface{})
	assert.Contains(t, payload, "estimated_monthly_savings",
		"the HCP payload prices the row; the component must declare it")
}

// TestOpenAPI_DetailPaths_UseIntendedComponents pins the component split that
// the #1134 recon established: the container alias keeps the legacy body, while
// the canonical and HCP detail routes serve the native-capable one. A response
// check cannot catch a swap, because the legacy body is a subset of the native
// body, so the reference itself is asserted.
func TestOpenAPI_DetailPaths_UseIntendedComponents(t *testing.T) {
	spec := loadOpenAPISpec(t)

	want := map[string]string{
		"/recommendations/openshift/{recommendation-id}":           "RecommendationDetail",
		"/recommendations/openshift/container/{recommendation-id}": "Recommendations",
		"/recommendations/openshift/hcp/{recommendation-id}":       "RecommendationDetail",
	}
	for path, component := range want {
		t.Run(path, func(t *testing.T) {
			raw, ok := spec.Paths[path]
			require.True(t, ok, "%s must be documented", path)
			var item openAPIPathItem
			require.NoError(t, json.Unmarshal(raw, &item))
			op := item.operation(http.MethodGet)
			require.NotNil(t, op, "%s must document GET", path)
			resp, ok := op.Responses["200"]
			require.True(t, ok, "%s must document a 200 response", path)
			rawSchema, ok := resp.jsonResponseSchema()
			require.True(t, ok, "%s must describe a JSON 200 response", path)

			var node struct {
				Ref string `json:"$ref"`
			}
			require.NoError(t, json.Unmarshal(rawSchema, &node))
			require.Equal(t, "#/components/schemas/"+component, node.Ref,
				"%s must be described by %s: the two bodies nest, so only the reference distinguishes them", path, component)
		})
	}
}

func TestOpenAPI_NamespaceRecommendations_List_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	_ = seedOpenAPINamespaceRecommendation(t, pool)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/namespaces?limit=1")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/namespaces")
	require.NotNil(t, schema, "openapi.json must describe the list response under its JSON media type")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_NamespaceRecommendations_List_OmitsBusinessHours(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	_ = seedOpenAPINamespaceRecommendation(t, pool)
	e := setupContractTestEcho(t, pool, orgID)

	// limit>1 so shouldSkipListEnrichment is false (limit<=1 is not the #497 path).
	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/namespaces?limit=10")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.NotContains(t, rec.Body.String(), `"business_hours"`)
}

func TestOpenAPI_NamespaceRecommendations_Detail_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	namespaceID := seedOpenAPINamespaceRecommendation(t, pool)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/namespaces/%s", apiV1Prefix, namespaceID))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/namespaces/{recommendation-id}")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_NamespaceRecommendations_History_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	namespaceID := seedOpenAPINamespaceRecommendation(t, pool)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/namespaces/%s/history?filter[term]=short_term&filter[engine]=cost&limit=10",
		apiV1Prefix, namespaceID))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/namespaces/{recommendation-id}/history")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("NamespaceRecommendationHistoryRow"))
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), listSchema, "namespace history")
}

func TestOpenAPI_NamespaceSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-ns-settings"
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/namespace")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/namespace")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func assertThresholdPluginFields(t *testing.T, body []byte, fields []string) {
	t.Helper()
	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(body, &resp))
	for _, field := range fields {
		_, ok := resp[field]
		assert.True(t, ok, "threshold settings missing field %q", field)
	}
}

func seedContractTestBHCluster(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID string) {
	t.Helper()
	ctx := context.Background()
	var tenantID int64
	err := pool.QueryRow(ctx, `
		INSERT INTO rh_accounts (org_id) VALUES ($1)
		ON CONFLICT (org_id) DO UPDATE SET org_id = EXCLUDED.org_id
		RETURNING id`, orgID).Scan(&tenantID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES ($1, $2::uuid, 'openapi-bh-cluster', 'src-bh-contract', now()) ON CONFLICT DO NOTHING`,
		tenantID, clusterUUID)
	require.NoError(t, err)
}

func assertBusinessHoursSettingsResponse(t *testing.T, body []byte, schema map[string]interface{}) {
	t.Helper()
	require.NotNil(t, schema, "business hours schema must be resolved from openapi.json")

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(body, &resp))

	_, ok := resp["enabled"].(bool)
	assert.True(t, ok, "business hours response must include enabled boolean")

	bhOptional := map[string]struct{}{
		"timezone":            {},
		"schedule":            {},
		"off_hours_weight":    {},
		"reship_status":       {},
		"reship_status_since": {},
		"settings_locked":     {},
		"locked_fields":       {},
	}
	for _, prop := range schemaPropertyNames(schema) {
		if _, skip := bhOptional[prop]; skip {
			continue
		}
		_, exists := resp[prop]
		assert.True(t, exists, "business hours response missing property %q", prop)
	}
}

func TestOpenAPI_NodeThresholdSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-node-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/node")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/node")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_GPUThresholdSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-gpu-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/gpu")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/gpu")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func seedOpenAPIPVCRecommendation(t *testing.T, pool *pgxpool.Pool, orgID string) (namespace, pvcName string) {
	t.Helper()
	ctx := context.Background()
	namespace = "openapi-pvc-ns"
	pvcName = "openapi-pvc-01"

	_, err := pool.Exec(ctx,
		`INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-pvc', 1, NOW()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID,
	)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO pvc_recommendation_sets (
			org_id, cluster_uuid, namespace, persistentvolumeclaim, term,
			storageclass, recommendation_type, usage_ratio, capacity_bytes, usage_bytes_max,
			notification_codes, data_days, updated_at
		) VALUES ($1, $2, $3, $4, 'medium', 'gp3-csi', 'oversized', 0.1, 10737418240, 1073741824, '{}', 14, NOW())
		ON CONFLICT (org_id, cluster_uuid, namespace, persistentvolumeclaim, term) DO NOTHING`,
		orgID, testutil.TestClusterUUID, namespace, pvcName,
	)
	require.NoError(t, err)
	return namespace, pvcName
}

func seedOpenAPIPVCDetailData(t *testing.T, pool *pgxpool.Pool, orgID, namespace, pvcName string) {
	t.Helper()
	ctx := context.Background()
	for _, term := range []string{"short", "medium", "long"} {
		_, err := pool.Exec(ctx, `
			INSERT INTO pvc_recommendation_sets (
				org_id, cluster_uuid, namespace, persistentvolumeclaim, term,
				recommendation_type, usage_ratio, capacity_bytes, usage_bytes_max,
				notification_codes, data_days, updated_at
			) VALUES ($1, $2, $3, $4, $5, 'near_full', 0.9, 10737418240, 9663676416, '{}', 30, NOW())
			ON CONFLICT (org_id, cluster_uuid, namespace, persistentvolumeclaim, term) DO NOTHING`,
			orgID, testutil.TestClusterUUID, namespace, pvcName, term,
		)
		require.NoError(t, err)
	}

	bucketDate := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	monthEnd := bucketDate.AddDate(0, 1, 0)
	partName := fmt.Sprintf("daily_pvc_digests_%s", bucketDate.Format("200601"))
	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s PARTITION OF daily_pvc_digests FOR VALUES FROM ('%s') TO ('%s')`,
		partName, bucketDate.Format("2006-01-02"), monthEnd.Format("2006-01-02"),
	))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_pvc_digests (
			bucket_date, org_id, cluster_uuid, namespace, persistentvolumeclaim,
			capacity_bytes, usage_bytes_min, usage_bytes_max, usage_bytes_avg, sample_count
		) VALUES ($1::date, $2, $3, $4, $5, 10737418240, 5000000000, 9000000000, 7000000000, 24)
		ON CONFLICT (cluster_uuid, namespace, persistentvolumeclaim, bucket_date) DO NOTHING`,
		bucketDate.Format("2006-01-02"), orgID, testutil.TestClusterUUID, namespace, pvcName,
	)
	require.NoError(t, err)
}

func TestOpenAPI_PVCList_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-pvc-list"
	_, _ = seedOpenAPIPVCRecommendation(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/pvcs?limit=1")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/pvcs")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("PVCRecommendation"))
}

func TestOpenAPI_PVCDetail_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-pvc-detail"
	namespace, pvcName := seedOpenAPIPVCRecommendation(t, pool, orgID)
	seedOpenAPIPVCDetailData(t, pool, orgID, namespace, pvcName)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/pvcs/detail?cluster_uuid=%s&namespace=%s&persistentvolumeclaim=%s",
		apiV1Prefix, testutil.TestClusterUUID, namespace, pvcName))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	detailSchema := getResponseSchema(spec, "/recommendations/openshift/pvcs/detail")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), detailSchema)
}

func TestOpenAPI_PVCThresholdSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-pvc-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/pvc")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/pvc")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func seedOpenAPIQuotaRecommendation(t *testing.T, pool *pgxpool.Pool, orgID string) (clusterUUID, namespace string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID = testutil.TestClusterUUID
	namespace = "openapi-quota-ns"

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			cpu_request_recommended_millicores,
			cpu_request_utilization_bp, recommendation_type, risk_level,
			last_observed_at
		) VALUES ($1, $2::uuid, $3, 100000, 25000, 36000, 2500, 'tighten', 'low', NOW())
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name) DO UPDATE SET
			recommendation_type = EXCLUDED.recommendation_type`,
		orgID, clusterUUID, namespace,
	)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO quota_recommendation_history (
			org_id, cluster_uuid, namespace, quota_name,
			resource, recommendation_type, risk_level,
			recommended_hard, current_hard, current_used, utilization_percent,
			recorded_at
		) VALUES ($1, $2::uuid, $3, '', 'cpu_request', 'tighten', 'low', 36000, 100000, 50000, 50, NOW() - INTERVAL '2 days')`,
		orgID, clusterUUID, namespace,
	)
	require.NoError(t, err)

	// A second quota in the same cluster whose recommendation type maps to a
	// category. The list test reads both rows, so `category` is observed rather
	// than only declared.
	_, err = pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			memory_request_hard_bytes, memory_request_used_bytes,
			recommendation_type, risk_level, last_observed_at
		) VALUES ($1, $2::uuid, $3, 4000, 3800, 4294967296, 3145728000,
			'oversized', 'medium', NOW())
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name) DO UPDATE SET
			recommendation_type = EXCLUDED.recommendation_type`,
		orgID, clusterUUID, namespace+"-2",
	)
	require.NoError(t, err)

	return clusterUUID, namespace
}

func TestOpenAPI_QuotaList_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-quota-list"
	_, _ = seedOpenAPIQuotaRecommendation(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/quota?limit=10")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/quota")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	rowSchema := spec.componentSchema("QuotaRecommendation")
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), rowSchema)
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), listSchema, "quota list")

	// Every row, not only data[0]: the seed carries one tighten row (no
	// category) and one oversized row (category), so one shape alone would leave
	// the other's fields unverified.
	var list map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	rows, ok := list["data"].([]interface{})
	require.True(t, ok)
	require.Len(t, rows, 2, "both seeded quotas must be listed")
	categories := 0
	for i, item := range rows {
		row, ok := item.(map[string]interface{})
		require.True(t, ok)
		assertObjectHasSpecProperties(t, row, rowSchema, fmt.Sprintf("data[%d]", i))
		if _, ok := row["category"]; ok {
			categories++
		}
	}
	assert.Equal(t, 1, categories, "exactly the oversized row carries a category")
}

func TestOpenAPI_QuotaTrend_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-quota-trend"
	clusterUUID, namespace := seedOpenAPIQuotaRecommendation(t, pool, orgID)

	reportDate := time.Now().UTC().AddDate(0, 0, -2).Truncate(24 * time.Hour)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, report_date,
			cpu_request_hard, cpu_request_used,
			memory_request_hard, memory_request_used
		) VALUES ($1, $2::uuid, $3, $4, 100000, 25000, 4294967296, 1073741824)`,
		orgID, clusterUUID, namespace, reportDate)
	require.NoError(t, err)

	quotaID := model.NativeQuotaID(clusterUUID, namespace, "")
	e := setupContractTestEcho(t, pool, orgID)
	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/quota/%s/trend",
		apiV1Prefix, quotaID))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	trendSchema := getResponseSchema(spec, "/recommendations/openshift/quota/{quota-id}/trend")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), trendSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("QuotaTrendEntry"))
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), trendSchema, "quota trend")
}

func TestOpenAPI_QuotaDetail_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-quota-detail"
	clusterUUID, namespace := seedOpenAPIQuotaRecommendation(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/quota/detail?cluster_uuid=%s&namespace=%s",
		apiV1Prefix, clusterUUID, namespace))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	detailSchema := getResponseSchema(spec, "/recommendations/openshift/quota/detail")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), detailSchema)

	var detail map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	history, ok := detail["history"].([]interface{})
	require.True(t, ok, "detail response must include history array")
	require.NotEmpty(t, history, "seeded quota history must appear in detail response")
	first, ok := history[0].(map[string]interface{})
	require.True(t, ok)
	assertObjectHasSpecProperties(t, first, spec.componentSchema("QuotaRecommendationHistoryEntry"), "history[0]")
}

// seedOpenAPIClusterQuotaRecommendation seeds one cluster resource quota with
// two namespaces and one history row.
func seedOpenAPIClusterQuotaRecommendation(t *testing.T, pool *pgxpool.Pool, orgID string) (clusterUUID, crqName string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID = testutil.TestClusterUUID
	crqName = "openapi-crq"

	_, err := pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			cpu_request_hard, cpu_request_used, cpu_request_recommended,
			recommendation_type, risk_level, namespaces,
			utilization_cpu_request_percent,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents, notification_codes
		) VALUES ($1, $2::uuid, $3, 100000, 25000, 36000, 'tighten', 'low',
			'openapi-ns-a,openapi-ns-b', 25, 2000, 1073741824, 5368709120, 5, 1200,
			ARRAY[]::smallint[])
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name) DO NOTHING`,
		orgID, clusterUUID, crqName)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_history (
			org_id, cluster_uuid, cluster_quota_name,
			resource, recommendation_type, risk_level,
			recommended_hard, current_hard, current_used, utilization_percent
		) VALUES ($1, $2::uuid, $3, 'cpu_request', 'tighten', 'low', 36000, 100000, 25000, 25)`,
		orgID, clusterUUID, crqName)
	require.NoError(t, err)
	return clusterUUID, crqName
}

func TestOpenAPI_ClusterQuotaList_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-crq-list"
	_, _ = seedOpenAPIClusterQuotaRecommendation(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/cluster-quota?limit=1")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/cluster-quota")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("ClusterQuotaRecommendation"))
	assertListMetaHasSpecProperties(t, spec, rec.Body.Bytes(), listSchema, "cluster quota list")
}

func TestOpenAPI_ClusterQuotaDetail_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-crq-detail"
	clusterUUID, crqName := seedOpenAPIClusterQuotaRecommendation(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/cluster-quota/detail?cluster_uuid=%s&cluster_quota_name=%s",
		apiV1Prefix, clusterUUID, crqName))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	detailSchema := getResponseSchema(spec, "/recommendations/openshift/cluster-quota/detail")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), detailSchema)

	var detail map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	history, ok := detail["history"].([]interface{})
	require.True(t, ok, "detail response must include history array")
	require.NotEmpty(t, history, "seeded cluster-quota history must appear in detail response")
	first, ok := history[0].(map[string]interface{})
	require.True(t, ok)
	assertObjectHasSpecProperties(t, first, spec.componentSchema("QuotaRecommendationHistoryEntry"), "history[0]")
}

func TestOpenAPI_QuotaSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-quota-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/quota")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/quota")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_ClusterQuotaSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-cluster-quota-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/cluster-quota")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/cluster-quota")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_SnapshotSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-snapshot-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/snapshot")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/snapshot")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)
	assertThresholdPluginFields(t, rec.Body.Bytes(), []string{
		"orphan_age_days",
		"never_restored_days",
		"stale_days",
		"redundant_threshold",
		"cost_per_gib_month_usd",
		"cost_per_gib_month_usd_source",
		"inventory_fresh_hours",
		"locked_fields",
	})
}

// seedOpenAPISnapshotRecommendations seeds three snapshots in one namespace:
// two actionable types and one active, with distinct sizes, ages and costs. The
// distinct values are the point — a SUM cannot pass as a MAX, the actionable
// filter is observable against a snapshot_count that differs from it, and the
// ages land in different histogram buckets.
func seedOpenAPISnapshotRecommendations(t *testing.T, pool *pgxpool.Pool, orgID string) (clusterUUID, namespace string) {
	t.Helper()
	ctx := context.Background()
	clusterUUID = testutil.TestClusterUUID
	namespace = "openapi-snapshot-ns"

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO snapshot_recommendation_sets (
			org_id, cluster_uuid, namespace, snapshot_name, creation_timestamp,
			restore_size_bytes, age_days, recommendation_type, estimated_cost_cents
		) VALUES
			($1, $2::uuid, $3, 'openapi-snap-orphaned', NOW() - INTERVAL '10 days', 1000, 10, 'orphaned', 100),
			($1, $2::uuid, $3, 'openapi-snap-stale',    NOW() - INTERVAL '200 days', 2000, 200, 'stale', 200),
			($1, $2::uuid, $3, 'openapi-snap-active',   NOW() - INTERVAL '20 days', 3000, 20, 'active', 400)`,
		orgID, clusterUUID, namespace)
	require.NoError(t, err)
	return clusterUUID, namespace
}

func TestOpenAPI_SnapshotSummary_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-snapshot-summary"
	clusterUUID, namespace := seedOpenAPISnapshotRecommendations(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/snapshots/summary")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	summarySchema := getResponseSchema(spec, "/recommendations/openshift/snapshots/summary")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), summarySchema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	rows, ok := resp["data"].([]interface{})
	require.True(t, ok)
	require.Len(t, rows, 1, "the three snapshots share one namespace, so they form one group")
	row, ok := rows[0].(map[string]interface{})
	require.True(t, ok)
	assertObjectHasSpecProperties(t, row, spec.componentSchema("SnapshotSummaryRow"), "data[0]")

	// The aggregates, not only the field names: sum-vs-max and
	// actionable-vs-total differ in this fixture, so a wrong aggregate shows.
	assert.Equal(t, float64(3), row["snapshot_count"])
	assert.Equal(t, float64(2), row["actionable_snapshot_count"], "actionable counts the four actionable types, not every snapshot")
	assert.Equal(t, float64(6000), row["total_restore_size_bytes"])
	assert.Equal(t, float64(3000), row["reclaimable_restore_size_bytes"], "reclaimable sums the actionable rows only")
	assert.Equal(t, float64(7), row["total_monthly_holding_cost_usd"])
	assert.Equal(t, float64(3), row["reclaimable_monthly_holding_cost_usd"])
	assert.Equal(t, namespace, row["namespace"])
	assert.Equal(t, clusterUUID, row["cluster_uuid"])

	counts, ok := row["counts_by_type"].(map[string]interface{})
	require.True(t, ok, "counts_by_type is always an object, empty groups included")
	assert.Equal(t, float64(1), counts["orphaned"])
	assert.Equal(t, float64(1), counts["stale"])
	assert.Equal(t, float64(1), counts["active"])
	assert.Equal(t, float64(0), counts["managed"], "types with no rows still carry a zero")
	ages, ok := row["age_days"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(10), ages["min"])
	assert.Equal(t, float64(200), ages["max"])

	// group_by=cluster serves the same component with namespace empty: the key
	// stays because the handler emits it unconditionally, and the cluster is
	// then the group's identity.
	clusterRec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/snapshots/summary?group_by[cluster]=*")
	require.Equal(t, http.StatusOK, clusterRec.Code, "body: %s", clusterRec.Body.String())
	require.NoError(t, json.Unmarshal(clusterRec.Body.Bytes(), &resp))
	rows, ok = resp["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, rows)
	clusterRow, ok := rows[0].(map[string]interface{})
	require.True(t, ok)
	assertObjectHasSpecProperties(t, clusterRow, spec.componentSchema("SnapshotSummaryRow"), "data[0] grouped by cluster")
	assert.Equal(t, "", clusterRow["namespace"])
}

func TestOpenAPI_SnapshotAgeDistribution_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-snapshot-age"
	seedOpenAPISnapshotRecommendations(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/snapshots/age-distribution")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	distSchema := getResponseSchema(spec, "/recommendations/openshift/snapshots/age-distribution")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), distSchema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	buckets, ok := resp["buckets"].([]interface{})
	require.True(t, ok)
	require.Len(t, buckets, 4, "the default boundaries 7/30/90 produce four buckets")

	// Ages 10 and 20 fall in 7-30, 200 falls in 90+; the empty buckets are
	// still served, so a client can draw the histogram without filling gaps.
	want := []struct {
		label string
		min   float64
		max   interface{}
		count float64
	}{
		{"<7 days", 0, float64(6), 0},
		{"7-30 days", 7, float64(29), 2},
		{"30-90 days", 30, float64(89), 0},
		{"90+ days", 90, nil, 1},
	}
	for i, expected := range want {
		bucket, ok := buckets[i].(map[string]interface{})
		require.True(t, ok)
		label := fmt.Sprintf("buckets[%d]", i)
		assertObjectHasSpecProperties(t, bucket, spec.componentSchema("SnapshotAgeBucket"), label)
		assert.Equal(t, expected.label, bucket["label"], label)
		assert.Equal(t, expected.min, bucket["min_days"], label)
		assert.Equal(t, expected.max, bucket["max_days"], label)
		assert.Equal(t, expected.count, bucket["count"], label)
	}
	assert.Equal(t, float64(3), resp["total"])
}

func TestOpenAPI_SnapshotCostByType_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-snapshot-cost"
	seedOpenAPISnapshotRecommendations(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/snapshots/cost-by-type")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	costSchema := getResponseSchema(spec, "/recommendations/openshift/snapshots/cost-by-type")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), costSchema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	rows, ok := resp["data"].([]interface{})
	require.True(t, ok)
	require.Len(t, rows, 3, "one row per recommendation type present")

	itemSchema := spec.componentSchema("SnapshotCostByTypeItem")
	for i, raw := range rows {
		row, ok := raw.(map[string]interface{})
		require.True(t, ok)
		assertObjectHasSpecProperties(t, row, itemSchema, fmt.Sprintf("data[%d]", i))
	}

	// Ordered by cost, descending, and each type sums its own rows.
	want := []struct {
		recType string
		cents   float64
	}{
		{"active", 400},
		{"stale", 200},
		{"orphaned", 100},
	}
	for i, expected := range want {
		row, ok := rows[i].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, expected.recType, row["recommendation_type"], fmt.Sprintf("data[%d]", i))
		assert.Equal(t, expected.cents, row["total_cost_cents"], fmt.Sprintf("data[%d]", i))
		assert.Equal(t, float64(1), row["count"], fmt.Sprintf("data[%d]", i))
	}
}

// seedOpenAPIOMTimeline seeds one container recommendation and three days of
// digests whose OOM counts differ (0, 1, 2). The distinct values are the point:
// meta.count must be the sum (3), not the number of non-zero days (2), and the
// zero day must stay out of the sparse series.
func seedOpenAPIOMTimeline(t *testing.T, pool *pgxpool.Pool) (containerID string, start, end time.Time) {
	t.Helper()
	containerID = seedOOMRecommendationSet(t, pool)
	baseDate := testutil.BaseDate
	for i := range 3 {
		testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
			BucketDate:     baseDate.AddDate(0, 0, i),
			OrgID:          testutil.TestOrgID,
			ClusterUUID:    testutil.TestClusterUUID,
			Namespace:      oomTestNamespace,
			Workload:       oomTestWorkload,
			WorkloadType:   testutil.TestWorkloadType,
			ContainerName:  oomTestContainer,
			CPUUsageP95MC:  100,
			MemUsageP95KiB: 1024,
			OOMCountSum:    int64(i),
			SampleCount:    24,
		})
	}
	return containerID, baseDate, baseDate.AddDate(0, 0, 2)
}

func TestOpenAPI_OOMTimeline_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	containerID, start, end := seedOpenAPIOMTimeline(t, pool)
	e := setupContractTestEcho(t, pool, testutil.TestOrgID)

	rec := makeContractRequest(t, e, fmt.Sprintf(
		"%s/recommendations/openshift/containers/%s/oom-timeline?start_date=%s&end_date=%s",
		apiV1Prefix, containerID, start.Format("2006-01-02"), end.Format("2006-01-02"),
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/containers/{recommendation-id}/oom-timeline")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp struct {
		Meta map[string]interface{}   `json:"meta"`
		Data []map[string]interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assertObjectHasSpecProperties(t, resp.Meta, spec.componentSchema("OOMTimelineMeta"), "meta")
	assert.Equal(t, containerID, resp.Meta["container_id"], "meta echoes the queried container")
	assert.Equal(t, start.Format("2006-01-02"), resp.Meta["start_date"])
	assert.Equal(t, end.Format("2006-01-02"), resp.Meta["end_date"])
	assert.Equal(t, float64(3), resp.Meta["count"], "count sums the OOM kills, it is not the number of non-zero days")

	entrySchema := spec.componentSchema("OOMTimelineEntry")
	require.Len(t, resp.Data, 2, "the day with zero OOM kills is absent: the series is sparse")
	want := []struct {
		date  string
		count float64
	}{
		{start.AddDate(0, 0, 1).Format("2006-01-02"), 1},
		{end.Format("2006-01-02"), 2},
	}
	for i, expected := range want {
		label := fmt.Sprintf("data[%d]", i)
		assertObjectHasSpecProperties(t, resp.Data[i], entrySchema, label)
		assert.Equal(t, expected.date, resp.Data[i]["date"], label)
		assert.Equal(t, expected.count, resp.Data[i]["oom_kill_count"], label)
	}
}

func TestOpenAPI_ClusterInstanceTypes_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	clusterUUID := uuid.New()
	require.NoError(t, vm.UpsertClusterInstanceTypes(context.Background(), pool, orgID, clusterUUID, vm.ClusterInstanceTypesPayload{
		ClusterUUID: clusterUUID.String(),
		CollectedAt: time.Date(2026, 5, 31, 20, 0, 0, 0, time.UTC),
		// Series carries the raw KubeVirt class label the ingest pipeline
		// receives; the column stores the normalized series name.
		InstanceTypes: []vm.ClusterInstanceTypeRecord{
			{Name: "openapi.u1.large", Series: "general-purpose", VCPU: 2, MemoryGiB: 8, GPUs: 1},
			{Name: "openapi.m1.small", Series: "memory-intensive", VCPU: 1, MemoryGiB: 4},
		},
	}))
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/instance-types?cluster_uuid="+clusterUUID.String())
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/instance-types")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp struct {
		ClusterUUID   string                   `json:"cluster_uuid"`
		CollectedAt   string                   `json:"collected_at"`
		InstanceTypes []map[string]interface{} `json:"instance_types"`
		Preferences   map[string]interface{}   `json:"preferences"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, clusterUUID.String(), resp.ClusterUUID)
	assert.Equal(t, "2026-05-31T20:00:00Z", resp.CollectedAt, "collected_at is the catalog's own timestamp, not the request time")

	itemSchema := spec.componentSchema("ClusterInstanceTypeItem")
	require.Len(t, resp.InstanceTypes, 2)
	// The catalog is served ordered by name (the list query's ORDER BY), not in
	// the order the payload happened to list its rows.
	want := []struct {
		name   string
		series string
		vcpu   float64
		memGiB float64
		gpus   float64
	}{
		{"openapi.m1.small", "memory-optimized", 1, 4, 0},
		{"openapi.u1.large", "general-purpose", 2, 8, 1},
	}
	for i, expected := range want {
		label := fmt.Sprintf("instance_types[%d]", i)
		assertObjectHasSpecProperties(t, resp.InstanceTypes[i], itemSchema, label)
		assert.Equal(t, expected.name, resp.InstanceTypes[i]["name"], label)
		assert.Equal(t, expected.series, resp.InstanceTypes[i]["series"], label)
		assert.Equal(t, expected.vcpu, resp.InstanceTypes[i]["vcpu"], label)
		assert.Equal(t, expected.memGiB, resp.InstanceTypes[i]["memory_gib"], label)
		assert.Equal(t, expected.gpus, resp.InstanceTypes[i]["gpus"], label)
	}

	assertObjectHasSpecProperties(t, resp.Preferences, spec.componentSchema("ClusterInstanceTypePreferences"), "preferences")
	assert.Equal(t, false, resp.Preferences["configured"], "no preferences are seeded, and the summary is still served")
	assert.Equal(t, float64(0), resp.Preferences["preference_count"])
	assert.Equal(t, float64(0), resp.Preferences["vm_preference_count"])
}

// seedOpenAPIMachineSets seeds two machinesets: worker-a with two nodes that
// each reduce by one node and save 120000 cents, worker-b with one node that is
// already optimal and saves 50000. The sums, the averages and the savings order
// are all observable against the per-node values.
func seedOpenAPIMachineSets(t *testing.T, pool *pgxpool.Pool, orgID string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'openapi-ms-cluster', 'src-ms', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (
			org_id, cluster_uuid, node, term, engine,
			cpu_util_p50, cpu_util_p95, mem_util_p50, mem_util_p95,
			cpu_overcommit_ratio, category, idle_state,
			stranded_resource, pod_count, trend_slope, notification_codes,
			machineset_name, instance_type, node_count_reduction, estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'openapi-ms-node-0', 'medium', 'cost',
			 0.1, 0.40, 0.15, 0.60, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}',
			 'openapi-worker-a', 'm5.xlarge', 1, 120000),
			($1, $2::uuid, 'openapi-ms-node-1', 'medium', 'cost',
			 0.2, 0.44, 0.25, 0.64, 1.0, 'underutilized', 'active', NULL, 5, 0, '{}',
			 'openapi-worker-a', 'm5.xlarge', 1, 120000),
			($1, $2::uuid, 'openapi-ms-node-2', 'medium', 'cost',
			 0.5, 0.55, 0.5, 0.55, 1.0, 'optimized', 'active', NULL, 20, 0, '{}',
			 'openapi-worker-b', 'm5.2xlarge', 0, 50000)`,
		orgID, testutil.TestClusterUUID)
	require.NoError(t, err)
}

func TestOpenAPI_MachineSetRecommendations_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	seedOpenAPIMachineSets(t, pool, orgID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/machinesets")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/machinesets")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp struct {
		Meta map[string]interface{}   `json:"meta"`
		Data []map[string]interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assertObjectHasSpecProperties(t, resp.Meta, spec.componentSchema("MachineSetRecommendationMeta"), "meta")
	assert.Equal(t, float64(2), resp.Meta["count"], "one row per machineset, not per node")
	assert.Equal(t, float64(10), resp.Meta["limit"])
	assert.Equal(t, float64(0), resp.Meta["offset"])
	assert.Equal(t, false, resp.Meta["has_next"])
	assert.NotEmpty(t, resp.Meta["currency"])

	rowSchema := spec.componentSchema("MachineSetRecommendation")
	require.Len(t, resp.Data, 2, "machinesets are grouped, not listed per node")

	// Ordered by total savings, descending: 2 x 120000 then 50000 cents.
	high, low := resp.Data[0], resp.Data[1]
	assertObjectHasSpecProperties(t, high, rowSchema, "data[0]")
	assertObjectHasSpecProperties(t, low, rowSchema, "data[1]")
	assert.Equal(t, "openapi-worker-a", high["machineset_name"])
	assert.Equal(t, float64(2), high["current_node_count"])
	assert.Equal(t, float64(0), high["recommended_node_count"], "two nodes minus the summed reduction of two")
	assert.Equal(t, float64(2), high["excess_nodes"])
	assert.Equal(t, []interface{}{"openapi-ms-node-0", "openapi-ms-node-1"}, high["nodes"])
	assert.InDelta(t, 0.42, high["avg_cpu_utilization"], 1e-6, "mean of the member nodes' p95")
	assert.InDelta(t, 0.62, high["avg_memory_utilization"], 1e-6)
	assertObjectHasSpecProperties(t, high["total_monthly_savings"].(map[string]interface{}), spec.componentSchema("MoneyAmount"), "data[0].total_monthly_savings")
	assert.Equal(t, map[string]interface{}{"units": "USD", "value": "2400.00"}, high["total_monthly_savings"],
		"savings sum the member nodes (2 x 120000 cents)")

	assert.Equal(t, "openapi-worker-b", low["machineset_name"])
	assert.Equal(t, float64(1), low["current_node_count"])
	assert.Equal(t, float64(1), low["recommended_node_count"])
	assert.Equal(t, float64(0), low["excess_nodes"])
	assert.Equal(t, map[string]interface{}{"units": "USD", "value": "500.00"}, low["total_monthly_savings"])
}

// TestOpenAPI_NamespaceAliasPaths_ResponseFields pins the two namespace list
// aliases and the deprecated detail alias. They serve the same handlers as the
// canonical /namespaces paths, so they carry the same components, and the test
// reads the nested meta object the canonical test only reads the envelope of.
func TestOpenAPI_NamespaceAliasPaths_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := testutil.TestOrgID
	namespaceID := seedOpenAPINamespaceRecommendation(t, pool)
	e := setupContractTestEcho(t, pool, orgID)

	listSchema := spec.componentSchema("NamespaceRecommendationList")
	require.NotNil(t, listSchema)
	listProps, ok := listSchema["properties"].(map[string]interface{})
	require.True(t, ok)
	metaSchema, ok := listProps["meta"].(map[string]interface{})
	require.True(t, ok, "the list meta is documented as an object")
	rowSchema := spec.componentSchema("NamespaceRecommendation")
	linkSchema := spec.componentSchema("PaginationLinks")

	// The list's default start_date is the first of the current month
	// (MapNativeNamespaceQueryParameters); the seed's recommendations carry
	// monitoring_end_time = BaseDate+6 (yesterday midnight), which on the 1st
	// of a month falls outside that default window. Pass an explicit
	// start_date that always covers the seed.
	startDate := testutil.BaseDate.AddDate(0, 0, 6).Format("2006-01-02")

	for _, path := range []string{
		"/recommendations/openshift/namespace",
		"/openshift/namespace/recommendations",
	} {
		t.Run(path, func(t *testing.T) {
			rec := makeContractRequest(t, e, apiV1Prefix+path+"?limit=1&start_date="+startDate)
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

			schema := getResponseSchema(spec, path)
			assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

			var resp struct {
				Meta  map[string]interface{}   `json:"meta"`
				Links map[string]interface{}   `json:"links"`
				Data  []map[string]interface{} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

			assertObjectHasSpecProperties(t, resp.Meta, metaSchema, "meta")
			assert.Equal(t, float64(1), resp.Meta["count"])
			assert.Equal(t, float64(1), resp.Meta["limit"])
			assert.Equal(t, false, resp.Meta["has_next"])
			assert.Contains(t, resp.Meta, "currency")
			assert.Contains(t, resp.Meta, "min_data_days", "the term data-window floor is served on every list page")

			assertObjectHasSpecProperties(t, resp.Links, linkSchema, "links")
			require.Len(t, resp.Data, 1)
			assertObjectHasSpecProperties(t, resp.Data[0], rowSchema, "data[0]")
			assert.Equal(t, namespaceID, resp.Data[0]["id"])
		})
	}

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/namespace/"+namespaceID)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), getResponseSchema(spec, "/recommendations/openshift/namespace/{recommendation-id}"))
	var detail map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assertObjectHasSpecProperties(t, detail, rowSchema, "detail")
	assert.Equal(t, namespaceID, detail["id"])

	// An org with no rows of its own still gets the same envelope and meta
	// shape from the native empty page (#1169 retired the fallback that used to
	// answer this org from a second dataset).
	empty := setupContractTestEcho(t, pool, "org-openapi-ns-alias-empty")
	emptyRec := makeContractRequest(t, empty, apiV1Prefix+"/recommendations/openshift/namespace?limit=1")
	require.Equal(t, http.StatusOK, emptyRec.Code, "body: %s", emptyRec.Body.String())
	assertResponseHasSpecProperties(t, emptyRec.Body.Bytes(), getResponseSchema(spec, "/recommendations/openshift/namespace"))
	var emptyResp struct {
		Meta map[string]interface{}   `json:"meta"`
		Data []map[string]interface{} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(emptyRec.Body.Bytes(), &emptyResp))
	assertObjectHasSpecProperties(t, emptyResp.Meta, metaSchema, "empty meta")
	assert.Equal(t, float64(0), emptyResp.Meta["count"])
	assert.Empty(t, emptyResp.Data, "an empty page is an empty array, not null")
}

func TestOpenAPI_HCPCorrelationSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-hcp-correlation")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/hcp-correlation")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	// The component declares every setting the response struct serves, so a
	// dropped field fails here and a new struct field without a schema fails too.
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), getResponseSchema(spec, "/recommendations/openshift/settings/hcp-correlation"))

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	locked, ok := resp["locked_fields"].([]interface{})
	require.True(t, ok, "locked_fields is always an array, empty when no field is pinned")
	assert.Empty(t, locked, "no field is pinned by configuration in the test environment")
	assert.NotContains(t, resp, "settings_locked", "settings_locked is omitted unless a field is locked")
	assert.Equal(t, float64(1), resp["window_h"], "the effective settings are the configured defaults")
}

func TestOpenAPI_IdleDetectionSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-idle-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/idle-detection")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/idle-detection")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	idleDetection, ok := resp["idle_detection"].(map[string]interface{})
	require.True(t, ok, "idle_detection object must be present")
	_, ok = idleDetection["enabled"].(bool)
	assert.True(t, ok, "idle_detection.enabled must be a boolean")
	assertObjectHasSpecProperties(t, idleDetection, spec.componentSchema("IdleDetectionSettings"), "idle_detection")
}

func TestOpenAPI_TermSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-term-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/terms?recommendation_type=container")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/terms")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "container", resp["recommendation_type"])
	terms, ok := resp["terms"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, terms)
	first, ok := terms[0].(map[string]interface{})
	require.True(t, ok)
	for _, prop := range []string{"name", "window_days", "min_data_days", "decay_halflife_hours", "locked", "is_default"} {
		_, exists := first[prop]
		assert.True(t, exists, "terms[0] missing property %q", prop)
	}
}

func TestOpenAPI_Capabilities_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-capabilities")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/capabilities")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/capabilities")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), schema)

	var resp map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	types, ok := resp["recommendation_types"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, types)
	first, ok := types[0].(map[string]interface{})
	require.True(t, ok)
	assertObjectHasSpecProperties(t, first, spec.componentSchema("CapabilityItem"), "recommendation_types[0]")
	_, ok = resp["business_hours"].(bool)
	assert.True(t, ok, "business_hours must be a boolean")
}

func TestOpenAPI_BusinessHoursSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-bh-settings")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/business-hours")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(spec, "/recommendations/openshift/settings/business-hours")
	assertBusinessHoursSettingsResponse(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_BusinessHoursClusterSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-bh-cluster"
	clusterUUID := testutil.TestClusterUUID
	seedContractTestBHCluster(t, pool, orgID, clusterUUID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/business-hours/clusters/"+clusterUUID)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(
		spec,
		"/recommendations/openshift/settings/business-hours/clusters/{cluster_id}",
	)
	assertBusinessHoursSettingsResponse(t, rec.Body.Bytes(), schema)
}

func TestOpenAPI_BusinessHoursNamespaceSettings_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-bh-namespace"
	clusterUUID := testutil.TestClusterUUID
	seedContractTestBHCluster(t, pool, orgID, clusterUUID)
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/business-hours/clusters/"+clusterUUID+"/namespaces/openshift-console")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	schema := getResponseSchema(
		spec,
		"/recommendations/openshift/settings/business-hours/clusters/{cluster_id}/namespaces/{namespace}",
	)
	assertBusinessHoursSettingsResponse(t, rec.Body.Bytes(), schema)
}

func openAPIPathHasQueryParam(spec openAPISpecDoc, path, method, paramName string) bool {
	pathRaw, ok := spec.Paths[path]
	if !ok {
		return false
	}
	var item openAPIPathItem
	if err := json.Unmarshal(pathRaw, &item); err != nil {
		return false
	}
	op := item.operation(method)
	if op == nil {
		return false
	}
	for _, p := range op.Parameters {
		if p.In == "query" && p.Name == paramName {
			return true
		}
	}
	return false
}

// validatingRoute is one Go route registration whose handler validates a
// mandatory query parameter before doing any work.
type validatingRoute struct {
	method  string
	path    string
	handler string
}

// routesValidatingRecommendationType returns the route registrations whose
// handler calls validateThresholdRecommendationType. It reads the package
// source instead of a hand-maintained table so the next handler that grows the
// validator is covered without editing this test.
func routesValidatingRecommendationType(t *testing.T) []validatingRoute {
	t.Helper()

	dir := filepath.Join(filepath.Dir(openapiJSONPath()), "internal", "api")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err, "read %s", dir)

	fileSet := token.NewFileSet()
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, parseErr := parser.ParseFile(fileSet, filepath.Join(dir, name), nil, 0)
		require.NoError(t, parseErr, "parse %s", name)
		files = append(files, file)
	}

	validatingHandlers := map[string]bool{}
	var registrations []validatingRoute

	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "validateThresholdRecommendationType" {
					validatingHandlers[fn.Name.Name] = true
				}
				return true
			})
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name != "GET" && sel.Sel.Name != "PUT" && sel.Sel.Name != "DELETE" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			path, unquoteErr := strconv.Unquote(lit.Value)
			if unquoteErr != nil {
				return true
			}
			handler, ok := call.Args[1].(*ast.Ident)
			if !ok {
				return true
			}
			registrations = append(registrations, validatingRoute{sel.Sel.Name, path, handler.Name})
			return true
		})
	}

	var out []validatingRoute
	seen := map[string]bool{}
	for _, reg := range registrations {
		if !validatingHandlers[reg.handler] {
			continue
		}
		key := reg.method + " " + reg.path
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, reg)
	}
	return out
}

// TestOpenAPI_MandatoryValidatorParamsAreDocumentedRequired is the #1032 guard:
// an operation whose handler calls validateThresholdRecommendationType answers
// 400 before the handler body runs unless the request carries
// recommendation_type, so the spec must declare it as a required query
// parameter. The affected operations are derived from the Go route table (see
// routesValidatingRecommendationType) rather than named here, because the
// drift was three operations documented with no parameters at all while the
// sibling term-settings routes documented the same parameter as required — a
// spec-generated client could not call them.
func TestOpenAPI_MandatoryValidatorParamsAreDocumentedRequired(t *testing.T) {
	const param = "recommendation_type"

	spec := loadOpenAPISpec(t)
	routes := routesValidatingRecommendationType(t)
	require.GreaterOrEqual(t, len(routes), 3,
		"found only %d route(s) whose handler validates %s; the source scan lost the registrations and the guard would pass by checking nothing",
		len(routes), param)

	for _, route := range routes {
		// Routes on the v1 group carry no API prefix; a route registered on the
		// root app would, so strip it when present.
		specPath := strings.TrimPrefix(route.path, apiV1Prefix)
		require.True(t, strings.HasPrefix(specPath, "/recommendations/openshift/"),
			"registered route %s %s is not a recommendations route", route.method, route.path)

		pathRaw, found := spec.Paths[specPath]
		require.True(t, found,
			"%s %s is registered in the Go router but missing from openapi.json", route.method, route.path)
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(pathRaw, &item))
		op := item.operation(route.method)
		require.NotNil(t, op, "%s %s is registered but not documented", route.method, specPath)

		var declared bool
		for _, p := range op.Parameters {
			if p.In != "query" || p.Name != param {
				continue
			}
			declared = true
			assert.True(t, p.Required,
				"%s %s: handler %s validates %s first, so it is mandatory, but the spec declares it optional — a generated client would omit it and get a 400",
				route.method, specPath, route.handler, param)
			assert.NotEmpty(t, p.Schema.Enum,
				"%s %s: %s must document the accepted values; the validator rejects everything else with a 400",
				route.method, specPath, param)
		}
		assert.True(t, declared,
			"%s %s: handler %s calls validateThresholdRecommendationType, but the operation declares no %s query parameter (#1032)",
			route.method, specPath, route.handler, param)
	}
}

func TestOpenAPI_TagFilter_QueryParameters(t *testing.T) {
	spec := loadOpenAPISpec(t)
	tagFilter := "filter[tag:environment]"
	tagGroupBy := "group_by[tag:environment]"

	pathsWithTagFilter := []string{
		"/recommendations/openshift",
		"/recommendations/openshift/history",
		"/recommendations/openshift/namespaces",
		"/recommendations/openshift/nodes",
		"/recommendations/openshift/pvcs",
		"/recommendations/openshift/vm",
		"/recommendations/openshift/gpu/mig",
		"/recommendations/openshift/gpu/timeslicing",
		"/recommendations/openshift/quota",
		"/recommendations/openshift/cluster-quota",
	}
	for _, path := range pathsWithTagFilter {
		assert.True(t, openAPIPathHasQueryParam(spec, path, http.MethodGet, tagFilter),
			"path %s should document %s", path, tagFilter)
	}

	assert.False(t, openAPIPathHasQueryParam(spec, "/recommendations/openshift/snapshots", http.MethodGet, tagFilter),
		"snapshot list must not expose tag filters")
	assert.True(t, openAPIPathHasQueryParam(spec, "/recommendations/openshift/savings-summary", http.MethodGet, tagGroupBy),
		"savings-summary should document group_by[tag:environment]")
}

func TestOpenAPI_AllRoutesHaveSpecEntry(t *testing.T) {
	spec := loadOpenAPISpec(t)
	enableAllPluginsForContractTest(t)

	e := echo.New()
	registerContractTestRoutes(e)
	registered := collectRegisteredRoutePatterns(e)
	specRoutes := collectOpenAPIRoutePatterns(spec)

	skipRoutes := map[string]struct{}{
		"GET /recommendations/openshift/openapi.json": {},
		// Operational/internal routes not part of the public API spec
		"GET /healthz":                            {},
		"GET /readyz":                             {},
		"GET /status":                             {},
		"GET /internal/tags/status":               {},
		"POST /internal/tags/sync":                {},
		"POST /internal/cost-groups/sync":         {},
		"POST /internal/recalculate-savings":      {},
		"POST /internal/backfill-gpu-timeslicing": {},
		// Legacy route kept for backward compatibility
		"GET /openshift/namespace/recommendations": {},
	}

	var undocumented []string
	for key := range registered {
		if _, skip := skipRoutes[key]; skip {
			continue
		}
		if _, ok := specRoutes[key]; !ok {
			undocumented = append(undocumented, key)
		}
	}
	sort.Strings(undocumented)
	assert.Empty(t, undocumented, "registered routes missing from OpenAPI spec")
}

// TestOpenAPI_HCPCapacityLatest_ResponseFields pins the W4 fleet-capacity
// latest endpoint (#392): spec paths present with x-plugin-required, and
// served rows carry every spec-defined property.
func TestOpenAPI_HCPCapacityLatest_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-hcp-cap-latest"
	hcpCapCleanup(t, orgID)
	t.Cleanup(func() { hcpCapCleanup(t, orgID) })
	seedHCPCapCluster(t, orgID, testutil.TestClusterUUID)
	seedHCPCapRow(t, orgID, testutil.TestClusterUUID, time.Now().UTC().Add(-30*time.Minute).Format(time.RFC3339))
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/hcp/fleet-capacity?filter[cluster_uuid]=%s",
		apiV1Prefix, testutil.TestClusterUUID))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/hcp/fleet-capacity")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("HCPCapacityRow"))
}

// TestOpenAPI_HCPCapacityHistory_ResponseFields pins the W4 history
// endpoint's spec paths and row schema (#392).
func TestOpenAPI_HCPCapacityHistory_ResponseFields(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-hcp-cap-hist"
	hcpCapCleanup(t, orgID)
	t.Cleanup(func() { hcpCapCleanup(t, orgID) })
	seedHCPCapCluster(t, orgID, testutil.TestClusterUUID)
	seedHCPCapRow(t, orgID, testutil.TestClusterUUID, time.Now().UTC().Add(-30*time.Minute).Format(time.RFC3339))
	seedHCPCapRow(t, orgID, testutil.TestClusterUUID, time.Now().UTC().Add(-90*time.Minute).Format(time.RFC3339))
	e := setupContractTestEcho(t, pool, orgID)

	rec := makeContractRequest(t, e, fmt.Sprintf("%s/recommendations/openshift/hcp/fleet-capacity/history?filter[cluster_uuid]=%s&limit=10&offset=0",
		apiV1Prefix, testutil.TestClusterUUID))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	listSchema := getResponseSchema(spec, "/recommendations/openshift/hcp/fleet-capacity/history")
	assertResponseHasSpecProperties(t, rec.Body.Bytes(), listSchema)
	assertResponseDataItemsHaveSpecProperties(t, rec.Body.Bytes(), spec.componentSchema("HCPCapacityRow"))
}

// ---------------------------------------------------------------------------
// #1059: the spec must describe the bodies, parameters, enums and plugin gates
// the handlers actually have. Each test below fails for its own mechanism.
// ---------------------------------------------------------------------------

// resolveSpecResponse follows a response-level $ref into components.responses.
func resolveSpecResponse(t *testing.T, spec openAPISpecDoc, response openAPIResponse) openAPIResponse {
	t.Helper()
	if response.Ref == "" {
		return response
	}
	const prefix = "#/components/responses/"
	require.True(t, strings.HasPrefix(response.Ref, prefix), "unexpected response ref %q", response.Ref)
	component, ok := spec.Components.Responses[strings.TrimPrefix(response.Ref, prefix)]
	require.True(t, ok, "%s does not resolve; a dangling response ref documents nothing", response.Ref)
	var resolved openAPIResponse
	require.NoError(t, json.Unmarshal(component, &resolved))
	return resolved
}

// responseStatusCodes sorts an operation's response codes so failures list them
// deterministically.
func responseStatusCodes(op *openAPIOperation) []string {
	codes := make([]string, 0, len(op.Responses))
	for code := range op.Responses {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes
}

func operationMap(item openAPIPathItem) map[string]*openAPIOperation {
	return map[string]*openAPIOperation{
		http.MethodGet:    item.Get,
		http.MethodPut:    item.Put,
		http.MethodPost:   item.Post,
		http.MethodDelete: item.Delete,
	}
}

// TestOpenAPI_ErrorResponsesCarryTheSharedEnvelope fails when a 4xx/5xx answer
// is documented without a JSON body, or with a body other than the shared
// ErrorResponse component.
//
// The defect this catches (#1059): 102 error answers carried no content at all
// and 50 more referenced the never-defined components.responses.BadRequest /
// Unauthorized / ForbiddenEntitlement, so the only machine-readable error
// contract in the document was a status code. A schema with no body also made
// every property assertion written against it pass without checking anything.
func TestOpenAPI_ErrorResponsesCarryTheSharedEnvelope(t *testing.T) {
	spec := loadOpenAPISpec(t)
	const errorSchemaRef = "#/components/schemas/ErrorResponse"
	const settingsLockedRef = "#/components/responses/SettingsWriteForbidden"

	checked := 0
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item))
		for method, op := range operationMap(item) {
			if op == nil {
				continue
			}
			for _, code := range responseStatusCodes(op) {
				status, err := strconv.Atoi(code)
				if err != nil || status < 400 {
					continue
				}
				checked++
				response := resolveSpecResponse(t, spec, op.Responses[code])
				schema, ok := response.jsonResponseSchema()
				if !ok || len(schema) == 0 {
					assert.Fail(t, fmt.Sprintf(
						"%s %s %s documents no application/json body; every error answer is a JSON object (#1059)",
						method, path, code))
					continue
				}

				if op.Responses[code].Ref == settingsLockedRef {
					// The environment-lock 403 answers {error, locked} — no
					// message — so it is its own component whose oneOf also
					// covers the permission-denied shape with a message.
					assertSettingsLockedEnvelope(t, spec, schema)
					continue
				}

				var ref struct {
					Ref string `json:"$ref"`
				}
				require.NoError(t, json.Unmarshal(schema, &ref), "%s %s %s: unreadable schema", method, path, code)
				assert.Equal(t, errorSchemaRef, ref.Ref,
					"%s %s %s must reference the shared %s, not an ad-hoc body (#1059)", method, path, code, errorSchemaRef)
			}
		}
	}

	require.Greater(t, checked, 100,
		"the walk found only %d error answers; the envelope contract would pass by checking almost nothing (#1059)", checked)

	errSchema := spec.componentSchema("ErrorResponse")
	require.NotNil(t, errSchema, "components.schemas.ErrorResponse is the envelope every error answer uses")
	props, _ := errSchema["properties"].(map[string]interface{})
	require.NotEmpty(t, props)
	for _, name := range []string{"message", "status", "error", "locked", "locked_fields", "locked_terms", "validation_errors"} {
		assert.Contains(t, props, name, "ErrorResponse must describe the %q field a handler emits", name)
	}
	required, _ := errSchema["required"].([]interface{})
	assert.Contains(t, required, "message", "message is the one field every error body carries")
}

// assertSettingsLockedEnvelope checks the one documented oneOf error shape: the
// settings-write 403, whose variants are the permission denial (status+message,
// optional locked_fields) and the environment lock ({error, locked}, no message).
func assertSettingsLockedEnvelope(t *testing.T, spec openAPISpecDoc, schema json.RawMessage) {
	t.Helper()
	resolved := spec.resolveSchema(schema)
	require.NotNil(t, resolved)
	variants, ok := resolved["oneOf"].([]interface{})
	require.True(t, ok && len(variants) >= 2,
		"SettingsWriteForbidden documents both the RBAC and lock shapes; got %v", resolved)
	var requiresMessage, requiresLock bool
	for _, variant := range variants {
		v, ok := variant.(map[string]interface{})
		if !ok {
			continue
		}
		if ref, ok := v["$ref"].(string); ok {
			if ref == "#/components/schemas/ErrorResponse" {
				requiresMessage = true
			}
			continue
		}
		required := map[string]bool{}
		if list, ok := v["required"].([]interface{}); ok {
			for _, name := range list {
				if s, ok := name.(string); ok {
					required[s] = true
				}
			}
		}
		if required["message"] {
			requiresMessage = true
		}
		if required["error"] && required["locked"] {
			requiresLock = true
		}
	}
	assert.True(t, requiresMessage, "one 403 variant must carry message; the permission denial has one")
	assert.True(t, requiresLock, "one 403 variant must carry {error, locked}; the environment lock has no message")
}

// TestOpenAPI_WorkloadTypeIsOpenEnded fails if workload_type is documented as a
// closed enum, or if a fabricated enum-validation message survives in the spec.
//
// The defect this catches (#1059, S29-06): the spec listed six workload kinds
// while validateWorkloadTypeValues enforces only shape (non-empty, <=63 chars,
// no whitespace, not "<none>") and real aggregator data contains "job". A
// spec-validating client refused a value the server accepts, and the documented
// 400 example text existed in no code path.
func TestOpenAPI_WorkloadTypeIsOpenEnded(t *testing.T) {
	spec := loadOpenAPISpec(t)
	documented := map[string]bool{}
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item))
		for method, op := range operationMap(item) {
			if op == nil {
				continue
			}
			for _, param := range op.Parameters {
				// The spelling may be the flat legacy form or the bracket
				// canonical form (#1136); the claim under test is the domain, not
				// the spelling.
				field := param.Name
				if i := strings.Index(field, "["); i >= 0 {
					field = strings.TrimSuffix(field[i+1:], "]")
				}
				if strings.TrimPrefix(field, "exact:") != "workload_type" {
					continue
				}
				documented[method+" "+path+" "+param.Name] = true
				assert.Empty(t, param.Schema.Enum,
					"%s %s %s: workload_type is matched exactly but its domain is open; an enum rejects values the server accepts (#1059)",
					method, path, param.Name)
			}
		}
	}
	require.GreaterOrEqual(t, len(documented), 3,
		"found only %d workload_type parameters; the open-domain check would pass by finding no parameters", len(documented))

	raw, err := os.ReadFile(openapiJSONPath())
	require.NoError(t, err)
	for _, fabricated := range []string{"must be one of: daemonset", "invalid workload_type"} {
		assert.NotContains(t, string(raw), fabricated,
			"the spec documents an error message no handler produces: %q (#1059)", fabricated)
	}
}

// TestOpenAPI_TermsEnumMatchesTermProviders fails when the recommendation_type
// enum on /settings/terms drifts from the plugins that actually implement
// TermProvider.
//
// The defect this catches (#1059, S29-05): the enum listed five plugins while
// isValidTermPlugin accepts any plugin.ByTrait[TermProvider] entry — vm among
// them — so a spec-validating client refused recommendation_type=vm that the
// server accepts and persists, and that GET /settings/capabilities advertises.
func TestOpenAPI_TermsEnumMatchesTermProviders(t *testing.T) {
	enableAllPluginsForContractTest(t)
	spec := loadOpenAPISpec(t)

	var want []string
	for _, provider := range plugin.ByTrait[plugin.TermProvider]() {
		want = append(want, provider.Name())
	}
	sort.Strings(want)
	require.NotEmpty(t, want, "no TermProvider plugins are registered; the enum check would compare against nothing")

	path := "/recommendations/openshift/settings/terms"
	raw, ok := spec.Paths[path]
	require.True(t, ok)
	var item openAPIPathItem
	require.NoError(t, json.Unmarshal(raw, &item))
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		op := item.operation(method)
		require.NotNil(t, op, "%s %s is not documented", method, path)
		var param *openAPIParameter
		for i := range op.Parameters {
			if op.Parameters[i].Name == "recommendation_type" && op.Parameters[i].In == "query" {
				param = &op.Parameters[i]
			}
		}
		require.NotNil(t, param, "%s %s must document its required recommendation_type query parameter", method, path)
		assert.ElementsMatch(t, want, param.Schema.Enum,
			"%s %s: recommendation_type enum must be exactly the plugins that implement TermProvider (#1059)", method, path)
	}
}

// TestOpenAPI_TermsEnumValuesAreAccepted proves the documented values live:
// every enum value answers 200 and a value outside it is a 400.
//
// The registry comparison above reads the same table the handler consults, so
// it cannot catch a second validator in the request path; this test can.
func TestOpenAPI_TermsEnumValuesAreAccepted(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	const path = "/recommendations/openshift/settings/terms"

	raw, ok := spec.Paths[path]
	require.True(t, ok)
	var item openAPIPathItem
	require.NoError(t, json.Unmarshal(raw, &item))
	op := item.Get
	require.NotNil(t, op)
	var documented []string
	for _, param := range op.Parameters {
		if param.Name == "recommendation_type" && param.In == "query" {
			documented = append(documented, param.Schema.Enum...)
		}
	}
	require.NotEmpty(t, documented, "the operation documents no recommendation_type values")

	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-terms-values")
	for _, value := range documented {
		rec := makeContractRequest(t, e, apiV1Prefix+path+"?recommendation_type="+value)
		assert.Equal(t, http.StatusOK, rec.Code,
			"recommendation_type=%q is documented, so the route must accept it (body: %s)", value, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"window_days"`,
			"recommendation_type=%q: a term settings answer carries each term's window_days", value)
	}

	rejected := makeContractRequest(t, e, apiV1Prefix+path+"?recommendation_type=not-a-plugin")
	require.Equal(t, http.StatusBadRequest, rejected.Code,
		"a value outside the enum is a 400 (body: %s)", rejected.Body.String())
	assert.Contains(t, rejected.Body.String(), "supports terms",
		"the 400 names the constraint the value violated")
}

// TestOpenAPI_ThresholdsAliasMatchesLiveValidator fails when the deprecated
// /settings/thresholds recommendation_type enum disagrees with the live
// validator, or when the deprecation the route announces is not in the spec.
//
// The defects this catches (#1059, S29-01/S29-02): the alias had no documented
// parameters at all while every request without recommendation_type answers 400,
// and it answered Deprecation: true with a successor Link while the spec showed
// no deprecated flag. Both directions of the enum are checked against the
// handler, so a plugin the alias starts accepting must also enter the spec.
func TestOpenAPI_ThresholdsAliasMatchesLiveValidator(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-thresholds-alias"
	e := setupContractTestEcho(t, pool, orgID)

	const path = "/recommendations/openshift/settings/thresholds"
	raw, ok := spec.Paths[path]
	require.True(t, ok)
	var item openAPIPathItem
	require.NoError(t, json.Unmarshal(raw, &item))

	enumSet := map[string]bool{}
	var reference []string
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		op := item.operation(method)
		require.NotNil(t, op, "%s %s is not documented", method, path)
		assert.True(t, op.Deprecated,
			"%s %s answers Deprecation: true and a successor Link, so the spec must mark it deprecated (#1059)", method, path)
		var param *openAPIParameter
		for i := range op.Parameters {
			if op.Parameters[i].Name == "recommendation_type" && op.Parameters[i].In == "query" {
				param = &op.Parameters[i]
			}
		}
		require.NotNil(t, param, "%s %s must document its required recommendation_type query parameter", method, path)
		require.True(t, param.Required,
			"%s %s: the handler rejects a missing recommendation_type with 400, so it is mandatory", method, path)
		if reference == nil {
			reference = param.Schema.Enum
			for _, value := range reference {
				enumSet[value] = true
			}
			continue
		}
		assert.ElementsMatch(t, reference, param.Schema.Enum,
			"%s %s: all three alias operations hit the same validator, so they document one enum (#1059)", method, path)
	}
	require.NotEmpty(t, enumSet, "the alias documents no recommendation_type values")

	// Candidate set: every registered plugin (the validator's domain is plugin
	// names) plus the documented values and one obvious non-value.
	candidates := map[string]bool{"bogus": true}
	for _, p := range plugin.All() {
		candidates[p.Name()] = true
	}
	for value := range enumSet {
		candidates[value] = true
	}

	var accepted, rejected int
	for candidate := range candidates {
		rec := makeContractRequest(t, e, apiV1Prefix+path+"?recommendation_type="+candidate)
		body := rec.Body.String()
		isRejected := rec.Code == http.StatusBadRequest && strings.Contains(body, "recommendation_type must be one of")
		if isRejected {
			rejected++
		} else {
			accepted++
		}
		assert.Equal(t, enumSet[candidate], !isRejected,
			"recommendation_type=%q: spec enum membership is %v but the live validator %s (#1059)",
			candidate, enumSet[candidate], map[bool]string{true: "rejects it", false: "accepts it"}[isRejected])
	}
	require.GreaterOrEqual(t, accepted, 2, "no candidate was accepted; the live comparison checked nothing")
	require.GreaterOrEqual(t, rejected, 2, "no candidate was rejected; the live comparison checked nothing")

	deprecatedRec := makeContractRequest(t, e, apiV1Prefix+path+"?recommendation_type=container")
	require.Equal(t, http.StatusOK, deprecatedRec.Code, "body: %s", deprecatedRec.Body.String())
	assert.Equal(t, "true", deprecatedRec.Header().Get("Deprecation"),
		"the spec says deprecated; the live route must say so too")
	assert.Contains(t, deprecatedRec.Header().Get("Link"), `rel="successor-version"`,
		"a Deprecation announcement must name the successor route in Link")
}

// TestOpenAPI_NodeDetailDocumentsQueryParameters fails when the node-detail
// operation stops documenting a handler-read query parameter, or documents one
// the handler ignores, and proves each documented parameter is live.
//
// The defect this catches (#1059, S29-07): the operation documented only the
// path parameter, cluster_uuid and the cluster filter refs while the handler
// reads term, engine, include, start_date and end_date — a client built from
// the spec could not select a term or date window.
func TestOpenAPI_NodeDetailDocumentsQueryParameters(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	spec := loadOpenAPISpec(t)
	const path = "/recommendations/openshift/nodes/{node}"
	raw, ok := spec.Paths[path]
	require.True(t, ok)
	var item openAPIPathItem
	require.NoError(t, json.Unmarshal(raw, &item))
	op := item.Get
	require.NotNil(t, op)

	queryParams := map[string]openAPIParameter{}
	for _, param := range op.Parameters {
		if param.In == "query" {
			queryParams[param.Name] = param
		}
	}
	for _, name := range []string{"filter[term]", "filter[engine]", "include", "start_date", "end_date"} {
		assert.Contains(t, queryParams, name,
			"%s does not document %q, which GetNodeUtilizationDetail reads (#1059)", path, name)
	}
	// The term filter is taught in bracket form (#1136); the runtime still
	// answers the flat spelling, which the request checks below prove.
	if term, ok := queryParams["filter[term]"]; ok {
		assert.ElementsMatch(t, []string{"short", "medium", "long", "short_term", "medium_term", "long_term"}, term.Schema.Enum,
			"term must document the spellings NormalizeRecommendationTermFilter accepts")
	}
	if engine, ok := queryParams["filter[engine]"]; ok {
		assert.ElementsMatch(t, []string{"cost", "performance"}, engine.Schema.Enum,
			"filter[engine] must document the values CollectEngineFilterValues accepts")
	}
	for _, code := range []string{"400", "404", "503"} {
		assert.Contains(t, op.Responses, code,
			"%s must document its %s answer; the handler emits it (#1059)", path, code)
	}

	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-node-detail-params"
	e := setupContractTestEcho(t, pool, orgID)
	// One row: term=medium, engine=cost, with explanation inputs so
	// include=explanation has an object to add.
	seedOpenAPINodeRecommendation(t, pool, orgID, "openapi-detail-params", "openapi-params-worker")
	_, err := pool.Exec(context.Background(), `
		UPDATE node_recommendations SET expl_data_days = 14, expl_target_utilization_bp = 5000
		WHERE org_id = $1 AND node = $2`, orgID, "openapi-params-worker")
	require.NoError(t, err)
	detail := apiV1Prefix + "/recommendations/openshift/nodes/openapi-params-worker"

	control := makeContractRequest(t, e, detail)
	require.Equal(t, http.StatusOK, control.Code, "body: %s", control.Body.String())
	assert.NotContains(t, control.Body.String(), `"explanation"`,
		"include is opt-in, so the default answer carries no explanation")

	for _, query := range []string{"?term=medium", "?filter[term]=medium"} {
		rec := makeContractRequest(t, e, detail+query)
		assert.Equal(t, http.StatusOK, rec.Code,
			"%s selects the seeded term through %s and must answer 200 (body: %s)", detail, query, rec.Body.String())
	}
	for _, query := range []string{"?term=short", "?filter[term]=short_term"} {
		rec := makeContractRequest(t, e, detail+query)
		assert.Equal(t, http.StatusNotFound, rec.Code,
			"%s does not select the seeded term for %s; term must narrow the answer (#1059)", detail, query)
	}

	badTerm := makeContractRequest(t, e, detail+"?term=enormous")
	assert.Equal(t, http.StatusBadRequest, badTerm.Code,
		"an invalid term is a 400, which the spec now documents")
	assert.Contains(t, badTerm.Body.String(), "filter[term]",
		"the 400 names the parameter the client has to fix")

	badEngine := makeContractRequest(t, e, detail+"?filter[engine]=bogus")
	require.Equal(t, http.StatusBadRequest, badEngine.Code,
		"an invalid engine is a 400, which the spec now documents")
	assert.Contains(t, badEngine.Body.String(), "invalid engine")

	explained := makeContractRequest(t, e, detail+"?include=explanation")
	require.Equal(t, http.StatusOK, explained.Code, "body: %s", explained.Body.String())
	assert.Contains(t, explained.Body.String(), `"explanation"`,
		"include=explanation must add the explanation object the spec documents")

	badDates := makeContractRequest(t, e, detail+"?start_date=not-a-date&end_date=also-not")
	assert.Equal(t, http.StatusOK, badDates.Code,
		"an unparseable start_date/end_date is ignored, not rejected (#1059)")
}

// TestOpenAPI_PluginRequiredMatchesGating fails when the x-plugin-required
// markers and the routes that actually disappear under a disabled plugin
// disagree, in either direction.
//
// The defect this catches (#1059, S29-04): filterSpecByPlugins drops a path only
// when an operation names a disabled plugin, but /settings/vm, /pvcs, /quota,
// /cluster-quota, /snapshots* and /settings/hcp-correlation carried no marker
// while their routes are removed (or replaced by the disabled-plugin 404) at
// registration time — a spec-driven client generated callers for dead routes.
// The false-marker direction is the same contract read backwards: a path that
// keeps answering must not vanish from the served spec.
func TestOpenAPI_PluginRequiredMatchesGating(t *testing.T) {
	type configuration struct {
		name  string
		apply func(t *testing.T)
	}
	var configurations []configuration
	for _, p := range plugin.All() {
		name := p.Name()
		configurations = append(configurations, configuration{
			name: name,
			apply: func(t *testing.T) {
				t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
				t.Setenv("ROS_DISABLED_PLUGINS", name)
			},
		})
	}
	// Business hours is a feature flag, not a plugin, but the spec gates its
	// routes with the same marker mechanism.
	configurations = append(configurations, configuration{
		name: "business-hours",
		apply: func(t *testing.T) {
			t.Setenv("ROS_DISABLED_PLUGINS", "")
			t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "false")
		},
	})

	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	t.Setenv("ROS_VISUAL_INSIGHTS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()
	baseline := registeredRouteHandlers(t)
	require.Greater(t, len(baseline), 50, "the route census is empty; the gating comparison would check nothing")

	markers := specPluginMarkers(t)
	require.Greater(t, len(markers), 50, "the spec carries only %d x-plugin-required markers", len(markers))

	known := map[string]bool{"business-hours": true}
	for _, p := range plugin.All() {
		known[p.Name()] = true
	}
	for key, marker := range markers {
		if marker == "" {
			continue
		}
		assert.True(t, known[marker],
			"%s names plugin %q, which is not registered; the served-spec filter would never match it", key, marker)
	}

	for _, configuration := range configurations {
		t.Run(configuration.name, func(t *testing.T) {
			configuration.apply(t)
			config.ResetForTest()
			_ = config.GetConfig()
			if configuration.name != "business-hours" {
				require.False(t, plugin.EnabledFor(configuration.name),
					"disabling %s did not take effect; the environment is not reaching the registry", configuration.name)
			}
			disabled := registeredRouteHandlers(t)

			for key := range baseline {
				disabledName, present := disabled[key]
				gated := !present || strings.Contains(disabledName, "disabledPluginRoute404")
				marked := markers[key] == configuration.name
				if gated && !marked {
					assert.Fail(t, fmt.Sprintf(
						"%s is removed when %s is disabled, but the spec does not mark it x-plugin-required: %s — the served spec advertises a dead route (#1059)",
						key, configuration.name, configuration.name))
				}
				if marked && !gated {
					assert.Fail(t, fmt.Sprintf(
						"%s is marked x-plugin-required: %s but still answers when %s is disabled; the served spec hides a live route (#1059)",
						key, configuration.name, configuration.name))
				}
			}
		})
	}
}

// registeredRouteHandlers censuses the v1 route table with the current plugin
// configuration, keyed the same way as openapi.json paths so a spec operation
// and its registration share a key.
func registeredRouteHandlers(t *testing.T) map[string]string {
	t.Helper()
	e := echo.New()
	registerContractTestRoutes(e)
	out := make(map[string]string)
	for _, route := range e.Routes() {
		if route.Method == http.MethodHead || route.Method == echo.RouteNotFound {
			continue
		}
		out[route.Method+" "+normalizeRoutePattern(route.Path)] = route.Name
	}
	return out
}

// specPluginMarkers maps every documented operation to its x-plugin-required
// value (empty when absent), keyed like registeredRouteHandlers.
func specPluginMarkers(t *testing.T) map[string]string {
	t.Helper()
	spec := loadOpenAPISpec(t)
	out := make(map[string]string)
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item))
		for method, op := range operationMap(item) {
			if op == nil {
				continue
			}
			out[method+" "+normalizeRoutePattern(path)] = op.XPluginRequired
		}
	}
	return out
}

// getOperation returns the GET operation documented at path, failing when the
// spec does not document the path or the method.
func getOperation(t *testing.T, spec openAPISpecDoc, path string) *openAPIOperation {
	t.Helper()
	raw, ok := spec.Paths[path]
	require.True(t, ok, "%s is not documented", path)
	var item openAPIPathItem
	require.NoError(t, json.Unmarshal(raw, &item))
	require.NotNil(t, item.Get, "%s has no GET operation", path)
	return item.Get
}

// operationsOf maps an operation's HTTP methods to their definitions, so a
// test walks every method without repeating the same four nil checks.
func operationsOf(item openAPIPathItem) map[string]*openAPIOperation {
	return map[string]*openAPIOperation{
		"GET":    item.Get,
		"PUT":    item.Put,
		"POST":   item.Post,
		"DELETE": item.Delete,
	}
}

// declaresAnyError reports whether the operation answers any 4xx/5xx at all.
func declaresAnyError(responses map[string]openAPIResponse) bool {
	for code := range responses {
		if n, err := strconv.Atoi(code); err == nil && n >= 400 {
			return true
		}
	}
	return false
}

// declaresStatus reports whether the operation documents a specific status.
func declaresStatus(op *openAPIOperation, status int) bool {
	_, ok := op.Responses[strconv.Itoa(status)]
	return ok
}

// TestOpenAPI_EveryOperationDeclaresAnErrorResponse fails when an operation
// documents no 4xx/5xx at all.
//
// The defect this catches (#1137): fifteen GET operations declared only `200`.
// A route with no error answer is not infallible — the identity middleware
// answers 401 for every path in the v1 group, and each of the fifteen has a
// handler branch for 400/404/500/503 as well — so a generated client had no
// shape for statuses it must handle, which is how #1059 found 86 error answers
// that carried no body at all.
func TestOpenAPI_EveryOperationDeclaresAnErrorResponse(t *testing.T) {
	spec := loadOpenAPISpec(t)
	require.NotEmpty(t, spec.Paths)

	checked := 0
	var missing []string
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item), "%s is not a path item", path)
		for method, op := range operationsOf(item) {
			if op == nil {
				continue
			}
			checked++
			if !declaresAnyError(op.Responses) {
				missing = append(missing, method+" "+path)
			}
		}
	}
	require.Greater(t, checked, 100, "only %d operations were checked; the walk is not reading the spec", checked)

	sort.Strings(missing)
	for _, key := range missing {
		assert.Fail(t, fmt.Sprintf(
			"%s declares no 4xx/5xx response: a spec-validating client sees the route as unable to fail (#1137)", key))
	}
}

// TestOpenAPI_ErrorAnswersAreTheStatusesTheRoutesServe proves the error answers
// added in #1137 describe what the routes actually do: a status a route answers
// must be declared, and the one pre-auth route must not claim a 401 it never
// sends.
//
// The declaration test above only reads the document; it would pass just as
// happily on invented codes. These probes force the statuses in-process: the
// real identity middleware for 401, an unset pool for 503, rejected query values
// for 400, and a disabled plugin for 404.
func TestOpenAPI_ErrorAnswersAreTheStatusesTheRoutesServe(t *testing.T) {
	enableAllPluginsForContractTest(t)
	spec := loadOpenAPISpec(t)

	// unauthenticated: the identity middleware answers 401 for every v1 path.
	// notification-codes is served before that middleware, so it must answer
	// something else and must not claim a 401.
	authEcho := echo.New()
	v1 := authEcho.Group(apiV1Prefix)
	v1.Use(ros_middleware.Identity)
	api.RegisterV1RoutesForTest(v1, &reship.NoopTriggerer{})
	api.RegisterTestReferenceRoutes(authEcho)

	v1Paths := []string{
		"/recommendations/openshift/containers/00000000-0000-0000-0000-000000000000/oom-timeline",
		"/recommendations/openshift/instance-types",
		"/recommendations/openshift/savings-summary",
		"/recommendations/openshift/settings/capabilities",
		"/recommendations/openshift/settings/container",
		"/recommendations/openshift/settings/gpu",
		"/recommendations/openshift/settings/idle-detection",
		"/recommendations/openshift/settings/namespace",
		"/recommendations/openshift/settings/node",
		"/recommendations/openshift/settings/pvc",
		"/recommendations/openshift/settings/thresholds",
		"/recommendations/openshift/vm",
		"/recommendations/openshift/vm/detail",
		"/recommendations/openshift/vms/vm-1/history",
	}
	t.Run("unauthenticated", func(t *testing.T) {
		for _, path := range v1Paths {
			rec := makeContractRequest(t, authEcho, apiV1Prefix+path)
			specPath := strings.Replace(path, "00000000-0000-0000-0000-000000000000", "{recommendation-id}", 1)
			specPath = strings.Replace(specPath, "/vms/vm-1/history", "/vms/{vm_name}/history", 1)
			require.Equal(t, http.StatusUnauthorized, rec.Code,
				"%s answered %d without an identity header; every v1 path is behind the identity middleware (body: %s)",
				path, rec.Code, rec.Body.String())
			assert.True(t, declaresStatus(getOperation(t, spec, specPath), http.StatusUnauthorized),
				"GET %s answers 401 without an identity header but does not declare it (#1137)", specPath)
		}

		rec := makeContractRequest(t, authEcho, apiV1Prefix+"/recommendations/openshift/notification-codes")
		require.NotEqual(t, http.StatusUnauthorized, rec.Code,
			"notification-codes is mounted before the identity middleware; a 401 here means the harness no longer mirrors production")
		assert.False(t, declaresStatus(getOperation(t, spec, "/recommendations/openshift/notification-codes"), http.StatusUnauthorized),
			"notification-codes is served before the identity middleware, so it must not declare a 401")
	})

	// forced failures with an identity: each of these statuses must be declared
	// on the operation it comes from.
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-error-answers")

	probes := []struct {
		name        string
		url         string
		spec        string
		withoutPool bool
		want        int
	}{
		{name: "notification-codes gate", url: "/recommendations/openshift/notification-codes?filter%5Bbogus%5D=1",
			spec: "/recommendations/openshift/notification-codes", want: http.StatusBadRequest},
		{name: "instance-types without cluster", url: "/recommendations/openshift/instance-types",
			spec: "/recommendations/openshift/instance-types", want: http.StatusBadRequest},
		{name: "vm history without namespace", url: "/recommendations/openshift/vms/vm-1/history?cluster_uuid=c1",
			spec: "/recommendations/openshift/vms/{vm_name}/history", want: http.StatusBadRequest},
		{name: "vm list invalid engine", url: "/recommendations/openshift/vm?engine=bogus",
			spec: "/recommendations/openshift/vm", want: http.StatusBadRequest},
		{name: "vm detail invalid engine", url: "/recommendations/openshift/vm/detail?engine=bogus",
			spec: "/recommendations/openshift/vm/detail", want: http.StatusBadRequest},
		{name: "savings summary invalid engine", url: "/recommendations/openshift/savings-summary?engine=bogus",
			spec: "/recommendations/openshift/savings-summary", want: http.StatusBadRequest},
		{name: "oom timeline invalid id", url: "/recommendations/openshift/containers/not-a-uuid/oom-timeline",
			spec: "/recommendations/openshift/containers/{recommendation-id}/oom-timeline", want: http.StatusBadRequest},
		{name: "thresholds alias invalid type", url: "/recommendations/openshift/settings/thresholds?recommendation_type=bogus",
			spec: "/recommendations/openshift/settings/thresholds", want: http.StatusBadRequest},
	}
	settingsReads := []string{
		"/recommendations/openshift/settings/container",
		"/recommendations/openshift/settings/gpu",
		"/recommendations/openshift/settings/idle-detection",
		"/recommendations/openshift/settings/namespace",
		"/recommendations/openshift/settings/node",
		"/recommendations/openshift/settings/pvc",
		"/recommendations/openshift/settings/thresholds?recommendation_type=node",
	}
	for _, path := range settingsReads {
		probes = append(probes, struct {
			name        string
			url         string
			spec        string
			withoutPool bool
			want        int
		}{
			name:        "no database: " + path,
			url:         path,
			spec:        strings.Split(path, "?")[0],
			withoutPool: true,
			want:        http.StatusServiceUnavailable,
		})
	}

	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			// The shared testcontainers pool is installed as a global override, so
			// clearing the package variable alone does not make GetPool nil; the
			// test hook that suppresses it is the only honest way to reach the
			// handlers' unavailable branches.
			restore := func() {}
			if probe.withoutPool {
				restore = database.SuspendForceTestPool()
			}
			rec := makeContractRequest(t, e, apiV1Prefix+probe.url)
			restore()
			require.Equal(t, probe.want, rec.Code,
				"GET %s answered %d, expected %d (body: %s)", probe.url, rec.Code, probe.want, rec.Body.String())
			assert.True(t, declaresStatus(getOperation(t, spec, probe.spec), probe.want),
				"GET %s answers %d but the spec does not declare it (#1137)", probe.spec, probe.want)
		})
	}

}

// pluginGetOperations lists the documented GET paths that name a plugin, so a
// gating test can enumerate them instead of hard-coding a sample.
func pluginGetOperations(t *testing.T, name string) []string {
	t.Helper()
	spec := loadOpenAPISpec(t)
	var out []string
	for path, raw := range spec.Paths {
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item), path)
		if item.Get != nil && item.Get.XPluginRequired == name {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// concreteSpecPath substitutes a value for each path parameter so a documented
// template can be requested as written.
func concreteSpecPath(path string) string {
	replacer := strings.NewReplacer(
		"{recommendation-id}", "00000000-0000-0000-0000-000000000000",
		"{cluster_id}", "cluster-1",
		"{namespace}", "ns-1",
		"{id}", "node-1",
		"{node}", "node-1",
		"{node-id}", "node-1",
		"{quota-id}", "quota-1",
		"{vm_name}", "vm-1",
	)
	return replacer.Replace(path)
}

// disablePlugin turns a registry plugin off for the current test.
func disablePlugin(name string) func(t *testing.T) {
	return func(t *testing.T) {
		t.Helper()
		t.Setenv("ROS_DISABLED_PLUGINS", name)
		config.ResetForTest()
		_ = config.GetConfig()
	}
}

// enabledChecker reports the registry's current verdict for a plugin.
func enabledChecker(name string) func() bool {
	return func() bool { return plugin.EnabledFor(name) }
}

// TestOpenAPI_DisabledPluginRoutesAnswerTheDocumented404 fails when a documented
// plugin-gated GET path answers something other than its declared 404 while the
// plugin is disabled.
//
// The guards are prefix-based, so a sub-path one of them does not cover falls
// through to /:recommendation-id and answers 400 "bad recommendation_id" on a
// healthy stack. Eleven documented paths did exactly that until the guards were
// widened (#1139); this census enumerates the paths from the spec's
// x-plugin-required markers rather than sampling them, so a new plugin route is
// covered the day it is documented.
func TestOpenAPI_DisabledPluginRoutesAnswerTheDocumented404(t *testing.T) {
	enableAllPluginsForContractTest(t)
	spec := loadOpenAPISpec(t)

	// plugin disabled: every documented GET that names a plugin must answer the
	// 404 it declares. The guard covers URL prefixes, so a sub-path the guard
	// forgets falls through to /:recommendation-id and answers 400
	// "bad recommendation_id" instead — which is what the vm, pvc, snapshot,
	// quota, cluster-quota and node prefixes all did until this test (#1137).
	t.Run("plugin disabled answers the declared 404", func(t *testing.T) {
		// business-hours is a feature flag rather than a registry plugin, but the
		// spec marks its routes with the same x-plugin-required mechanism, so the
		// census below must see it too.
		gates := []struct {
			name    string
			disable func(t *testing.T)
			check   func() bool
		}{
			{name: "gpu", disable: disablePlugin("gpu"), check: enabledChecker("gpu")},
			{name: "hcp", disable: disablePlugin("hcp"), check: enabledChecker("hcp")},
			{name: "namespace", disable: disablePlugin("namespace"), check: enabledChecker("namespace")},
			{name: "node", disable: disablePlugin("node"), check: enabledChecker("node")},
			{name: "pvc", disable: disablePlugin("pvc"), check: enabledChecker("pvc")},
			{name: "quota", disable: disablePlugin("quota"), check: enabledChecker("quota")},
			{name: "cluster-quota", disable: disablePlugin("cluster-quota"), check: enabledChecker("cluster-quota")},
			{name: "snapshot", disable: disablePlugin("snapshot"), check: enabledChecker("snapshot")},
			{name: "vm", disable: disablePlugin("vm"), check: enabledChecker("vm")},
			{name: "business-hours", disable: func(t *testing.T) {
				t.Helper()
				t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "false")
				config.ResetForTest()
				_ = config.GetConfig()
			}, check: func() bool { return config.BusinessHoursFeatureEnabled() }},
		}
		for _, gate := range gates {
			t.Run(gate.name, func(t *testing.T) {
				gate.disable(t)
				t.Cleanup(func() { enableAllPluginsForContractTest(t) })
				require.False(t, gate.check(),
					"disabling %s did not take effect; the environment is not reaching the registry", gate.name)

				disabledEcho := echo.New()
				disabledEcho.Use(contractTestIdentityMiddleware("org-openapi-error-answers"))
				registerContractTestRoutes(disabledEcho)

				paths := pluginGetOperations(t, gate.name)
				require.NotEmpty(t, paths, "no documented GET operation names plugin %q; the census checks nothing", gate.name)
				for _, specPath := range paths {
					rec := makeContractRequest(t, disabledEcho, apiV1Prefix+concreteSpecPath(specPath))
					// assert, not require: one fall-through must not hide the
					// rest behind it, or the census reports one path per run.
					if !assert.Equal(t, http.StatusNotFound, rec.Code,
						"GET %s answered %d with %s disabled; a plugin-gated route must answer the documented 404, not a fall-through (body: %s)",
						specPath, rec.Code, gate.name, rec.Body.String()) {
						continue
					}
					assert.True(t, declaresStatus(getOperation(t, spec, specPath), http.StatusNotFound),
						"GET %s answers 404 with %s disabled but does not declare it (#1137)", specPath, gate.name)
				}
			})
		}
	})
}
