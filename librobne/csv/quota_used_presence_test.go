package csv

import (
	"strings"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Pre-fix behavior excluded here: an empty used cell was indistinguishable
// from an explicit zero because both became int64(0), and daily aggregation
// started MAX at zero, which erased an unknown first observation and could
// never represent "unknown".

const (
	nsUsedHeader = "interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_limit_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_limit_namespace_sum,memory_usage_namespace_avg,cpu_request_namespace_used,cpu_limit_namespace_used,memory_request_namespace_used,memory_limit_namespace_used,storage_request_namespace_hard,storage_request_namespace_used,pods_namespace_hard,pods_namespace_used,object_count_namespace_hard,object_count_namespace_used"
	nsUsedRow    = "2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,4.000,0.250,2147483648,4294967296,536870912,1.250,2.500,1073741824,2147483648,999999,3456789,50,7,60,11"

	clusterUsedHeader = "interval_start,interval_end,cluster_quota_name,cpu_request_hard,cpu_request_used,cpu_limit_hard,cpu_limit_used,memory_request_hard,memory_request_used,memory_limit_hard,memory_limit_used,storage_request_hard,storage_request_used,pods_hard,pods_used,object_count_hard,object_count_used,namespaces"
	clusterUsedRow    = `2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,10.000,3.000,20.000,5.000,1073741824,536870912,2147483648,1073741824,999999,3456789,40,7,60,11,"app,other"`
)

func allUsedInput() quota.UsedInputMask {
	return quota.UsedInputCPURequest.
		With(quota.UsedInputCPULimit).
		With(quota.UsedInputMemoryRequest).
		With(quota.UsedInputMemoryLimit).
		With(quota.UsedInputStorageRequest).
		With(quota.UsedInputPods).
		With(quota.UsedInputObjectCount)
}

func TestParseNamespaceQuotaUsedPresence(t *testing.T) {
	t.Parallel()

	t.Run("missing used columns are unknown and mask is clear", func(t *testing.T) {
		csvBody := strings.Join([]string{
			"interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg",
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,0.250,2147483648,536870912",
		}, "\n")
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.UnknownUsed(), r.CPURequestUsedMC)
		assert.Equal(t, quota.UnknownUsed(), r.CPULimitUsedMC)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.PodsUsed)
		assert.Equal(t, quota.UnknownUsed(), r.ObjectCountUsed)
		assert.Equal(t, quota.UsedInputMask(0), r.UsedInput)
		assert.False(t, r.HasQuotaUsedInput(), "no used column means no used input")
	})

	t.Run("present empty used cells are unknown and mask is set", func(t *testing.T) {
		csvBody := strings.Join([]string{
			nsUsedHeader,
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,4.000,0.250,2147483648,4294967296,536870912,,,,,,,,,,",
		}, "\n")
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.UnknownUsed(), r.CPURequestUsedMC, "empty CPU used must be unknown, not observed zero")
		assert.Equal(t, quota.UnknownUsed(), r.CPULimitUsedMC)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.PodsUsed)
		assert.Equal(t, quota.UnknownUsed(), r.ObjectCountUsed)
		assert.Equal(t, allUsedInput(), r.UsedInput)
		assert.True(t, r.HasQuotaUsedInput())
		// Hard parsing is unchanged: empty hard cells stay zero.
		assert.Zero(t, r.StorageRequestHardBytes)
		assert.Zero(t, r.PodsHard)
		assert.Zero(t, r.ObjectCountHard)
	})

	t.Run("explicit zero is observed zero", func(t *testing.T) {
		csvBody := strings.Join([]string{
			nsUsedHeader,
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,4.000,0.250,2147483648,4294967296,536870912,0.000,0.000,0,0,0,0,0,0,0,0",
		}, "\n")
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.KnownUsed(0), r.CPURequestUsedMC)
		assert.Equal(t, quota.KnownUsed(0), r.CPULimitUsedMC)
		assert.Equal(t, quota.KnownUsed(0), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(0), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.KnownUsed(0), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(0), r.PodsUsed)
		assert.Equal(t, quota.KnownUsed(0), r.ObjectCountUsed)
		assert.Equal(t, allUsedInput(), r.UsedInput)
	})

	t.Run("positive values are distinct and hard parsing is unchanged", func(t *testing.T) {
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(nsUsedHeader + "\n" + nsUsedRow))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.KnownUsed(1250), r.CPURequestUsedMC)
		assert.Equal(t, quota.KnownUsed(2500), r.CPULimitUsedMC)
		assert.Equal(t, quota.KnownUsed(1073741824), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(2147483648), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.KnownUsed(3456789), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(7), r.PodsUsed)
		assert.Equal(t, quota.KnownUsed(11), r.ObjectCountUsed)
		assert.Equal(t, allUsedInput(), r.UsedInput)
		// Hard fields keep their existing conversion and values.
		assert.Equal(t, int64(2000), r.CPURequestMC)
		assert.Equal(t, int64(4000), r.CPULimitMC)
		assert.Equal(t, int64(2097152), r.MemRequestKiB)
		assert.Equal(t, int64(4194304), r.MemLimitKiB)
		assert.Equal(t, int64(999999), r.StorageRequestHardBytes)
		assert.Equal(t, int64(50), r.PodsHard)
		assert.Equal(t, int64(60), r.ObjectCountHard)
	})

	t.Run("malformed non-empty used cell skips the whole row", func(t *testing.T) {
		csvBody := strings.Join([]string{
			nsUsedHeader,
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,4.000,0.250,2147483648,4294967296,536870912,bogus,2.500,1073741824,2147483648,999999,3456789,50,7,60,11",
		}, "\n")
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		assert.Equal(t, 1, skipped)
		assert.Empty(t, rows)
	})
}

