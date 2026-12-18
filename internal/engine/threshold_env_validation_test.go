package engine

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// #1068: a quota or cluster-quota value pinned by the environment must be
// applied or stop startup. Both resolvers treat an out-of-range value as
// "unset" and fall back to the platform default while locked_fields still
// reports the field as pinned, so the operator's typo never surfaced and the
// tenant was refused a value that was never in force.
func TestValidateThresholdEnvConfig(t *testing.T) {
	allVars := []string{
		"ROS_QUOTA_HEADROOM_PERCENT",
		"ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT",
		"ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT",
		"ROS_CLUSTER_QUOTA_HEADROOM_PERCENT",
		"ROS_CLUSTER_QUOTA_HIGH_RISK_THRESHOLD_PERCENT",
		"ROS_CLUSTER_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT",
		// Same startup gate, same rule: an ambient OOM multiplier must not
		// leak into a quota-only case (#1173).
		"ROS_OOM_BASE_BUMP",
		"ROS_OOM_MAX_BUMP",
	}
	clearAll := func(t *testing.T) {
		t.Helper()
		for _, name := range allVars {
			t.Setenv(name, "")
		}
	}

	cases := []struct {
		name    string
		env     map[string]string
		wantErr []string
	}{
		{
			name: "unset passes",
			env:  map[string]string{},
		},
		{
			name: "in-range values pass",
			env: map[string]string{
				"ROS_QUOTA_HEADROOM_PERCENT":                      "0",
				"ROS_CLUSTER_QUOTA_HEADROOM_PERCENT":              "100",
				"ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT":           "100",
				"ROS_CLUSTER_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT": "99",
				"ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT":         "1",
				"ROS_CLUSTER_QUOTA_HIGH_RISK_THRESHOLD_PERCENT":   "50",
			},
		},
		{
			name:    "negative headroom is refused",
			env:     map[string]string{"ROS_CLUSTER_QUOTA_HEADROOM_PERCENT": "-5"},
			wantErr: []string{"ROS_CLUSTER_QUOTA_HEADROOM_PERCENT=-5", "headroom_percent", "0..100"},
		},
		{
			name:    "zero high-risk on the quota document is refused",
			env:     map[string]string{"ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT": "0"},
			wantErr: []string{"ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT=0", "1..100"},
		},
		{
			name:    "medium above its ceiling is refused",
			env:     map[string]string{"ROS_CLUSTER_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT": "100"},
			wantErr: []string{"ROS_CLUSTER_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT=100", "1..99"},
		},
		{
			name:    "non-integer is refused",
			env:     map[string]string{"ROS_QUOTA_HEADROOM_PERCENT": "ten"},
			wantErr: []string{"ROS_QUOTA_HEADROOM_PERCENT=\"ten\"", "is not an integer"},
		},
		{
			name:    "whitespace is trimmed before parsing",
			env:     map[string]string{"ROS_QUOTA_HEADROOM_PERCENT": " 15 "},
			wantErr: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearAll(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := ValidateThresholdEnvConfig()
			if len(tc.wantErr) == 0 {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, want := range tc.wantErr {
				assert.True(t, strings.Contains(err.Error(), want),
					"error must name %q, got: %v", want, err)
			}
		})
	}
}

// The guard exists because the resolver drops the same value silently while
// the API still reports the field as env-locked. Pin that asymmetry: it is the
// defect, not a hypothesis.
func TestClusterQuotaResolver_DropsOutOfRangeEnvValue(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_CLUSTER_QUOTA_HEADROOM_PERCENT", "-5")

	cfg := config.GetConfig()
	require.NotNil(t, cfg)
	assert.Equal(t, -5, cfg.ClusterQuotaHeadroomPercent,
		"config must carry the raw pinned value")
	assert.Equal(t, clusterQuotaDefaultHeadroomPercent,
		clusterQuotaSettingsFromConfig(cfg).HeadroomPercent,
		"the resolver replaces the negative pin with the platform default")

	assert.Contains(t, lockedClusterQuotaFieldsFromEnv(), "headroom_percent",
		"locked_fields must not claim a value the resolver discarded, or startup must refuse it")

	require.Error(t, ValidateThresholdEnvConfig(),
		"startup must refuse the value the resolver would discard")
}
