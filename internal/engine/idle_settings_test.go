package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestValidateIdleDetectionUpdate_RejectsUnknownField(t *testing.T) {
	err := validateIdleDetectionUpdate(json.RawMessage(`{"foo": true}`))
	require.Error(t, err)
	var valErr *ThresholdValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.Error(), "unknown field")
}

func TestValidateIdleDetectionUpdate_AcceptsZombieThresholds(t *testing.T) {
	body := `{"idle_detection":{"thresholds":{"zombie_cpu_millicores":5,"zombie_peak_millicores":50}}}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	assert.NoError(t, err)
}

func TestValidateIdleDetectionUpdate_RejectsZombieOutOfRange(t *testing.T) {
	body := `{"idle_detection":{"thresholds":{"zombie_cpu_millicores":200}}}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	assert.Error(t, err)
}

func TestValidateIdleDetectionUpdate_AcceptsThresholds(t *testing.T) {
	body := `{
		"idle_detection": {
			"enabled": true,
			"thresholds": {
				"cpu_utilization_percent": 3,
				"memory_utilization_percent": 4
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.NoError(t, err)
}

// #1108: only the flat body was checked against the known key set, so a typo
// nested under thresholds validated against nothing, persisted, and changed no
// behaviour. Both nested subtrees must reject names they cannot apply.
func TestValidateIdleDetectionUpdate_RejectsUnknownNestedKey(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "typo under thresholds",
			body: `{"idle_detection":{"thresholds":{"zombie_cpu_millicores_typo":0}}}`,
			want: "zombie_cpu_millicores_typo",
		},
		{
			name: "wrong name under exclusions",
			body: `{"idle_detection":{"exclusions":{"namespace":["kube-system"]}}}`,
			want: "namespace",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateIdleDetectionUpdate(json.RawMessage(tc.body))
			require.Error(t, err)
			var valErr *ThresholdValidationError
			require.ErrorAs(t, err, &valErr)
			assert.Contains(t, valErr.Error(), tc.want)
		})
	}
}

// The strict key set must not shrink what already works: every documented
// nested key keeps its 200. The nested object holds threshold keys only —
// `enabled`, `exclusions` and the exclusion lists are top-level names, and
// nesting them was the V21-LEG1-S08-01 defect, so they are covered by
// TestValidateIdleDetectionUpdate_ThresholdsRejectsFlatSettingNames instead.
func TestValidateIdleDetectionUpdate_AcceptsNestedKnownKeys(t *testing.T) {
	body := `{
		"idle_detection": {
			"enabled": true,
			"thresholds": {
				"cpu_utilization_percent": 3,
				"memory_utilization_percent": 4,
				"burst_ratio": 10,
				"minimum_observation_days": 14,
				"gpu_sm_active_basis_points": 500,
				"gpu_dram_active_basis_points": 500,
				"zombie_cpu_millicores": 1,
				"zombie_peak_millicores": 10
			},
			"exclusions": {
				"namespaces": ["kube-system", "openshift-*"],
				"workload_types": ["DaemonSet"]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.NoError(t, err)
}

func TestValidateIdleDetectionUpdate_AcceptsKnownWorkloadTypes(t *testing.T) {
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": ["Domain", "VirtualMachine", "Deployment"]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	assert.NoError(t, err)
}

func TestValidateIdleDetectionUpdate_RejectsUnknownWorkloadType(t *testing.T) {
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": ["NotARealKind"]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "recognized")
}

func TestValidateIdleDetectionUpdate_RejectsEmptyWorkloadType(t *testing.T) {
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": [""]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.Error(t, err)
}

func TestValidateIdleDetectionUpdate_RejectsTooLongWorkloadType(t *testing.T) {
	long := strings.Repeat("x", 64)
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": ["` + long + `"]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.Error(t, err)
}

func TestValidateIdleDetectionUpdate_RejectsSentinelWorkloadType(t *testing.T) {
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": ["<none>"]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.Error(t, err)
	var valErr *ThresholdValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.Error(), "sentinel")
}

func TestValidateIdleDetectionUpdate_RejectsWhitespaceWorkloadType(t *testing.T) {
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": ["deploy ment"]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.Error(t, err)
	var valErr *ThresholdValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.Error(), "whitespace")
}

func TestValidateIdleDetectionUpdate_RejectsWhitespaceOnlyWorkloadType(t *testing.T) {
	body := `{
		"idle_detection": {
			"exclusions": {
				"workload_types": ["   "]
			}
		}
	}`
	err := validateIdleDetectionUpdate(json.RawMessage(body))
	require.Error(t, err)
	var valErr *ThresholdValidationError
	require.ErrorAs(t, err, &valErr)
	assert.Contains(t, valErr.Error(), "empty")
}

func TestGpuIdleConfigFromSettings(t *testing.T) {
	cfg := gpuIdleConfigFromSettings(IdleDetectionSettings{
		Enabled: true,
		Thresholds: IdleDetectionThresholds{
			GPUSMActiveBasisPoints:   400,
			GPUDRAMActiveBasisPoints: 450,
			MinimumObservationDays:   10,
		},
	})
	assert.Equal(t, int64(400), cfg.IdleSMActiveBP)
	assert.Equal(t, 10, cfg.MinObservationDays)
}

func TestResolveIdleSettings_EnvOverridesDB(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_IDLE_CPU_UTILIZATION_PCT", "5")
	_ = config.GetConfig()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-idle-settings-env-db"

	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_thresholds (org_id, recommendation_type, thresholds)
		VALUES ($1, 'idle_detection', '{"cpu_utilization_percent": 3}'::jsonb)
		ON CONFLICT (org_id, recommendation_type)
		DO UPDATE SET thresholds = EXCLUDED.thresholds`, orgID)
	require.NoError(t, err)

	settings, err := resolveIdleDetectionSettings(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Equal(t, int64(5), settings.Thresholds.CPUUtilizationPercent)
}

func TestResolveIdleSettings_NoEnv_DBWins(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-idle-settings-no-env-db"

	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_thresholds (org_id, recommendation_type, thresholds)
		VALUES ($1, 'idle_detection', '{"cpu_utilization_percent": 4}'::jsonb)
		ON CONFLICT (org_id, recommendation_type)
		DO UPDATE SET thresholds = EXCLUDED.thresholds`, orgID)
	require.NoError(t, err)

	settings, err := resolveIdleDetectionSettings(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Equal(t, int64(4), settings.Thresholds.CPUUtilizationPercent)
}

// clearIdleEnvForTest removes ROS_IDLE_* variables for the duration of a test so
// the stored-overlay tier can be asserted without an ambient env lock winning.
func clearIdleEnvForTest(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		old, ok := os.LookupEnv(key)
		if !ok {
			continue
		}
		require.NoError(t, os.Unsetenv(key))
		t.Cleanup(func() { _ = os.Setenv(key, old) })
	}
	config.ResetForTest()
}