func TestParseClusterQuotaUsedPresence(t *testing.T) {
	t.Parallel()

	t.Run("missing used columns are unknown and mask is clear", func(t *testing.T) {
		csvBody := strings.Join([]string{
			"interval_start,interval_end,cluster_quota_name,cpu_request_hard",
			"2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,10.000",
		}, "\n")
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, int64(10000), r.CPURequestHardMC, "hard parsing unchanged")
		assert.Equal(t, quota.UnknownUsed(), r.CPURequestUsedMC)
		assert.Equal(t, quota.UnknownUsed(), r.CPULimitUsedMC)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.PodsUsed)
		assert.Equal(t, quota.UnknownUsed(), r.ObjectCountUsed)
		assert.Equal(t, quota.UsedInputMask(0), r.UsedInput)
		assert.False(t, r.HasQuotaUsedInput())
	})

	t.Run("present empty used cells are unknown and mask is set", func(t *testing.T) {
		csvBody := strings.Join([]string{
			clusterUsedHeader,
			"2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,10.000,,20.000,,1073741824,,2147483648,,999999,,40,,60,,",
		}, "\n")
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.UnknownUsed(), r.CPURequestUsedMC, "empty used must be unknown, not observed zero")
		assert.Equal(t, quota.UnknownUsed(), r.CPULimitUsedMC)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.UnknownUsed(), r.PodsUsed)
		assert.Equal(t, quota.UnknownUsed(), r.ObjectCountUsed)
		assert.Equal(t, allUsedInput(), r.UsedInput)
		assert.True(t, r.HasQuotaUsedInput())
		assert.Equal(t, int64(10000), r.CPURequestHardMC, "hard parsing unchanged")
	})

	t.Run("explicit zero is observed zero", func(t *testing.T) {
		csvBody := strings.Join([]string{
			clusterUsedHeader,
			"2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,10.000,0.000,20.000,0.000,1073741824,0,2147483648,0,999999,0,40,0,60,0,",
		}, "\n")
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.KnownUsed(0), r.CPURequestUsedMC)
		assert.Equal(t, quota.KnownUsed(0), r.CPULimitUsedMC)
		assert.Equal(t, quota.KnownUsed(0), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(0), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.KnownUsed(0), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(0), r.PodsUsed)
		assert.Equal(t, quota.KnownUsed(0), r.ObjectCountUsed)
		assert.Equal(t, allUsedInput(), r.UsedInput)
	})

	t.Run("positive values are distinct and hard parsing is unchanged", func(t *testing.T) {
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(clusterUsedHeader + "\n" + clusterUsedRow))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		r := rows[0]
		assert.Equal(t, quota.KnownUsed(3000), r.CPURequestUsedMC)
		assert.Equal(t, quota.KnownUsed(5000), r.CPULimitUsedMC)
		assert.Equal(t, quota.KnownUsed(536870912), r.MemoryRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(1073741824), r.MemoryLimitUsedBytes)
		assert.Equal(t, quota.KnownUsed(3456789), r.StorageRequestUsedBytes)
		assert.Equal(t, quota.KnownUsed(7), r.PodsUsed)
		assert.Equal(t, quota.KnownUsed(11), r.ObjectCountUsed)
		assert.Equal(t, allUsedInput(), r.UsedInput)
		assert.Equal(t, int64(10000), r.CPURequestHardMC)
		assert.Equal(t, int64(20000), r.CPULimitHardMC)
		assert.Equal(t, int64(1073741824), r.MemoryRequestHardBytes)
		assert.Equal(t, int64(2147483648), r.MemoryLimitHardBytes)
		assert.Equal(t, int64(999999), r.StorageRequestHardBytes)
		assert.Equal(t, int64(40), r.PodsHard)
		assert.Equal(t, int64(60), r.ObjectCountHard)
		assert.Equal(t, "app,other", r.Namespaces)
	})

	t.Run("malformed non-empty used cell skips the whole row", func(t *testing.T) {
		csvBody := strings.Join([]string{
			clusterUsedHeader,
			"2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,10.000,bogus,20.000,5.000,1073741824,536870912,2147483648,1073741824,999999,3456789,40,7,60,11,app",
		}, "\n")
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		assert.Equal(t, 1, skipped)
		assert.Empty(t, rows)
	})
}

