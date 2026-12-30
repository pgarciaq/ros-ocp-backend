package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// #1233 Task 5: the legacy daily_namespace_digests quota-used snapshot is
// hidden and unread, so both new snapshot writers store SQL NULL for all four
// used columns. The table is deliberately NOT one of the six fenced quota
// authorities: old binaries bind non-NULL zeroes here and must remain live
// after expand. Quota digest/current/history tables carry the fence controls.
func TestDailyNamespaceDigestQuotaSnapshotNotFenced(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-qup-daily-ns-quarantine"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	// Processor writer: the namespace CSV carries quota used observations.
	// The hidden daily_namespace_digests snapshot must remain NULL; the
	// authoritative quota digest table is the only used-value destination.
	processorCSV := strings.Join([]string{
		"interval_start,interval_end,namespace,quota_name," +
			"cpu_request_namespace_sum,cpu_limit_namespace_sum,cpu_usage_namespace_avg," +
			"memory_request_namespace_sum,memory_limit_namespace_sum,memory_usage_namespace_avg," +
			"cpu_request_namespace_used,cpu_limit_namespace_used," +
			"memory_request_namespace_used,memory_limit_namespace_used",
		"2026-10-25 00:00:00 +0000 UTC,2026-10-25 00:59:59 +0000 UTC,ns-processor,quota-a," +
			"1,2,0.5,1048576,2097152,524288,0.25,0.75,262144,524288",
		"",
	}, "\n")
	require.NoError(t, ingestion.ProcessNamespaceCSVToDigests(
		ctx, pool, strings.NewReader(processorCSV), orgID, cluster))

	// CLI writer: both schedule entry points use the same quarantined SQL.
	// Exercise the all-hours convenience wrapper and the schedule-aware path
	// used by the business-hours digest writer.
	grouped := map[namespace.NamespaceKey][]types.DigestRow{
		{Namespace: "ns-cli"}: {{
			BucketDate: day, CPUUsageP95MC: 100, SampleCount: 24,
		}},
	}
	_, wErr := pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster, grouped)
	require.NoError(t, wErr)
	_, wErr = pgdigest.WriteNamespaceDigestsWithSchedule(
		ctx, pool, orgID, cluster, pgdigest.ScheduleBusinessHours,
		map[namespace.NamespaceKey][]types.DigestRow{
			{Namespace: "ns-cli-bh"}: {{
				BucketDate: day, CPUUsageP95MC: 200, SampleCount: 12,
			}},
		})
	require.NoError(t, wErr)

	for _, tc := range []struct {
		name      string
		namespace string
		schedule  string
	}{
		{name: "processor", namespace: "ns-processor", schedule: "all_hours"},
		{name: "cli", namespace: "ns-cli", schedule: "all_hours"},
		{name: "cli schedule", namespace: "ns-cli-bh", schedule: "business_hours"},
	} {
		t.Run(tc.name+" leaves snapshot NULL", func(t *testing.T) {
			var cpuReq, cpuLim, memReq, memLim *int64
			require.NoError(t, pool.QueryRow(ctx, `
				SELECT cpu_request_used_millicores, cpu_limit_used_millicores,
				       memory_request_used_bytes, memory_limit_used_bytes
				FROM daily_namespace_digests
				WHERE org_id = $1 AND cluster_uuid = $2::uuid
				  AND namespace = $3 AND bucket_date = $4 AND schedule_type = $5`,
				orgID, cluster, tc.namespace, day, tc.schedule).Scan(
				&cpuReq, &cpuLim, &memReq, &memLim))
			assert.Nil(t, cpuReq, "cpu_request_used_millicores")
			assert.Nil(t, cpuLim, "cpu_limit_used_millicores")
			assert.Nil(t, memReq, "memory_request_used_bytes")
			assert.Nil(t, memLim, "memory_limit_used_bytes")
		})
	}

	// The old writers bound zero (and other values) into these columns. These
	// are real INSERT/UPDATE statements, not WHERE FALSE no-ops: they prove the
	// removed quarantine guards would have broken the expand-window contract.
	assertOldSnapshotWriteCompatible(t, ctx, pool, orgID, cluster, day, "ns-old-processor")
	assertOldSnapshotWriteCompatible(t, ctx, pool, orgID, cluster, day, "ns-old-cli")

	// Ordinary non-quota namespace-digest maintenance stays unfenced.
	_, err := pool.Exec(ctx, `
		UPDATE daily_namespace_digests
		SET sample_count = 99, cpu_request_hard_millicores = 1234
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-cli'`,
		orgID, cluster)
	require.NoError(t, err)
	var sampleCount, hard int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT sample_count, cpu_request_hard_millicores FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-cli'`,
		orgID, cluster).Scan(&sampleCount, &hard))
	assert.Equal(t, int64(99), sampleCount)
	assert.Equal(t, int64(1234), hard)

	_, err = pool.Exec(ctx, `
		DELETE FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-cli-bh'`,
		orgID, cluster)
	require.NoError(t, err)
}

