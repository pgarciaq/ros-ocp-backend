package vmsettings

import (
	"strconv"
	"strings"
	"testing"
)

func lookup(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

// The 52 numeric lock-map knobs split into 37 with a positive lower bound and
// these 15 for which zero is a real tenant-facing value.
func TestSpecs_ZeroClassification(t *testing.T) {
	zeroValid := map[string]bool{
		"ROS_VM_CPU_MARGIN_MIN":                   true,
		"ROS_VM_CPU_MARGIN_MAX":                   true,
		"ROS_VM_MEM_MARGIN_MIN":                   true,
		"ROS_VM_IDLE_CPU_MC":                      true,
		"ROS_VM_IDLE_MEMORY_MIB":                  true,
		"ROS_VM_IDLE_CPU_MC_WINDOWS":              true,
		"ROS_VM_IDLE_MEMORY_MIB_WINDOWS":          true,
		"ROS_VM_WINDOWS_KERNEL_RESERVE_GIB":       true,
		"ROS_VM_DISK_HEADROOM_PCT":                true,
		"ROS_VM_NETWORK_DROP_RATIO_BP":            true,
		"ROS_VM_GPU_IDLE_THRESHOLD":               true,
		"ROS_VM_GPU_UNDERUTIL_THRESHOLD":          true,
		"ROS_VM_GPU_FB_SATURATION_MIB":            true,
		"ROS_VM_GPU_COMPUTE_SATURATION_THRESHOLD": true,
		"ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD": true,
	}

	numericLockEnvs := []string{
		"ROS_VM_CPU_PERCENTILE_COST",
		"ROS_VM_CPU_PERCENTILE_PERF",
		"ROS_VM_CPU_MARGIN_MIN",
		"ROS_VM_CPU_MARGIN_MAX",
		"ROS_VM_MEM_MARGIN_MIN",
		"ROS_VM_DOWNSIZE_HYSTERESIS_RATIO",
		"ROS_VM_MIN_VCPU_CHANGE",
		"ROS_VM_MIN_GIB_CHANGE",
		"ROS_VM_IDLE_CPU_MC",
		"ROS_VM_IDLE_MEMORY_MIB",
		"ROS_VM_IDLE_CPU_MC_WINDOWS",
		"ROS_VM_IDLE_MEMORY_MIB_WINDOWS",
		"ROS_VM_ABANDONED_MIN_DAYS",
		"ROS_VM_LINUX_MEMORY_FLOOR_GIB",
		"ROS_VM_WINDOWS_MEMORY_FLOOR_GIB",
		"ROS_VM_DISK_PROJECTION_DAYS",
		"ROS_VM_DISK_HEADROOM_PCT",
		"ROS_VM_DISK_ROUND_STEP_GIB",
		"ROS_VM_DISK_MIN_GROWTH_MIB_PER_DAY",
		"ROS_VM_HIGH_IOPS_THRESHOLD",
		"ROS_VM_IO_SEQUENTIAL_THRESHOLD_BYTES",
		"ROS_VM_IO_RANDOM_THRESHOLD_BYTES",
		"ROS_VM_IO_MIN_IOPS_CLASSIFICATION",
		"ROS_VM_WINDOWS_KERNEL_RESERVE_GIB",
		"ROS_VM_DOWNSIZE_STABILITY_DAYS",
		"ROS_VM_CRASH_LOOP_RESTART_THRESHOLD",
		"ROS_VM_GPU_IDLE_THRESHOLD",
		"ROS_VM_GPU_UNDERUTIL_THRESHOLD",
		"ROS_VM_GPU_FB_SATURATION_MIB",
		"ROS_VM_GPU_COMPUTE_SATURATION_THRESHOLD",
		"ROS_VM_GPU_TIMESLICE_MIN_REPLICAS",
		"ROS_VM_GPU_TIMESLICE_MAX_REPLICAS",
		"ROS_VM_GPU_TIMESLICE_FB_SAFETY_BP",
		"ROS_VM_GPU_TIMESLICE_DRAM_PENALTY_BP",
		"ROS_VM_NETWORK_THROUGHPUT_THRESHOLD_BPS",
		"ROS_VM_NETWORK_PPS_THRESHOLD",
		"ROS_VM_NETWORK_DROP_RATIO_BP",
		"ROS_VM_NETWORK_SUSTAINED_DAYS",
		"ROS_VM_PLACEMENT_SKEW_RATIO",
		"ROS_VM_NUMA_NODE_MEMORY_GIB",
		"ROS_VM_NUMA_ASSUMED_SOCKETS",
		"ROS_VM_POWER_OFF_MIN_IDLE_DAYS",
		"ROS_VM_POWER_OFF_IDLE_RATIO_THRESHOLD",
		"ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD",
		"ROS_VM_NETWORK_QOS_SRIOV_THROUGHPUT_BPS",
		"ROS_VM_NETWORK_QOS_DPDK_PPS_THRESHOLD",
		"ROS_VM_STORAGE_TIERING_MIN_DAYS",
		"ROS_VM_STORAGE_TIERING_COLD_MIN_DAYS",
		"ROS_VM_STORAGE_TIERING_IOPS_MIN_DAYS",
		"ROS_VM_STORAGE_TIERING_THROUGHPUT_MIN_DAYS",
		"ROS_VM_STORAGE_TIERING_HIGH_IOPS_THRESHOLD",
		"ROS_VM_STORAGE_TIERING_HIGH_THROUGHPUT_BPS",
	}
	if len(numericLockEnvs) != 52 {
		t.Fatalf("test fixture has %d numeric lock envs, want 52", len(numericLockEnvs))
	}

	seenZeroValid := map[string]bool{}
	for _, env := range numericLockEnvs {
		spec, ok := Lookup(env)
		if !ok {
			t.Errorf("%s has no shared settings spec", env)
			continue
		}
		if spec.Kind == Bool {
			t.Errorf("%s is numeric in the lock map but declared bool", env)
			continue
		}
		allowsZero := spec.Min <= 0
		if allowsZero != zeroValid[env] {
			t.Errorf("%s zero-valid=%v, want %v (range %g..%g)", env, allowsZero, zeroValid[env], spec.Min, spec.Max)
		}
		if allowsZero {
			seenZeroValid[env] = true
		}
	}
	for env := range zeroValid {
		if !seenZeroValid[env] {
			t.Errorf("zero-valid fixture entry %s was not checked", env)
		}
	}

	boolEnvs := []string{
		"ROS_VM_ENABLE_INSTANCE_TYPE_MATCHING",
		"ROS_VM_CPU_ADAPTIVE_MARGIN_ENABLED",
		"ROS_VM_ENABLE_NETWORK_SERIES",
		"ROS_VM_ENABLE_PLACEMENT_CHECKS",
		"ROS_VM_ENABLE_SHARED_PVC_CORRELATION",
		"ROS_VM_ENABLE_POWER_SCHEDULE",
		"ROS_VM_NETWORK_QOS_ENABLED",
		"ROS_VM_STORAGE_TIERING_ENABLED",
	}
	for _, env := range boolEnvs {
		spec, ok := Lookup(env)
		if !ok {
			t.Errorf("%s has no shared settings spec", env)
			continue
		}
		if spec.Kind != Bool {
			t.Errorf("%s kind=%v, want Bool", env, spec.Kind)
		}
	}

	history, ok := Lookup("ROS_VM_REC_HISTORY_RETENTION_DAYS")
	if !ok {
		t.Fatal("history retention has no shared settings spec")
	}
	if history.Field != "history_retention_days" || history.Min != 1 || history.Max != 3650 {
		t.Errorf("history spec = %+v, want field history_retention_days range 1..3650", history)
	}
}

func TestSpecs_CoverEveryVMPin(t *testing.T) {
	if got := len(All()); got != 61 {
		t.Fatalf("All() has %d specs, want 61 (60 env-lock entries plus history retention)", got)
	}
	seen := make(map[string]bool, 61)
	for _, spec := range All() {
		if seen[spec.Env] {
			t.Errorf("duplicate spec for %s", spec.Env)
		}
		seen[spec.Env] = true
		if spec.Field == "" {
			t.Errorf("%s has no settings field", spec.Env)
		}
	}
}

// TestSpecs_CanonicalRanges pins the reviewed tenant-API contract. The
// boundary tests below derive their inputs from the specs, so they cannot
// catch a transposed or widened range; this table can. Update it only with a
// deliberate contract change.
func TestSpecs_CanonicalRanges(t *testing.T) {
	type bounds struct {
		min, max float64
		envToAPI float64 // zero means 1
	}
	want := map[string]bounds{
		"ROS_VM_CPU_PERCENTILE_COST":                 {0.01, 1.0, 0},
		"ROS_VM_CPU_PERCENTILE_PERF":                 {0.01, 1.0, 0},
		"ROS_VM_CPU_MARGIN_MIN":                      {0.0, 5.0, 0},
		"ROS_VM_CPU_MARGIN_MAX":                      {0.0, 5.0, 0},
		"ROS_VM_MEM_MARGIN_MIN":                      {0.0, 5.0, 0},
		"ROS_VM_DOWNSIZE_HYSTERESIS_RATIO":           {0.01, 1.0, 0},
		"ROS_VM_MIN_VCPU_CHANGE":                     {1, 64, 0},
		"ROS_VM_MIN_GIB_CHANGE":                      {1, 1024, 0},
		"ROS_VM_IDLE_CPU_MC":                         {0, 100000, 0},
		"ROS_VM_IDLE_MEMORY_MIB":                     {0, 1048576, 0},
		"ROS_VM_IDLE_CPU_MC_WINDOWS":                 {0, 100000, 0},
		"ROS_VM_IDLE_MEMORY_MIB_WINDOWS":             {0, 1048576, 0},
		"ROS_VM_ABANDONED_MIN_DAYS":                  {1, 90, 0},
		"ROS_VM_LINUX_MEMORY_FLOOR_GIB":              {1, 1024, 0},
		"ROS_VM_WINDOWS_MEMORY_FLOOR_GIB":            {1, 1024, 0},
		"ROS_VM_WINDOWS_KERNEL_RESERVE_GIB":          {0.0, 64.0, 0},
		"ROS_VM_DOWNSIZE_STABILITY_DAYS":             {1, 30, 0},
		"ROS_VM_CRASH_LOOP_RESTART_THRESHOLD":        {1, 100, 0},
		"ROS_VM_DISK_PROJECTION_DAYS":                {1, 365, 0},
		"ROS_VM_DISK_HEADROOM_PCT":                   {0.0, 5.0, 0},
		"ROS_VM_DISK_ROUND_STEP_GIB":                 {1, 1024, 0},
		"ROS_VM_DISK_MIN_GROWTH_MIB_PER_DAY":         {1, 1048576, 0},
		"ROS_VM_HIGH_IOPS_THRESHOLD":                 {1, 10000000, 0},
		"ROS_VM_IO_SEQUENTIAL_THRESHOLD_BYTES":       {4096, 1048576, 0},
		"ROS_VM_IO_RANDOM_THRESHOLD_BYTES":           {512, 524288, 0},
		"ROS_VM_IO_MIN_IOPS_CLASSIFICATION":          {1, 1000000, 0},
		"ROS_VM_GPU_IDLE_THRESHOLD":                  {0, 10000, 10000},
		"ROS_VM_GPU_UNDERUTIL_THRESHOLD":             {0, 10000, 10000},
		"ROS_VM_GPU_FB_SATURATION_MIB":               {0, 1048576, 0},
		"ROS_VM_GPU_COMPUTE_SATURATION_THRESHOLD":    {0, 10000, 10000},
		"ROS_VM_GPU_TIMESLICE_MIN_REPLICAS":          {1, 16, 0},
		"ROS_VM_GPU_TIMESLICE_MAX_REPLICAS":          {1, 32, 0},
		"ROS_VM_GPU_TIMESLICE_FB_SAFETY_BP":          {1000, 10000, 0},
		"ROS_VM_GPU_TIMESLICE_DRAM_PENALTY_BP":       {1000, 10000, 0},
		"ROS_VM_NETWORK_THROUGHPUT_THRESHOLD_BPS":    {1, 1000000000000, 0},
		"ROS_VM_NETWORK_PPS_THRESHOLD":               {1, 100000000, 0},
		"ROS_VM_NETWORK_DROP_RATIO_BP":               {0, 10000, 0},
		"ROS_VM_NETWORK_SUSTAINED_DAYS":              {1, 90, 0},
		"ROS_VM_PLACEMENT_SKEW_RATIO":                {2, 20, 0},
		"ROS_VM_NUMA_NODE_MEMORY_GIB":                {1.0, 2048.0, 0},
		"ROS_VM_NUMA_ASSUMED_SOCKETS":                {1, 64, 0},
		"ROS_VM_POWER_OFF_MIN_IDLE_DAYS":             {1, 90, 0},
		"ROS_VM_POWER_OFF_IDLE_RATIO_THRESHOLD":      {0.01, 1.0, 0},
		"ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD":    {0.0, 1.0, 0},
		"ROS_VM_NETWORK_QOS_SRIOV_THROUGHPUT_BPS":    {1, 1000000000000, 0},
		"ROS_VM_NETWORK_QOS_DPDK_PPS_THRESHOLD":      {1, 100000000, 0},
		"ROS_VM_STORAGE_TIERING_MIN_DAYS":            {1, 90, 0},
		"ROS_VM_STORAGE_TIERING_COLD_MIN_DAYS":       {1, 90, 0},
		"ROS_VM_STORAGE_TIERING_IOPS_MIN_DAYS":       {1, 90, 0},
		"ROS_VM_STORAGE_TIERING_THROUGHPUT_MIN_DAYS": {1, 90, 0},
		"ROS_VM_STORAGE_TIERING_HIGH_IOPS_THRESHOLD": {1, 10000000, 0},
		"ROS_VM_STORAGE_TIERING_HIGH_THROUGHPUT_BPS": {1, 1000000000000, 0},
		"ROS_VM_REC_HISTORY_RETENTION_DAYS":          {1, 3650, 0},
	}

	numeric := 0
	for _, spec := range All() {
		if spec.Kind == Bool {
			continue
		}
		numeric++
		w, ok := want[spec.Env]
		if !ok {
			t.Errorf("%s has no canonical range entry", spec.Env)
			continue
		}
		if spec.Min != w.min || spec.Max != w.max || spec.EnvToAPI != w.envToAPI {
			t.Errorf("%s = min %g max %g envToAPI %g, want %g/%g/%g",
				spec.Env, spec.Min, spec.Max, spec.EnvToAPI, w.min, w.max, w.envToAPI)
		}
	}
	if len(want) != numeric {
		t.Errorf("canonical table has %d entries, specs have %d numeric pins", len(want), numeric)
	}
}

func TestValidateEnvValues_ZeroClassificationForEveryNumericPin(t *testing.T) {
	for _, spec := range All() {
		if spec.Kind == Bool {
			continue
		}
		err := ValidateEnvValues(lookup(map[string]string{spec.Env: "0"}))
		if spec.Min <= 0 {
			if err != nil {
				t.Errorf("%s accepts zero through the tenant contract, env zero rejected: %v", spec.Env, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s has positive minimum %g but accepted zero", spec.Env, spec.Min)
			continue
		}
		if !strings.Contains(err.Error(), spec.Env) {
			t.Errorf("%s zero rejection does not name the variable: %v", spec.Env, err)
		}
	}
}

func TestValidateEnvDecoding(t *testing.T) {
	tests := []struct {
		name       string
		env        map[string]string
		wantErr    string
		wantDetail string
	}{
		{name: "unset"},
		{name: "empty is unset", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": ""}},
		{name: "valid integer", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "64"}},
		// Viper's mapstructure decoder uses strconv.ParseInt(..., 0, bits):
		// base prefixes, octal and underscores are valid, so preflight must
		// not reject a value the later decode would accept.
		{name: "hex integer", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "0x10"}},
		{name: "octal integer", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "010"}},
		{name: "underscored integer", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "1_0"}},
		{name: "valid float", env: map[string]string{"ROS_VM_GPU_IDLE_THRESHOLD": "0.00009"}},
		{name: "valid bool", env: map[string]string{"ROS_VM_ENABLE_NETWORK_SERIES": "false"}},
		{name: "Viper bool spelling", env: map[string]string{"ROS_VM_ENABLE_NETWORK_SERIES": "t"}},
		{
			name:       "malformed integer",
			env:        map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "1.5"},
			wantErr:    "ROS_VM_MIN_VCPU_CHANGE",
			wantDetail: "accepted range 1..64",
		},
		{
			name:       "integer overflow",
			env:        map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "2147483648"},
			wantErr:    "ROS_VM_MIN_VCPU_CHANGE",
			wantDetail: "accepted range 1..64",
		},
		{
			name:       "whitespace is not empty",
			env:        map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "  "},
			wantErr:    "ROS_VM_MIN_VCPU_CHANGE",
			wantDetail: "not an integer",
		},
		{
			name:       "malformed bool",
			env:        map[string]string{"ROS_VM_ENABLE_NETWORK_SERIES": "yes"},
			wantErr:    "ROS_VM_ENABLE_NETWORK_SERIES",
			wantDetail: "true/false",
		},
		{
			name:       "NaN",
			env:        map[string]string{"ROS_VM_CPU_MARGIN_MIN": "NaN"},
			wantErr:    "ROS_VM_CPU_MARGIN_MIN",
			wantDetail: "finite number",
		},
		{
			name:       "infinity",
			env:        map[string]string{"ROS_VM_CPU_MARGIN_MIN": "Inf"},
			wantErr:    "ROS_VM_CPU_MARGIN_MIN",
			wantDetail: "finite number",
		},
		{
			name: "out of range is decodable",
			env:  map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "0"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEnvDecoding(lookup(tt.env))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateEnvDecoding() error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("ValidateEnvDecoding() succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), tt.wantDetail) {
				t.Fatalf("error %q must contain %q and %q", err, tt.wantErr, tt.wantDetail)
			}
		})
	}
}

