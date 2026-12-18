package csv

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #999: the operator formats every Prometheus value with
// strconv.FormatFloat(v, 'f', 6, 64), so its integer columns arrive as
// "0.000000", not "0". The consumer parsed them with strconv.ParseInt, so
// every VM row was rejected and the file still completed (#999).

// operatorVMUsageCSV mirrors the column order koku-metrics-operator's
// rosVMRow.csvHeader writes, including restart_count and the GPU columns it
// formats through floatToString.
const operatorVMUsageHeader = "interval_start,interval_end,vm_name,namespace,node_name,guest_os," +
	"cpu_usage_mc,cpu_request_mc,cpu_limit_mc,memory_usage_kib,memory_request_kib,memory_available_kib," +
	"disk_allocated_bytes,filesystem_used_bytes,filesystem_capacity_bytes,disk_read_iops,disk_write_iops," +
	"disk_read_bytes_per_sec,disk_write_bytes_per_sec,restart_count,gpu_count,gpu_model," +
	"gpu_utilization_avg,gpu_utilization_max,gpu_fb_used_avg_mib,gpu_fb_used_max_mib," +
	"gpu_sm_active_avg,gpu_tensor_active_avg,gpu_dram_active_avg,gpu_mig_profile,gpu_max_slices," +
	"net_rx_bytes_per_sec,net_tx_bytes_per_sec,net_rx_packets_per_sec,net_tx_packets_per_sec," +
	"net_rx_drops_per_sec,net_tx_drops_per_sec"

const operatorVMUsageRow = "2026-05-01T12:00:00Z,2026-05-01T12:15:00Z,web-vm,production,worker-1,linux," +
	"1500.000000,2000.000000,4000.000000,1048576.000000,2097152.000000,1572864.000000," +
	"107374182400.000000,53687091200.000000,107374182400.000000,120.000000,80.000000," +
	"1048576.000000,524288.000000,0.000000,1,A100," +
	"0.000000,0.000000,0.000000,0.000000," +
	"0.000000,0.000000,0.000000,,8.000000," +
	"1024.000000,2048.000000,10.000000,20.000000,0.000000,0.000000"

