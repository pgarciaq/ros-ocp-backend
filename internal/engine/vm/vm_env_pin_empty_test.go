package vm

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// #1173 (V21-LEG5-SVC-B-06): the env overlay runs after the stored overlay in
// resolveVMRecConfigUncached, and it keyed on presence. A `ROS_VM_IDLE_CPU_MC=`
// (empty) therefore replaced the org's saved threshold with the platform
// default on every resolve, while reporting the field as admin-locked.
func TestApplyVMEnvLocks_EmptyEnvIsUnset(t *testing.T) {
	t.Setenv("ROS_VM_IDLE_CPU_MC", "")
	t.Setenv("ROS_VM_CPU_MARGIN_MIN", "")
	config.ResetForTest()

	base := VMRecConfig{IdleCPUMC: 99, CPUMarginMin: 0.42}
	got := applyVMEnvLocks(base, config.GetConfig())

	assert.Equal(t, int64(99), got.IdleCPUMC,
		"an empty value pins nothing and must not overwrite the stored setting")
	assert.InDelta(t, 0.42, got.CPUMarginMin, 1e-9)
}

func TestApplyVMEnvLocks_ZeroIsPinned(t *testing.T) {
	t.Setenv("ROS_VM_IDLE_CPU_MC", "0")
	config.ResetForTest()

	got := applyVMEnvLocks(VMRecConfig{IdleCPUMC: 99}, config.GetConfig())
	assert.Equal(t, int64(0), got.IdleCPUMC,
		"0 is a real threshold and must still pin the field")
}

// The write side: the same predicate decides whether the Settings API refuses a
// field. An empty value must not turn an accepted PUT into a 403.
func TestLockedVMFieldsInUpdate_EmptyEnvDoesNotLock(t *testing.T) {
	t.Setenv("ROS_VM_IDLE_CPU_MC", "")
	t.Setenv("ROS_VM_CPU_MARGIN_MIN", "0")

	locked := lockedVMFieldsInUpdate(json.RawMessage(
		`{"thresholds": {"idle_cpu_mc": 99, "cpu_margin_min": 0.2}}`))
	assert.NotContains(t, locked, "thresholds.idle_cpu_mc")
	assert.Contains(t, locked, "thresholds.cpu_margin_min",
		"a real value, including 0, still locks the field")
}
