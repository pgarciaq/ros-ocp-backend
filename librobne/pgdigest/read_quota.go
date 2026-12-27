package pgdigest

import (
	"context"
	"fmt"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// ReadNamespaceQuotaDigests loads namespace quota days in [start, end]
// (report_date window). Empty result is not an error. Caller reduces to latest
// day per namespace×quota_name. Used values stay NULL when unknown; the
// row-level provenance marker and input mask are interpreted here so legacy
// zero/NULL cannot be mistaken for an observed zero.
func ReadNamespaceQuotaDigests(ctx context.Context, q Querier, orgID, clusterUUID string, start, end time.Time) ([]quota.NamespaceQuotaSnapshot, error) {
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return nil, err
	}
	if err := requireQuerier(q); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT namespace, quota_name, report_date,
			COALESCE(cpu_request_hard, 0), cpu_request_used,
			COALESCE(cpu_limit_hard, 0), cpu_limit_used,
			COALESCE(memory_request_hard, 0), memory_request_used,
			COALESCE(memory_limit_hard, 0), memory_limit_used,
			COALESCE(storage_request_hard, 0), storage_request_used,
			COALESCE(pods_hard, 0), pods_used,
			COALESCE(object_count_hard, 0), object_count_used,
			used_semantics, used_input_mask
		FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND report_date >= $3 AND report_date <= $4
		ORDER BY namespace, quota_name, report_date`,
		orgID, clusterUUID, start.Format(dateLayout), end.Format(dateLayout))
	if err != nil {
		return nil, fmt.Errorf("pgdigest: query namespace quota digests: %w", err)
	}
	defer rows.Close()
	var out []quota.NamespaceQuotaSnapshot
	for rows.Next() {
		var s quota.NamespaceQuotaSnapshot
		var used [7]*int64
		var semanticsRaw, maskRaw int16
		if err := rows.Scan(
			&s.Namespace, &s.QuotaName, &s.LastObservedAt,
			&s.CPURequestHardMC, &used[0],
			&s.CPULimitHardMC, &used[1],
			&s.MemoryRequestHardBytes, &used[2],
			&s.MemoryLimitHardBytes, &used[3],
			&s.StorageRequestHardBytes, &used[4],
			&s.PodsHard, &used[5],
			&s.ObjectCountHard, &used[6],
			&semanticsRaw, &maskRaw,
		); err != nil {
			return nil, fmt.Errorf("pgdigest: scan namespace quota digest: %w", err)
		}
		semantics := quota.UsedSemantics(semanticsRaw)
		s.CPURequestUsedMC = quota.UsedFromStored(used[0], semantics)
		s.CPULimitUsedMC = quota.UsedFromStored(used[1], semantics)
		s.MemoryRequestUsedBytes = quota.UsedFromStored(used[2], semantics)
		s.MemoryLimitUsedBytes = quota.UsedFromStored(used[3], semantics)
		s.StorageRequestUsedBytes = quota.UsedFromStored(used[4], semantics)
		s.PodsUsed = quota.UsedFromStored(used[5], semantics)
		s.ObjectCountUsed = quota.UsedFromStored(used[6], semantics)
		s.UsedSemantics = semantics
		s.UsedInput = quota.UsedInputMaskFromInt16(maskRaw)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgdigest: iterate namespace quota digests: %w", err)
	}
	return out, nil
}

// ReadClusterQuotaDigests loads CRQ days in [start, end]. Empty namespaces
// stored as NULL reconstruct as "". Empty result is not an error. Caller
// reduces to latest day with hard limits.
func ReadClusterQuotaDigests(ctx context.Context, q Querier, orgID, clusterUUID string, start, end time.Time) ([]quota.ClusterQuotaSnapshot, error) {
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return nil, err
	}
	if err := requireQuerier(q); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT cluster_quota_name, report_date, namespaces,
			COALESCE(cpu_request_hard, 0), cpu_request_used,
			COALESCE(cpu_limit_hard, 0), cpu_limit_used,
			COALESCE(memory_request_hard, 0), memory_request_used,
			COALESCE(memory_limit_hard, 0), memory_limit_used,
			COALESCE(storage_request_hard, 0), storage_request_used,
			COALESCE(pods_hard, 0), pods_used,
			COALESCE(object_count_hard, 0), object_count_used,
			used_semantics, used_input_mask
		FROM daily_cluster_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND report_date >= $3 AND report_date <= $4
		ORDER BY cluster_quota_name, report_date`,
		orgID, clusterUUID, start.Format(dateLayout), end.Format(dateLayout))
	if err != nil {
		return nil, fmt.Errorf("pgdigest: query cluster quota digests: %w", err)
	}
	defer rows.Close()
	var out []quota.ClusterQuotaSnapshot
	for rows.Next() {
		var s quota.ClusterQuotaSnapshot
		var ns *string
		var used [7]*int64
		var semanticsRaw, maskRaw int16
		if err := rows.Scan(
			&s.ClusterQuotaName, &s.LastObservedAt, &ns,
			&s.CPURequestHardMC, &used[0],
			&s.CPULimitHardMC, &used[1],
			&s.MemoryRequestHardBytes, &used[2],
			&s.MemoryLimitHardBytes, &used[3],
			&s.StorageRequestHardBytes, &used[4],
			&s.PodsHard, &used[5],
			&s.ObjectCountHard, &used[6],
			&semanticsRaw, &maskRaw,
		); err != nil {
			return nil, fmt.Errorf("pgdigest: scan cluster quota digest: %w", err)
		}
		semantics := quota.UsedSemantics(semanticsRaw)
		s.CPURequestUsedMC = quota.UsedFromStored(used[0], semantics)
		s.CPULimitUsedMC = quota.UsedFromStored(used[1], semantics)
		s.MemoryRequestUsedBytes = quota.UsedFromStored(used[2], semantics)
		s.MemoryLimitUsedBytes = quota.UsedFromStored(used[3], semantics)
		s.StorageRequestUsedBytes = quota.UsedFromStored(used[4], semantics)
		s.PodsUsed = quota.UsedFromStored(used[5], semantics)
		s.ObjectCountUsed = quota.UsedFromStored(used[6], semantics)
		s.UsedSemantics = semantics
		s.UsedInput = quota.UsedInputMaskFromInt16(maskRaw)
		s.Namespaces = derefString(ns)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgdigest: iterate cluster quota digests: %w", err)
	}
	return out, nil
}
