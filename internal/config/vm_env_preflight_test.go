package config

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVMEnvPreflightHelperProcess is not a test on its own. The parent test
// re-executes this binary with a malformed VM pin; GetConfig must exit with the
// VM-specific error before Viper gets a chance to emit its generic unmarshal
// failure.
func TestVMEnvPreflightHelperProcess(t *testing.T) {
	if os.Getenv("ROS_VM_PREFLIGHT_HELPER") != "1" {
		return
	}
	GetConfig()
}

func TestVMEnvPreflight_FailsBeforeViperDecode(t *testing.T) {
	baseEnv := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "ROS_VM_") {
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
			name:       "malformed integer",
			env:        "ROS_VM_MIN_VCPU_CHANGE",
			value:      "1.5",
			wantDetail: "accepted range 1..64",
		},
		{
			name:       "out of range history",
			env:        "ROS_VM_REC_HISTORY_RETENTION_DAYS",
			value:      "0",
			wantDetail: "accepted range 1..3650",
		},
		{
			name:       "malformed boolean",
			env:        "ROS_VM_ENABLE_NETWORK_SERIES",
			value:      "yes",
			wantDetail: "true/false",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestVMEnvPreflightHelperProcess$") //nolint:gosec // G204: re-runs this test binary with fixed args
			cmd.Env = append([]string{}, baseEnv...)
			cmd.Env = append(cmd.Env,
				"ROS_VM_PREFLIGHT_HELPER=1",
				tt.env+"="+tt.value,
			)

			out, err := cmd.CombinedOutput()
			require.Error(t, err, "invalid VM pin must stop startup: %s", out)
			assert.Contains(t, string(out), tt.env)
			assert.Contains(t, string(out), tt.wantDetail)
			assert.NotContains(t, string(out), "cannot unmarshal configuration",
				"VM preflight must run before Viper coercion")
		})
	}
}