func assertOldSnapshotWriteCompatible(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, cluster string, day time.Time, ns string,
) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_namespace_digests (
			bucket_date, org_id, cluster_uuid, namespace, schedule_type,
			cpu_request_p95_mc, sample_count,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes
		) VALUES ($1, $2, $3::uuid, $4, 'all_hours', 100, 24, 0, 0, 0, 0)`,
		day, orgID, cluster, ns)
	require.NoError(t, err)

	// The old conflict path is likewise accepted. It updates only an ordinary
	// column and leaves the legacy hidden values alone.
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_namespace_digests (
			bucket_date, org_id, cluster_uuid, namespace, schedule_type,
			cpu_request_p95_mc, sample_count,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes
		) VALUES ($1, $2, $3::uuid, $4, 'all_hours', 100, 24, 0, 0, 0, 0)
		ON CONFLICT (org_id, cluster_uuid, namespace, bucket_date, schedule_type)
		DO UPDATE SET sample_count = EXCLUDED.sample_count`,
		day, orgID, cluster, ns)
	require.NoError(t, err)

	// An old UPDATE of the hidden snapshot is compatible even when the row
	// originated from a compliant writer.
	_, err = pool.Exec(ctx, `
		UPDATE daily_namespace_digests
		SET cpu_request_used_millicores = 0
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-cli'`,
		orgID, cluster)
	require.NoError(t, err)

	var count int
	var cpuUsed int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(max(cpu_request_used_millicores), -1)
		FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3`,
		orgID, cluster, ns).Scan(&count, &cpuUsed))
	assert.Equal(t, 1, count)
	assert.Zero(t, cpuUsed, "old writer literal zero remains readable")

	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used_millicores FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-cli'`,
		orgID, cluster).Scan(&cpuUsed))
	assert.Zero(t, cpuUsed)
}

// #1233 Task 6: the released CLI digest path must read and write the same
// presence semantics as the processor. The pre-fix behavior these tests
// exclude is the COALESCE(...,0) read plus GREATEST(COALESCE(...)) write: an
// omitted CSV cell or legacy zero became an observed zero, and a marker could
// be upgraded without its values and input mask.

func qupAllUsedMask() quota.UsedInputMask {
	return quota.UsedInputCPURequest.
		With(quota.UsedInputCPULimit).
		With(quota.UsedInputMemoryRequest).
		With(quota.UsedInputMemoryLimit).
		With(quota.UsedInputStorageRequest).
		With(quota.UsedInputPods).
		With(quota.UsedInputObjectCount)
}

func qupPtr64(v int64) *int64 { return &v }

func qupReadNamespaceSnapshot(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, ns, quotaName string, day time.Time,
) quota.NamespaceQuotaSnapshot {
	t.Helper()
	rows, err := pgdigest.ReadNamespaceQuotaDigests(ctx, pool, orgID, testutil.TestClusterUUID, day, day)
	require.NoError(t, err)
	for _, row := range rows {
		if row.Namespace == ns && row.QuotaName == quotaName {
			return row
		}
	}
	t.Fatalf("namespace quota digest %s/%s not found", ns, quotaName)
	return quota.NamespaceQuotaSnapshot{}
}

func qupReadClusterSnapshot(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, cluster, quotaName string, day time.Time,
) quota.ClusterQuotaSnapshot {
	t.Helper()
	rows, err := pgdigest.ReadClusterQuotaDigests(ctx, pool, orgID, cluster, day, day)
	require.NoError(t, err)
	for _, row := range rows {
		if row.ClusterQuotaName == quotaName {
			return row
		}
	}
	t.Fatalf("cluster quota digest %s not found", quotaName)
	return quota.ClusterQuotaSnapshot{}
}

type qupStoredUsed struct {
	values    [7]*int64
	semantics int16
	mask      int16
}

