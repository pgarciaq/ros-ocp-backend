// Package vmsettings is the single source of truth for the VM settings
// contract shared by the tenant API and admin environment pins.
//
// The range values intentionally live here, not in a second env-only table.
// ValidateVMSettingsResponse and the startup env preflight both consume these
// specs, so a value accepted from a tenant is accepted from the environment
// (after the documented unit conversion), and vice versa.
package vmsettings

import (
	"fmt"
	"math"
	"strconv"
)

// Kind describes the raw environment representation of a setting.
type Kind uint8

const (
	Int Kind = iota + 1
	Float
	Bool
)

// Spec is one VM setting's canonical range. Min and Max are in tenant-API
// units; EnvToAPI converts raw env units to those units (for example GPU
// fractions to basis points). Zero EnvToAPI means 1.
type Spec struct {
	Env        string
	Field      string
	Kind       Kind
	Min        float64
	Max        float64
	Bits       int // integer env width: 32 for int32 fields, 64 otherwise
	EnvToAPI   float64
	APIInteger bool
}

var specs = []Spec{
	// Thresholds. Keep this order aligned with ValidateVMSettingsResponse.
	{Env: "ROS_VM_CPU_PERCENTILE_COST", Field: "thresholds.cpu_percentile_cost", Kind: Float, Min: 0.01, Max: 1.0},
	{Env: "ROS_VM_CPU_PERCENTILE_PERF", Field: "thresholds.cpu_percentile_perf", Kind: Float, Min: 0.01, Max: 1.0},
	{Env: "ROS_VM_CPU_MARGIN_MIN", Field: "thresholds.cpu_margin_min", Kind: Float, Min: 0.0, Max: 5.0},
	{Env: "ROS_VM_CPU_MARGIN_MAX", Field: "thresholds.cpu_margin_max", Kind: Float, Min: 0.0, Max: 5.0},
	{Env: "ROS_VM_MEM_MARGIN_MIN", Field: "thresholds.mem_margin_min", Kind: Float, Min: 0.0, Max: 5.0},
	{Env: "ROS_VM_DOWNSIZE_HYSTERESIS_RATIO", Field: "thresholds.downsize_hysteresis_ratio", Kind: Float, Min: 0.01, Max: 1.0},
	{Env: "ROS_VM_MIN_VCPU_CHANGE", Field: "thresholds.min_vcpu_change", Kind: Int, Min: 1, Max: 64, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_MIN_GIB_CHANGE", Field: "thresholds.min_gib_change", Kind: Int, Min: 1, Max: 1024, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_IDLE_CPU_MC", Field: "thresholds.idle_cpu_mc", Kind: Int, Min: 0, Max: 100000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_IDLE_MEMORY_MIB", Field: "thresholds.idle_memory_mib", Kind: Int, Min: 0, Max: 1048576, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_IDLE_CPU_MC_WINDOWS", Field: "thresholds.idle_cpu_mc_windows", Kind: Int, Min: 0, Max: 100000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_IDLE_MEMORY_MIB_WINDOWS", Field: "thresholds.idle_memory_mib_windows", Kind: Int, Min: 0, Max: 1048576, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_ABANDONED_MIN_DAYS", Field: "thresholds.abandoned_min_days", Kind: Int, Min: 1, Max: 90, Bits: 32, APIInteger: true},

	// Memory floors and stability.
	{Env: "ROS_VM_LINUX_MEMORY_FLOOR_GIB", Field: "memory_floors.linux_gib", Kind: Int, Min: 1, Max: 1024, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_WINDOWS_MEMORY_FLOOR_GIB", Field: "memory_floors.windows_gib", Kind: Int, Min: 1, Max: 1024, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_WINDOWS_KERNEL_RESERVE_GIB", Field: "memory_floors.windows_kernel_reserve_gib", Kind: Float, Min: 0.0, Max: 64.0},
	{Env: "ROS_VM_DOWNSIZE_STABILITY_DAYS", Field: "stability.downsize_stability_days", Kind: Int, Min: 1, Max: 30, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_CRASH_LOOP_RESTART_THRESHOLD", Field: "stability.crash_loop_restart_threshold", Kind: Int, Min: 1, Max: 100, Bits: 32, APIInteger: true},

	// Disk and I/O.
	{Env: "ROS_VM_DISK_PROJECTION_DAYS", Field: "disk.projection_window_days", Kind: Int, Min: 1, Max: 365, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_DISK_HEADROOM_PCT", Field: "disk.headroom_pct", Kind: Float, Min: 0.0, Max: 5.0},
	{Env: "ROS_VM_DISK_ROUND_STEP_GIB", Field: "disk.round_step_gib", Kind: Int, Min: 1, Max: 1024, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_DISK_MIN_GROWTH_MIB_PER_DAY", Field: "disk.min_growth_mib_per_day", Kind: Int, Min: 1, Max: 1048576, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_HIGH_IOPS_THRESHOLD", Field: "io.high_iops_threshold", Kind: Int, Min: 1, Max: 10000000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_IO_SEQUENTIAL_THRESHOLD_BYTES", Field: "io.sequential_threshold_bytes", Kind: Int, Min: 4096, Max: 1048576, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_IO_RANDOM_THRESHOLD_BYTES", Field: "io.random_threshold_bytes", Kind: Int, Min: 512, Max: 524288, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_IO_MIN_IOPS_CLASSIFICATION", Field: "io.min_iops_for_classification", Kind: Int, Min: 1, Max: 1000000, Bits: 64, APIInteger: true},

	// GPU classification. The env names are fractions; the API stores basis
	// points. Range checks happen after this exact scale, before int32
	// truncation in vmRecConfigToGPUAPI.
	{Env: "ROS_VM_GPU_IDLE_THRESHOLD", Field: "gpu.idle_threshold_bp", Kind: Float, Min: 0, Max: 10000, EnvToAPI: 10000, APIInteger: true},
	{Env: "ROS_VM_GPU_UNDERUTIL_THRESHOLD", Field: "gpu.underutil_threshold_bp", Kind: Float, Min: 0, Max: 10000, EnvToAPI: 10000, APIInteger: true},
	{Env: "ROS_VM_GPU_FB_SATURATION_MIB", Field: "gpu.fb_saturation_mib", Kind: Float, Min: 0, Max: 1048576, APIInteger: true},
	{Env: "ROS_VM_GPU_COMPUTE_SATURATION_THRESHOLD", Field: "gpu.compute_saturation_threshold_bp", Kind: Float, Min: 0, Max: 10000, EnvToAPI: 10000, APIInteger: true},
	{Env: "ROS_VM_GPU_TIMESLICE_MIN_REPLICAS", Field: "gpu.gpu_timeslice_min_replicas", Kind: Int, Min: 1, Max: 16, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_GPU_TIMESLICE_MAX_REPLICAS", Field: "gpu.gpu_timeslice_max_replicas", Kind: Int, Min: 1, Max: 32, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_GPU_TIMESLICE_FB_SAFETY_BP", Field: "gpu.gpu_timeslice_fb_safety_threshold_bp", Kind: Int, Min: 1000, Max: 10000, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_GPU_TIMESLICE_DRAM_PENALTY_BP", Field: "gpu.gpu_timeslice_dram_penalty_threshold_bp", Kind: Int, Min: 1000, Max: 10000, Bits: 32, APIInteger: true},

	// Network classification.
	{Env: "ROS_VM_NETWORK_THROUGHPUT_THRESHOLD_BPS", Field: "network.throughput_threshold_bps", Kind: Int, Min: 1, Max: 1000000000000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_NETWORK_PPS_THRESHOLD", Field: "network.pps_threshold", Kind: Int, Min: 1, Max: 100000000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_NETWORK_DROP_RATIO_BP", Field: "network.drop_ratio_bp", Kind: Int, Min: 0, Max: 10000, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_NETWORK_SUSTAINED_DAYS", Field: "network.sustained_days", Kind: Int, Min: 1, Max: 90, Bits: 64, APIInteger: true},

	// Placement / NUMA.
	{Env: "ROS_VM_PLACEMENT_SKEW_RATIO", Field: "placement.placement_skew_ratio", Kind: Int, Min: 2, Max: 20, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_NUMA_NODE_MEMORY_GIB", Field: "placement.numa_node_memory_gib", Kind: Float, Min: 1.0, Max: 2048.0},
	{Env: "ROS_VM_NUMA_ASSUMED_SOCKETS", Field: "placement.numa_assumed_sockets", Kind: Int, Min: 1, Max: 64, Bits: 64, APIInteger: true},

	// Power schedule.
	{Env: "ROS_VM_POWER_OFF_MIN_IDLE_DAYS", Field: "power_schedule.min_idle_days", Kind: Int, Min: 1, Max: 90, Bits: 32, APIInteger: true},
	{Env: "ROS_VM_POWER_OFF_IDLE_RATIO_THRESHOLD", Field: "power_schedule.idle_ratio_threshold", Kind: Float, Min: 0.01, Max: 1.0},

	// Network QoS hints.
	{Env: "ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD", Field: "network_qos.sriov_drop_threshold", Kind: Float, Min: 0.0, Max: 1.0},
	{Env: "ROS_VM_NETWORK_QOS_SRIOV_THROUGHPUT_BPS", Field: "network_qos.sriov_throughput_bps", Kind: Int, Min: 1, Max: 1000000000000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_NETWORK_QOS_DPDK_PPS_THRESHOLD", Field: "network_qos.dpdk_pps_threshold", Kind: Int, Min: 1, Max: 100000000, Bits: 64, APIInteger: true},

	// Storage tiering hints.
	{Env: "ROS_VM_STORAGE_TIERING_MIN_DAYS", Field: "storage_tiering.min_days", Kind: Int, Min: 1, Max: 90, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_STORAGE_TIERING_COLD_MIN_DAYS", Field: "storage_tiering.cold_min_days", Kind: Int, Min: 1, Max: 90, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_STORAGE_TIERING_IOPS_MIN_DAYS", Field: "storage_tiering.iops_min_days", Kind: Int, Min: 1, Max: 90, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_STORAGE_TIERING_THROUGHPUT_MIN_DAYS", Field: "storage_tiering.throughput_min_days", Kind: Int, Min: 1, Max: 90, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_STORAGE_TIERING_HIGH_IOPS_THRESHOLD", Field: "storage_tiering.high_iops_threshold", Kind: Int, Min: 1, Max: 10000000, Bits: 64, APIInteger: true},
	{Env: "ROS_VM_STORAGE_TIERING_HIGH_THROUGHPUT_BPS", Field: "storage_tiering.high_throughput_bps", Kind: Int, Min: 1, Max: 1000000000000, Bits: 64, APIInteger: true},

	// The eight boolean lock-map entries.
	{Env: "ROS_VM_ENABLE_INSTANCE_TYPE_MATCHING", Field: "instance_type_matching", Kind: Bool},
	{Env: "ROS_VM_CPU_ADAPTIVE_MARGIN_ENABLED", Field: "cpu_adaptive_margin_enabled", Kind: Bool},
	{Env: "ROS_VM_ENABLE_NETWORK_SERIES", Field: "network.enable_network_series", Kind: Bool},
	{Env: "ROS_VM_ENABLE_PLACEMENT_CHECKS", Field: "placement.enable_placement_checks", Kind: Bool},
	{Env: "ROS_VM_ENABLE_SHARED_PVC_CORRELATION", Field: "placement.enable_shared_pvc_correlation", Kind: Bool},
	{Env: "ROS_VM_ENABLE_POWER_SCHEDULE", Field: "power_schedule.enabled", Kind: Bool},
	{Env: "ROS_VM_NETWORK_QOS_ENABLED", Field: "network_qos.enabled", Kind: Bool},
	{Env: "ROS_VM_STORAGE_TIERING_ENABLED", Field: "storage_tiering.enabled", Kind: Bool},

	// VM-specific history retention is env-only, but the API exposes it
	// read-only as history_retention_days.
	{Env: "ROS_VM_REC_HISTORY_RETENTION_DAYS", Field: "history_retention_days", Kind: Int, Min: 1, Max: 3650, Bits: 64, APIInteger: true},
}

var (
	byEnv   = make(map[string]Spec, len(specs))
	byField = make(map[string]Spec, len(specs))
)

func init() {
	for _, spec := range specs {
		byEnv[spec.Env] = spec
		if spec.Kind != Bool {
			byField[spec.Field] = spec
		}
	}
}

// Lookup returns the canonical spec for an environment pin.
func Lookup(env string) (Spec, bool) {
	spec, ok := byEnv[env]
	return spec, ok
}

// LookupField returns the canonical spec for a tenant settings field.
func LookupField(field string) (Spec, bool) {
	spec, ok := byField[field]
	return spec, ok
}

// All returns a copy of every VM env spec.
func All() []Spec {
	out := make([]Spec, len(specs))
	copy(out, specs)
	return out
}

func (s Spec) scale() float64 {
	if s.EnvToAPI == 0 {
		return 1
	}
	return s.EnvToAPI
}

func formatBound(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// EnvRangeText renders the accepted range in raw env units.
func (s Spec) EnvRangeText() string {
	return formatBound(s.Min/s.scale()) + ".." + formatBound(s.Max/s.scale())
}

// ValidateEnvDecoding checks raw env syntax using the same strconv primitives
// and integer widths as Viper's mapstructure decode. It runs before
// viper.Unmarshal so a malformed pin fails with the variable and range instead
// of Viper's generic whole-config error. Empty and unset variables are ignored.
func ValidateEnvDecoding(lookup func(string) (string, bool)) error {
	for _, spec := range specs {
		raw, ok := lookup(spec.Env)
		if !ok || raw == "" {
			continue
		}
		if _, err := decodeEnvValue(spec, raw); err != nil {
			return err
		}
	}
	return nil
}

// ValidateEnvValues checks raw syntax and the canonical range for every
// non-empty VM env pin. Values are range-checked in tenant-API units after the
// spec's exact EnvToAPI scaling, before any int truncation.
func ValidateEnvValues(lookup func(string) (string, bool)) error {
	for _, spec := range specs {
		raw, ok := lookup(spec.Env)
		if !ok || raw == "" {
			continue
		}
		value, err := decodeEnvValue(spec, raw)
		if err != nil {
			return err
		}
		if spec.Kind == Bool {
			continue
		}
		apiValue := value * spec.scale()
		if math.IsNaN(apiValue) || math.IsInf(apiValue, 0) || apiValue < spec.Min || apiValue > spec.Max {
			return fmt.Errorf(
				"invalid VM configuration: %s=%s is outside the accepted range %s for %s",
				spec.Env, raw, spec.EnvRangeText(), spec.Field)
		}
	}
	return nil
}

// DecodeEnvValues returns the non-empty numeric env values in tenant-API units.
// It is used by cross-field validation so fractional GPU values retain their
// precision instead of being truncated to int32 basis points first.
func DecodeEnvValues(lookup func(string) (string, bool)) (map[string]float64, error) {
	out := make(map[string]float64)
	for _, spec := range specs {
		if spec.Kind == Bool {
			continue
		}
		raw, ok := lookup(spec.Env)
		if !ok || raw == "" {
			continue
		}
		value, err := decodeEnvValue(spec, raw)
		if err != nil {
			return nil, err
		}
		out[spec.Field] = value * spec.scale()
	}
	return out, nil
}

func decodeEnvValue(spec Spec, raw string) (float64, error) {
	switch spec.Kind {
	case Int:
		n, err := strconv.ParseInt(raw, 0, 64)
		if err != nil {
			return 0, fmt.Errorf(
				"invalid VM configuration: %s=%q is not an integer (field %s, accepted range %s)",
				spec.Env, raw, spec.Field, spec.EnvRangeText())
		}
		if spec.Bits == 32 && (n < math.MinInt32 || n > math.MaxInt32) {
			return 0, fmt.Errorf(
				"invalid VM configuration: %s=%s is outside the accepted range %s for %s",
				spec.Env, raw, spec.EnvRangeText(), spec.Field)
		}
		return float64(n), nil
	case Float:
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf(
				"invalid VM configuration: %s=%q is not a finite number (field %s, accepted range %s)",
				spec.Env, raw, spec.Field, spec.EnvRangeText())
		}
		// APIInteger with no unit conversion means the env and tenant API
		// share one integer unit (currently GPU frame-buffer MiB). A fraction
		// would be used at runtime but truncated in the API projection, so the
		// pin would not behave like the tenant value it reports.
		if spec.APIInteger && spec.scale() == 1 && f != math.Trunc(f) {
			return 0, fmt.Errorf(
				"invalid VM configuration: %s=%q is not an integer (field %s, accepted range %s)",
				spec.Env, raw, spec.Field, spec.EnvRangeText())
		}
		return f, nil
	case Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return 0, fmt.Errorf(
				"invalid VM configuration: %s=%q is not a boolean (field %s, accepted values true/false)",
				spec.Env, raw, spec.Field)
		}
		if b {
			return 1, nil
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("invalid VM configuration: %s has no supported value kind", spec.Env)
	}
}

// Violation is a cross-field settings constraint failure.
type Violation struct {
	Field      string
	OtherField string
	Message    string
}

// ValidateCrossField applies the ordering constraints shared by tenant writes
// and effective env-pinned settings. Values are in tenant-API units. Missing
// fields are ignored so callers can validate partial env overlays.
func ValidateCrossField(values map[string]float64) []Violation {
	var out []Violation
	checkLE := func(left, right, message string) {
		lv, lok := values[left]
		rv, rok := values[right]
		if lok && rok && lv > rv {
			out = append(out, Violation{Field: left, OtherField: right, Message: message})
		}
	}
	checkLT := func(left, right, message string) {
		lv, lok := values[left]
		rv, rok := values[right]
		if lok && rok && lv >= rv {
			out = append(out, Violation{Field: left, OtherField: right, Message: message})
		}
	}

	checkLE("thresholds.cpu_margin_min", "thresholds.cpu_margin_max",
		"must be less than or equal to cpu_margin_max")
	checkLT("io.random_threshold_bytes", "io.sequential_threshold_bytes",
		"must be less than sequential_threshold_bytes")
	checkLE("gpu.idle_threshold_bp", "gpu.underutil_threshold_bp",
		"must be less than or equal to underutil_threshold_bp")
	checkLE("gpu.underutil_threshold_bp", "gpu.compute_saturation_threshold_bp",
		"must be less than or equal to compute_saturation_threshold_bp")
	checkLE("gpu.gpu_timeslice_min_replicas", "gpu.gpu_timeslice_max_replicas",
		"must be less than or equal to gpu_timeslice_max_replicas")
	return out
}
