package ingestion

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// #1233 Task 5 regression tests. The pre-fix behavior these exclude is the
// legacy GREATEST(COALESCE(used, 0)) merge: a missing/empty observation became
// a fabricated zero, a legacy zero became an observed zero, and a marker could
// be upgraded independently of the values it describes.

var qupUsedColumns = [7]string{
	"cpu_request_used",
	"cpu_limit_used",
	"memory_request_used",
	"memory_limit_used",
	"storage_request_used",
	"pods_used",
	"object_count_used",
}

type qupUsedState struct {
	values    [7]*int64
	semantics int16
	mask      int16
}

func qupPtr(v int64) *int64 { return &v }

func qupAllUsedMask() quota.UsedInputMask {
	return quota.UsedInputCPURequest.
		With(quota.UsedInputCPULimit).
		With(quota.UsedInputMemoryRequest).
		With(quota.UsedInputMemoryLimit).
		With(quota.UsedInputStorageRequest).
		With(quota.UsedInputPods).
		With(quota.UsedInputObjectCount)
}

func qupUnknownUsed() [7]quota.UsedValue {
	return [7]quota.UsedValue{}
}

func qupSetNamespaceUsed(agg *namespaceQuotaDigestAgg, values [7]quota.UsedValue, mask quota.UsedInputMask) {
	agg.initialized = true
	agg.usedInput = mask
	agg.cpuRequestUsed = values[0]
	agg.cpuLimitUsed = values[1]
	agg.memoryRequestUsed = values[2]
	agg.memoryLimitUsed = values[3]
	agg.storageRequestUsed = values[4]
	agg.podsUsed = values[5]
	agg.objectCountUsed = values[6]
}

func qupSetClusterUsed(agg *clusterQuotaDigestAgg, values [7]quota.UsedValue, mask quota.UsedInputMask) {
	agg.initialized = true
	agg.usedInput = mask
	agg.cpuRequestUsed = values[0]
	agg.cpuLimitUsed = values[1]
	agg.memoryRequestUsed = values[2]
	agg.memoryLimitUsed = values[3]
	agg.storageRequestUsed = values[4]
	agg.podsUsed = values[5]
	agg.objectCountUsed = values[6]
}

func qupSeedNamespaceLegacy(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, ns string, day time.Time, values [7]*int64) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			cpu_limit_hard, cpu_limit_used,
			memory_request_hard, memory_request_used,
			memory_limit_hard, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used
		) VALUES (
			$1, $2::uuid, $3, $4, $5,
			0, $6, 0, $7, 0, $8, 0, $9, 0, $10, 0, $11, 0, $12
		)`,
		orgID, cluster, ns, "quota-a", day,
		values[0], values[1], values[2], values[3], values[4], values[5], values[6])
	require.NoError(t, err)
}

func qupSeedClusterLegacy(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, quotaName string, day time.Time, values [7]*int64) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			cpu_limit_hard, cpu_limit_used,
			memory_request_hard, memory_request_used,
			memory_limit_hard, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used
		) VALUES (
			$1, $2::uuid, $3, $4,
			0, $5, 0, $6, 0, $7, 0, $8, 0, $9, 0, $10, 0, $11
		)`,
		orgID, cluster, quotaName, day,
		values[0], values[1], values[2], values[3], values[4], values[5], values[6])
	require.NoError(t, err)
}

func qupReadNamespaceUsed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, ns string, day time.Time) qupUsedState {
	t.Helper()
	var got qupUsedState
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_limit_used,
		       memory_request_used, memory_limit_used,
		       storage_request_used, pods_used, object_count_used,
		       used_semantics, used_input_mask
		FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
		  AND quota_name = 'quota-a' AND report_date = $4`,
		orgID, cluster, ns, day).Scan(
		&got.values[0], &got.values[1], &got.values[2], &got.values[3],
		&got.values[4], &got.values[5], &got.values[6],
		&got.semantics, &got.mask))
	return got
}

func qupReadClusterUsed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, quotaName string, day time.Time) qupUsedState {
	t.Helper()
	var got qupUsedState
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_limit_used,
		       memory_request_used, memory_limit_used,
		       storage_request_used, pods_used, object_count_used,
		       used_semantics, used_input_mask
		FROM daily_cluster_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND cluster_quota_name = $3 AND report_date = $4`,
		orgID, cluster, quotaName, day).Scan(
		&got.values[0], &got.values[1], &got.values[2], &got.values[3],
		&got.values[4], &got.values[5], &got.values[6],
		&got.semantics, &got.mask))
	return got
}

func qupRequireUsed(t *testing.T, got qupUsedState, want [7]*int64, semantics, mask int16) {
	t.Helper()
	for i := range qupUsedColumns {
		if want[i] == nil {
			assert.Nilf(t, got.values[i], "%s must be SQL NULL (unknown)", qupUsedColumns[i])
			continue
		}
		if assert.NotNilf(t, got.values[i], "%s must be present", qupUsedColumns[i]) {
			assert.Equalf(t, *want[i], *got.values[i], "%s", qupUsedColumns[i])
		}
	}
	assert.Equal(t, semantics, got.semantics, "used_semantics")
	assert.Equal(t, mask, got.mask, "used_input_mask")
}

