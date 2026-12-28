package ingestion

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	libcsv "github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgschema"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// ClusterQuotaMetricRow is a parsed ClusterResourceQuota CSV row (librobne/csv.ClusterQuotaRow).
type ClusterQuotaMetricRow = libcsv.ClusterQuotaRow

// forEachClusterQuotaCSVRow parses cluster-quota CSV rows one at a time without
// retaining a full-slice copy. Processor ingest uses this; ParseClusterQuotaCSVRows
// collects from it for tests.
func forEachClusterQuotaCSVRow(ctx context.Context, r io.Reader, fn func(ClusterQuotaMetricRow) error) (int, error) {
	count := 0
	skipped, err := libcsv.ForEachClusterQuota(ctx, r, func(row libcsv.ClusterQuotaRow) error {
		if err := fn(row); err != nil {
			return err
		}
		count++
		return nil
	})
	if skipped > 0 {
		metrics.IncCSVRowsSkipped("cluster-quota", skipped)
		logging.GetLogger().Warnf("ParseClusterQuotaCSVRows: skipped %d malformed or invalid rows", skipped)
	}
	return count, err
}

// ParseClusterQuotaCSVRows parses cluster ResourceQuota CSV rows.
// Processor ingest uses forEachClusterQuotaCSVRow; this collector is for tests
// and callers that still want a slice. Empty names are dropped. Bad
// timestamps/numbers are skipped.
func ParseClusterQuotaCSVRows(r io.Reader) ([]ClusterQuotaMetricRow, error) {
	var rows []ClusterQuotaMetricRow
	_, err := forEachClusterQuotaCSVRow(context.Background(), r, func(row ClusterQuotaMetricRow) error {
		rows = append(rows, row)
		return nil
	})
	return rows, err
}

type clusterQuotaDigestKey struct {
	orgID            string
	clusterUUID      string
	clusterQuotaName string
	reportDate       time.Time
}

type clusterQuotaDigestAgg struct {
	key                clusterQuotaDigestKey
	initialized        bool
	usedInput          quota.UsedInputMask
	cpuRequestHard     int64
	cpuRequestUsed     quota.UsedValue
	cpuLimitHard       int64
	cpuLimitUsed       quota.UsedValue
	memoryRequestHard  int64
	memoryRequestUsed  quota.UsedValue
	memoryLimitHard    int64
	memoryLimitUsed    quota.UsedValue
	storageRequestHard int64
	storageRequestUsed quota.UsedValue
	podsHard           int64
	podsUsed           quota.UsedValue
	objectCountHard    int64
	objectCountUsed    quota.UsedValue
	namespaces         string
}

