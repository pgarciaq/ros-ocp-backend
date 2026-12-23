package pgdigest

import (
	"context"
	"fmt"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// ReadNamespaceDigests loads all_hours namespace usage days in [start, end].
// Empty result is not an error. Hard/used quota columns on this table are unused
// (quota recs read daily_namespace_quota_digests).
func ReadNamespaceDigests(ctx context.Context, q Querier, orgID, clusterUUID string, start, end time.Time) (map[namespace.NamespaceKey][]types.DigestRow, error) {
	return ReadNamespaceDigestsBySchedule(ctx, q, orgID, clusterUUID, start, end, ScheduleAllHours)
}

// NamespacePageKey identifies one namespace on a page for scoped aggregates.
// The cluster component is required: namespace names are not unique across
// clusters.
type NamespacePageKey struct {
	ClusterUUID string
	Namespace   string
}

// ReadNamespaceOOMCountsBySchedule aggregates container OOM evidence by
// namespace and UTC bucket day for one schedule stream. The container table is
// the evidence source; no namespace rows are created here. Empty input is a
// successful empty map. Query, scan, and iteration failures are returned.
func ReadNamespaceOOMCountsBySchedule(
	ctx context.Context,
	q Querier,
	orgID, clusterUUID string,
	start, end time.Time,
	scheduleType string,
) (map[namespace.NamespaceKey]map[time.Time]int64, error) {
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return nil, err
	}
	if scheduleType == "" {
		return nil, fmt.Errorf("pgdigest: schedule_type is required")
	}
	if err := requireQuerier(q); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT namespace, bucket_date, COALESCE(SUM(oom_count_sum), 0)::bigint
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = $5
		GROUP BY namespace, bucket_date
		ORDER BY namespace, bucket_date`,
		orgID, clusterUUID, start.Format(dateLayout), end.Format(dateLayout), scheduleType)
	if err != nil {
		return nil, fmt.Errorf("pgdigest: query namespace oom counts: %w", err)
	}
	defer rows.Close()

	out := make(map[namespace.NamespaceKey]map[time.Time]int64)
	for rows.Next() {
		var ns string
		var bucketDate time.Time
		var count int64
		if err := rows.Scan(&ns, &bucketDate, &count); err != nil {
			return nil, fmt.Errorf("pgdigest: scan namespace oom count: %w", err)
		}
		key := namespace.NamespaceKey{Namespace: ns}
		if out[key] == nil {
			out[key] = make(map[time.Time]int64)
		}
		out[key][bucketDate] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgdigest: iterate namespace oom counts: %w", err)
	}
	return out, nil
}

// ReadNamespaceOOMCountsByScheduleForNamespaces is the page-scoped form of
// ReadNamespaceOOMCountsBySchedule. It runs one set-based query keyed by
// (cluster_uuid, namespace), so identically named namespaces in different
// clusters never share evidence. Empty keys are a successful no-op.
func ReadNamespaceOOMCountsByScheduleForNamespaces(
	ctx context.Context,
	q Querier,
	orgID string,
	keys []NamespacePageKey,
	start, end time.Time,
	scheduleType string,
) (map[string]map[namespace.NamespaceKey]map[time.Time]int64, error) {
	out := make(map[string]map[namespace.NamespaceKey]map[time.Time]int64)
	if len(keys) == 0 {
		return out, nil
	}
	if orgID == "" {
		return nil, fmt.Errorf("pgdigest: org_id is required")
	}
	if scheduleType == "" {
		return nil, fmt.Errorf("pgdigest: schedule_type is required")
	}
	if err := requireQuerier(q); err != nil {
		return nil, err
	}

	clusterUUIDs := make([]string, len(keys))
	namespaces := make([]string, len(keys))
	uniqueClusters := make([]string, 0, len(keys))
	seenCluster := make(map[string]bool, len(keys))
	for i, key := range keys {
		clusterUUIDs[i] = key.ClusterUUID
		namespaces[i] = key.Namespace
		if !seenCluster[key.ClusterUUID] {
			seenCluster[key.ClusterUUID] = true
			uniqueClusters = append(uniqueClusters, key.ClusterUUID)
		}
	}

	rows, err := q.Query(ctx, `
		SELECT cluster_uuid::text, namespace, bucket_date,
			COALESCE(SUM(oom_count_sum), 0)::bigint
		FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = ANY($2::uuid[])
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = $5
		  AND (cluster_uuid, namespace) IN (
			SELECT u.c, u.n
			FROM unnest($6::uuid[], $7::text[]) AS u(c, n)
		  )
		GROUP BY cluster_uuid, namespace, bucket_date
		ORDER BY cluster_uuid, namespace, bucket_date`,
		orgID, uniqueClusters, start.Format(dateLayout), end.Format(dateLayout), scheduleType,
		clusterUUIDs, namespaces)
	if err != nil {
		return nil, fmt.Errorf("pgdigest: query namespace oom counts for namespaces: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var clusterUUID, ns string
		var bucketDate time.Time
		var count int64
		if err := rows.Scan(&clusterUUID, &ns, &bucketDate, &count); err != nil {
			return nil, fmt.Errorf("pgdigest: scan namespace oom count: %w", err)
		}
		if out[clusterUUID] == nil {
			out[clusterUUID] = make(map[namespace.NamespaceKey]map[time.Time]int64)
		}
		key := namespace.NamespaceKey{Namespace: ns}
		if out[clusterUUID][key] == nil {
			out[clusterUUID][key] = make(map[time.Time]int64)
		}
		out[clusterUUID][key][bucketDate] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgdigest: iterate namespace oom counts: %w", err)
	}
	return out, nil
}

// ReadNamespaceDigestsBySchedule loads namespace usage days for one schedule_type.
func ReadNamespaceDigestsBySchedule(ctx context.Context, q Querier, orgID, clusterUUID string, start, end time.Time, scheduleType string) (map[namespace.NamespaceKey][]types.DigestRow, error) {
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return nil, err
	}
	if scheduleType == "" {
		return nil, fmt.Errorf("pgdigest: schedule_type is required")
	}
	if err := requireQuerier(q); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		SELECT bucket_date, namespace,
			COALESCE(cpu_request_p50_mc, 0), COALESCE(cpu_request_p60_mc, 0),
			COALESCE(cpu_request_p95_mc, 0), COALESCE(cpu_request_p98_mc, 0), COALESCE(cpu_request_p99_mc, 0),
			COALESCE(cpu_usage_p50_mc, 0), COALESCE(cpu_usage_p60_mc, 0),
			COALESCE(cpu_usage_p95_mc, 0), COALESCE(cpu_usage_p98_mc, 0), COALESCE(cpu_usage_p99_mc, 0),
			COALESCE(cpu_usage_max_mc, 0),
			COALESCE(memory_request_p50_kib, 0), COALESCE(memory_request_p60_kib, 0),
			COALESCE(memory_request_p95_kib, 0), COALESCE(memory_request_p98_kib, 0), COALESCE(memory_request_p99_kib, 0),
			COALESCE(memory_usage_p50_kib, 0), COALESCE(memory_usage_p60_kib, 0),
			COALESCE(memory_usage_p95_kib, 0), COALESCE(memory_usage_p98_kib, 0), COALESCE(memory_usage_p99_kib, 0),
			COALESCE(memory_usage_max_kib, 0),
			COALESCE(cpu_usage_mean_mc, 0), COALESCE(memory_usage_mean_kib, 0), COALESCE(sample_count, 0)
		FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = $5
		ORDER BY namespace, bucket_date`,
		orgID, clusterUUID, start.Format(dateLayout), end.Format(dateLayout), scheduleType)
	if err != nil {
		return nil, fmt.Errorf("pgdigest: query namespace digests: %w", err)
	}
	defer rows.Close()
	out := make(map[namespace.NamespaceKey][]types.DigestRow)
	for rows.Next() {
		var ns string
		var d types.DigestRow
		if err := rows.Scan(
			&d.BucketDate, &ns,
			&d.CPURequestP50MC, &d.CPURequestP60MC, &d.CPURequestP95MC, &d.CPURequestP98MC, &d.CPURequestP99MC,
			&d.CPUUsageP50MC, &d.CPUUsageP60MC, &d.CPUUsageP95MC, &d.CPUUsageP98MC, &d.CPUUsageP99MC, &d.CPUUsageMaxMC,
			&d.MemRequestP50KiB, &d.MemRequestP60KiB, &d.MemRequestP95KiB, &d.MemRequestP98KiB, &d.MemRequestP99KiB,
			&d.MemUsageP50KiB, &d.MemUsageP60KiB, &d.MemUsageP95KiB, &d.MemUsageP98KiB, &d.MemUsageP99KiB, &d.MemUsageMaxKiB,
			&d.CPUUsageMeanMC, &d.MemUsageMeanKiB, &d.SampleCount,
		); err != nil {
			return nil, fmt.Errorf("pgdigest: scan namespace digest: %w", err)
		}
		key := namespace.NamespaceKey{Namespace: ns}
		out[key] = append(out[key], d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pgdigest: iterate namespace digests: %w", err)
	}
	return out, nil
}