func qupReadNamespaceStoredUsed(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, ns, quotaName string, day time.Time,
) qupStoredUsed {
	t.Helper()
	var got qupStoredUsed
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_limit_used,
		       memory_request_used, memory_limit_used,
		       storage_request_used, pods_used, object_count_used,
		       used_semantics, used_input_mask
		FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
		  AND quota_name = $4 AND report_date = $5`,
		orgID, testutil.TestClusterUUID, ns, quotaName, day).Scan(
		&got.values[0], &got.values[1], &got.values[2], &got.values[3],
		&got.values[4], &got.values[5], &got.values[6],
		&got.semantics, &got.mask))
	return got
}

func qupReadClusterStoredUsed(
	t *testing.T, ctx context.Context, pool *pgxpool.Pool,
	orgID, cluster, quotaName string, day time.Time,
) qupStoredUsed {
	t.Helper()
	var got qupStoredUsed
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_limit_used,
		       memory_request_used, memory_limit_used,
		       storage_request_used, pods_used, object_count_used,
		       used_semantics, used_input_mask
		FROM daily_cluster_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = $3
		  AND report_date = $4`,
		orgID, cluster, quotaName, day).Scan(
		&got.values[0], &got.values[1], &got.values[2], &got.values[3],
		&got.values[4], &got.values[5], &got.values[6],
		&got.semantics, &got.mask))
	return got
}

func qupAssertStoredUsed(
	t *testing.T, got qupStoredUsed,
	want [7]*int64, wantMask quota.UsedInputMask,
) {
	t.Helper()
	for i := range want {
		switch {
		case want[i] == nil:
			assert.Nil(t, got.values[i], "used column %d must stay NULL", i)
		case got.values[i] == nil:
			t.Fatalf("used column %d: got NULL, want %d", i, *want[i])
		default:
			assert.Equal(t, *want[i], *got.values[i], "used column %d", i)
		}
	}
	assert.Equal(t, int16(quota.UsedSemanticsPresenceV1), got.semantics)
	assert.Equal(t, wantMask.Int16(), got.mask)
}

func qupAssertUsedValues(
	t *testing.T, got [7]quota.UsedValue, want [7]quota.UsedValue,
) {
	t.Helper()
	for i := range want {
		assert.Equal(t, want[i], got[i], "used value %d", i)
	}
}

func TestQuotaDigestPresence_NamespaceRoundTripMergeAndMask(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-qup-cli-ns-roundtrip"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	all := qupAllUsedMask()

	first := quota.NamespaceQuotaSnapshot{
		Namespace: "ns-a", QuotaName: "quota-a", LastObservedAt: day,
		CPURequestHardMC:        1000,
		CPULimitHardMC:          2000,
		MemoryRequestHardBytes:  0,
		MemoryLimitHardBytes:    4 << 30,
		StorageRequestHardBytes: 5 << 30,
		PodsHard:                10,
		CPURequestUsedMC:        quota.KnownUsed(100),
		CPULimitUsedMC:          quota.UnknownUsed(),
		MemoryRequestUsedBytes:  quota.KnownUsed(0),
		MemoryLimitUsedBytes:    quota.KnownUsed(3 << 30),
		StorageRequestUsedBytes: quota.UnknownUsed(),
		PodsUsed:                quota.KnownUsed(0),
		ObjectCountUsed:         quota.KnownUsed(1),
		UsedInput:               all,
	}
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{first}))

	qupAssertStoredUsed(t, qupReadNamespaceStoredUsed(t, ctx, pool, orgID, "ns-a", "quota-a", day),
		[7]*int64{qupPtr64(100), nil, qupPtr64(0), qupPtr64(3 << 30), nil, qupPtr64(0), qupPtr64(1)},
		all)

	got := qupReadNamespaceSnapshot(t, ctx, pool, orgID, "ns-a", "quota-a", day)
	assert.Equal(t, quota.UsedSemanticsPresenceV1, got.UsedSemantics)
	assert.Equal(t, all, got.UsedInput)
	qupAssertUsedValues(t, [7]quota.UsedValue{
		got.CPURequestUsedMC, got.CPULimitUsedMC, got.MemoryRequestUsedBytes,
		got.MemoryLimitUsedBytes, got.StorageRequestUsedBytes, got.PodsUsed, got.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(100), quota.UnknownUsed(), quota.KnownUsed(0),
		quota.KnownUsed(3 << 30), quota.UnknownUsed(), quota.KnownUsed(0), quota.KnownUsed(1),
	})

	second := quota.NamespaceQuotaSnapshot{
		Namespace: "ns-a", QuotaName: "quota-a", LastObservedAt: day,
		CPURequestHardMC:        1000,
		CPULimitHardMC:          2000,
		MemoryRequestHardBytes:  0,
		MemoryLimitHardBytes:    4 << 30,
		StorageRequestHardBytes: 5 << 30,
		PodsHard:                10,
		CPURequestUsedMC:        quota.KnownUsed(50),
		CPULimitUsedMC:          quota.UnknownUsed(),
		MemoryRequestUsedBytes:  quota.KnownUsed(0),
		MemoryLimitUsedBytes:    quota.KnownUsed(4 << 30),
		StorageRequestUsedBytes: quota.UnknownUsed(),
		PodsUsed:                quota.KnownUsed(7),
		ObjectCountUsed:         quota.KnownUsed(3),
		UsedInput:               all.With(quota.UsedInputStorageRequest),
	}
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{second}))
	wantMerged := [7]*int64{
		qupPtr64(100), nil, qupPtr64(0), qupPtr64(4 << 30), nil, qupPtr64(7), qupPtr64(3),
	}
	qupAssertStoredUsed(t, qupReadNamespaceStoredUsed(t, ctx, pool, orgID, "ns-a", "quota-a", day),
		wantMerged, all)

	// A repeated delivery is idempotent for values and mask.
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{second}))
	qupAssertStoredUsed(t, qupReadNamespaceStoredUsed(t, ctx, pool, orgID, "ns-a", "quota-a", day),
		wantMerged, all)

	got = qupReadNamespaceSnapshot(t, ctx, pool, orgID, "ns-a", "quota-a", day)
	qupAssertUsedValues(t, [7]quota.UsedValue{
		got.CPURequestUsedMC, got.CPULimitUsedMC, got.MemoryRequestUsedBytes,
		got.MemoryLimitUsedBytes, got.StorageRequestUsedBytes, got.PodsUsed, got.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(100), quota.UnknownUsed(), quota.KnownUsed(0),
		quota.KnownUsed(4 << 30), quota.UnknownUsed(), quota.KnownUsed(7), quota.KnownUsed(3),
	})
}