func qupSQLValue(v *int64) string {
	if v == nil {
		return "NULL"
	}
	return strconv.FormatInt(*v, 10)
}

// qupInstallAtomicUpdateGuard proves the conflict path exposes one complete
// marker/value/mask tuple. An implementation that upgrades the marker first
// and merges values (or the mask) in a later UPDATE is rejected by this row
// trigger's first intermediate tuple.
func qupInstallAtomicUpdateGuard(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table string, want [7]*int64, mask int16) {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	fn := "qup_atomic_fn_" + suffix
	trigger := "qup_atomic_tr_" + suffix
	checks := []string{
		"NEW.used_semantics IS DISTINCT FROM 1",
		fmt.Sprintf("NEW.used_input_mask IS DISTINCT FROM %d", mask),
	}
	for i, col := range qupUsedColumns {
		checks = append(checks, fmt.Sprintf("NEW.%s IS DISTINCT FROM %s", col, qupSQLValue(want[i])))
	}
	_, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			IF %s THEN
				RAISE EXCEPTION 'non-atomic quota used tuple on %%: marker=%% mask=%%',
					TG_TABLE_NAME, NEW.used_semantics, NEW.used_input_mask;
			END IF;
			RETURN NEW;
		END
		$fn$`, fn, strings.Join(checks, " OR ")))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, fmt.Sprintf(`
		CREATE TRIGGER %s AFTER UPDATE ON %s
		FOR EACH ROW EXECUTE FUNCTION %s()`, trigger, table, fn))
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, trigger, table))
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
	})
}

func qupRequirePGCode(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var pgErr *pgconn.PgError
	require.True(t, errors.As(err, &pgErr), "expected *pgconn.PgError, got %T: %v", err, err)
	require.Equal(t, "42501", pgErr.Code, "SQLSTATE: %s", pgErr.Message)
}

func qupStagingColumns(mask quota.UsedInputMask, ns string, used [7]string) ([]string, []string) {
	header := []string{
		"interval_start", "interval_end", "namespace", "quota_name",
		"cpu_request_namespace_sum", "cpu_limit_namespace_sum", "cpu_usage_namespace_avg",
		"memory_request_namespace_sum", "memory_limit_namespace_sum",
		"memory_usage_namespace_avg", "memory_usage_namespace_max", "memory_usage_namespace_min",
		"storage_request_namespace_hard", "pods_namespace_hard", "object_count_namespace_hard",
	}
	values := []string{
		"2026-10-25 00:00:00 +0000 UTC", "2026-10-25 00:59:59 +0000 UTC", ns, "quota-a",
		"1", "1", "0.5",
		"1048576", "2097152",
		"524288", "524288", "524288",
		"1000", "20", "30",
	}
	optional := []struct {
		bit    quota.UsedInputMask
		column string
		value  string
	}{
		{quota.UsedInputCPURequest, "cpu_request_namespace_used", used[0]},
		{quota.UsedInputCPULimit, "cpu_limit_namespace_used", used[1]},
		{quota.UsedInputMemoryRequest, "memory_request_namespace_used", used[2]},
		{quota.UsedInputMemoryLimit, "memory_limit_namespace_used", used[3]},
		{quota.UsedInputStorageRequest, "storage_request_namespace_used", used[4]},
		{quota.UsedInputPods, "pods_namespace_used", used[5]},
		{quota.UsedInputObjectCount, "object_count_namespace_used", used[6]},
	}
	for _, col := range optional {
		if mask.Has(col.bit) {
			header = append(header, col.column)
			values = append(values, col.value)
		}
	}
	return header, values
}

func qupStagingHeader(mask quota.UsedInputMask) string {
	header, _ := qupStagingColumns(mask, "", [7]string{})
	return strings.Join(header, ",") + "\n"
}

func qupStagingRow(mask quota.UsedInputMask, ns string, used [7]string) string {
	_, values := qupStagingColumns(mask, ns, used)
	return strings.Join(values, ",") + "\n"
}

func qupReadStagedUsed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, ns string) qupUsedState {
	t.Helper()
	var got qupUsedState
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used_mc, cpu_limit_used_mc,
		       memory_request_used_bytes, memory_limit_used_bytes,
		       storage_request_used_bytes, pods_used, object_count_used,
		       0, used_input_mask
		FROM namespace_metric_samples_staging
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3`,
		orgID, cluster, ns).Scan(
		&got.values[0], &got.values[1], &got.values[2], &got.values[3],
		&got.values[4], &got.values[5], &got.values[6],
		&got.semantics, &got.mask))
	return got
}

