package config

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1234: the OOM multiplier bounds live in config so CLI and server startup
// share one validator. These cases preserve the #1173 contract verbatim.
func TestValidateOOMBumpEnv(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		t.Setenv("ROS_OOM_BASE_BUMP", "")
		t.Setenv("ROS_OOM_MAX_BUMP", "")
	}

	cases := []struct {
		name       string
		env        map[string]string
		wantErr    string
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
			wantErr: "ROS_OOM_BASE_BUMP=0",
		},
		{
			name:    "negative base is silently defaulted",
			env:     map[string]string{"ROS_OOM_BASE_BUMP": "-0.2"},
			wantErr: "ROS_OOM_BASE_BUMP=-0.2",
		},
		{
			name:    "base above one doubles on a single OOM",
			env:     map[string]string{"ROS_OOM_BASE_BUMP": "1.5"},
			wantErr: "ROS_OOM_BASE_BUMP=1.5",
		},
		{
			name:    "max below one is clamped by the engine",
			env:     map[string]string{"ROS_OOM_MAX_BUMP": "0.5"},
			wantErr: "ROS_OOM_MAX_BUMP=0.5",
		},
		{
			name:    "decimal-drop typo in max",
			env:     map[string]string{"ROS_OOM_MAX_BUMP": "16"},
			wantErr: "ROS_OOM_MAX_BUMP=16",
		},
		{
			name:    "max above the judgment bound",
			env:     map[string]string{"ROS_OOM_MAX_BUMP": "5.1"},
			wantErr: "ROS_OOM_MAX_BUMP=5.1",
		},
		{
			name:       "non-numeric base",
			env:        map[string]string{"ROS_OOM_BASE_BUMP": "fifteen"},
			wantErr:    "ROS_OOM_BASE_BUMP=\"fifteen\"",
			wantDetail: "not a finite number",
		},
		{
			name:       "NaN max",
			env:        map[string]string{"ROS_OOM_MAX_BUMP": "NaN"},
			wantErr:    "ROS_OOM_MAX_BUMP=\"NaN\"",
			wantDetail: "not a finite number",
		},
		{
			name:       "infinite max",
			env:        map[string]string{"ROS_OOM_MAX_BUMP": "Inf"},
			wantErr:    "ROS_OOM_MAX_BUMP=\"Inf\"",
			wantDetail: "not a finite number",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clear(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			err := ValidateOOMBumpEnv()
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Contains(t, err.Error(), "invalid OOM bump configuration:")
			if tc.wantDetail != "" {
				assert.Contains(t, err.Error(), tc.wantDetail)
			}
		})
	}
}

func TestValidateOOMBumpEnv_EmptyIsUnset(t *testing.T) {
	t.Setenv("ROS_OOM_BASE_BUMP", "")
	t.Setenv("ROS_OOM_MAX_BUMP", "")
	require.NoError(t, ValidateOOMBumpEnv())
}

func TestValidateOOMBumpEnv_WhitespaceIsRejected(t *testing.T) {
	t.Setenv("ROS_OOM_MAX_BUMP", "  ")
	err := ValidateOOMBumpEnv()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ROS_OOM_MAX_BUMP")
	assert.Contains(t, err.Error(), "not a finite number")
}

// TestOOMEnvPreflightHelperProcess is not a test on its own. The parent
// re-executes this binary with a malformed OOM pin; GetConfig must exit with
// the OOM-specific error before Viper gets a chance to emit its generic
// unmarshal failure.
func TestOOMEnvPreflightHelperProcess(t *testing.T) {
	if os.Getenv("ROS_OOM_PREFLIGHT_HELPER") != "1" {
		return
	}
	GetConfig()
}

func TestOOMEnvPreflight_FailsBeforeViperDecode(t *testing.T) {
	baseEnv := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "ROS_OOM_") || strings.HasPrefix(entry, "ROS_VM_") {
			continue
		}
		baseEnv = append(baseEnv, entry)
	}

	tests := []struct {
		name       string
		env        string
		value      string
		wantDetail string
	}{
		{
			name:       "malformed float",
			env:        "ROS_OOM_BASE_BUMP",
			value:      "not-a-number",
			wantDetail: "accepted range (0, 1]",
		},
		{
			name:       "out of range max",
			env:        "ROS_OOM_MAX_BUMP",
			value:      "16",
			wantDetail: "accepted range [1, 5]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestOOMEnvPreflightHelperProcess$") //nolint:gosec // G204: re-runs this test binary with fixed args
			cmd.Env = append([]string{}, baseEnv...)
			cmd.Env = append(cmd.Env,
				"ROS_OOM_PREFLIGHT_HELPER=1",
				tt.env+"="+tt.value,
			)

			out, err := cmd.CombinedOutput()
			require.Error(t, err, "invalid OOM pin must stop startup: %s", out)
			assert.Contains(t, string(out), tt.env)
			assert.Contains(t, string(out), tt.wantDetail)
			assert.NotContains(t, string(out), "cannot unmarshal configuration",
				"OOM preflight must run before Viper coercion")
		})
	}
}
