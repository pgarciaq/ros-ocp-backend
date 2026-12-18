package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1173 (V21-LEG5-SVC-B-06): `ROS_QUOTA_HEADROOM_PERCENT=` (empty) passes
// startup, resolves to the platform default through Viper, and used to be
// reported in locked_fields and refused on PUT. The tenant was locked out of a
// field nobody pinned. Presence is not a pin — a value is.
func TestLockedFieldsFromEnvMap_EmptyIsUnsetAndZeroIsPinned(t *testing.T) {
	t.Setenv("ROS_QUOTA_HEADROOM_PERCENT", "")
	t.Setenv("ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT", "")
	t.Setenv("ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT", "0")

	locked := LockedFieldsFromEnvMap(quotaEnvLockMap())
	assert.NotContains(t, locked, "headroom_percent", "an empty value pins nothing")
	assert.NotContains(t, locked, "high_risk_threshold_percent", "an empty value pins nothing")
	assert.Contains(t, locked, "medium_risk_threshold_percent",
		"0 is a real value and must stay pinned")
}

func TestIsFieldLockedInMap_EmptyIsUnsetAndZeroIsPinned(t *testing.T) {
	t.Setenv("ROS_QUOTA_HEADROOM_PERCENT", "")
	t.Setenv("ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT", "0")

	assert.False(t, isFieldLockedInMap(quotaEnvLockMap(), "headroom_percent"),
		"PUT must accept a field the environment does not pin")
	assert.True(t, isFieldLockedInMap(quotaEnvLockMap(), "medium_risk_threshold_percent"),
		"a real value, including 0, still pins the field")
}

func TestLockedQuotaFieldsInUpdate_EmptyEnvDoesNotLock(t *testing.T) {
	t.Setenv("ROS_QUOTA_HEADROOM_PERCENT", "")

	locked := lockedQuotaFieldsInUpdate(json.RawMessage(`{"headroom_percent": 30}`))
	assert.Empty(t, locked)
}

func TestLockedClusterQuotaFieldsInUpdate_EmptyEnvDoesNotLock(t *testing.T) {
	t.Setenv("ROS_CLUSTER_QUOTA_HEADROOM_PERCENT", "")

	locked := lockedClusterQuotaFieldsInUpdate(json.RawMessage(`{"headroom_percent": 30}`))
	assert.Empty(t, locked)
}

// The other half of the same mechanism: the env overlay runs after the stored
// overlay, so an empty value used to overwrite the tenant's saved setting with
// the platform default on every resolve. That is the "silently does nothing"
// failure the lock fix would otherwise create on the write side.
func TestResolveQuotaSettings_EmptyEnvKeepsStoredValue(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_QUOTA_HEADROOM_PERCENT", "")
	t.Setenv("ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT", "")
	t.Setenv("ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT", "")
	_ = config.GetConfig()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-quota-settings-empty-env"

	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_thresholds (org_id, recommendation_type, thresholds)
		VALUES ($1, 'quota', '{"headroom_percent": 22}'::jsonb)
		ON CONFLICT (org_id, recommendation_type)
		DO UPDATE SET thresholds = EXCLUDED.thresholds`, orgID)
	require.NoError(t, err)

	settings, err := ResolveQuotaSettings(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Equal(t, 22, settings.HeadroomPercent,
		"an empty environment value must not overwrite the tenant's stored setting")
}

func TestResolveClusterQuotaSettings_EmptyEnvKeepsStoredValue(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_CLUSTER_QUOTA_HEADROOM_PERCENT", "")
	_ = config.GetConfig()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-cluster-quota-settings-empty-env"

	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_thresholds (org_id, recommendation_type, thresholds)
		VALUES ($1, 'cluster-quota', '{"headroom_percent": 21}'::jsonb)
		ON CONFLICT (org_id, recommendation_type)
		DO UPDATE SET thresholds = EXCLUDED.thresholds`, orgID)
	require.NoError(t, err)

	settings, err := ResolveClusterQuotaSettings(ctx, pool, orgID)
	require.NoError(t, err)
	assert.Equal(t, 21, settings.HeadroomPercent,
		"an empty environment value must not overwrite the tenant's stored setting")
}

func TestResolveIdleDetectionSettings_EmptyEnvKeepsStoredValue(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_IDLE_DETECTION_ENABLED", "")
	t.Setenv("ROS_IDLE_CPU_UTILIZATION_PCT", "")
	_ = config.GetConfig()

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-idle-settings-empty-env"

	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_thresholds (org_id, recommendation_type, thresholds)
		VALUES ($1, 'idle_detection', '{"enabled": false, "cpu_utilization_percent": 35}'::jsonb)
		ON CONFLICT (org_id, recommendation_type)
		DO UPDATE SET thresholds = EXCLUDED.thresholds`, orgID)
	require.NoError(t, err)

	settings, err := resolveIdleDetectionSettingsUncached(ctx, pool, orgID)
	require.NoError(t, err)
	assert.False(t, settings.Enabled,
		"an empty ROS_IDLE_DETECTION_ENABLED must not re-enable a tenant that turned it off")
	assert.Equal(t, int64(35), settings.Thresholds.CPUUtilizationPercent,
		"an empty environment value must not overwrite the tenant's stored threshold")
}

func TestLockedHCPFieldsInUpdate_EmptyEnvDoesNotLock(t *testing.T) {
	t.Setenv("ROS_HCP_H_P99_THRESHOLD_S", "")
	t.Setenv("ROS_HCP_C_CPU_PCT", "0")

	locked := lockedHCPFieldsInUpdate(json.RawMessage(
		`{"h_p99_threshold_s": 0.5, "c_cpu_pct": 85}`))
	assert.NotContains(t, locked, "h_p99_threshold_s",
		"an empty value must not refuse the tenant's write")
	assert.Contains(t, locked, "c_cpu_pct",
		"a real value, including 0, still locks the field")
}

func TestLockedIdleFieldsInUpdate_EmptyEnvDoesNotLock(t *testing.T) {
	t.Setenv("ROS_IDLE_CPU_UTILIZATION_PCT", "")
	t.Setenv("ROS_IDLE_MEMORY_UTILIZATION_PCT", "0")

	locked := lockedIdleFieldsInUpdate(map[string]json.RawMessage{
		"thresholds": json.RawMessage(
			`{"cpu_utilization_percent": 35, "memory_utilization_percent": 60}`),
	})
	assert.NotContains(t, locked, "cpu_utilization_percent",
		"an empty value must not refuse the tenant's write")
	assert.Contains(t, locked, "memory_utilization_percent",
		"a real value, including 0, still locks the field")
}
