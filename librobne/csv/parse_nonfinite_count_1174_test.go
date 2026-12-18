package csv

// #1174 / V21-LEG5-DATA-01: a non-finite count is missing data, not a number.
//
// optionalRoundedInt parsed with strconv.ParseFloat, which accepts "NaN" and
// "Inf" without error, and then converted with int64(math.Round(f)). Go leaves
// a non-finite float-to-integer conversion implementation-defined; on amd64 it
// yields math.MinInt64. A single "NaN" in oom_count therefore reached the digest
// as -9223372036854775808, and the row was not even skipped — every sibling
// optional helper treats an unparseable value as absent (0), and this one
// invented an extreme instead.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nonFiniteCountHeader() string {
	return "interval_start,interval_end,namespace,workload,workload_type,container_name,pod," +
		"cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg," +
		"oom_count,restart_count,workload_pod_count,desired_replicas,available_replicas,node_allocatable_gpu_count"
}

func nonFiniteCountRow(pod, oom, restart, pods, desired, available, gpu string) string {
	return strings.Join([]string{
		"2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC",
		"app", "api", "deployment", "api", pod,
		"0.1", "0.05", "104857600", "52428800",
		oom, restart, pods, desired, available, gpu,
	}, ",")
}

func TestParseRows_NonFiniteCountIsMissing(t *testing.T) {
	t.Parallel()
	csvBody := nonFiniteCountHeader() + "\n" +
		nonFiniteCountRow("all-nan", "NaN", "NaN", "NaN", "NaN", "NaN", "NaN") + "\n" +
		nonFiniteCountRow("all-inf", "Inf", "+Inf", "-Inf", "Inf", "-Inf", "Inf") + "\n" +
		nonFiniteCountRow("valid", "2", "3", "4", "5", "6", "7") + "\n"

	rows, skipped, err := ParseRows(strings.NewReader(csvBody))
	require.NoError(t, err)
	require.Zero(t, skipped, "a non-finite count must not make the row unparseable")
	require.Len(t, rows, 3)

	// Missing, never converted: every field is 0 on the non-finite rows.
	for i, name := range []string{"all-nan", "all-inf"} {
		row := rows[i]
		assert.Zero(t, row.OOMCount, "%s: oom_count", name)
		assert.Zero(t, row.RestartCount, "%s: restart_count", name)
		assert.Zero(t, row.WorkloadPodCount, "%s: workload_pod_count", name)
		assert.Zero(t, row.DesiredReplicas, "%s: desired_replicas", name)
		assert.Zero(t, row.AvailableReplicas, "%s: available_replicas", name)
		assert.Zero(t, row.NodeAllocatableGPUCount, "%s: node_allocatable_gpu_count", name)
	}

	// The extreme the conversion used to produce names the mechanism, so a
	// regression that reintroduces it fails on the assertion above with a
	// recognisable number rather than an incidental one.
	assert.NotEqual(t, int64(-9223372036854775808), rows[0].OOMCount,
		"int64(math.Round(NaN)) is the bug, not a missing value")

	// Finite counts still land, so the guard is not a blanket zero.
	valid := rows[2]
	assert.Equal(t, int64(2), valid.OOMCount)
	assert.Equal(t, int64(3), valid.RestartCount)
	assert.Equal(t, int64(4), valid.WorkloadPodCount)
	assert.Equal(t, int64(5), valid.DesiredReplicas)
	assert.Equal(t, int64(6), valid.AvailableReplicas)
	assert.Equal(t, int64(7), valid.NodeAllocatableGPUCount)
}
