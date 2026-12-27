package ingestion

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgschema"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

type namespaceQuotaDigestKey struct {
	orgID       string
	clusterUUID string
	namespace   string
	quotaName   string
	reportDate  time.Time
}

type namespaceQuotaDigestAgg struct {
	key                namespaceQuotaDigestKey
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
}

func namespaceRowHasQuotaHardOrUsed(r NamespaceMetricRow) bool {
	return r.CPURequestHardMC > 0 || r.CPULimitHardMC > 0 ||
		r.MemoryRequestHardBytes > 0 || r.MemoryLimitHardBytes > 0 ||
		r.StorageRequestHardBytes > 0 || r.PodsHard > 0 || r.ObjectCountHard > 0 ||
		r.HasQuotaUsedInput()
}

// accumulate adds one source row. The first row initializes every used value
// and the applicability mask; later rows use the shared unknown-absorbing
// algebra. Without first-row initialization a zero-value UsedValue (unknown)
// would silently participate as an observed zero.
func (a *namespaceQuotaDigestAgg) accumulate(r NamespaceMetricRow) {
	if !a.initialized {
		a.initialized = true
		a.usedInput = r.UsedInput
		a.cpuRequestHard = r.CPURequestHardMC
		a.cpuRequestUsed = r.CPURequestUsedMC
		a.cpuLimitHard = r.CPULimitHardMC
		a.cpuLimitUsed = r.CPULimitUsedMC
		a.memoryRequestHard = r.MemoryRequestHardBytes
		a.memoryRequestUsed = r.MemoryRequestUsedBytes
		a.memoryLimitHard = r.MemoryLimitHardBytes
		a.memoryLimitUsed = r.MemoryLimitUsedBytes
		a.storageRequestHard = r.StorageRequestHardBytes
		a.storageRequestUsed = r.StorageRequestUsedBytes
		a.podsHard = r.PodsHard
		a.podsUsed = r.PodsUsed
		a.objectCountHard = r.ObjectCountHard
		a.objectCountUsed = r.ObjectCountUsed
		return
	}
	a.usedInput |= r.UsedInput
	a.cpuRequestHard = maxInt64NS(a.cpuRequestHard, r.CPURequestHardMC)
	a.cpuRequestUsed = quota.MergeUsed(a.cpuRequestUsed, r.CPURequestUsedMC)
	a.cpuLimitHard = maxInt64NS(a.cpuLimitHard, r.CPULimitHardMC)
	a.cpuLimitUsed = quota.MergeUsed(a.cpuLimitUsed, r.CPULimitUsedMC)
	a.memoryRequestHard = maxInt64NS(a.memoryRequestHard, r.MemoryRequestHardBytes)
	a.memoryRequestUsed = quota.MergeUsed(a.memoryRequestUsed, r.MemoryRequestUsedBytes)
	a.memoryLimitHard = maxInt64NS(a.memoryLimitHard, r.MemoryLimitHardBytes)
	a.memoryLimitUsed = quota.MergeUsed(a.memoryLimitUsed, r.MemoryLimitUsedBytes)
	a.storageRequestHard = maxInt64NS(a.storageRequestHard, r.StorageRequestHardBytes)
	a.storageRequestUsed = quota.MergeUsed(a.storageRequestUsed, r.StorageRequestUsedBytes)
	a.podsHard = maxInt64NS(a.podsHard, r.PodsHard)
	a.podsUsed = quota.MergeUsed(a.podsUsed, r.PodsUsed)
	a.objectCountHard = maxInt64NS(a.objectCountHard, r.ObjectCountHard)
	a.objectCountUsed = quota.MergeUsed(a.objectCountUsed, r.ObjectCountUsed)
}

// sortNamespaceQuotaAggs orders aggs by the digest table's unique index —
// (org_id, cluster_uuid, namespace, quota_name, report_date) — so concurrent
// writers acquire row locks in the same order and cannot deadlock
// (docs/agents/db-upsert-safety.md).
func sortNamespaceQuotaAggs(aggs []*namespaceQuotaDigestAgg) {
	slices.SortFunc(aggs, func(a, b *namespaceQuotaDigestAgg) int {
		if c := cmpStr(a.key.orgID, b.key.orgID); c != 0 {
			return c
		}
		if c := cmpStr(a.key.clusterUUID, b.key.clusterUUID); c != 0 {
			return c
		}
		if c := cmpStr(a.key.namespace, b.key.namespace); c != 0 {
			return c
		}
		if c := cmpStr(a.key.quotaName, b.key.quotaName); c != 0 {
			return c
		}
		return a.key.reportDate.Compare(b.key.reportDate)
	})
}

