package pgdigest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pgschema"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

type quotaUsedResource struct {
	column   string
	inputBit quota.UsedInputMask
}

// quotaUsedResources is the namespace/cluster resource-to-bit mapping shared
// by both upserts. It drives the per-resource merge assignments and the
// legacy-positive applicability derivation on a marker 0 -> 1 transition.
var quotaUsedResources = []quotaUsedResource{
	{column: "cpu_request_used", inputBit: quota.UsedInputCPURequest},
	{column: "cpu_limit_used", inputBit: quota.UsedInputCPULimit},
	{column: "memory_request_used", inputBit: quota.UsedInputMemoryRequest},
	{column: "memory_limit_used", inputBit: quota.UsedInputMemoryLimit},
	{column: "storage_request_used", inputBit: quota.UsedInputStorageRequest},
	{column: "pods_used", inputBit: quota.UsedInputPods},
	{column: "object_count_used", inputBit: quota.UsedInputObjectCount},
}

func quotaUsedMergeAssignments(table string) string {
	assignments := make([]string, 0, len(quotaUsedResources))
	for _, resource := range quotaUsedResources {
		col := resource.column
		assignments = append(assignments, fmt.Sprintf("%[1]s = %[2]s", col,
			pgschema.MergeUsedExpr(
				table+"."+col, "EXCLUDED."+col,
				table+".used_semantics", "EXCLUDED.used_semantics",
			)))
	}
	return strings.Join(assignments, ",\n\t\t\t")
}

func quotaUsedMaskMerge(table string) string {
	mappings := make([]pgschema.UsedResourceBit, 0, len(quotaUsedResources))
	for _, resource := range quotaUsedResources {
		mappings = append(mappings, pgschema.UsedResourceBit{
			ValueExpr: table + "." + resource.column,
			Bit:       int(resource.inputBit),
		})
	}
	return pgschema.MergeUsedInputMaskWithLegacyPositiveExpr(
		table+".used_input_mask", "EXCLUDED.used_input_mask",
		table+".used_semantics", "EXCLUDED.used_semantics",
		mappings,
	)
}

var namespaceQuotaUpsertSQL = fmt.Sprintf(`
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			cpu_limit_hard, cpu_limit_used,
			memory_request_hard, memory_request_used,
			memory_limit_hard, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask
		) VALUES (
			$1, $2::uuid, $3, $4, $5,
			$6, $7, $8, $9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18, $19,
			$20, $21
		)
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name, report_date)
		DO UPDATE SET
			cpu_request_hard = GREATEST(COALESCE(daily_namespace_quota_digests.cpu_request_hard, 0), COALESCE(EXCLUDED.cpu_request_hard, 0)),
			%[1]s,
			cpu_limit_hard = GREATEST(COALESCE(daily_namespace_quota_digests.cpu_limit_hard, 0), COALESCE(EXCLUDED.cpu_limit_hard, 0)),
			memory_request_hard = GREATEST(COALESCE(daily_namespace_quota_digests.memory_request_hard, 0), COALESCE(EXCLUDED.memory_request_hard, 0)),
			memory_limit_hard = GREATEST(COALESCE(daily_namespace_quota_digests.memory_limit_hard, 0), COALESCE(EXCLUDED.memory_limit_hard, 0)),
			storage_request_hard = GREATEST(COALESCE(daily_namespace_quota_digests.storage_request_hard, 0), COALESCE(EXCLUDED.storage_request_hard, 0)),
			pods_hard = GREATEST(COALESCE(daily_namespace_quota_digests.pods_hard, 0), COALESCE(EXCLUDED.pods_hard, 0)),
			object_count_hard = GREATEST(COALESCE(daily_namespace_quota_digests.object_count_hard, 0), COALESCE(EXCLUDED.object_count_hard, 0)),
			used_semantics = %[2]s,
			used_input_mask = %[3]s`,
	quotaUsedMergeAssignments("daily_namespace_quota_digests"),
	pgschema.MergeUsedSemanticsExpr("daily_namespace_quota_digests.used_semantics", "EXCLUDED.used_semantics"),
	quotaUsedMaskMerge("daily_namespace_quota_digests"),
)