// TestIdleZombieThresholdReportedValueMatchesClassifier is the #1010 acceptance
// test at the unit level: the value GET serializes (Thresholds) must equal the
// value the classifier consumes (IdleConfig), for 0, for 1, and for a large
// value. Pre-fix the 0 row failed here: GET said 0, the classifier used 1.
func TestIdleZombieThresholdReportedValueMatchesClassifier(t *testing.T) {
	clearIdleEnvForTest(t, "ROS_IDLE_ZOMBIE_CPU_MILLICORES", "ROS_IDLE_ZOMBIE_PEAK_MILLICORES")

	tests := []struct {
		name   string
		cpuMC  int64
		peakMC int64
	}{
		{"explicit zero", 0, 0},
		{"minimum positive", 1, 1},
		{"large values", 87, 640},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := defaultIdleDetectionSettings()
			applyIdleStoredOverlay(&settings, &idleDetectionStored{
				ZombieCPUMillicores:  idleInt64Ptr(tt.cpuMC),
				ZombiePeakMillicores: idleInt64Ptr(tt.peakMC),
			})

			reported := settings.Thresholds
			used := idleConfigFromSettings(settings)

			assert.Equal(t, tt.cpuMC, reported.ZombieCPUMillicores, "GET must report the stored value")
			assert.Equal(t, reported.ZombieCPUMillicores, used.ZombieCPUP95MC,
				"classifier must use the value GET reports, not a fallback default")
			assert.Equal(t, tt.peakMC, reported.ZombiePeakMillicores, "GET must report the stored value")
			assert.Equal(t, reported.ZombiePeakMillicores, used.ZombieCPUPeakMC,
				"classifier must use the value GET reports, not a fallback default")
		})
	}
}