// beginQuotaUsedWriteTx begins a writer transaction and proves the active
// transaction-local fence before any DML runs. The attestation cannot leak
// through a pooled session.
func beginQuotaUsedWriteTx(ctx context.Context, pool *pgxpool.Pool) (pgx.Tx, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin quota used write tx: %w", err)
	}
	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

type quotaUsedResource struct {
	column   string
	inputBit quota.UsedInputMask
}

// quotaUsedResources is the one explicit resource-to-bit mapping shared by
// namespace and cluster upserts. It drives both value merge assignments and
// legacy-positive applicability derivation.
var quotaUsedResources = []quotaUsedResource{
	{column: "cpu_request_used", inputBit: quota.UsedInputCPURequest},
	{column: "cpu_limit_used", inputBit: quota.UsedInputCPULimit},
	{column: "memory_request_used", inputBit: quota.UsedInputMemoryRequest},
	{column: "memory_limit_used", inputBit: quota.UsedInputMemoryLimit},
	{column: "storage_request_used", inputBit: quota.UsedInputStorageRequest},
	{column: "pods_used", inputBit: quota.UsedInputPods},
	{column: "object_count_used", inputBit: quota.UsedInputObjectCount},
}

func mergeUsedAssignments(table string, resources []quotaUsedResource) string {
	assignments := make([]string, 0, len(resources))
	for _, resource := range resources {
		col := resource.column
		assignments = append(assignments, fmt.Sprintf("%[1]s = %[2]s", col,
			pgschema.MergeUsedExpr(
				table+"."+col, "EXCLUDED."+col,
				table+".used_semantics", "EXCLUDED.used_semantics",
			)))
	}
	return strings.Join(assignments, ",\n\t\t\t")
}

func mergeUsedInputMask(table string, resources []quotaUsedResource) string {
	mappings := make([]pgschema.UsedResourceBit, 0, len(resources))
	for _, resource := range resources {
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

func writeNamespaceQuotaDigest(ctx context.Context, tx pgx.Tx, agg *namespaceQuotaDigestAgg) error {
	usedAssignments := mergeUsedAssignments("daily_namespace_quota_digests", quotaUsedResources)
	_, err := tx.Exec(ctx, fmt.Sprintf(`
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
		usedAssignments,
		pgschema.MergeUsedSemanticsExpr("daily_namespace_quota_digests.used_semantics", "EXCLUDED.used_semantics"),
		mergeUsedInputMask("daily_namespace_quota_digests", quotaUsedResources),
	),
		agg.key.orgID, agg.key.clusterUUID, agg.key.namespace, agg.key.quotaName, agg.key.reportDate,
		nullableInt64Digest(agg.cpuRequestHard), agg.cpuRequestUsed.Ptr(),
		nullableInt64Digest(agg.cpuLimitHard), agg.cpuLimitUsed.Ptr(),
		nullableInt64Digest(agg.memoryRequestHard), agg.memoryRequestUsed.Ptr(),
		nullableInt64Digest(agg.memoryLimitHard), agg.memoryLimitUsed.Ptr(),
		nullableInt64Digest(agg.storageRequestHard), agg.storageRequestUsed.Ptr(),
		nullableInt64Digest(agg.podsHard), agg.podsUsed.Ptr(),
		nullableInt64Digest(agg.objectCountHard), agg.objectCountUsed.Ptr(),
		quota.UsedSemanticsPresenceV1, agg.usedInput.Int16(),
	)
	if err != nil {
		return fmt.Errorf("upsert namespace quota digest %s/%s: %w", agg.key.namespace, agg.key.quotaName, err)
	}
	return nil
}

func upsertNamespaceQuotaDigest(ctx context.Context, pool *pgxpool.Pool, agg *namespaceQuotaDigestAgg) error {
	tx, err := beginQuotaUsedWriteTx(ctx, pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeNamespaceQuotaDigest(ctx, tx, agg); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit namespace quota digest %s/%s: %w", agg.key.namespace, agg.key.quotaName, err)
	}
	return nil
}