var clusterQuotaUpsertSQL = fmt.Sprintf(`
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
			$13, $14, $15, $16, $17, $18, $19,
			$20, $21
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
	quotaUsedMergeAssignments("daily_cluster_quota_digests"),
	pgschema.MergeUsedSemanticsExpr("daily_cluster_quota_digests.used_semantics", "EXCLUDED.used_semantics"),
	quotaUsedMaskMerge("daily_cluster_quota_digests"),
)

// WriteNamespaceQuotaDigests upserts already-computed namespace quota days
// with the same presence-aware merge as ingest
// (internal/ingestion/namespace_quota.go). Heap table — no partitions. Empty
// slice is a no-op. report_date is LastObservedAt.
func WriteNamespaceQuotaDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, rows []quota.NamespaceQuotaSnapshot) error {
	if len(rows) == 0 {
		return nil
	}
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return err
	}
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, func(a, b quota.NamespaceQuotaSnapshot) int {
		if c := cmp.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		if c := cmp.Compare(a.QuotaName, b.QuotaName); c != 0 {
			return c
		}
		return a.LastObservedAt.Compare(b.LastObservedAt)
	})
	return withQuotaWriteTx(ctx, pool, func(tx pgx.Tx) error {
		if err := flushQueued(ctx, tx, len(sorted), func(batch *pgx.Batch, i int) {
			queueNamespaceQuotaInsert(batch, orgID, clusterUUID, sorted[i])
		}); err != nil {
			return fmt.Errorf("upsert namespace quota digest: %w", err)
		}
		return nil
	})
}

func queueNamespaceQuotaInsert(batch *pgx.Batch, orgID, clusterUUID string, s quota.NamespaceQuotaSnapshot) {
	batch.Queue(namespaceQuotaUpsertSQL,
		orgID, clusterUUID, s.Namespace, s.QuotaName, s.LastObservedAt,
		s.CPURequestHardMC, s.CPURequestUsedMC.Ptr(),
		s.CPULimitHardMC, s.CPULimitUsedMC.Ptr(),
		s.MemoryRequestHardBytes, s.MemoryRequestUsedBytes.Ptr(),
		s.MemoryLimitHardBytes, s.MemoryLimitUsedBytes.Ptr(),
		s.StorageRequestHardBytes, s.StorageRequestUsedBytes.Ptr(),
		s.PodsHard, s.PodsUsed.Ptr(),
		s.ObjectCountHard, s.ObjectCountUsed.Ptr(),
		quota.UsedSemanticsPresenceV1, s.UsedInput.Int16(),
	)
}

// WriteClusterQuotaDigests upserts already-computed CRQ days with the same
// presence-aware merge as ingest (internal/ingestion/cluster_quota.go). Heap
// table — no partitions. Empty slice is a no-op. Empty EXCLUDED.namespaces
// keeps the existing list.
func WriteClusterQuotaDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, rows []quota.ClusterQuotaSnapshot) error {
	if len(rows) == 0 {
		return nil
	}
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return err
	}
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, func(a, b quota.ClusterQuotaSnapshot) int {
		if c := cmp.Compare(a.ClusterQuotaName, b.ClusterQuotaName); c != 0 {
			return c
		}
		return a.LastObservedAt.Compare(b.LastObservedAt)
	})
	return withQuotaWriteTx(ctx, pool, func(tx pgx.Tx) error {
		if err := flushQueued(ctx, tx, len(sorted), func(batch *pgx.Batch, i int) {
			queueClusterQuotaInsert(batch, orgID, clusterUUID, sorted[i])
		}); err != nil {
			return fmt.Errorf("upsert cluster quota digest: %w", err)
		}
		return nil
	})
}

func queueClusterQuotaInsert(batch *pgx.Batch, orgID, clusterUUID string, s quota.ClusterQuotaSnapshot) {
	batch.Queue(clusterQuotaUpsertSQL,
		orgID, clusterUUID, s.ClusterQuotaName, s.LastObservedAt,
		s.CPURequestHardMC, s.CPURequestUsedMC.Ptr(),
		s.CPULimitHardMC, s.CPULimitUsedMC.Ptr(),
		s.MemoryRequestHardBytes, s.MemoryRequestUsedBytes.Ptr(),
		s.MemoryLimitHardBytes, s.MemoryLimitUsedBytes.Ptr(),
		s.StorageRequestHardBytes, s.StorageRequestUsedBytes.Ptr(),
		s.PodsHard, s.PodsUsed.Ptr(),
		s.ObjectCountHard, s.ObjectCountUsed.Ptr(),
		nullableString(s.Namespaces),
		quota.UsedSemanticsPresenceV1, s.UsedInput.Int16(),
	)
}