func TestQuotaDigestPresence_MergeBothOrdersAndRepeatedUpserts(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-qup-cli-merge-orders"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	all := qupAllUsedMask()

	a := quota.NamespaceQuotaSnapshot{
		QuotaName: "quota-a", LastObservedAt: day,
		CPURequestUsedMC:        quota.KnownUsed(10),
		CPULimitUsedMC:          quota.KnownUsed(0),
		MemoryRequestUsedBytes:  quota.UnknownUsed(),
		MemoryLimitUsedBytes:    quota.KnownUsed(1),
		StorageRequestUsedBytes: quota.KnownUsed(5),
		PodsUsed:                quota.UnknownUsed(),
		ObjectCountUsed:         quota.KnownUsed(0),
		UsedInput:               all,
	}
	b := quota.NamespaceQuotaSnapshot{
		QuotaName: "quota-a", LastObservedAt: day,
		CPURequestUsedMC:        quota.KnownUsed(20),
		CPULimitUsedMC:          quota.UnknownUsed(),
		MemoryRequestUsedBytes:  quota.KnownUsed(7),
		MemoryLimitUsedBytes:    quota.KnownUsed(2),
		StorageRequestUsedBytes: quota.UnknownUsed(),
		PodsUsed:                quota.UnknownUsed(),
		ObjectCountUsed:         quota.KnownUsed(0),
		UsedInput: quota.UsedInputCPURequest.
			With(quota.UsedInputMemoryRequest).
			With(quota.UsedInputMemoryLimit).
			With(quota.UsedInputObjectCount),
	}
	want := [7]*int64{qupPtr64(20), nil, nil, qupPtr64(2), nil, nil, qupPtr64(0)}

	// The same pair is delivered in opposite orders on distinct keys, then
	// repeated. Merge must be order-independent and idempotent.
	a.Namespace, b.Namespace = "ns-ab", "ns-ab"
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{a}))
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{b}))
	a.Namespace, b.Namespace = "ns-ba", "ns-ba"
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{b}))
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{a}))
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{a}))
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.NamespaceQuotaSnapshot{b}))

	for _, ns := range []string{"ns-ab", "ns-ba"} {
		qupAssertStoredUsed(t, qupReadNamespaceStoredUsed(t, ctx, pool, orgID, ns, "quota-a", day),
			want, all)
		got := qupReadNamespaceSnapshot(t, ctx, pool, orgID, ns, "quota-a", day)
		qupAssertUsedValues(t, [7]quota.UsedValue{
			got.CPURequestUsedMC, got.CPULimitUsedMC, got.MemoryRequestUsedBytes,
			got.MemoryLimitUsedBytes, got.StorageRequestUsedBytes, got.PodsUsed, got.ObjectCountUsed,
		}, [7]quota.UsedValue{
			quota.KnownUsed(20), quota.UnknownUsed(), quota.UnknownUsed(),
			quota.KnownUsed(2), quota.UnknownUsed(), quota.UnknownUsed(), quota.KnownUsed(0),
		})
	}
}