func TestQuotaUsedInputMaskIsPerResource(t *testing.T) {
	t.Parallel()

	t.Run("namespace CPU used does not set memory or other bits", func(t *testing.T) {
		csvBody := strings.Join([]string{
			"interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg,cpu_request_namespace_used",
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,0.250,2147483648,536870912,0.500",
		}, "\n")
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		assert.Equal(t, quota.KnownUsed(500), rows[0].CPURequestUsedMC)
		assert.Equal(t, quota.UsedInputCPURequest, rows[0].UsedInput,
			"only the CPU request bit may be set; memory presence must not be inferred")
	})

	t.Run("cluster memory used does not set CPU or other bits", func(t *testing.T) {
		csvBody := strings.Join([]string{
			"interval_start,interval_end,cluster_quota_name,memory_request_cluster_used",
			"2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,1073741824",
		}, "\n")
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		assert.Equal(t, quota.KnownUsed(1073741824), rows[0].MemoryRequestUsedBytes)
		assert.Equal(t, quota.UsedInputMemoryRequest, rows[0].UsedInput,
			"only the memory request bit may be set")
	})
}

func TestQuotaUsedInputMetadataAdmitsEmptyUsedColumns(t *testing.T) {
	t.Parallel()

	t.Run("namespace empty pods used column keeps row applicable", func(t *testing.T) {
		csvBody := strings.Join([]string{
			"interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg,pods_namespace_used",
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,compute,2.000,0.250,2147483648,536870912,",
		}, "\n")
		rows, skipped, err := ParseNamespaceRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		assert.True(t, rows[0].UsedInput.Has(quota.UsedInputPods))
		assert.True(t, rows[0].HasQuotaUsedInput(),
			"a present-but-empty used column is applicable unknown data, not absent quota data")
		assert.Equal(t, quota.UnknownUsed(), rows[0].PodsUsed)

		daily := DailyNamespaceQuotaDigests(rows)
		require.Len(t, daily, 1)
		assert.True(t, daily[0].UsedInput.Has(quota.UsedInputPods))
		assert.Equal(t, quota.UnknownUsed(), daily[0].PodsUsed)
		assert.Equal(t, quota.UsedSemanticsPresenceV1, daily[0].UsedSemantics,
			"newly parsed CSV snapshots must carry presence semantics, not legacy zero-value semantics")
	})

	t.Run("cluster empty pods used column keeps row applicable", func(t *testing.T) {
		csvBody := strings.Join([]string{
			"interval_start,interval_end,cluster_quota_name,pods_used",
			"2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,team-a,",
		}, "\n")
		rows, skipped, err := ParseClusterQuotaRows(strings.NewReader(csvBody))
		require.NoError(t, err)
		require.Zero(t, skipped)
		require.Len(t, rows, 1)
		assert.True(t, rows[0].UsedInput.Has(quota.UsedInputPods))
		assert.True(t, rows[0].HasQuotaUsedInput())
		assert.Equal(t, quota.UnknownUsed(), rows[0].PodsUsed)

		daily := DailyClusterQuotaDigests(rows)
		require.Len(t, daily, 1)
		assert.True(t, daily[0].UsedInput.Has(quota.UsedInputPods))
		assert.Equal(t, quota.UnknownUsed(), daily[0].PodsUsed)
		assert.Equal(t, quota.UsedSemanticsPresenceV1, daily[0].UsedSemantics)
	})
}