// TestIdleZombieThresholdZeroDisablesClassification pins the semantic chosen for
// #1010: 0 is an explicit disable, not "unset". A tenant who stores 0 asked for
// no zombie classification and must not get the compiled defaults (P95 1 mC,
// peak 10 mC) behind a GET that reports 0.
func TestIdleZombieThresholdZeroDisablesClassification(t *testing.T) {
	clearIdleEnvForTest(t, "ROS_IDLE_ZOMBIE_CPU_MILLICORES", "ROS_IDLE_ZOMBIE_PEAK_MILLICORES")

	// CPU P95 0 mC / peak 5 mC with non-zero memory: not AllZeroUsage, so the
	// threshold comparison decides, and the compiled defaults classify zombie.
	rows := observationRows(14, 0, 5, 0, 0)
	require.Equal(t, IdleStateZombie,
		ClassifyIdleState(rows, 1000, 8192, "Deployment", "app", DefaultIdleConfig()).State,
		"sanity: the default thresholds classify these rows as zombie")

	settings := defaultIdleDetectionSettings()
	applyIdleStoredOverlay(&settings, &idleDetectionStored{
		ZombieCPUMillicores:  idleInt64Ptr(0),
		ZombiePeakMillicores: idleInt64Ptr(0),
	})

	got := ClassifyIdleState(rows, 1000, 8192, "Deployment", "app", idleConfigFromSettings(settings))
	assert.NotEqual(t, IdleStateZombie, got.State,
		"a stored zombie threshold of 0 must disable zombie classification instead of restoring the defaults")
}

// TestIdleZombieThresholdEnvZeroLocksAndDisables covers the env-lock tier: when
// ROS_IDLE_ZOMBIE_CPU_MILLICORES is explicitly 0 the field is locked, GET must
// report 0, and the classifier must honour it. A nil pool keeps this container-free.
func TestIdleZombieThresholdEnvZeroLocksAndDisables(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_IDLE_ZOMBIE_CPU_MILLICORES", "0")

	settings, err := resolveIdleDetectionSettings(context.Background(), nil, "org-idle-env-zero")
	require.NoError(t, err)
	require.Equal(t, int64(0), settings.Thresholds.ZombieCPUMillicores, "GET must report the locked env value")
	assert.Equal(t, int64(0), idleConfigFromSettings(settings).ZombieCPUP95MC,
		"classifier must honour an explicit env 0 instead of the compiled default")
}

func idleInt64Ptr(v int64) *int64 { return &v }

// TestLockedIdleFieldsInUpdate_NestedShapes pins the two accepted request
// shapes to the same lock check (#1103). Before the fix the check skipped
// thresholds and exclusions outright, so a nested update could overwrite a
// pinned field, persist it, and still echo the environment value.
func TestLockedIdleFieldsInUpdate_NestedShapes(t *testing.T) {
	t.Setenv("ROS_IDLE_ZOMBIE_CPU_MILLICORES", "1")
	t.Setenv("ROS_IDLE_DETECTION_ENABLED", "true")
	t.Setenv("ROS_IDLE_EXCLUDE_NAMESPACES", "kube-system")
	t.Setenv("ROS_IDLE_EXCLUDE_WORKLOAD_TYPES", "daemonset")

	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "nested threshold",
			body: `{"thresholds":{"zombie_cpu_millicores":0}}`,
			want: []string{"zombie_cpu_millicores"},
		},
		{
			name: "nested enabled under thresholds",
			body: `{"thresholds":{"enabled":false}}`,
			want: []string{"enabled"},
		},
		{
			name: "nested exclusion namespaces map to the stored name",
			body: `{"exclusions":{"namespaces":["kube-public"]}}`,
			want: []string{"exclude_namespaces"},
		},
		{
			name: "nested exclusion workload types map to the stored name",
			body: `{"exclusions":{"workload_types":["job"]}}`,
			want: []string{"exclude_workload_types"},
		},
		{
			name: "flat and nested naming the same field yield one entry",
			body: `{"zombie_cpu_millicores":0,"thresholds":{"zombie_cpu_millicores":0}}`,
			want: []string{"zombie_cpu_millicores"},
		},
		{
			name: "nested unlocked key",
			body: `{"thresholds":{"burst_ratio":5}}`,
			want: nil,
		},
		{
			name: "flat unlocked key",
			body: `{"cpu_utilization_percent":5}`,
			want: nil,
		},
		{
			name: "exclusions without pinned members",
			body: `{"exclusions":{}}`,
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var update map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(tc.body), &update))
			assert.Equal(t, tc.want, lockedIdleFieldsInUpdate(update))
		})
	}
}