func TestValidateEnvValues(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "empty", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": ""}},
		{name: "positive minimum", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "1"}},
		{name: "positive maximum", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "64"}},
		{name: "below positive minimum", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "0"}, wantErr: "accepted range 1..64"},
		{name: "above maximum", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "65"}, wantErr: "accepted range 1..64"},
		{name: "zero valid", env: map[string]string{"ROS_VM_NETWORK_DROP_RATIO_BP": "0"}},
		{name: "zero valid upper edge", env: map[string]string{"ROS_VM_NETWORK_DROP_RATIO_BP": "10000"}},
		{name: "zero valid above edge", env: map[string]string{"ROS_VM_NETWORK_DROP_RATIO_BP": "10001"}, wantErr: "accepted range 0..10000"},
		{name: "GPU raw fraction", env: map[string]string{"ROS_VM_GPU_IDLE_THRESHOLD": "0.05"}},
		{name: "GPU raw fraction above one", env: map[string]string{"ROS_VM_GPU_IDLE_THRESHOLD": "1.0001"}, wantErr: "accepted range 0..1"},
		{name: "GPU negative fraction truncates to zero in API", env: map[string]string{"ROS_VM_GPU_IDLE_THRESHOLD": "-0.0001"}, wantErr: "accepted range 0..1"},
		{name: "history minimum", env: map[string]string{"ROS_VM_REC_HISTORY_RETENTION_DAYS": "1"}},
		{name: "history maximum", env: map[string]string{"ROS_VM_REC_HISTORY_RETENTION_DAYS": "3650"}},
		{name: "history zero", env: map[string]string{"ROS_VM_REC_HISTORY_RETENTION_DAYS": "0"}, wantErr: "accepted range 1..3650"},
		{name: "history above maximum", env: map[string]string{"ROS_VM_REC_HISTORY_RETENTION_DAYS": "3651"}, wantErr: "accepted range 1..3650"},
		{name: "malformed still fails", env: map[string]string{"ROS_VM_MIN_VCPU_CHANGE": "abc"}, wantErr: "not an integer"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEnvValues(lookup(tt.env))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateEnvValues() error = %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("ValidateEnvValues() succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %q must contain %q", err, tt.wantErr)
			}
		})
	}
}