func namespaceRowWithAllUsed(at time.Time, v quota.UsedValue, mask quota.UsedInputMask) NamespaceRow {
	return NamespaceRow{
		IntervalStart:           at,
		IntervalEnd:             at.Add(time.Hour),
		Namespace:               "app",
		QuotaName:               "compute",
		CPURequestMC:            1000,
		CPULimitMC:              2000,
		MemRequestKiB:           1024,
		MemLimitKiB:             2048,
		CPURequestUsedMC:        v,
		CPULimitUsedMC:          v,
		MemoryRequestUsedBytes:  v,
		MemoryLimitUsedBytes:    v,
		StorageRequestUsedBytes: v,
		PodsUsed:                v,
		ObjectCountUsed:         v,
		UsedInput:               mask,
	}
}

func clusterRowWithAllUsed(at time.Time, v quota.UsedValue, mask quota.UsedInputMask) ClusterQuotaRow {
	return ClusterQuotaRow{
		IntervalStart:           at,
		IntervalEnd:             at.Add(time.Hour),
		ClusterQuotaName:        "team-a",
		CPURequestHardMC:        1000,
		CPULimitHardMC:          2000,
		MemoryRequestHardBytes:  1024,
		MemoryLimitHardBytes:    2048,
		CPURequestUsedMC:        v,
		CPULimitUsedMC:          v,
		MemoryRequestUsedBytes:  v,
		MemoryLimitUsedBytes:    v,
		StorageRequestUsedBytes: v,
		PodsUsed:                v,
		ObjectCountUsed:         v,
		UsedInput:               mask,
	}
}

func assertNamespaceAggUsed(t *testing.T, agg *quotaDigestAgg, want quota.UsedValue) {
	t.Helper()
	require.NotNil(t, agg)
	assert.Equal(t, want, agg.cpuRequestUsed, "CPU request used")
	assert.Equal(t, want, agg.cpuLimitUsed, "CPU limit used")
	assert.Equal(t, want, agg.memoryRequestUsed, "memory request used")
	assert.Equal(t, want, agg.memoryLimitUsed, "memory limit used")
	assert.Equal(t, want, agg.storageRequestUsed, "storage used")
	assert.Equal(t, want, agg.podsUsed, "pods used")
	assert.Equal(t, want, agg.objectCountUsed, "object count used")
}

