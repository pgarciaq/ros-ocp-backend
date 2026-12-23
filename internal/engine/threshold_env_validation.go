package engine

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// thresholdEnvRange is one environment-pinned percentage knob together with the
// bounds the tenant API enforces for the same field.
type thresholdEnvRange struct {
	env   string
	field string
	min   int
	max   int
}

// quotaEnvRanges mirrors validateQuotaSettingsFields /
// validateClusterQuotaSettingsFields. Both settings documents accept the same
// range for each field; keeping the list here means an env-pinned value can
// never be wider than the API's rule for the field it pins.
func quotaEnvRanges() []thresholdEnvRange {
	return []thresholdEnvRange{
		{"ROS_QUOTA_HEADROOM_PERCENT", "headroom_percent", 0, 100},
		{"ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT", "high_risk_threshold_percent", 1, 100},
		{"ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT", "medium_risk_threshold_percent", 1, 99},
		{"ROS_CLUSTER_QUOTA_HEADROOM_PERCENT", "headroom_percent", 0, 100},
		{"ROS_CLUSTER_QUOTA_HIGH_RISK_THRESHOLD_PERCENT", "high_risk_threshold_percent", 1, 100},
		{"ROS_CLUSTER_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT", "medium_risk_threshold_percent", 1, 99},
	}
}

// ValidateThresholdEnvConfig refuses a quota or cluster-quota value, or an OOM
// multiplier, pinned by the environment that the resolver would ignore or
// misapply (#1068, #1173).
//
// Both quota resolvers treat a non-positive high/medium value as "unset" and
// fall back to the platform default, while locked_fields still reports the
// field as pinned: the tenant is refused a value that is not actually in force,
// and the operator's typo never surfaces. A locked value must either be applied
// or stop startup — there is no third state.
func ValidateThresholdEnvConfig() error {
	seen := make(map[string]bool)
	for _, r := range quotaEnvRanges() {
		raw, ok := os.LookupEnv(r.env)
		if !ok || seen[r.env] || !config.EnvPinned(r.env) {
			continue
		}
		seen[r.env] = true
		value := strings.TrimSpace(raw)
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf(
				"invalid threshold configuration: %s=%q is not an integer (field %s, accepted range %d..%d)",
				r.env, raw, r.field, r.min, r.max)
		}
		if n < r.min || n > r.max {
			return fmt.Errorf(
				"invalid threshold configuration: %s=%d is outside the accepted range %d..%d for %s; the value would be silently replaced by the platform default while locked_fields still reports it as pinned",
				r.env, n, r.min, r.max, r.field)
		}
	}

	return config.ValidateOOMBumpEnv()
}