func TestQuotaDigestPresence_ClusterRoundTripMergeAndLegacyReads(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-qup-cli-cluster-roundtrip"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	all := qupAllUsedMask()

	first := quota.ClusterQuotaSnapshot{
		ClusterQuotaName: "crq-a", Namespaces: "ns-a,ns-b", LastObservedAt: day,
		CPURequestHardMC:        1000,
		CPULimitHardMC:          2000,
		MemoryRequestHardBytes:  1 << 30,
		MemoryLimitHardBytes:    2 << 30,
		StorageRequestHardBytes: 3 << 30,
		PodsHard:                20,
		ObjectCountHard:         30,
		CPURequestUsedMC:        quota.KnownUsed(0),
		CPULimitUsedMC:          quota.KnownUsed(10),
		MemoryRequestUsedBytes:  quota.UnknownUsed(),
		MemoryLimitUsedBytes:    quota.KnownUsed(1 << 30),
		StorageRequestUsedBytes: quota.KnownUsed(0),
		PodsUsed:                quota.UnknownUsed(),
		ObjectCountUsed:         quota.KnownUsed(2),
		UsedInput:               all,
	}
	require.NoError(t, pgdigest.WriteClusterQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.ClusterQuotaSnapshot{first}))
	qupAssertStoredUsed(t, qupReadClusterStoredUsed(t, ctx, pool, orgID, cluster, "crq-a", day),
		[7]*int64{qupPtr64(0), qupPtr64(10), nil, qupPtr64(1 << 30), qupPtr64(0), nil, qupPtr64(2)},
		all)

	second := first
	second.Namespaces = ""
	second.CPURequestUsedMC = quota.KnownUsed(5)
	second.CPULimitUsedMC = quota.UnknownUsed()
	second.MemoryRequestUsedBytes = quota.KnownUsed(7)
	second.MemoryLimitUsedBytes = quota.KnownUsed(2 << 30)
	second.StorageRequestUsedBytes = quota.UnknownUsed()
	second.PodsUsed = quota.KnownUsed(4)
	second.ObjectCountUsed = quota.KnownUsed(1)
	second.UsedInput = quota.UsedInputCPURequest.
		With(quota.UsedInputMemoryRequest).
		With(quota.UsedInputMemoryLimit).
		With(quota.UsedInputPods)
	require.NoError(t, pgdigest.WriteClusterQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.ClusterQuotaSnapshot{second}))
	require.NoError(t, pgdigest.WriteClusterQuotaDigests(ctx, pool, orgID, cluster,
		[]quota.ClusterQuotaSnapshot{second}))

	want := [7]*int64{qupPtr64(5), nil, nil, qupPtr64(2 << 30), nil, nil, qupPtr64(2)}
	qupAssertStoredUsed(t, qupReadClusterStoredUsed(t, ctx, pool, orgID, cluster, "crq-a", day),
		want, all)
	got := qupReadClusterSnapshot(t, ctx, pool, orgID, cluster, "crq-a", day)
	assert.Equal(t, "ns-a,ns-b", got.Namespaces, "empty second namespace list keeps the first")
	qupAssertUsedValues(t, [7]quota.UsedValue{
		got.CPURequestUsedMC, got.CPULimitUsedMC, got.MemoryRequestUsedBytes,
		got.MemoryLimitUsedBytes, got.StorageRequestUsedBytes, got.PodsUsed, got.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(5), quota.UnknownUsed(), quota.UnknownUsed(),
		quota.KnownUsed(2 << 30), quota.UnknownUsed(), quota.UnknownUsed(), quota.KnownUsed(2),
	})

	// Legacy cluster rows: positive is usable; zero and NULL are unknown.
	// Seed in the expand-phase window; raw marker-0 writes are rejected once
	// the fence is active.
	legacyOrg := "org-qup-cli-cluster-legacy"
	testutil.EnsureInactiveQuotaUsedWriterFence(t, pool)
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date,
			cpu_request_used, cpu_limit_used, memory_request_used, memory_limit_used,
			storage_request_used, pods_used, object_count_used
		) VALUES ($1, $2::uuid, 'crq-legacy', $3, 11, 0, NULL, 22, 0, NULL, 33)`,
		legacyOrg, cluster, day)
	require.NoError(t, err)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	legacy := qupReadClusterSnapshot(t, ctx, pool, legacyOrg, cluster, "crq-legacy", day)
	assert.Equal(t, quota.UsedSemanticsLegacy, legacy.UsedSemantics)
	assert.Equal(t, quota.UsedInputMask(0), legacy.UsedInput)
	qupAssertUsedValues(t, [7]quota.UsedValue{
		legacy.CPURequestUsedMC, legacy.CPULimitUsedMC, legacy.MemoryRequestUsedBytes,
		legacy.MemoryLimitUsedBytes, legacy.StorageRequestUsedBytes, legacy.PodsUsed, legacy.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(11), quota.UnknownUsed(), quota.UnknownUsed(),
		quota.KnownUsed(22), quota.UnknownUsed(), quota.UnknownUsed(), quota.KnownUsed(33),
	})

	// The cluster upsert has the same marker transition and legacy-positive
	// applicability rule as the namespace path; an incoming marker-1 row must
	// not launder legacy zero/NULL into observed zero.
	upgrade := quota.ClusterQuotaSnapshot{
		ClusterQuotaName: "crq-legacy", LastObservedAt: day,
		CPURequestUsedMC:        quota.KnownUsed(50),
		CPULimitUsedMC:          quota.KnownUsed(5),
		MemoryRequestUsedBytes:  quota.KnownUsed(0),
		MemoryLimitUsedBytes:    quota.UnknownUsed(),
		StorageRequestUsedBytes: quota.UnknownUsed(),
		PodsUsed:                quota.UnknownUsed(),
		ObjectCountUsed:         quota.UnknownUsed(),
		UsedInput: quota.UsedInputCPULimit.
			With(quota.UsedInputMemoryRequest),
	}
	require.NoError(t, pgdigest.WriteClusterQuotaDigests(ctx, pool, legacyOrg, cluster,
		[]quota.ClusterQuotaSnapshot{upgrade}))
	wantMask := quota.UsedInputCPURequest.
		With(quota.UsedInputCPULimit).
		With(quota.UsedInputMemoryRequest).
		With(quota.UsedInputMemoryLimit).
		With(quota.UsedInputObjectCount)
	qupAssertStoredUsed(t, qupReadClusterStoredUsed(t, ctx, pool, legacyOrg, cluster, "crq-legacy", day),
		[7]*int64{qupPtr64(50), nil, nil, nil, nil, nil, nil}, wantMask)
	got = qupReadClusterSnapshot(t, ctx, pool, legacyOrg, cluster, "crq-legacy", day)
	qupAssertUsedValues(t, [7]quota.UsedValue{
		got.CPURequestUsedMC, got.CPULimitUsedMC, got.MemoryRequestUsedBytes,
		got.MemoryLimitUsedBytes, got.StorageRequestUsedBytes, got.PodsUsed, got.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(50), quota.UnknownUsed(), quota.UnknownUsed(),
		quota.UnknownUsed(), quota.UnknownUsed(), quota.UnknownUsed(), quota.UnknownUsed(),
	})
}

func TestQuotaDigestPresence_LegacyNamespaceReadsAndMarkerUpgrade(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	legacyOrg := "org-qup-cli-ns-legacy"

	// Seed through the legacy fixture while the fence is inactive: marker 0,
	// mask 0, with positive, zero, and NULL observations side by side.
	testutil.SeedNamespaceQuotaDigest(t, pool, testutil.NamespaceQuotaDigestRow{
		ReportDate: day, OrgID: legacyOrg, ClusterUUID: cluster,
		Namespace: "ns-legacy", QuotaName: "quota-legacy",
		CPURequestUsed: qupPtr64(11), CPULimitUsed: qupPtr64(0),
		MemoryRequestUsed: nil, MemoryLimitUsed: qupPtr64(22),
		StorageRequestUsed: qupPtr64(0), PodsUsed: nil, ObjectCountUsed: qupPtr64(33),
	})
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	legacy := qupReadNamespaceSnapshot(t, ctx, pool, legacyOrg, "ns-legacy", "quota-legacy", day)
	assert.Equal(t, quota.UsedSemanticsLegacy, legacy.UsedSemantics)
	assert.Equal(t, quota.UsedInputMask(0), legacy.UsedInput,
		"marker-0 masks stay zero; positive values do not invent input bits")
	qupAssertUsedValues(t, [7]quota.UsedValue{
		legacy.CPURequestUsedMC, legacy.CPULimitUsedMC, legacy.MemoryRequestUsedBytes,
		legacy.MemoryLimitUsedBytes, legacy.StorageRequestUsedBytes, legacy.PodsUsed, legacy.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(11), quota.UnknownUsed(), quota.UnknownUsed(),
		quota.KnownUsed(22), quota.UnknownUsed(), quota.UnknownUsed(), quota.KnownUsed(33),
	})

	// Marker 0 -> 1 transition. Legacy positive CPU request remains usable and
	// contributes its applicability bit; legacy zero/NULL stay unknown and
	// cannot be laundered into an observed zero by a new write.
	upgrade := quota.NamespaceQuotaSnapshot{
		Namespace: "ns-legacy", QuotaName: "quota-legacy", LastObservedAt: day,
		CPURequestUsedMC:        quota.KnownUsed(50),
		CPULimitUsedMC:          quota.KnownUsed(5),
		MemoryRequestUsedBytes:  quota.KnownUsed(0),
		MemoryLimitUsedBytes:    quota.UnknownUsed(),
		StorageRequestUsedBytes: quota.UnknownUsed(),
		PodsUsed:                quota.UnknownUsed(),
		ObjectCountUsed:         quota.UnknownUsed(),
		UsedInput: quota.UsedInputCPULimit.
			With(quota.UsedInputMemoryRequest),
	}
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, legacyOrg, cluster,
		[]quota.NamespaceQuotaSnapshot{upgrade}))
	wantMask := quota.UsedInputCPURequest.
		With(quota.UsedInputCPULimit).
		With(quota.UsedInputMemoryRequest).
		With(quota.UsedInputMemoryLimit).
		With(quota.UsedInputObjectCount)
	qupAssertStoredUsed(t, qupReadNamespaceStoredUsed(t, ctx, pool, legacyOrg, "ns-legacy", "quota-legacy", day),
		[7]*int64{qupPtr64(50), nil, nil, nil, nil, nil, nil}, wantMask)
	got := qupReadNamespaceSnapshot(t, ctx, pool, legacyOrg, "ns-legacy", "quota-legacy", day)
	qupAssertUsedValues(t, [7]quota.UsedValue{
		got.CPURequestUsedMC, got.CPULimitUsedMC, got.MemoryRequestUsedBytes,
		got.MemoryLimitUsedBytes, got.StorageRequestUsedBytes, got.PodsUsed, got.ObjectCountUsed,
	}, [7]quota.UsedValue{
		quota.KnownUsed(50), quota.UnknownUsed(), quota.UnknownUsed(),
		quota.UnknownUsed(), quota.UnknownUsed(), quota.UnknownUsed(), quota.UnknownUsed(),
	})
}

func t9AttestedDeleteCurrent(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `SELECT set_config('ros.quota_used_writer', 'v1', TRUE)`)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, statement, args...)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

// The CLI persistence path discovers current keys in its write transaction
// and passes them to the shared pgrec writers. A snapshot-existing key must be
// updated only; a concurrent delete is a conflict, never an upsert that
// resurrects the row.
func TestQuotaCLIPersistence_SnapshotExistingNeverResurrects(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()

	t.Run("namespace", func(t *testing.T) {
		orgID, clusterUUID := "org-t9-cli-delete-ns", uuid.NewString()
		require.NoError(t, pgrec.EnsureAccountCluster(ctx, pool, orgID, clusterUUID,
			time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)))
		rec := quota.QuotaRec{
			OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: "ns-a", QuotaName: "quota-a",
			Snapshot: quota.NamespaceQuotaSnapshot{
				Namespace: "ns-a", QuotaName: "quota-a",
				CPURequestHardMC: 1000, CPURequestUsedMC: quota.KnownUsed(100),
				UsedSemantics: quota.UsedSemanticsPresenceV1,
				UsedInput:     quota.UsedInputCPURequest,
			},
			Recommended:        quota.QuotaResourceBundle{CPURequestMillicores: 110},
			RecommendationType: quota.QuotaRecTypeTighten,
			RiskLevel:          quota.QuotaRiskLow,
			NotificationCodes:  []int16{},
		}
		require.NoError(t, pgrec.WriteQuotaRecommendations(ctx, pool, []quota.QuotaRec{rec}))

		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		existing, err := pgrec.QueryNamespaceQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		require.NoError(t, err)
		require.Len(t, existing, 1)

		t9AttestedDeleteCurrent(t, pool, `
			DELETE FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-a' AND quota_name='quota-a'`,
			orgID, clusterUUID)
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		err = pgrec.WriteQuotaRecommendationsTx(ctx, tx, []quota.QuotaRec{rec}, existing, nil)
		require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
		assert.Contains(t, err.Error(), "disappeared after snapshot")
		require.NoError(t, tx.Rollback(ctx))

		var rows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&rows))
		assert.Zero(t, rows, "snapshot-existing CLI key must not be reinserted")
	})

	t.Run("cluster", func(t *testing.T) {
		orgID, clusterUUID := "org-t9-cli-delete-crq", uuid.NewString()
		require.NoError(t, pgrec.EnsureAccountCluster(ctx, pool, orgID, clusterUUID,
			time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)))
		rec := quota.ClusterQuotaRec{
			OrgID: orgID, ClusterUUID: clusterUUID,
			ClusterQuotaName: "crq-a", Namespaces: "ns-a",
			Snapshot: quota.ClusterQuotaSnapshot{
				ClusterQuotaName: "crq-a", Namespaces: "ns-a",
				CPURequestHardMC: 2000, CPURequestUsedMC: quota.KnownUsed(200),
				UsedSemantics: quota.UsedSemanticsPresenceV1,
				UsedInput:     quota.UsedInputCPURequest,
			},
			Recommended:        quota.QuotaResourceBundle{CPURequestMillicores: 220},
			RecommendationType: quota.QuotaRecTypeTighten,
			RiskLevel:          quota.QuotaRiskLow,
			NotificationCodes:  []int16{},
		}
		require.NoError(t, pgrec.WriteClusterQuotaRecommendations(ctx, pool, []quota.ClusterQuotaRec{rec}))

		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		existing, err := pgrec.QueryClusterQuotaRecommendationKeys(ctx, tx, orgID, clusterUUID)
		require.NoError(t, err)
		require.Len(t, existing, 1)

		t9AttestedDeleteCurrent(t, pool, `
			DELETE FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-a'`,
			orgID, clusterUUID)
		require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
		err = pgrec.WriteClusterQuotaRecommendationsTx(ctx, tx, []quota.ClusterQuotaRec{rec}, existing, nil)
		require.ErrorIs(t, err, pgrec.ErrQuotaCurrentConflict)
		assert.Contains(t, err.Error(), "disappeared after snapshot")
		require.NoError(t, tx.Rollback(ctx))

		var rows int
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT COUNT(*) FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).Scan(&rows))
		assert.Zero(t, rows, "snapshot-existing CLI key must not be reinserted")
	})
}