func assertClusterAggUsed(t *testing.T, agg *clusterQuotaDigestAgg, want quota.UsedValue) {
	t.Helper()
	require.NotNil(t, agg)
	assert.Equal(t, want, agg.cpuRequestUsed, "CPU request used")
	assert.Equal(t, want, agg.cpuLimitUsed, "CPU limit used")
	assert.Equal(t, want, agg.memoryRequestUsed, "memory request used")
	assert.Equal(t, want, agg.memoryLimitUsed, "memory limit used")
	assert.Equal(t, want, agg.storageRequestUsed, "storage used")
	assert.Equal(t, want, agg.podsUsed, "pods used")
	assert.Equal(t, want, agg.objectCountUsed, "object count used")
}

func TestNamespaceQuotaDigestUsedMergePresence(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC)
	key := quotaDigestKey{Namespace: "app", QuotaName: "compute", Date: day}
	unknown := quota.UnknownUsed()
	zero := quota.KnownUsed(0)
	nine := quota.KnownUsed(9)

	cases := []struct {
		name string
		a, b quota.UsedValue
		want quota.UsedValue
	}{
		{"unknown_zero", unknown, zero, unknown},
		{"zero_unknown", zero, unknown, unknown},
		{"unknown_nine", unknown, nine, unknown},
		{"nine_unknown", nine, unknown, unknown},
		{"zero_nine", zero, nine, nine},
		{"nine_zero", nine, zero, nine},
	}
	for _, tc := range cases {
		for _, order := range []struct {
			name          string
			first, second quota.UsedValue
		}{
			{"forward", tc.a, tc.b},
			{"reversed", tc.b, tc.a},
		} {
			t.Run(tc.name+"/"+order.name, func(t *testing.T) {
				rows := []NamespaceRow{
					namespaceRowWithAllUsed(day, order.first, allUsedInput()),
					namespaceRowWithAllUsed(day, order.second, allUsedInput()),
				}
				agg := aggregateNamespaceQuotaDays(rows)[key]
				assertNamespaceAggUsed(t, agg, tc.want)
				assert.Equal(t, allUsedInput(), agg.usedInput)
			})
		}
	}

	t.Run("first row unknown is an observation, not an identity", func(t *testing.T) {
		rows := []NamespaceRow{
			namespaceRowWithAllUsed(day, unknown, quota.UsedInputCPURequest),
			namespaceRowWithAllUsed(day, nine, quota.UsedInputCPURequest),
		}
		agg := aggregateNamespaceQuotaDays(rows)[key]
		assertNamespaceAggUsed(t, agg, unknown)
	})

	t.Run("first row known zero is initialized directly", func(t *testing.T) {
		rows := []NamespaceRow{namespaceRowWithAllUsed(day, zero, allUsedInput())}
		agg := aggregateNamespaceQuotaDays(rows)[key]
		require.NotNil(t, agg)
		assert.True(t, agg.cpuRequestUsed.Known,
			"first-row observed zero must be assigned directly, not merged into an unknown zero-value aggregate")
		assert.Equal(t, zero, agg.cpuRequestUsed)
	})

	t.Run("repeated accumulation is idempotent", func(t *testing.T) {
		for _, v := range []quota.UsedValue{zero, nine, unknown} {
			rows := []NamespaceRow{
				namespaceRowWithAllUsed(day, v, quota.UsedInputCPURequest),
				namespaceRowWithAllUsed(day, v, quota.UsedInputCPURequest),
				namespaceRowWithAllUsed(day, v, quota.UsedInputCPURequest),
			}
			agg := aggregateNamespaceQuotaDays(rows)[key]
			assertNamespaceAggUsed(t, agg, v)
			assert.Equal(t, quota.UsedInputCPURequest, agg.usedInput)
		}
	})

	t.Run("per-resource masks OR while values merge independently", func(t *testing.T) {
		first := namespaceRowWithAllUsed(day, quota.KnownUsed(5), quota.UsedInputCPURequest)
		second := namespaceRowWithAllUsed(day, quota.KnownUsed(7), quota.UsedInputMemoryRequest)
		second.CPURequestUsedMC = unknown
		agg := aggregateNamespaceQuotaDays([]NamespaceRow{first, second})[key]
		require.NotNil(t, agg)
		assert.Equal(t, quota.UsedInputCPURequest.With(quota.UsedInputMemoryRequest), agg.usedInput,
			"mask must be the OR of per-resource inputs, not inferred from values")
		assert.Equal(t, unknown, agg.cpuRequestUsed, "known CPU plus unknown CPU is unknown")
		assert.Equal(t, quota.KnownUsed(7), agg.memoryRequestUsed)
		assert.False(t, agg.usedInput.Has(quota.UsedInputPods))
		assert.False(t, agg.usedInput.Has(quota.UsedInputObjectCount))
	})

	t.Run("multiple quota keys do not poison each other", func(t *testing.T) {
		otherKey := quotaDigestKey{Namespace: "other", QuotaName: "compute", Date: day}
		other := namespaceRowWithAllUsed(day, nine, allUsedInput())
		other.Namespace = "other"
		agg := aggregateNamespaceQuotaDays([]NamespaceRow{
			namespaceRowWithAllUsed(day, unknown, quota.UsedInputCPURequest),
			other,
		})
		assertNamespaceAggUsed(t, agg[key], unknown)
		assert.Equal(t, quota.UsedInputCPURequest, agg[key].usedInput)
		assertNamespaceAggUsed(t, agg[otherKey], nine)
		assert.Equal(t, allUsedInput(), agg[otherKey].usedInput)
	})

	t.Run("snapshot copies presence values, mask, and semantics", func(t *testing.T) {
		rows := []NamespaceRow{namespaceRowWithAllUsed(day, zero, quota.UsedInputCPURequest)}
		snap := aggregateNamespaceQuotaDays(rows)[key].snapshot(key)
		assert.Equal(t, zero, snap.CPURequestUsedMC)
		assert.Equal(t, quota.UsedInputCPURequest, snap.UsedInput)
		assert.Equal(t, quota.UsedSemanticsPresenceV1, snap.UsedSemantics)
	})
}

