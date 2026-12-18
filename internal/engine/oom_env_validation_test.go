package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1173 (V21-LEG1-S08-03): OOMBumpParams forwarded both multipliers verbatim
// and startup validated neither, so `ROS_OOM_MAX_BUMP=16` (a dropped decimal —
// 1.6) raised the ceiling on every container with OOM evidence to 16x the
// request. The lower end has its own leak: MemoryConfigFromSizing treats a
// non-positive base as "unset" and substitutes 0.15, and both recommendation
// paths clamp a ceiling below 1.0 to 1.0, so an out-of-range value was either
// silently replaced or silently applied.
//
// The bounds are a judgment call, not a derived contract: base must be in
// (0, 1.0] — one OOM cannot more than double the request — and max in [1.0, 5.0]
// — 1.0 is the code's own floor, and 5.0 is above anything reachable inside the
// product's 90-day lookback (1 OOM/s tops out near 4.43x at the default base),
// so the upper bound only rejects the decimal-drop typo class.
func TestValidateThresholdEnvConfig_OOMBumps(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		t.Setenv("ROS_OOM_BASE_BUMP", "")
		t.Setenv("ROS_OOM_MAX_BUMP", "")
	}

	cases := []struct {
		name    string
		env     map[string]string
		wantErr string
		// wantDetail distinguishes the two rejection reasons: a value that is
		// not a number at all, and a number outside the bounds.
		wantDetail string
	}{
		{name: "both unset", env: map[string]string{}},
		{
			name: "defaults pass",
			env:  map[string]string{"ROS_OOM_BASE_BUMP": "0.15", "ROS_OOM_MAX_BUMP": "1.60"},
		},
		{
			name: "upper edges pass",
			env:  map[string]string{"ROS_OOM_BASE_BUMP": "1.0", "ROS_OOM_MAX_BUMP": "5.0"},
		},
		{
			name: "lower edge of max passes",
			env:  map[string]string{"ROS_OOM_MAX_BUMP": "1.0"},
		},
		{
			name:    "zero base is silently defaulted",
			env:     map[string]string{"ROS_OOM_BASE_BUMP": "0"},
			wantErr: "ROS_OOM_BASE_BUMP",
		},
		{
			name:    "negative base is silently defaulted",
			env:     map[string]string{"ROS_OOM_BASE_BUMP": "-0.2"},
			wantErr: "ROS_OOM_BASE_BUMP",
		},
		{
			name:    "base above one doubles on a single OOM",
			env:     map[string]string{"ROS_OOM_BASE_BUMP": "1.5"},
			wantErr: "ROS_OOM_BASE_BUMP",
		},
		{
			name:    "max below one is clamped by the engine",
			env:     map[string]string{"ROS_OOM_MAX_BUMP": "0.5"},
			wantErr: "ROS_OOM_MAX_BUMP",
		},
		{
			name:    "decimal-drop typo in max",
			env:     map[string]string{"ROS_OOM_MAX_BUMP": "16"},
			wantErr: "ROS_OOM_MAX_BUMP",
		},
		{
			name:    "max above the judgment bound",
			env:     map[string]string{"ROS_OOM_MAX_BUMP": "5.1"},
			wantErr: "ROS_OOM_MAX_BUMP",
		},
		{
			name:       "non-numeric base",
			env:        map[string]string{"ROS_OOM_BASE_BUMP": "fifteen"},
			wantErr:    "ROS_OOM_BASE_BUMP",
			wantDetail: "not a finite number",
		},
		{
			name:       "NaN max",
			env:        map[string]string{"ROS_OOM_MAX_BUMP": "NaN"},
			wantErr:    "ROS_OOM_MAX_BUMP",
			wantDetail: "not a finite number",
		},
		{
			name:       "infinite max",
			env:        map[string]string{"ROS_OOM_MAX_BUMP": "Inf"},
			wantErr:    "ROS_OOM_MAX_BUMP",
			wantDetail: "not a finite number",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clear(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := ValidateThresholdEnvConfig()
			if tc.wantErr == "" {
				require.NoError(t, err, "a value the resolver can apply must not stop startup")
				return
			}
			require.Error(t, err, "a value the resolver cannot apply verbatim must stop startup")
			assert.Contains(t, err.Error(), tc.wantErr,
				"the error must name the variable so the operator can find it")
			if tc.wantDetail != "" {
				assert.Contains(t, err.Error(), tc.wantDetail)
			}
		})
	}
}

// An empty value is unset, not zero — one predicate decides that everywhere
// (config.EnvPinned, which mirrors Viper's own rule), so a stray
// `ROS_OOM_MAX_BUMP=` in a deployment file must not fail startup.
func TestValidateThresholdEnvConfig_OOMBumpEmptyIsUnset(t *testing.T) {
	t.Setenv("ROS_OOM_BASE_BUMP", "")
	t.Setenv("ROS_OOM_MAX_BUMP", "")
	require.NoError(t, ValidateThresholdEnvConfig())
}

// Whitespace is not empty to Viper either: `ROS_OOM_MAX_BUMP="  "` resolves as
// a value and fails the config decode, so the validator must name the variable
// rather than pass quietly. Trimming it away here would hide the failure one
// layer down.
func TestValidateThresholdEnvConfig_OOMBumpWhitespaceIsRejected(t *testing.T) {
	t.Setenv("ROS_OOM_MAX_BUMP", "  ")
	err := ValidateThresholdEnvConfig()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ROS_OOM_MAX_BUMP")
	assert.Contains(t, err.Error(), "not a finite number")
}
