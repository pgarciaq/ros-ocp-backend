package engine

import (
	"fmt"
	"math"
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

// oomEnvRange is one OOM multiplier the recommendation path applies verbatim.
// The lower bound rejects a value the resolver would silently replace; the
// upper bound rejects one it would silently apply.
type oomEnvRange struct {
	env          string
	field        string
	min          float64
	minInclusive bool
	max          float64
}

// oomEnvRanges bounds the two multipliers OOMBumpParams forwards unchecked
// (#1173, V21-LEG1-S08-03).
//
// These bounds are a judgment call, not a derived contract:
//
//   - base in (0, 1.0]: MemoryConfigFromSizing treats a non-positive base as
//     unset and substitutes 0.15, so 0 or a negative number is silently
//     discarded while the environment still looks configured. The ceiling of
//     1.0 says one OOM cannot more than double a request — at that point the
//     cap, not the logarithm, is doing the work.
//   - max in [1.0, 5.0]: both recommendation paths clamp a ceiling below 1.0 up
//     to 1.0, so a smaller value is silently replaced by a larger one. 5.0 sits
//     above anything reachable inside the product's 90-day lookback (at the
//     default base, one OOM per second tops out near 4.43x), so the upper bound
//     does not constrain normal operation — it rejects the decimal-drop typo
//     class (1.6 as 16, 1.0 as 10).
func oomEnvRanges() []oomEnvRange {
	return []oomEnvRange{
		{env: "ROS_OOM_BASE_BUMP", field: "base bump factor", min: 0, max: 1.0},
		{env: "ROS_OOM_MAX_BUMP", field: "max bump multiplier", min: 1.0, minInclusive: true, max: 5.0},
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

	for _, r := range oomEnvRanges() {
		raw, ok := os.LookupEnv(r.env)
		if !ok || seen[r.env] || !config.EnvPinned(r.env) {
			continue
		}
		seen[r.env] = true
		value := strings.TrimSpace(raw)
		f, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf(
				"invalid OOM bump configuration: %s=%q is not a finite number (field %s, accepted range %s)",
				r.env, raw, r.field, oomRangeText(r))
		}
		belowMin := f < r.min || (!r.minInclusive && f == r.min)
		if !belowMin && f <= r.max {
			continue
		}
		if belowMin {
			return fmt.Errorf(
				"invalid OOM bump configuration: %s=%g is below the accepted range %s for %s; a value that low is silently replaced rather than applied, so the configured multiplier would never take effect",
				r.env, f, oomRangeText(r), r.field)
		}
		return fmt.Errorf(
			"invalid OOM bump configuration: %s=%g is above the accepted range %s for %s; the multiplier is applied verbatim to every memory recommendation with OOM evidence, so the ceiling would raise requests far beyond the intended bump",
			r.env, f, oomRangeText(r), r.field)
	}

	return nil
}

func oomRangeText(r oomEnvRange) string {
	lo := fmt.Sprintf("%g", r.min)
	if !r.minInclusive {
		lo = "(" + lo
	} else {
		lo = "[" + lo
	}
	return fmt.Sprintf("%s, %g]", lo, r.max)
}