func TestClusterQuotaDigestUsedMergePresence(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	key := clusterQuotaDigestKey{Name: "team-a", Date: day}
	unknown := quota.UnknownUsed()
	zero := quota.KnownUsed(0)
	nine := quota.KnownUsed(9)

	cases := []struct {
		name string
		a, b quota.UsedValue
		want quota.UsedValue
	}{
		{"unknown_zero", unknown, zero, unknown},
		{"zero_unknown", zero, unknown, unknown},
		{"unknown_nine", unknown, nine, unknown},
		{"nine_unknown", nine, unknown, unknown},
		{"zero_nine", zero, nine, nine},
		{"nine_zero", nine, zero, nine},
	}
	for _, tc := range cases {
		for _, order := range []struct {
			name          string
			first, second quota.UsedValue
		}{
			{"forward", tc.a, tc.b},
			{"reversed", tc.b, tc.a},
		} {
			t.Run(tc.name+"/"+order.name, func(t *testing.T) {
				rows := []ClusterQuotaRow{
					clusterRowWithAllUsed(day, order.first, allUsedInput()),
					clusterRowWithAllUsed(day, order.second, allUsedInput()),
				}
				agg := aggregateClusterQuotaDays(rows)[key]
				assertClusterAggUsed(t, agg, tc.want)
				assert.Equal(t, allUsedInput(), agg.usedInput)
			})
		}
	}

	t.Run("first row unknown is an observation, not an identity", func(t *testing.T) {
		rows := []ClusterQuotaRow{
			clusterRowWithAllUsed(day, unknown, quota.UsedInputCPURequest),
			clusterRowWithAllUsed(day, nine, quota.UsedInputCPURequest),
		}
		agg := aggregateClusterQuotaDays(rows)[key]
		assertClusterAggUsed(t, agg, unknown)
	})

	t.Run("first row known zero is initialized directly", func(t *testing.T) {
		rows := []ClusterQuotaRow{clusterRowWithAllUsed(day, zero, allUsedInput())}
		agg := aggregateClusterQuotaDays(rows)[key]
		require.NotNil(t, agg)
		assert.True(t, agg.cpuRequestUsed.Known,
			"first-row observed zero must be assigned directly, not merged into an unknown zero-value aggregate")
		assert.Equal(t, zero, agg.cpuRequestUsed)
	})

	t.Run("repeated accumulation is idempotent", func(t *testing.T) {
		for _, v := range []quota.UsedValue{zero, nine, unknown} {
			rows := []ClusterQuotaRow{
				clusterRowWithAllUsed(day, v, quota.UsedInputCPURequest),
				clusterRowWithAllUsed(day, v, quota.UsedInputCPURequest),
				clusterRowWithAllUsed(day, v, quota.UsedInputCPURequest),
			}
			agg := aggregateClusterQuotaDays(rows)[key]
			assertClusterAggUsed(t, agg, v)
			assert.Equal(t, quota.UsedInputCPURequest, agg.usedInput)
		}
	})

	t.Run("per-resource masks OR while values merge independently", func(t *testing.T) {
		first := clusterRowWithAllUsed(day, quota.KnownUsed(5), quota.UsedInputCPURequest)
		second := clusterRowWithAllUsed(day, quota.KnownUsed(7), quota.UsedInputMemoryRequest)
		second.CPULimitUsedMC = unknown
		agg := aggregateClusterQuotaDays([]ClusterQuotaRow{first, second})[key]
		require.NotNil(t, agg)
		assert.Equal(t, quota.UsedInputCPURequest.With(quota.UsedInputMemoryRequest), agg.usedInput)
		assert.Equal(t, unknown, agg.cpuLimitUsed, "known CPU limit plus unknown CPU limit is unknown")
		assert.Equal(t, quota.KnownUsed(7), agg.memoryRequestUsed)
		assert.False(t, agg.usedInput.Has(quota.UsedInputStorageRequest))
	})

	t.Run("multiple quota keys do not poison each other", func(t *testing.T) {
		otherKey := clusterQuotaDigestKey{Name: "team-b", Date: day}
		other := clusterRowWithAllUsed(day, nine, allUsedInput())
		other.ClusterQuotaName = "team-b"
		agg := aggregateClusterQuotaDays([]ClusterQuotaRow{
			clusterRowWithAllUsed(day, unknown, quota.UsedInputCPURequest),
			other,
		})
		assertClusterAggUsed(t, agg[key], unknown)
		assert.Equal(t, quota.UsedInputCPURequest, agg[key].usedInput)
		assertClusterAggUsed(t, agg[otherKey], nine)
		assert.Equal(t, allUsedInput(), agg[otherKey].usedInput)
	})

	t.Run("snapshot copies presence values, mask, and semantics", func(t *testing.T) {
		rows := []ClusterQuotaRow{clusterRowWithAllUsed(day, zero, quota.UsedInputCPURequest)}
		snap := aggregateClusterQuotaDays(rows)[key].snapshot(key.Name, key.Date)
		assert.Equal(t, zero, snap.CPURequestUsedMC)
		assert.Equal(t, quota.UsedInputCPURequest, snap.UsedInput)
		assert.Equal(t, quota.UsedSemanticsPresenceV1, snap.UsedSemantics)
	})
}