// The env and tenant API share an integer unit for this pin. Accepting a
// fraction would let runtime use 0.5 MiB while the API reports 0 (auto-detect).
func TestValidateEnvValues_IntegerAPIUnitRejectsFraction(t *testing.T) {
	for _, raw := range []string{"0.5", "1.5", "1048575.5"} {
		err := ValidateEnvValues(lookup(map[string]string{"ROS_VM_GPU_FB_SATURATION_MIB": raw}))
		if err == nil {
			t.Errorf("fractional MiB value %q accepted", raw)
			continue
		}
		if !strings.Contains(err.Error(), "ROS_VM_GPU_FB_SATURATION_MIB") ||
			!strings.Contains(err.Error(), "not an integer") ||
			!strings.Contains(err.Error(), "0..1048576") {
			t.Errorf("fractional MiB error lacks variable/integer/range detail: %v", err)
		}
	}
	for _, raw := range []string{"0", "1", "1.0", "1048576"} {
		if err := ValidateEnvValues(lookup(map[string]string{"ROS_VM_GPU_FB_SATURATION_MIB": raw})); err != nil {
			t.Errorf("integral MiB value %q rejected: %v", raw, err)
		}
	}
}

// Every pin is exercised at both range boundaries, just outside both
// boundaries, and with a type mismatch. A table with one representative knob
// would let a transposed maximum survive for dozens of settings.
func TestValidateEnvValues_EveryPinBoundariesAndType(t *testing.T) {
	for _, spec := range All() {
		t.Run(spec.Env, func(t *testing.T) {
			if spec.Kind == Bool {
				for _, raw := range []string{"true", "false", "t", "0"} {
					if err := ValidateEnvValues(lookup(map[string]string{spec.Env: raw})); err != nil {
						t.Errorf("bool %q rejected: %v", raw, err)
					}
				}
				if err := ValidateEnvValues(lookup(map[string]string{spec.Env: "yes"})); err == nil {
					t.Error("non-boolean value accepted")
				}
				return
			}

			minRaw := spec.Min / spec.scale()
			maxRaw := spec.Max / spec.scale()
			for _, raw := range []string{
				strconv.FormatFloat(minRaw, 'f', -1, 64),
				strconv.FormatFloat(maxRaw, 'f', -1, 64),
			} {
				if err := ValidateEnvValues(lookup(map[string]string{spec.Env: raw})); err != nil {
					t.Errorf("in-range value %q rejected: %v", raw, err)
				}
			}
			for _, raw := range []string{
				strconv.FormatFloat(minRaw-1, 'f', -1, 64),
				strconv.FormatFloat(maxRaw+1, 'f', -1, 64),
			} {
				err := ValidateEnvValues(lookup(map[string]string{spec.Env: raw}))
				if err == nil {
					t.Errorf("out-of-range value %q accepted", raw)
				} else if !strings.Contains(err.Error(), spec.Env) {
					t.Errorf("range error does not name %s: %v", spec.Env, err)
				}
			}

			bad := "1.5"
			if spec.Kind == Float {
				bad = "not-a-number"
			}
			if err := ValidateEnvValues(lookup(map[string]string{spec.Env: bad})); err == nil {
				t.Errorf("malformed value %q accepted", bad)
			}
		})
	}
}
