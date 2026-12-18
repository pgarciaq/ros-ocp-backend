package engine

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1173 (V21-LEG1-S08-01): the nested `thresholds` object validated its keys
// against the FLAT setting-name set, so a body could nest any top-level name
// under it. The flatten in UpdateIdleDetectionSettings then lifted that name to
// the top level: `thresholds.enabled` silently acted as `enabled` under a
// spelling no documentation offers, and `thresholds.thresholds` /
// `thresholds.exclusions` persisted as keys the stored decoder drops — a 200
// for a setting that lands nowhere. The nested object now has its own key set.
func TestValidateIdleDetectionUpdate_ThresholdsRejectsFlatSettingNames(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "enabled is a top-level key, not a threshold",
			body: `{"idle_detection":{"thresholds":{"enabled":false}}}`,
			want: "thresholds.enabled",
		},
		{
			name: "thresholds does not nest",
			body: `{"idle_detection":{"thresholds":{"thresholds":{"cpu_utilization_percent":2}}}}`,
			want: "thresholds.thresholds",
		},
		{
			name: "exclusions does not nest under thresholds",
			body: `{"idle_detection":{"thresholds":{"exclusions":{"namespaces":["prod"]}}}}`,
			want: "thresholds.exclusions",
		},
		{
			name: "exclusion names are a top-level key",
			body: `{"idle_detection":{"thresholds":{"exclude_namespaces":["prod"]}}}`,
			want: "thresholds.exclude_namespaces",
		},
		{
			name: "exclusion workload types are a top-level key",
			body: `{"idle_detection":{"thresholds":{"exclude_workload_types":["DaemonSet"]}}}`,
			want: "thresholds.exclude_workload_types",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateIdleDetectionUpdate(json.RawMessage(tc.body))
			require.Error(t, err, "a name the nested object cannot hold must be a 400")
			var valErr *ThresholdValidationError
			require.ErrorAs(t, err, &valErr)
			assert.Contains(t, valErr.Error(), tc.want,
				"the error must name the path the caller wrote, not the flattened spelling")
		})
	}
}

// The nested object's own vocabulary is unchanged.
func TestValidateIdleDetectionUpdate_ThresholdsAcceptsEveryThresholdKey(t *testing.T) {
	body := `{"idle_detection":{"thresholds":{
		"cpu_utilization_percent": 2,
		"memory_utilization_percent": 5,
		"burst_ratio": 10,
		"minimum_observation_days": 14,
		"gpu_sm_active_basis_points": 500,
		"gpu_dram_active_basis_points": 500,
		"zombie_cpu_millicores": 1,
		"zombie_peak_millicores": 10
	}}}`
	require.NoError(t, validateIdleDetectionUpdate(json.RawMessage(body)))
}

// The switch has no fall-through: a key that passes an allowlist but names no
// handled threshold must record a constraint rather than validate against
// nothing. Reached directly here because the route's allowlists keep it out of
// the public path — this guards the agreement between the two.
func TestValidateIdleThresholdKey_FailsClosedOnUnknownKey(t *testing.T) {
	v := &FieldValidator{}
	validateIdleThresholdKey(v, "thresholds.enabled", "enabled", json.RawMessage(`false`))
	err := v.Result()
	require.Error(t, err, "an unhandled key must not validate clean")
	var valErr *ThresholdValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.Error(), "thresholds.enabled")
	assert.Contains(t, valErr.Error(), `unknown field "enabled"`)
}

// The flat spelling of the two exclusion lists is documented and applied, so it
// must keep working — and it must be validated like the nested spelling, which
// used to be the only one checked (#1173).
func TestValidateIdleDetectionUpdate_FlatExclusionListsValidated(t *testing.T) {
	require.NoError(t, validateIdleDetectionUpdate(json.RawMessage(
		`{"idle_detection":{"exclude_namespaces":["kube-system"],"exclude_workload_types":["DaemonSet"]}}`)))

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{
			name: "unknown workload kind",
			body: `{"idle_detection":{"exclude_workload_types":["NotAKind"]}}`,
			want: "recognized Kubernetes workload kind",
		},
		{
			name: "empty workload kind",
			body: `{"idle_detection":{"exclude_workload_types":[""]}}`,
			want: "must not be empty",
		},
		{
			name: "namespaces is not a string list",
			body: `{"idle_detection":{"exclude_namespaces":"kube-system"}}`,
			want: "must be an array of strings",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateIdleDetectionUpdate(json.RawMessage(tc.body))
			require.Error(t, err)
			var valErr *ThresholdValidationError
			require.ErrorAs(t, err, &valErr)
			assert.Contains(t, valErr.Error(), tc.want)
		})
	}
}
