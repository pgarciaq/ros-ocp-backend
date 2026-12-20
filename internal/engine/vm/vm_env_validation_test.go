package vm

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/vmsettings"
)

func clearVMEnvPins(t *testing.T) {
	t.Helper()
	for env := range vmEnvLockMap() {
		t.Setenv(env, "")
	}
	t.Setenv("ROS_VM_REC_HISTORY_RETENTION_DAYS", "")
}

// The env contract and the lock map are two views of the same 61 knobs. Drift
// here means either an unprotected pin or a validator for a variable the
// runtime never reads.
func TestVMEnvContract_CoversEveryLockAndHistoryRetention(t *testing.T) {
	specs := vmsettings.All()
	want := make(map[string]string, len(vmEnvLockMap())+1)
	for env, field := range vmEnvLockMap() {
		want[env] = field
	}
	want["ROS_VM_REC_HISTORY_RETENTION_DAYS"] = "history_retention_days"

	require.Len(t, specs, len(want))
	for _, spec := range specs {
		field, ok := want[spec.Env]
		if !ok {
			t.Errorf("spec for %s is not a VM env pin", spec.Env)
			continue
		}
		assert.Equal(t, field, spec.Field, "%s must map to its tenant settings field", spec.Env)
		delete(want, spec.Env)
	}
	for env := range want {
		t.Errorf("%s has no validation spec", env)
	}
}

func TestValidateVMEnvConfig_RejectsCrossFieldViolation(t *testing.T) {
	clearVMEnvPins(t)
	t.Setenv("ROS_VM_CPU_MARGIN_MIN", "2.0")
	t.Setenv("ROS_VM_CPU_MARGIN_MAX", "1.0")
	config.ResetForTest()

	err := ValidateVMEnvConfig()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "thresholds.cpu_margin_min")
}

// The env knobs are fractions, while the API stores basis points. Converting
// before checking order can hide two distinct raw values as the same int32.
// Cross-field validation must see the unrounded env values.
func TestValidateVMEnvConfig_RejectsSubBasisPointGPUOrderCollapse(t *testing.T) {
	clearVMEnvPins(t)
	t.Setenv("ROS_VM_GPU_IDLE_THRESHOLD", "0.0500001")
	t.Setenv("ROS_VM_GPU_UNDERUTIL_THRESHOLD", "0.05000005")
	config.ResetForTest()

	err := ValidateVMEnvConfig()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gpu.idle_threshold_bp")
	assert.Contains(t, err.Error(), "underutil_threshold_bp")
}

func TestValidateVMEnvConfig_RejectsEveryCrossFieldViolation(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		wantField string
	}{
		{
			name:      "CPU minimum above default maximum",
			env:       map[string]string{"ROS_VM_CPU_MARGIN_MIN": "0.60"},
			wantField: "thresholds.cpu_margin_min",
		},
		{
			name:      "random I/O threshold above default sequential threshold",
			env:       map[string]string{"ROS_VM_IO_RANDOM_THRESHOLD_BYTES": "70000"},
			wantField: "io.random_threshold_bytes",
		},
		{
			name:      "GPU idle above default underutilized threshold",
			env:       map[string]string{"ROS_VM_GPU_IDLE_THRESHOLD": "0.31"},
			wantField: "gpu.idle_threshold_bp",
		},
		{
			name:      "GPU underutilized above default compute saturation",
			env:       map[string]string{"ROS_VM_GPU_UNDERUTIL_THRESHOLD": "0.90"},
			wantField: "gpu.underutil_threshold_bp",
		},
		{
			name: "time-slice minimum above maximum",
			env: map[string]string{
				"ROS_VM_GPU_TIMESLICE_MIN_REPLICAS": "16",
				"ROS_VM_GPU_TIMESLICE_MAX_REPLICAS": "2",
			},
			wantField: "gpu.gpu_timeslice_min_replicas",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearVMEnvPins(t)
			for env, value := range tt.env {
				t.Setenv(env, value)
			}
			config.ResetForTest()

			err := ValidateVMEnvConfig()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantField)
		})
	}
}

func TestValidateVMEnvConfig_RejectsInvalidHistoryRetention(t *testing.T) {
	clearVMEnvPins(t)
	t.Setenv("ROS_VM_REC_HISTORY_RETENTION_DAYS", "0")
	config.ResetForTest()

	err := ValidateVMEnvConfig()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ROS_VM_REC_HISTORY_RETENTION_DAYS")
	assert.Contains(t, err.Error(), "accepted range 1..3650")
}