func TestForEachVM_OperatorFloatFormattedIntegers(t *testing.T) {
	var rows []VMRow
	skipped, err := ForEachVM(context.Background(), strings.NewReader(operatorVMUsageHeader+"\n"+operatorVMUsageRow+"\n"), func(r VMRow) error {
		rows = append(rows, r)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 0, skipped, "an operator-formatted row must not be skipped")
	require.Len(t, rows, 1)

	require.NotNil(t, rows[0].RestartCount)
	assert.Equal(t, int32(0), *rows[0].RestartCount)
	require.NotNil(t, rows[0].GPUMaxSlices)
	assert.Equal(t, int32(8), *rows[0].GPUMaxSlices)
	require.NotNil(t, rows[0].GPUCount)
	assert.Equal(t, int32(1), *rows[0].GPUCount)
	assert.InDelta(t, 1024, *rows[0].NetRxBytesPerSec, 0.001)
}

// TestForEachVM_OperatorFractionalRestartCountKept pins the end-to-end half
// of V21-LEG3-S19-03: averageVMSamples writes restart_count as a mean, so
// "2.500000" is a legitimate operator row. Before the fix the row was
// counted skipped and dropped whole — losing its CPU, memory and disk usage
// and the restart evidence the crash-loop notification exists to see.
func TestForEachVM_OperatorFractionalRestartCountKept(t *testing.T) {
	row := strings.Replace(operatorVMUsageRow,
		"1048576.000000,524288.000000,0.000000,1,A100,",
		"1048576.000000,524288.000000,2.500000,1,A100,", 1)
	require.NotEqual(t, operatorVMUsageRow, row, "fixture must carry a fractional restart_count")

	var rows []VMRow
	skipped, err := ForEachVM(context.Background(), strings.NewReader(operatorVMUsageHeader+"\n"+row+"\n"), func(r VMRow) error {
		rows = append(rows, r)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 0, skipped, "a fractional restart_count must not drop the row")
	require.Len(t, rows, 1, "the VM row must survive")
	require.NotNil(t, rows[0].RestartCount)
	assert.Equal(t, int32(3), *rows[0].RestartCount, "2.5 rounds half away from zero")
	assert.InDelta(t, 1500, rows[0].CPUUsageMC, 0.001, "usage columns must survive with the row")
}

// operatorGPUDeviceCSV mirrors the ros-openshift-vm-gpu-device companion,
// whose max_slices also goes through floatToString in the operator.
const operatorGPUDeviceCSV = "interval_start,namespace,vm_name,gpu_uuid,gpu_model," +
	"utilization_avg,utilization_max,fb_used_avg_mib,fb_used_max_mib,sm_active_avg," +
	"tensor_active_avg,dram_active_avg,mig_profile,max_slices\n" +
	"2026-05-01T12:00:00Z,production,web-vm,gpu-0,A100," +
	"10.000000,20.000000,512.000000,1024.000000,5.000000," +
	"6.000000,7.000000,1g.10gb,8.000000\n"

func TestForEachVMGPUDevice_OperatorFloatFormattedMaxSlices(t *testing.T) {
	var rows []VMGPURow
	skipped, err := ForEachVMGPU(context.Background(), strings.NewReader(operatorGPUDeviceCSV), func(r VMGPURow) error {
		rows = append(rows, r)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 0, skipped)
	require.Len(t, rows, 1)
	assert.Equal(t, int32(8), rows[0].MaxSlices)
}

func TestParseOptionalInt32_IntegerFormats(t *testing.T) {
	ok := map[string]int32{
		"3":          3,
		"3.000000":   3,
		"0.000000":   0,
		" 2 ":        2,
		"+2":         2,
		"1e3":        1000,
		"2147483647": 2147483647,
	}
	for in, want := range ok {
		v, err := parseOptionalInt32(in)
		require.NoErrorf(t, err, "input %q", in)
		require.NotNilf(t, v, "input %q", in)
		assert.Equalf(t, want, *v, "input %q", in)
	}

	v, err := parseOptionalInt32("")
	require.NoError(t, err)
	assert.Nil(t, v)
}

// TestParseOptionalInt32_RejectsNegativeOutOfRangeAndNonFinite pins the
// half of V21-LEG3-S19-03 that must not change: a count is non-negative and
// finite, so those inputs stay errors. Fractional finite values are no
// longer errors — see TestParseOptionalInt32_RoundsFractionalCounts.
func TestParseOptionalInt32_RejectsNegativeOutOfRangeAndNonFinite(t *testing.T) {
	for _, in := range []string{"-1", "-0.5", "-1.5", "2147483648", "2147483647.6", "1e12", "NaN", "Inf", "-Inf", "abc"} {
		v, err := parseOptionalInt32(in)
		assert.Errorf(t, err, "input %q must be rejected", in)
		assert.Nilf(t, v, "input %q must not yield a value", in)
	}
}

// TestParseOptionalInt32_RoundsFractionalCounts pins V21-LEG3-S19-03:
// koku-metrics-operator's averageVMSamples writes restart_count as
// sum/count, so a legitimate row can carry 2.500000. Rejecting it dropped
// the whole VM row (usage and crash-loop evidence). Rounding is half away
// from zero, matching the integer columns' existing convention.
func TestParseOptionalInt32_RoundsFractionalCounts(t *testing.T) {
	cases := map[string]int32{
		"2.500000": 3,
		"2.499999": 2,
		"0.500000": 1,
		"0.499999": 0,
		"1.500000": 2,
		"2.000000": 2,
	}
	for in, want := range cases {
		v, err := parseOptionalInt32(in)
		require.NoErrorf(t, err, "input %q must parse", in)
		require.NotNilf(t, v, "input %q", in)
		assert.Equalf(t, want, *v, "input %q must round half away from zero", in)
	}
}