func TestNamespaceStagedSampleScanPreservesNullAndZero(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-qup-stage-scan"
	cluster := uuid.NewString()
	runID := uuid.NewString()
	mask := qupAllUsedMask()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO namespace_metric_samples_staging (
					run_id, manifest_id, org_id, cluster_uuid, namespace,
					bucket_date, schedule_type, interval_start,
					cpu_request_used_mc, cpu_limit_used_mc,
					memory_request_used_bytes, memory_limit_used_bytes,
					storage_request_used_bytes, pods_used, object_count_used,
					used_input_mask
				) VALUES (
					$1, 'manifest-qup-scan', $2, $3::uuid, 'ns-scan',
					DATE '2026-10-25', 'all_hours', TIMESTAMPTZ '2026-10-25 00:00:00+00',
					NULL, 0, NULL, 123, NULL, 5, NULL, $4
				)`, runID, orgID, cluster, mask.Int16())
			return err
		}))

	rows, err := pool.Query(ctx, `
		SELECT `+stagedNamespaceSampleColumns+`
		FROM namespace_metric_samples_staging
		WHERE run_id = $1`, runID)
	require.NoError(t, err)
	defer rows.Close()
	require.True(t, rows.Next(), "the staged fixture row must be readable")
	key, row, err := scanStagedNamespaceSample(rows)
	require.NoError(t, err)
	require.False(t, rows.Next(), "exactly one staged row is expected")
	require.NoError(t, rows.Err())

	assert.Equal(t, orgID, key.OrgID)
	assert.Equal(t, "ns-scan", key.Namespace)
	assert.Equal(t, ScheduleTypeAllHours, key.ScheduleType)
	assert.Equal(t, quota.UnknownUsed(), row.CPURequestUsedMC)
	assert.Equal(t, quota.KnownUsed(0), row.CPULimitUsedMC)
	assert.Equal(t, quota.UnknownUsed(), row.MemoryRequestUsedBytes)
	assert.Equal(t, quota.KnownUsed(123), row.MemoryLimitUsedBytes)
	assert.Equal(t, quota.UnknownUsed(), row.StorageRequestUsedBytes)
	assert.Equal(t, quota.KnownUsed(5), row.PodsUsed)
	assert.Equal(t, quota.UnknownUsed(), row.ObjectCountUsed)
	assert.Equal(t, mask, row.UsedInput)
}

func TestNamespaceQuotaUsedStagingPresence(t *testing.T) {
	t.Run("empty zero missing and positive cells", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-stage-cells"
		cluster := uuid.NewString()

		t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "1")
		config.ResetForTest()
		t.Cleanup(config.ResetForTest)
		batch, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, orgID, cluster, "manifest-qup-stage-cells")
		require.NoError(t, err)

		allUsed := qupUnknownUsed()
		allUsed[0] = quota.KnownUsed(0) // unused field placeholder keeps the array explicit
		_ = allUsed
		// Present columns: empty CPU-request, explicit-zero CPU-limit,
		// positive memory-request, empty memory-limit, explicit-zero storage,
		// positive pods, empty object count.
		mixed := [7]string{"", "0", "1048576", "", "0", "7", ""}
		_, err = batch.AddFile(ctx, strings.NewReader(qupStagingHeader(qupAllUsedMask())+qupStagingRow(qupAllUsedMask(), "ns-mixed", mixed)))
		require.NoError(t, err)
		// All columns are present, so every applicability bit is set even
		// though three cells were empty.
		assert.Equal(t, qupAllUsedMask().Int16(), qupReadStagedUsed(t, ctx, pool, orgID, cluster, "ns-mixed").mask)
		qupRequireUsed(t, qupReadStagedUsed(t, ctx, pool, orgID, cluster, "ns-mixed"),
			[7]*int64{nil, qupPtr(0), qupPtr(1048576), nil, qupPtr(0), qupPtr(7), nil}, 0, qupAllUsedMask().Int16())
		assert.Empty(t, batch.quotaAggs, "the staging boundary must flush and clear quotaAggs")

		// This header omits CPU-limit, memory-limit and object-count used
		// columns. They must stay NULL with their bits clear; present
		// positive cells must retain their distinct values and bits.
		const missingMask = quota.UsedInputCPURequest | quota.UsedInputMemoryRequest |
			quota.UsedInputStorageRequest | quota.UsedInputPods
		missing := [7]string{"2.5", "", "2097152", "", "123", "4", ""}
		_, err = batch.AddFile(ctx, strings.NewReader(qupStagingHeader(missingMask)+qupStagingRow(missingMask, "ns-missing", missing)))
		require.NoError(t, err)
		qupRequireUsed(t, qupReadStagedUsed(t, ctx, pool, orgID, cluster, "ns-missing"),
			[7]*int64{qupPtr(2500), nil, qupPtr(2097152), nil, qupPtr(123), qupPtr(4), nil}, 0, int16(missingMask))
	})

	t.Run("staged and in-memory portions absorb unknown in both orders", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-stage-boundary"
		cluster := uuid.NewString()
		day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)

		t.Setenv("ROS_INGEST_FLUSH_BATCH_SIZE", "2")
		config.ResetForTest()
		t.Cleanup(config.ResetForTest)
		batch, err := newNamespaceDigestBatchForWriterTest(t, ctx, pool, orgID, cluster, "manifest-qup-stage-boundary")
		require.NoError(t, err)

		// Two keys cross the threshold: ns-forward and ns-reverse are both
		// flushed to staging. The former carries unknown, the latter known.
		header := qupStagingHeader(qupAllUsedMask())
		fileA := header +
			qupStagingRow(qupAllUsedMask(), "ns-forward", [7]string{"", "", "", "", "", "", ""}) +
			qupStagingRow(qupAllUsedMask(), "ns-reverse", [7]string{"9", "", "", "", "", "", ""})
		_, err = batch.AddFile(ctx, strings.NewReader(fileA))
		require.NoError(t, err)
		require.NotZero(t, batch.digestBatchesStaged)
		assert.Empty(t, batch.quotaAggs)

		// The remainder is in memory only: known for ns-forward, unknown
		// for ns-reverse. Neither order may heal to the known value.
		fileB := header +
			qupStagingRow(qupAllUsedMask(), "ns-forward", [7]string{"4", "", "", "", "", "", ""}) +
			qupStagingRow(qupAllUsedMask(), "ns-reverse", [7]string{"", "", "", "", "", "", ""})
		_, err = batch.AddFile(ctx, strings.NewReader(fileB))
		require.NoError(t, err)
		require.NoError(t, flushNamespaceDigestBatchForWriterTest(t, ctx, batch))

		for _, ns := range []string{"ns-forward", "ns-reverse"} {
			got := qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, ns, day)
			assert.Nilf(t, got.values[0], "%s: unknown is absorbing across the staging boundary", ns)
			assert.Equal(t, int16(1), got.semantics)
			assert.Equal(t, qupAllUsedMask().Int16(), got.mask)
		}
	})
}

func TestQuotaAggregateFirstRowInitializesUsed(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		aggs := make(map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg)
		cluster := uuid.NewString()
		first := NamespaceMetricRow{
			Namespace: "ns-a", QuotaName: "quota-a",
			CPURequestUsedMC: quota.KnownUsed(0),
			UsedInput:        quota.UsedInputCPURequest,
		}
		second := NamespaceMetricRow{
			Namespace: "ns-a", QuotaName: "quota-a",
			CPURequestUsedMC: quota.KnownUsed(7),
			UsedInput:        quota.UsedInputCPURequest,
		}
		accumulateNamespaceQuotaRow(aggs, first, "org-a", cluster)
		accumulateNamespaceQuotaRow(aggs, second, "org-a", cluster)
		require.Len(t, aggs, 1)
		for _, agg := range aggs {
			assert.Equal(t, quota.KnownUsed(7), agg.cpuRequestUsed,
				"the first observed zero must initialize directly; merging it into zero-value unknown would poison the aggregate")
		}
	})

	t.Run("cluster", func(t *testing.T) {
		groups := make(map[clusterQuotaDigestKey]*clusterQuotaDigestAgg)
		cluster := uuid.NewString()
		first := ClusterQuotaMetricRow{
			ClusterQuotaName: "crq-a",
			ObjectCountUsed:  quota.KnownUsed(0),
			UsedInput:        quota.UsedInputObjectCount,
		}
		second := ClusterQuotaMetricRow{
			ClusterQuotaName: "crq-a",
			ObjectCountUsed:  quota.KnownUsed(9),
			UsedInput:        quota.UsedInputObjectCount,
		}
		addClusterQuotaRowToGroups(groups, first, "org-a", cluster)
		addClusterQuotaRowToGroups(groups, second, "org-a", cluster)
		require.Len(t, groups, 1)
		for _, agg := range groups {
			assert.Equal(t, quota.KnownUsed(9), agg.objectCountUsed,
				"the first observed zero must initialize directly; merging it into zero-value unknown would poison the aggregate")
		}
	})
}

func TestNamespaceQuotaApplicabilityWithEmptyUsedInput(t *testing.T) {
	t.Run("namespace gate uses input presence not numeric zero", func(t *testing.T) {
		presentEmpty := NamespaceMetricRow{
			Namespace: "ns-a", QuotaName: "quota-a",
			UsedInput: quota.UsedInputPods,
			PodsUsed:  quota.UnknownUsed(),
		}
		assert.True(t, presentEmpty.HasQuotaUsedInput())
		assert.True(t, namespaceRowHasQuotaHardOrUsed(presentEmpty),
			"a present-but-empty used column is applicable quota data")

		absent := NamespaceMetricRow{Namespace: "ns-a", QuotaName: "quota-a"}
		assert.False(t, absent.HasQuotaUsedInput())
		assert.False(t, namespaceRowHasQuotaHardOrUsed(absent),
			"no hard and no used-input bit remains non-applicable")

		aggs := make(map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg)
		accumulateNamespaceQuotaRow(aggs, presentEmpty, "org-a", uuid.NewString())
		require.Len(t, aggs, 1)
		for _, agg := range aggs {
			assert.Equal(t, quota.UsedInputPods, agg.usedInput)
			assert.Equal(t, quota.UnknownUsed(), agg.podsUsed)
		}
		accumulateNamespaceQuotaRow(aggs, absent, "org-a", uuid.NewString())
		assert.Len(t, aggs, 1, "a non-applicable row must not create a quota aggregate")
	})

	t.Run("cluster accumulator keeps present-empty used input", func(t *testing.T) {
		row := ClusterQuotaMetricRow{
			ClusterQuotaName: "crq-a",
			UsedInput:        quota.UsedInputObjectCount,
			ObjectCountUsed:  quota.UnknownUsed(),
		}
		groups := make(map[clusterQuotaDigestKey]*clusterQuotaDigestAgg)
		addClusterQuotaRowToGroups(groups, row, "org-a", uuid.NewString())
		require.Len(t, groups, 1)
		for _, agg := range groups {
			assert.Equal(t, quota.UsedInputObjectCount, agg.usedInput)
			assert.Equal(t, quota.UnknownUsed(), agg.objectCountUsed)
		}

		// A named ClusterResourceQuota with no used columns still carries
		// hard/capacity identity; it must not be dropped by a used-value gate.
		plain := ClusterQuotaMetricRow{ClusterQuotaName: "crq-b"}
		addClusterQuotaRowToGroups(groups, plain, "org-a", uuid.NewString())
		assert.Len(t, groups, 2)
	})
}

func TestNamespaceQuotaDigestUpsertUsedMergePresence(t *testing.T) {
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)

	t.Run("legacy generation transitions atomically", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-ns-legacy"
		cluster := uuid.NewString()
		qupSeedNamespaceLegacy(t, ctx, pool, orgID, cluster, "ns-a", day,
			[7]*int64{qupPtr(10), qupPtr(0), nil, qupPtr(20), qupPtr(30), nil, qupPtr(0)})
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		incoming := [7]quota.UsedValue{
			quota.KnownUsed(0), quota.KnownUsed(7), quota.KnownUsed(9),
			quota.KnownUsed(25), quota.KnownUsed(20), quota.KnownUsed(0), quota.KnownUsed(0),
		}
		mask := qupAllUsedMask()
		want := [7]*int64{qupPtr(10), nil, nil, qupPtr(25), qupPtr(30), nil, nil}
		qupInstallAtomicUpdateGuard(t, ctx, pool, "daily_namespace_quota_digests", want, mask.Int16())

		agg := &namespaceQuotaDigestAgg{key: namespaceQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, namespace: "ns-a", quotaName: "quota-a", reportDate: day,
		}}
		qupSetNamespaceUsed(agg, incoming, mask)
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, agg))
		qupRequireUsed(t, qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day), want, 1, mask.Int16())

		// A corrected upload is idempotent once unknown has won.
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, agg))
		qupRequireUsed(t, qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day), want, 1, mask.Int16())
	})

	t.Run("presence zero positive and unknown merge in both orders", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-ns-presence"
		cluster := uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		mask := qupAllUsedMask()

		first := &namespaceQuotaDigestAgg{key: namespaceQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, namespace: "ns-a", quotaName: "quota-a", reportDate: day,
		}}
		qupSetNamespaceUsed(first, [7]quota.UsedValue{
			quota.KnownUsed(0), quota.KnownUsed(0), quota.KnownUsed(10),
			quota.KnownUsed(10), quota.UnknownUsed(), quota.KnownUsed(5), quota.KnownUsed(0),
		}, mask)
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, first))
		qupRequireUsed(t, qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day),
			[7]*int64{qupPtr(0), qupPtr(0), qupPtr(10), qupPtr(10), nil, qupPtr(5), qupPtr(0)}, 1, mask.Int16())

		second := &namespaceQuotaDigestAgg{key: first.key}
		qupSetNamespaceUsed(second, [7]quota.UsedValue{
			quota.KnownUsed(0), quota.KnownUsed(7), quota.KnownUsed(0),
			quota.UnknownUsed(), quota.KnownUsed(3), quota.UnknownUsed(), quota.KnownUsed(0),
		}, mask)
		want := [7]*int64{qupPtr(0), qupPtr(7), qupPtr(10), nil, nil, nil, qupPtr(0)}
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, second))
		qupRequireUsed(t, qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day), want, 1, mask.Int16())
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, second))
		qupRequireUsed(t, qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day), want, 1, mask.Int16())
	})

	t.Run("mask bits union independently", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-ns-mask"
		cluster := uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		key := namespaceQuotaDigestKey{orgID: orgID, clusterUUID: cluster, namespace: "ns-a", quotaName: "quota-a", reportDate: day}

		first := &namespaceQuotaDigestAgg{key: key}
		firstValues := qupUnknownUsed()
		firstValues[0] = quota.KnownUsed(1)
		qupSetNamespaceUsed(first, firstValues, quota.UsedInputCPURequest)
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, first))
		got := qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day)
		assert.Equal(t, int16(quota.UsedInputCPURequest), got.mask)

		second := &namespaceQuotaDigestAgg{key: key}
		secondValues := qupUnknownUsed()
		secondValues[2] = quota.KnownUsed(2)
		qupSetNamespaceUsed(second, secondValues, quota.UsedInputMemoryRequest)
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, second))
		got = qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day)
		assert.Equal(t, int16(quota.UsedInputCPURequest|quota.UsedInputMemoryRequest), got.mask,
			"CPU presence must not fabricate the memory bit, and memory must not clear CPU")
		assert.Nil(t, got.values[0], "an absent CPU-used column is unknown, not an observation")
		assert.Nil(t, got.values[2], "unknown is absorbing across the two upserts")
	})
}

func TestClusterQuotaDigestUpsertUsedMergePresence(t *testing.T) {
	day := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)

	t.Run("legacy generation transitions atomically", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-cl-legacy"
		cluster := uuid.NewString()
		qupSeedClusterLegacy(t, ctx, pool, orgID, cluster, "crq-a", day,
			[7]*int64{qupPtr(11), qupPtr(0), nil, qupPtr(21), qupPtr(31), nil, qupPtr(0)})
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		incoming := [7]quota.UsedValue{
			quota.KnownUsed(1), quota.KnownUsed(8), quota.KnownUsed(10),
			quota.KnownUsed(26), quota.KnownUsed(21), quota.KnownUsed(0), quota.KnownUsed(0),
		}
		mask := qupAllUsedMask()
		want := [7]*int64{qupPtr(11), nil, nil, qupPtr(26), qupPtr(31), nil, nil}
		qupInstallAtomicUpdateGuard(t, ctx, pool, "daily_cluster_quota_digests", want, mask.Int16())

		agg := &clusterQuotaDigestAgg{key: clusterQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, clusterQuotaName: "crq-a", reportDate: day,
		}}
		qupSetClusterUsed(agg, incoming, mask)
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, agg))
		qupRequireUsed(t, qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day), want, 1, mask.Int16())
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, agg))
		qupRequireUsed(t, qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day), want, 1, mask.Int16())
	})

	t.Run("presence zero positive and unknown merge in both orders", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-cl-presence"
		cluster := uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		mask := qupAllUsedMask()
		key := clusterQuotaDigestKey{orgID: orgID, clusterUUID: cluster, clusterQuotaName: "crq-a", reportDate: day}

		first := &clusterQuotaDigestAgg{key: key}
		qupSetClusterUsed(first, [7]quota.UsedValue{
			quota.KnownUsed(0), quota.KnownUsed(0), quota.KnownUsed(12),
			quota.KnownUsed(12), quota.UnknownUsed(), quota.KnownUsed(6), quota.KnownUsed(0),
		}, mask)
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, first))

		second := &clusterQuotaDigestAgg{key: key}
		qupSetClusterUsed(second, [7]quota.UsedValue{
			quota.KnownUsed(0), quota.KnownUsed(9), quota.KnownUsed(0),
			quota.UnknownUsed(), quota.KnownUsed(4), quota.UnknownUsed(), quota.KnownUsed(0),
		}, mask)
		want := [7]*int64{qupPtr(0), qupPtr(9), qupPtr(12), nil, nil, nil, qupPtr(0)}
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, second))
		qupRequireUsed(t, qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day), want, 1, mask.Int16())
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, second))
		qupRequireUsed(t, qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day), want, 1, mask.Int16())
	})

	t.Run("mask bits union independently", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID := "org-qup-cl-mask"
		cluster := uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		key := clusterQuotaDigestKey{orgID: orgID, clusterUUID: cluster, clusterQuotaName: "crq-a", reportDate: day}

		first := &clusterQuotaDigestAgg{key: key}
		firstValues := qupUnknownUsed()
		firstValues[1] = quota.KnownUsed(3)
		qupSetClusterUsed(first, firstValues, quota.UsedInputCPULimit)
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, first))

		second := &clusterQuotaDigestAgg{key: key}
		secondValues := qupUnknownUsed()
		secondValues[5] = quota.KnownUsed(8)
		qupSetClusterUsed(second, secondValues, quota.UsedInputPods)
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, second))

		got := qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day)
		assert.Equal(t, int16(quota.UsedInputCPULimit|quota.UsedInputPods), got.mask)
		assert.Nil(t, got.values[1])
		assert.Nil(t, got.values[5])
	})
}

var qupLegacyPositiveCases = []struct {
	name  string
	bit   quota.UsedInputMask
	value int64
}{
	{name: "cpu_request", bit: quota.UsedInputCPURequest, value: 11},
	{name: "cpu_limit", bit: quota.UsedInputCPULimit, value: 22},
	{name: "memory_request", bit: quota.UsedInputMemoryRequest, value: 33},
	{name: "memory_limit", bit: quota.UsedInputMemoryLimit, value: 44},
	{name: "storage_request", bit: quota.UsedInputStorageRequest, value: 55},
	{name: "pods", bit: quota.UsedInputPods, value: 66},
	{name: "object_count", bit: quota.UsedInputObjectCount, value: 77},
}

// qupLegacyPositiveFixture makes exactly one resource legacy-positive. Every
// other resource is legacy zero, NULL, or negative, and the incoming mask has
// one unrelated bit. This separates legacy applicability from value merging:
// the positive value must become SQL NULL, but its resource bit must survive
// the marker-1 transition. The incoming bit must survive as well.
func qupLegacyPositiveFixture(target int) ([7]*int64, quota.UsedInputMask) {
	var values [7]*int64
	for i := range values {
		switch (i + target) % 3 {
		case 0:
			values[i] = nil
		case 1:
			values[i] = qupPtr(0)
		case 2:
			values[i] = qupPtr(-int64(101 + i))
		}
	}
	values[target] = qupPtr(qupLegacyPositiveCases[target].value)
	incomingBit := qupLegacyPositiveCases[(target+1)%len(qupLegacyPositiveCases)].bit
	return values, incomingBit
}

func qupRequireNamespaceHardZero(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, ns, quotaName string, day time.Time) {
	t.Helper()
	var ok bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_hard IS NOT DISTINCT FROM 0
		   AND cpu_limit_hard IS NOT DISTINCT FROM 0
		   AND memory_request_hard IS NOT DISTINCT FROM 0
		   AND memory_limit_hard IS NOT DISTINCT FROM 0
		   AND storage_request_hard IS NOT DISTINCT FROM 0
		   AND pods_hard IS NOT DISTINCT FROM 0
		   AND object_count_hard IS NOT DISTINCT FROM 0
		FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
		  AND quota_name = $4 AND report_date = $5`,
		orgID, cluster, ns, quotaName, day).Scan(&ok))
	require.True(t, ok, "all namespace hard columns must remain explicit zero")
}

