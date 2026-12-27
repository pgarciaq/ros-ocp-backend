package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// Quota used presence has a per-resource three-state public contract (#1233):
// a field is omitted when not applicable, null when applicable but unknown,
// and numeric zero when observed as zero. The whole object may also be omitted.
// These checks are structural because the ordinary response-shape walker only
// proves that present fields are known to the spec; it cannot catch an
// omitted/null/zero distinction being erased on paper.
//
// Pre-fix failure: QuotaUsed is absent, quota_used points at the six-optional
// hard/recommended shape, history omits current_used under omitempty, and
// unknown verdicts/reasons are missing from the documented enums.
func TestOpenAPI_QuotaUsedPresenceContract(t *testing.T) {
	spec := loadOpenAPISpec(t)
	used := requireComponent(t, spec, "QuotaUsed")

	fields := []string{
		"cpu_request_millicores",
		"cpu_limit_millicores",
		"memory_request_bytes",
		"memory_limit_bytes",
		"storage_request_bytes",
		"pods",
	}
	required := requiredPropertyNames(used)
	require.Empty(t, required, "every QuotaUsed member must be omittable when its resource is not applicable")
	for _, name := range fields {
		property := requireProperty(t, used, name)
		require.Equal(t, "integer", property["type"], "QuotaUsed.%s", name)
		require.Equal(t, true, property["nullable"], "QuotaUsed.%s must distinguish unknown from zero", name)
		require.NotContains(t, required, name, "QuotaUsed.%s must be omittable when not applicable", name)
	}

	for _, component := range []string{
		"QuotaRecommendation",
		"QuotaRecommendationDetail",
		"ClusterQuotaRecommendation",
		"ClusterQuotaRecommendationDetail",
	} {
		usedProperty := requireProperty(t, requireComponent(t, spec, component), "quota_used")
		require.Equal(t, "#/components/schemas/QuotaUsed", usedProperty["$ref"],
			"%s.quota_used must use the per-field presence shape", component)
	}

	history := requireComponent(t, spec, "QuotaRecommendationHistoryEntry")
	currentUsed := requireProperty(t, history, "current_used")
	require.Equal(t, true, currentUsed["nullable"])
	require.Contains(t, requiredPropertyNames(history), "current_used",
		"current_used must always be present so history can distinguish null from zero")
}

func TestOpenAPI_QuotaUnknownEnumsAndReasons(t *testing.T) {
	spec := loadOpenAPISpec(t)

	for _, component := range []string{
		"QuotaRecommendation",
		"QuotaRecommendationDetail",
		"ClusterQuotaRecommendation",
		"ClusterQuotaRecommendationDetail",
		"QuotaRecommendationHistoryEntry",
	} {
		schema := requireComponent(t, spec, component)
		require.Contains(t, stringEnum(t, requireProperty(t, schema, "recommendation_type")), "unknown",
			"%s.recommendation_type", component)
		require.Contains(t, stringEnum(t, requireProperty(t, schema, "risk_level")), "unknown",
			"%s.risk_level", component)
	}

	for _, path := range []string{
		"/recommendations/openshift/quota",
		"/recommendations/openshift/cluster-quota",
	} {
		raw := spec.Paths[path]
		var item openAPIPathItem
		require.NoError(t, json.Unmarshal(raw, &item), "decode %s", path)
		op := item.operation(http.MethodGet)
		require.NotNil(t, op, "%s GET", path)
		require.Contains(t, parameterEnum(t, op.Parameters, "filter[recommendation_type]"), "unknown", path)
		require.Contains(t, parameterEnum(t, op.Parameters, "filter[risk_level]"), "unknown", path)
	}

	for _, component := range []string{"QuotaExplanationAPI", "ClusterQuotaExplanationAPI"} {
		reason := requireProperty(t, requireComponent(t, spec, component), "recommendation_reason")
		values := stringEnum(t, reason)
		require.Contains(t, values, "used_unknown", component)
		require.Contains(t, values, "object_count_used_unknown", component)
	}
}

func stringEnum(t *testing.T, property map[string]interface{}) []string {
	t.Helper()
	raw, ok := property["enum"].([]interface{})
	require.True(t, ok, "property has no enum: %#v", property)
	values := make([]string, 0, len(raw))
	for _, value := range raw {
		text, ok := value.(string)
		require.True(t, ok, "enum contains a non-string value: %#v", value)
		values = append(values, text)
	}
	return values
}

func parameterEnum(t *testing.T, parameters []openAPIParameter, name string) []string {
	t.Helper()
	for _, parameter := range parameters {
		if parameter.Name == name {
			return parameter.Schema.Enum
		}
	}
	t.Fatalf("parameter %s is not documented", name)
	return nil
}
