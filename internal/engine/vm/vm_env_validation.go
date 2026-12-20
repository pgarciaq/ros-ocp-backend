package vm

import (
	"fmt"
	"os"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/vmsettings"
)

// ValidateVMEnvConfig validates effective VM settings after admin env pins are
// applied to the compiled defaults. Raw pins have already been checked before
// Viper by internal/config; this second phase catches constraints that only
// make sense across fields (margin order, I/O threshold order, GPU threshold
// order and time-slice min/max).
//
// The cross-field check uses raw env values in tenant-API units, not the int32
// API projection: two distinct GPU fractions can truncate to the same basis
// point value while still violating the ordering contract.
func ValidateVMEnvConfig() error {
	if err := vmsettings.ValidateEnvValues(os.LookupEnv); err != nil {
		return err
	}
	cfg := config.GetConfig()
	if cfg == nil {
		return nil
	}

	effective := applyVMEnvLocks(DefaultVMRecConfig(), cfg)
	resp := vmSettingsResponseForEnvValidation(effective, cfg.VMRecHistoryRetentionDays)
	values := vmSettingsNumericValues(resp)

	rawValues, err := vmsettings.DecodeEnvValues(os.LookupEnv)
	if err != nil {
		return err
	}
	for field, value := range rawValues {
		values[field] = value
	}

	for _, violation := range vmsettings.ValidateCrossField(values) {
		return vmEnvCrossFieldError(violation)
	}
	if err := ValidateVMSettingsResponse(resp); err != nil {
		return fmt.Errorf("invalid VM configuration: %w", err)
	}
	return nil
}

// vmSettingsResponseForEnvValidation builds the settings document without
// consulting plugin state or the process-wide config cache. Startup validation
// must be deterministic for every org-independent pin.
func vmSettingsResponseForEnvValidation(cfg VMRecConfig, historyRetentionDays int) VMSettingsResponse {
	return VMSettingsResponse{
		HistoryRetentionDays: historyRetentionDays,
		Thresholds:           vmRecConfigToThresholdAPI(cfg),
		MemoryFloors:         vmRecConfigToMemoryFloorsAPI(cfg),
		Stability:            vmRecConfigToStabilityAPI(cfg),
		Disk:                 vmRecConfigToDiskAPI(cfg),
		IO:                   vmRecConfigToIOAPI(cfg),
		Network:              vmRecConfigToNetworkAPI(cfg),
		GPU:                  vmRecConfigToGPUAPI(cfg),
		Placement:            vmRecConfigToPlacementAPI(cfg),
		PowerSchedule:        vmRecConfigToPowerScheduleAPI(cfg),
		NetworkQoS:           vmRecConfigToNetworkQoSAPI(cfg),
		StorageTiering:       vmRecConfigToStorageTieringAPI(cfg),
	}
}

func vmEnvCrossFieldError(violation vmsettings.Violation) error {
	left, leftOK := vmsettings.LookupField(violation.Field)
	right, rightOK := vmsettings.LookupField(violation.OtherField)
	if leftOK && rightOK {
		return fmt.Errorf(
			"invalid VM configuration: %s (%s) %s; check %s and %s together",
			left.Env, violation.Field, violation.Message, left.Env, right.Env)
	}
	return fmt.Errorf("invalid VM configuration: %s %s", violation.Field, violation.Message)
}