func TestQuotaDigestPresence_WritesRequireFence(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-qup-cli-fence-required"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)

	nsRows := []quota.NamespaceQuotaSnapshot{{
		Namespace: "ns-a", QuotaName: "quota-a", LastObservedAt: day,
		CPURequestUsedMC: quota.KnownUsed(1),
	}}
	clRows := []quota.ClusterQuotaSnapshot{{
		ClusterQuotaName: "crq-a", LastObservedAt: day,
		CPURequestUsedMC: quota.KnownUsed(1),
	}}
	err := pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster, nsRows)
	require.Error(t, err)
	assert.True(t, errors.Is(err, pgfence.ErrFenceInactive), "namespace write: %v", err)
	err = pgdigest.WriteClusterQuotaDigests(ctx, pool, orgID, cluster, clRows)
	require.Error(t, err)
	assert.True(t, errors.Is(err, pgfence.ErrFenceInactive), "cluster write: %v", err)
	// Empty writes stay no-ops even while the fence is inactive.
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster, nil))
	require.NoError(t, pgdigest.WriteClusterQuotaDigests(ctx, pool, orgID, cluster, nil))

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, pgdigest.WriteNamespaceQuotaDigests(ctx, pool, orgID, cluster, nsRows))
	require.NoError(t, pgdigest.WriteClusterQuotaDigests(ctx, pool, orgID, cluster, clRows))

	// Raw unattested DML is rejected once the fence is active, even for the
	// rows the writer just created; this is the statement guard, not an
	// application fallback.
	_, err = pool.Exec(ctx, `
		DELETE FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, cluster)
	require.Error(t, err)
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "expected PgError, got %T: %v", err, err)
	assert.Equal(t, "42501", pgErr.Code)

	_, err = pool.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date, cpu_request_used
		) VALUES ($1, $2::uuid, 'crq-raw', $3, 1)`, orgID, cluster, day)
	require.Error(t, err)
	require.True(t, errors.As(err, &pgErr), "expected PgError, got %T: %v", err, err)
	assert.Equal(t, "42501", pgErr.Code)
}