// Mutation check for #1235: every zero-valid pin must overwrite a distinct
// tenant/default value with zero. Removing any single assignment in
// applyVMEnvLocks leaves that field non-zero here and fails.
func TestApplyVMEnvLocks_EveryLegitimateZeroPins(t *testing.T) {
	clearVMEnvPins(t)
	zeroValid := []string{
		"ROS_VM_CPU_MARGIN_MIN",
		"ROS_VM_CPU_MARGIN_MAX",
		"ROS_VM_MEM_MARGIN_MIN",
		"ROS_VM_IDLE_CPU_MC",
		"ROS_VM_IDLE_MEMORY_MIB",
		"ROS_VM_IDLE_CPU_MC_WINDOWS",
		"ROS_VM_IDLE_MEMORY_MIB_WINDOWS",
		"ROS_VM_WINDOWS_KERNEL_RESERVE_GIB",
		"ROS_VM_DISK_HEADROOM_PCT",
		"ROS_VM_NETWORK_DROP_RATIO_BP",
		"ROS_VM_GPU_IDLE_THRESHOLD",
		"ROS_VM_GPU_UNDERUTIL_THRESHOLD",
		"ROS_VM_GPU_FB_SATURATION_MIB",
		"ROS_VM_GPU_COMPUTE_SATURATION_THRESHOLD",
		"ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD",
	}
	for _, env := range zeroValid {
		t.Setenv(env, "0")
	}
	config.ResetForTest()
	require.NoError(t, ValidateVMEnvConfig(), "zero must remain a valid tenant-equivalent pin")

	base := DefaultVMRecConfig()
	base.CPUMarginMin = 0.11
	base.CPUMarginMax = 0.51
	base.MemMarginMin = 0.21
	base.IdleCPUMC = 51
	base.IdleMemoryMiB = 513
	base.IdleCPUMCWindows = 201
	base.IdleMemoryMiBWindows = 3073
	base.WindowsKernelReserveGiB = 1.6
	base.DiskHeadroomPct = 0.26
	base.NetworkDropRatioBP = 11
	base.GPUIdleThreshold = 0.06
	base.GPUUnderutilThreshold = 0.31
	base.GPUFBSaturationMiB = 1
	base.GPUComputeSaturationThreshold = 0.86
	base.NetworkQoSSRIOVDropThreshold = 0.02

	want := base
	want.CPUMarginMin = 0
	want.CPUMarginMax = 0
	want.MemMarginMin = 0
	want.IdleCPUMC = 0
	want.IdleMemoryMiB = 0
	want.IdleCPUMCWindows = 0
	want.IdleMemoryMiBWindows = 0
	want.WindowsKernelReserveGiB = 0
	want.DiskHeadroomPct = 0
	want.NetworkDropRatioBP = 0
	want.GPUIdleThreshold = 0
	want.GPUUnderutilThreshold = 0
	want.GPUFBSaturationMiB = 0
	want.GPUComputeSaturationThreshold = 0
	want.NetworkQoSSRIOVDropThreshold = 0

	assert.Equal(t, want, applyVMEnvLocks(base, config.GetConfig()))
}

func TestValidateVMEnvConfig_RejectsFractionalFBSaturation(t *testing.T) {
	clearVMEnvPins(t)
	t.Setenv("ROS_VM_GPU_FB_SATURATION_MIB", "0.5")
	config.ResetForTest()

	err := ValidateVMEnvConfig()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ROS_VM_GPU_FB_SATURATION_MIB")
	assert.Contains(t, err.Error(), "not an integer")
	assert.Contains(t, err.Error(), "0..1048576")
}

// Every numeric lock-map assignment must change its canonical API field from a
// zero base. This covers the non-zero pins that the zero-specific mutation test
// above cannot see; deleting any one assignment leaves its field at zero.
func TestApplyVMEnvLocks_EveryNumericPinChangesEffectiveField(t *testing.T) {
	clearVMEnvPins(t)
	for _, spec := range vmsettings.All() {
		if spec.Kind == vmsettings.Bool || spec.Env == "ROS_VM_REC_HISTORY_RETENTION_DAYS" {
			continue
		}
		scale := spec.EnvToAPI
		if scale == 0 {
			scale = 1
		}
		raw := spec.Min / scale
		if raw == 0 {
			raw = spec.Max / scale
		}
		t.Setenv(spec.Env, strconv.FormatFloat(raw, 'f', -1, 64))
	}
	config.ResetForTest()

	got := applyVMEnvLocks(VMRecConfig{}, config.GetConfig())
	values := vmSettingsNumericValues(VMSettingsResponseFromConfig(got))
	for _, spec := range vmsettings.All() {
		if spec.Kind == vmsettings.Bool || spec.Env == "ROS_VM_REC_HISTORY_RETENTION_DAYS" {
			continue
		}
		if values[spec.Field] == 0 {
			t.Errorf("%s did not change effective field %s from the zero base", spec.Env, spec.Field)
		}
	}
}

// The eight boolean lock-map entries need the same all-assignment coverage.
func TestApplyVMEnvLocks_EveryBooleanPinChangesEffectiveField(t *testing.T) {
	clearVMEnvPins(t)
	for _, spec := range vmsettings.All() {
		if spec.Kind == vmsettings.Bool {
			t.Setenv(spec.Env, "true")
		}
	}
	config.ResetForTest()

	resp := VMSettingsResponseFromConfig(applyVMEnvLocks(VMRecConfig{}, config.GetConfig()))
	checks := map[string]bool{
		"ROS_VM_ENABLE_INSTANCE_TYPE_MATCHING": resp.InstanceTypeMatching,
		"ROS_VM_CPU_ADAPTIVE_MARGIN_ENABLED":   resp.CPUAdaptiveMarginEnabled,
		"ROS_VM_ENABLE_NETWORK_SERIES":         resp.Network.EnableNetworkSeries,
		"ROS_VM_ENABLE_PLACEMENT_CHECKS":       resp.Placement.EnablePlacementChecks,
		"ROS_VM_ENABLE_SHARED_PVC_CORRELATION": resp.Placement.EnableSharedPVCCorrelation,
		"ROS_VM_ENABLE_POWER_SCHEDULE":         resp.PowerSchedule.Enabled,
		"ROS_VM_NETWORK_QOS_ENABLED":           resp.NetworkQoS.Enabled,
		"ROS_VM_STORAGE_TIERING_ENABLED":       resp.StorageTiering.Enabled,
	}
	for env, got := range checks {
		if !got {
			t.Errorf("%s did not change its effective boolean field", env)
		}
	}
}