func qupRequireClusterHardZero(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, cluster, quotaName string, day time.Time) {
	t.Helper()
	var ok bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_hard IS NOT DISTINCT FROM 0
		   AND cpu_limit_hard IS NOT DISTINCT FROM 0
		   AND memory_request_hard IS NOT DISTINCT FROM 0
		   AND memory_limit_hard IS NOT DISTINCT FROM 0
		   AND storage_request_hard IS NOT DISTINCT FROM 0
		   AND pods_hard IS NOT DISTINCT FROM 0
		   AND object_count_hard IS NOT DISTINCT FROM 0
		FROM daily_cluster_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND cluster_quota_name = $3 AND report_date = $4`,
		orgID, cluster, quotaName, day).Scan(&ok))
	require.True(t, ok, "all cluster hard columns must remain explicit zero")
}

func TestNamespaceQuotaDigestLegacyPositiveMaskTransition(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

	for i, tc := range qupLegacyPositiveCases {
		t.Run(tc.name, func(t *testing.T) {
			pool := testutil.SetupTestDB(t)
			orgID := fmt.Sprintf("org-qup-ns-legacy-mask-%d", i)
			cluster := uuid.NewString()
			legacyValues, incomingBit := qupLegacyPositiveFixture(i)
			qupSeedNamespaceLegacy(t, ctx, pool, orgID, cluster, "ns-a", day, legacyValues)
			require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

			agg := &namespaceQuotaDigestAgg{key: namespaceQuotaDigestKey{
				orgID: orgID, clusterUUID: cluster, namespace: "ns-a", quotaName: "quota-a", reportDate: day,
			}}
			qupSetNamespaceUsed(agg, qupUnknownUsed(), incomingBit)
			wantMask := (tc.bit | incomingBit).Int16()

			require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, agg))
			got := qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day)
			qupRequireUsed(t, got, [7]*int64{}, 1, wantMask)
			qupRequireNamespaceHardZero(t, ctx, pool, orgID, cluster, "ns-a", "quota-a", day)

			// Retrying the same presence write is idempotent: the derived bit
			// and the unrelated incoming bit are both retained.
			require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, agg))
			got = qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-a", day)
			qupRequireUsed(t, got, [7]*int64{}, 1, wantMask)
			qupRequireNamespaceHardZero(t, ctx, pool, orgID, cluster, "ns-a", "quota-a", day)
		})
	}
}

func TestClusterQuotaDigestLegacyPositiveMaskTransition(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

	for i, tc := range qupLegacyPositiveCases {
		t.Run(tc.name, func(t *testing.T) {
			pool := testutil.SetupTestDB(t)
			orgID := fmt.Sprintf("org-qup-cl-legacy-mask-%d", i)
			cluster := uuid.NewString()
			legacyValues, incomingBit := qupLegacyPositiveFixture(i)
			qupSeedClusterLegacy(t, ctx, pool, orgID, cluster, "crq-a", day, legacyValues)
			require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

			agg := &clusterQuotaDigestAgg{key: clusterQuotaDigestKey{
				orgID: orgID, clusterUUID: cluster, clusterQuotaName: "crq-a", reportDate: day,
			}}
			qupSetClusterUsed(agg, qupUnknownUsed(), incomingBit)
			wantMask := (tc.bit | incomingBit).Int16()

			require.NoError(t, upsertClusterQuotaDigest(ctx, pool, agg))
			got := qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day)
			qupRequireUsed(t, got, [7]*int64{}, 1, wantMask)
			qupRequireClusterHardZero(t, ctx, pool, orgID, cluster, "crq-a", day)

			// Retrying the same presence write is idempotent: the derived bit
			// and the unrelated incoming bit are both retained.
			require.NoError(t, upsertClusterQuotaDigest(ctx, pool, agg))
			got = qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-a", day)
			qupRequireUsed(t, got, [7]*int64{}, 1, wantMask)
			qupRequireClusterHardZero(t, ctx, pool, orgID, cluster, "crq-a", day)
		})
	}
}

func TestQuotaDigestWritersRequireActiveFence(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)

	t.Run("namespace", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		orgID := "org-qup-ns-fence"
		cluster := uuid.NewString()
		qupSeedNamespaceLegacy(t, ctx, pool, orgID, cluster, "ns-old", day,
			[7]*int64{qupPtr(1), nil, nil, nil, nil, nil, nil})

		agg := &namespaceQuotaDigestAgg{key: namespaceQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, namespace: "ns-new", quotaName: "quota-a", reportDate: day,
		}}
		qupSetNamespaceUsed(agg, [7]quota.UsedValue{quota.KnownUsed(2)}, quota.UsedInputCPURequest)
		err := upsertNamespaceQuotaDigest(ctx, pool, agg)
		require.ErrorIs(t, err, pgfence.ErrFenceInactive)
		var count int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND namespace = 'ns-new'`, orgID).Scan(&count))
		assert.Zero(t, count, "a failed fence check must abort before DML")

		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		require.NoError(t, upsertNamespaceQuotaDigest(ctx, pool, agg))

		// An old writer still emits marker-0/default state. Once active, the
		// statement guard rejects its INSERT with 42501.
		_, err = pool.Exec(ctx, `
			INSERT INTO daily_namespace_quota_digests (
				org_id, cluster_uuid, namespace, quota_name, report_date, cpu_request_used
			) VALUES ($1, $2::uuid, 'ns-old-writer', 'quota-a', $3, 5)`, orgID, cluster, day)
		qupRequirePGCode(t, err)
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND namespace = 'ns-old-writer'`, orgID).Scan(&count))
		assert.Zero(t, count)

		// Updating either a legacy row or a marker-1 row without attestation
		// is rejected too.
		for _, ns := range []string{"ns-old", "ns-new"} {
			_, err = pool.Exec(ctx, `
				UPDATE daily_namespace_quota_digests SET cpu_request_used = 99
				WHERE org_id = $1 AND namespace = $2`, orgID, ns)
			qupRequirePGCode(t, err)
		}
	})

	t.Run("cluster", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		orgID := "org-qup-cl-fence"
		cluster := uuid.NewString()
		qupSeedClusterLegacy(t, ctx, pool, orgID, cluster, "crq-old", day,
			[7]*int64{qupPtr(1), nil, nil, nil, nil, nil, nil})

		agg := &clusterQuotaDigestAgg{key: clusterQuotaDigestKey{
			orgID: orgID, clusterUUID: cluster, clusterQuotaName: "crq-new", reportDate: day,
		}}
		qupSetClusterUsed(agg, [7]quota.UsedValue{quota.KnownUsed(2)}, quota.UsedInputCPURequest)
		err := upsertClusterQuotaDigest(ctx, pool, agg)
		require.ErrorIs(t, err, pgfence.ErrFenceInactive)
		var count int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM daily_cluster_quota_digests WHERE org_id = $1 AND cluster_quota_name = 'crq-new'`, orgID).Scan(&count))
		assert.Zero(t, count)

		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
		require.NoError(t, upsertClusterQuotaDigest(ctx, pool, agg))

		_, err = pool.Exec(ctx, `
			INSERT INTO daily_cluster_quota_digests (
				org_id, cluster_uuid, cluster_quota_name, report_date, cpu_request_used
			) VALUES ($1, $2::uuid, 'crq-old-writer', $3, 5)`, orgID, cluster, day)
		qupRequirePGCode(t, err)
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM daily_cluster_quota_digests WHERE org_id = $1 AND cluster_quota_name = 'crq-old-writer'`, orgID).Scan(&count))
		assert.Zero(t, count)

		for _, name := range []string{"crq-old", "crq-new"} {
			_, err = pool.Exec(ctx, `
				UPDATE daily_cluster_quota_digests SET cpu_request_used = 99
				WHERE org_id = $1 AND cluster_quota_name = $2`, orgID, name)
			qupRequirePGCode(t, err)
		}
	})
}

func TestLegacyQuotaWriterPreActivationStaysMarkerZero(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-qup-legacy-writer"
	cluster := uuid.NewString()
	day := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)

	qupSeedNamespaceLegacy(t, ctx, pool, orgID, cluster, "ns-old", day,
		[7]*int64{qupPtr(5), qupPtr(0), nil, nil, nil, nil, nil})
	qupSeedClusterLegacy(t, ctx, pool, orgID, cluster, "crq-old", day,
		[7]*int64{qupPtr(6), qupPtr(0), nil, nil, nil, nil, nil})

	_, err := pool.Exec(ctx, `
		UPDATE daily_namespace_quota_digests SET cpu_request_used = 7
		WHERE org_id = $1 AND namespace = 'ns-old'`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE daily_cluster_quota_digests SET cpu_request_used = 8
		WHERE org_id = $1 AND cluster_quota_name = 'crq-old'`, orgID)
	require.NoError(t, err)

	nsState := qupReadNamespaceUsed(t, ctx, pool, orgID, cluster, "ns-old", day)
	qupRequireUsed(t, nsState, [7]*int64{qupPtr(7), qupPtr(0), nil, nil, nil, nil, nil}, 0, 0)
	clState := qupReadClusterUsed(t, ctx, pool, orgID, cluster, "crq-old", day)
	qupRequireUsed(t, clState, [7]*int64{qupPtr(8), qupPtr(0), nil, nil, nil, nil, nil}, 0, 0)
}