func addClusterQuotaRowToGroups(out map[clusterQuotaDigestKey]*clusterQuotaDigestAgg, row ClusterQuotaMetricRow, orgID, clusterUUID string) {
	reportDate := time.Date(row.IntervalEnd.Year(), row.IntervalEnd.Month(), row.IntervalEnd.Day(), 0, 0, 0, 0, time.UTC)
	key := clusterQuotaDigestKey{
		orgID:            orgID,
		clusterUUID:      clusterUUID,
		clusterQuotaName: row.ClusterQuotaName,
		reportDate:       reportDate,
	}
	agg, ok := out[key]
	if !ok {
		agg = &clusterQuotaDigestAgg{key: key}
		out[key] = agg
	}
	if !agg.initialized {
		agg.initialized = true
		agg.usedInput = row.UsedInput
		agg.cpuRequestHard = row.CPURequestHardMC
		agg.cpuRequestUsed = row.CPURequestUsedMC
		agg.cpuLimitHard = row.CPULimitHardMC
		agg.cpuLimitUsed = row.CPULimitUsedMC
		agg.memoryRequestHard = row.MemoryRequestHardBytes
		agg.memoryRequestUsed = row.MemoryRequestUsedBytes
		agg.memoryLimitHard = row.MemoryLimitHardBytes
		agg.memoryLimitUsed = row.MemoryLimitUsedBytes
		agg.storageRequestHard = row.StorageRequestHardBytes
		agg.storageRequestUsed = row.StorageRequestUsedBytes
		agg.podsHard = row.PodsHard
		agg.podsUsed = row.PodsUsed
		agg.objectCountHard = row.ObjectCountHard
		agg.objectCountUsed = row.ObjectCountUsed
	} else {
		agg.usedInput |= row.UsedInput
		agg.cpuRequestHard = maxInt64(agg.cpuRequestHard, row.CPURequestHardMC)
		agg.cpuRequestUsed = quota.MergeUsed(agg.cpuRequestUsed, row.CPURequestUsedMC)
		agg.cpuLimitHard = maxInt64(agg.cpuLimitHard, row.CPULimitHardMC)
		agg.cpuLimitUsed = quota.MergeUsed(agg.cpuLimitUsed, row.CPULimitUsedMC)
		agg.memoryRequestHard = maxInt64(agg.memoryRequestHard, row.MemoryRequestHardBytes)
		agg.memoryRequestUsed = quota.MergeUsed(agg.memoryRequestUsed, row.MemoryRequestUsedBytes)
		agg.memoryLimitHard = maxInt64(agg.memoryLimitHard, row.MemoryLimitHardBytes)
		agg.memoryLimitUsed = quota.MergeUsed(agg.memoryLimitUsed, row.MemoryLimitUsedBytes)
		agg.storageRequestHard = maxInt64(agg.storageRequestHard, row.StorageRequestHardBytes)
		agg.storageRequestUsed = quota.MergeUsed(agg.storageRequestUsed, row.StorageRequestUsedBytes)
		agg.podsHard = maxInt64(agg.podsHard, row.PodsHard)
		agg.podsUsed = quota.MergeUsed(agg.podsUsed, row.PodsUsed)
		agg.objectCountHard = maxInt64(agg.objectCountHard, row.ObjectCountHard)
		agg.objectCountUsed = quota.MergeUsed(agg.objectCountUsed, row.ObjectCountUsed)
	}
	if row.Namespaces != "" {
		agg.namespaces = row.Namespaces
	}
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// ProcessClusterQuotaCSV parses cluster-quota CSV and upserts daily_cluster_quota_digests.
// Rows are grouped in the callback (max hard/used per day). This does not use CLI
// DailyClusterQuotaDigests / LatestClusterQuotaSnapshots — processor upserts every
// day with GREATEST merge against existing digest rows.
func ProcessClusterQuotaCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
	groups := make(map[clusterQuotaDigestKey]*clusterQuotaDigestAgg)
	n := 0
	_, err := forEachClusterQuotaCSVRow(ctx, r, func(row ClusterQuotaMetricRow) error {
		addClusterQuotaRowToGroups(groups, row, orgID, clusterUUID)
		n++
		return nil
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	entries := make([]*clusterQuotaDigestAgg, 0, len(groups))
	for _, agg := range groups {
		entries = append(entries, agg)
	}
	// Keep per-write transaction boundaries, but make their order deterministic
	// so concurrent cluster-quota writers acquire row locks in index order.
	slices.SortFunc(entries, func(a, b *clusterQuotaDigestAgg) int {
		if c := strings.Compare(a.key.orgID, b.key.orgID); c != 0 {
			return c
		}
		if c := strings.Compare(a.key.clusterUUID, b.key.clusterUUID); c != 0 {
			return c
		}
		if c := strings.Compare(a.key.clusterQuotaName, b.key.clusterQuotaName); c != 0 {
			return c
		}
		return a.key.reportDate.Compare(b.key.reportDate)
	})
	for _, agg := range entries {
		if err := upsertClusterQuotaDigest(ctx, pool, agg); err != nil {
			metrics.ObserveQuotaFenceRejection(metrics.QuotaWriterClusterIngest, err)
			return err
		}
	}
	return nil
}

func writeClusterQuotaDigest(ctx context.Context, tx pgx.Tx, agg *clusterQuotaDigestAgg) error {
	usedAssignments := mergeUsedAssignments("daily_cluster_quota_digests", quotaUsedResources)
	_, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			cpu_limit_hard, cpu_limit_used,
			memory_request_hard, memory_request_used,
			memory_limit_hard, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			namespaces, used_semantics, used_input_mask
		) VALUES (
			$1, $2::uuid, $3, $4,
			$5, $6, $7, $8, $9, $10, $11, $12,
			$13, $14, $15, $16, $17, $18,
			$19, $20, $21
		)
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name, report_date)
		DO UPDATE SET
			cpu_request_hard = GREATEST(COALESCE(daily_cluster_quota_digests.cpu_request_hard, 0), COALESCE(EXCLUDED.cpu_request_hard, 0)),
			%[1]s,
			cpu_limit_hard = GREATEST(COALESCE(daily_cluster_quota_digests.cpu_limit_hard, 0), COALESCE(EXCLUDED.cpu_limit_hard, 0)),
			memory_request_hard = GREATEST(COALESCE(daily_cluster_quota_digests.memory_request_hard, 0), COALESCE(EXCLUDED.memory_request_hard, 0)),
			memory_limit_hard = GREATEST(COALESCE(daily_cluster_quota_digests.memory_limit_hard, 0), COALESCE(EXCLUDED.memory_limit_hard, 0)),
			storage_request_hard = GREATEST(COALESCE(daily_cluster_quota_digests.storage_request_hard, 0), COALESCE(EXCLUDED.storage_request_hard, 0)),
			pods_hard = GREATEST(COALESCE(daily_cluster_quota_digests.pods_hard, 0), COALESCE(EXCLUDED.pods_hard, 0)),
			object_count_hard = GREATEST(COALESCE(daily_cluster_quota_digests.object_count_hard, 0), COALESCE(EXCLUDED.object_count_hard, 0)),
			used_semantics = %[2]s,
			used_input_mask = %[3]s,
			namespaces = COALESCE(NULLIF(EXCLUDED.namespaces, ''), daily_cluster_quota_digests.namespaces)`,
		usedAssignments,
		pgschema.MergeUsedSemanticsExpr("daily_cluster_quota_digests.used_semantics", "EXCLUDED.used_semantics"),
		mergeUsedInputMask("daily_cluster_quota_digests", quotaUsedResources),
	),
		agg.key.orgID, agg.key.clusterUUID, agg.key.clusterQuotaName, agg.key.reportDate,
		nullableInt64Digest(agg.cpuRequestHard), agg.cpuRequestUsed.Ptr(),
		nullableInt64Digest(agg.cpuLimitHard), agg.cpuLimitUsed.Ptr(),
		nullableInt64Digest(agg.memoryRequestHard), agg.memoryRequestUsed.Ptr(),
		nullableInt64Digest(agg.memoryLimitHard), agg.memoryLimitUsed.Ptr(),
		nullableInt64Digest(agg.storageRequestHard), agg.storageRequestUsed.Ptr(),
		nullableInt64Digest(agg.podsHard), agg.podsUsed.Ptr(),
		nullableInt64Digest(agg.objectCountHard), agg.objectCountUsed.Ptr(),
		nullableStringDigest(agg.namespaces),
		quota.UsedSemanticsPresenceV1, agg.usedInput.Int16(),
	)
	if err != nil {
		return fmt.Errorf("upsert cluster quota digest %s: %w", agg.key.clusterQuotaName, err)
	}
	return nil
}

func upsertClusterQuotaDigest(ctx context.Context, pool *pgxpool.Pool, agg *clusterQuotaDigestAgg) error {
	tx, err := beginQuotaUsedWriteTx(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeClusterQuotaDigest(ctx, tx, agg); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit cluster quota digest %s: %w", agg.key.clusterQuotaName, err)
	}
	return nil
}

func nullableInt64Digest(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func nullableStringDigest(v string) any {
	if v == "" {
		return nil
	}
	return v
}
