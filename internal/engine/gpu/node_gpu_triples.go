package gpu

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NodeGPUTriple identifies a distinct GPU-bearing node × model within a cluster for listing/pagination.
type NodeGPUTriple struct {
	ClusterUUID string
	NodeName    string
	GPUModel    string
}

func gpuTripleOrderExpr(orderByColumn string, desc bool) string {
	var col string
	switch orderByColumn {
	case "cluster_uuid":
		col = "g.cluster_uuid::text"
	case "gpu_model", "gpu_model_name":
		col = "g.gpu_model_name"
	default:
		col = "g.node_name"
	}
	dir := "ASC"
	if desc {
		dir = "DESC"
	}
	// Stable tie-breakers for pagination.
	return fmt.Sprintf("%s %s NULLS LAST, g.cluster_uuid::text ASC, g.gpu_model_name ASC", col, dir)
}

// CountNodeGPUTriples returns the number of distinct (cluster, node, gpu_model) groups visible to the org,
// after excluding nodes whose latest digest row is older than the GPU freshness window (aligned with ComputeNodeTimeslicingRec).
// clusterUUIDs must already be scoped to the org (from getClustersForOrg + RBAC).
func CountNodeGPUTriples(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string, start, end, now time.Time, nodeInclude, nodeExclude []string, gpuContains string) (int, error) {
	if len(clusterUUIDs) == 0 {
		return 0, nil
	}
	startD := start.Format("2006-01-02")
	endD := end.Format("2006-01-02")
	cutoff := now.Add(-time.Duration(CurrentGPUThresholdSettings().NodeFreshnessDays) * 24 * time.Hour)
	q := `
SELECT COUNT(*) FROM (
  SELECT g.cluster_uuid, g.node_name, g.gpu_model_name
  FROM gpu_container_digests g
  INNER JOIN (
    SELECT g3.cluster_uuid, g3.node_name
    FROM gpu_container_digests g3
    WHERE g3.org_id = $8
      AND g3.interval_start >= $1::date AND g3.interval_start <= $2::date
      AND g3.cluster_uuid::text = ANY($3::text[])
      AND g3.schedule_type = 'all_hours'
    GROUP BY g3.cluster_uuid, g3.node_name
    HAVING MAX(g3.interval_start) >= $7::timestamptz
  ) fresh ON fresh.cluster_uuid = g.cluster_uuid AND fresh.node_name = g.node_name
  WHERE g.org_id = $8
    AND g.interval_start >= $1::date AND g.interval_start <= $2::date
    AND g.cluster_uuid::text = ANY($3::text[])
    AND g.schedule_type = 'all_hours'
    AND (COALESCE(cardinality($4::text[]), 0) = 0 OR g.node_name = ANY($4::text[]))
    AND (COALESCE(cardinality($5::text[]), 0) = 0 OR NOT (g.node_name = ANY($5::text[])))
    AND ($6::text = '' OR STRPOS(LOWER(g.gpu_model_name), LOWER($6)) > 0)
  GROUP BY g.cluster_uuid, g.node_name, g.gpu_model_name
) sub`
	var n int
	err := pool.QueryRow(ctx, q, startD, endD, clusterUUIDs, nodeInclude, nodeExclude, gpuContains, cutoff, orgID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count node GPU triples: %w", err)
	}
	return n, nil
}

// NodeGPUTripleSeek is the keyset cursor position for GPU triple pagination.
type NodeGPUTripleSeek struct {
	SortValue   interface{}
	ClusterUUID string
	NodeName    string
	GPUModel    string
}

// ListNodeGPUTriplesPage returns one page of distinct (cluster, node, gpu_model) keys
// after excluding nodes outside the GPU freshness window (see CountNodeGPUTriples).
// When seek is non-nil, offset is ignored and a keyset seek is applied after seek.SortValue.
func ListNodeGPUTriplesPage(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string, start, end, now time.Time, nodeInclude, nodeExclude []string, gpuContains string, orderByColumn string, orderDesc bool, limit, offset int, seek *NodeGPUTripleSeek) ([]NodeGPUTriple, error) {
	if len(clusterUUIDs) == 0 {
		return nil, nil
	}
	orderSQL := gpuTripleOrderExpr(orderByColumn, orderDesc)
	sortCol := "node_name"
	switch orderByColumn {
	case "cluster_uuid":
		sortCol = "cluster_uuid"
	case "gpu_model", "gpu_model_name":
		sortCol = "gpu_model_name"
	}
	startD := start.Format("2006-01-02")
	endD := end.Format("2006-01-02")
	cutoff := now.Add(-time.Duration(CurrentGPUThresholdSettings().NodeFreshnessDays) * 24 * time.Hour)
	q := `
SELECT page_keys.cluster_uuid, page_keys.node_name, page_keys.gpu_model_name
FROM (
  SELECT g.cluster_uuid::text AS cluster_uuid, g.node_name, g.gpu_model_name
  FROM gpu_container_digests g
  INNER JOIN (
    SELECT g3.cluster_uuid, g3.node_name
    FROM gpu_container_digests g3
    WHERE g3.org_id = $8
      AND g3.interval_start >= $1::date AND g3.interval_start <= $2::date
      AND g3.cluster_uuid::text = ANY($3::text[])
      AND g3.schedule_type = 'all_hours'
    GROUP BY g3.cluster_uuid, g3.node_name
    HAVING MAX(g3.interval_start) >= $7::timestamptz
  ) fresh ON fresh.cluster_uuid = g.cluster_uuid AND fresh.node_name = g.node_name
  WHERE g.org_id = $8
    AND g.interval_start >= $1::date AND g.interval_start <= $2::date
    AND g.cluster_uuid::text = ANY($3::text[])
    AND g.schedule_type = 'all_hours'
    AND (COALESCE(cardinality($4::text[]), 0) = 0 OR g.node_name = ANY($4::text[]))
    AND (COALESCE(cardinality($5::text[]), 0) = 0 OR NOT (g.node_name = ANY($5::text[])))
    AND ($6::text = '' OR STRPOS(LOWER(g.gpu_model_name), LOWER($6)) > 0)
  GROUP BY g.cluster_uuid, g.node_name, g.gpu_model_name
) page_keys`

	args := []any{startD, endD, clusterUUIDs, nodeInclude, nodeExclude, gpuContains, cutoff, orgID}
	argIdx := 9
	if seek != nil && seek.ClusterUUID != "" {
		sortOp := ">"
		if orderDesc {
			sortOp = "<"
		}
		tie := "(page_keys.cluster_uuid, page_keys.node_name, page_keys.gpu_model_name)"
		if seek.SortValue != nil {
			q += fmt.Sprintf(` WHERE ((page_keys.%s) %s $%d OR ((page_keys.%s) IS NOT DISTINCT FROM $%d AND %s > ($%d, $%d, $%d)))`,
				sortCol, sortOp, argIdx, sortCol, argIdx,
				tie, argIdx+1, argIdx+2, argIdx+3)
			args = append(args, seek.SortValue, seek.SortValue, seek.ClusterUUID, seek.NodeName, seek.GPUModel)
			argIdx += 5
		} else {
			q += fmt.Sprintf(` WHERE %s > ($%d, $%d, $%d)`, tie, argIdx, argIdx+1, argIdx+2)
			args = append(args, seek.ClusterUUID, seek.NodeName, seek.GPUModel)
			argIdx += 3
		}
	}
	q += ` ORDER BY ` + strings.ReplaceAll(orderSQL, "g.", "page_keys.")

	if limit > 0 {
		q += fmt.Sprintf(` LIMIT $%d`, argIdx)
		args = append(args, limit)
		argIdx++
		if seek == nil && offset > 0 {
			q += fmt.Sprintf(` OFFSET $%d`, argIdx)
			args = append(args, offset)
		}
	}

	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list node GPU triples page: %w", err)
	}
	defer rows.Close()

	var out []NodeGPUTriple
	for rows.Next() {
		var t NodeGPUTriple
		if err := rows.Scan(&t.ClusterUUID, &t.NodeName, &t.GPUModel); err != nil {
			return nil, fmt.Errorf("scan node GPU triple: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GPUOrderColumnSupportsTriplePagination reports whether ORDER BY can be pushed down to gpu_container_digests grouping.
func GPUOrderColumnSupportsTriplePagination(orderByColumn string) bool {
	switch strings.TrimSpace(orderByColumn) {
	case "node_name", "cluster_uuid", "gpu_model", "gpu_model_name":
		return true
	default:
		return false
	}
}

// CountOrgGPUInventory returns how many distinct clusters hold GPU inventory
// for the visible clusters, and how many distinct (cluster, node, GPU model)
// devices that inventory describes. It unions the digests with the persisted
// recommendation tables (#1126): the two sources age out on different keys —
// digests by usage-month partition, persisted recommendations by write
// timestamp — so the digest partitions can go while the persisted rows still
// describe devices that were analysed and still have recommendations. On a
// live org the persisted rows are a subset of the digests, so the counts do not
// move.
func CountOrgGPUInventory(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string) (distinctClusters int, distinctTriples int, err error) {
	if len(clusterUUIDs) == 0 {
		return 0, 0, nil
	}

	// Clusters: any source that holds a row for the org, including rows without
	// a device identity.
	const qClusters = `
SELECT COUNT(*)::int FROM (
  SELECT g.cluster_uuid FROM gpu_container_digests g
   WHERE g.org_id = $2 AND g.cluster_uuid::text = ANY($1::text[])
     AND g.schedule_type = 'all_hours'
  UNION
  SELECT m.cluster_uuid FROM gpu_mig_recommendation_sets m
   WHERE m.org_id = $2 AND m.cluster_uuid::text = ANY($1::text[])
  UNION
  SELECT t.cluster_uuid FROM node_gpu_timeslicing_recommendations t
   WHERE t.org_id = $2 AND t.cluster_uuid::text = ANY($1::text[])
) clusters`
	if err := pool.QueryRow(ctx, qClusters, clusterUUIDs, orgID).Scan(&distinctClusters); err != nil {
		return 0, 0, fmt.Errorf("count org GPU inventory clusters: %w", err)
	}

	// Devices: only rows that name both a node and a model describe a triple.
	const qTriples = `
SELECT COUNT(*)::int FROM (
  SELECT g.cluster_uuid, g.node_name, g.gpu_model_name
    FROM gpu_container_digests g
   WHERE g.org_id = $2 AND g.cluster_uuid::text = ANY($1::text[])
     AND g.schedule_type = 'all_hours'
  UNION
  SELECT m.cluster_uuid, m.node_name, m.gpu_model_name
    FROM gpu_mig_recommendation_sets m
   WHERE m.org_id = $2 AND m.cluster_uuid::text = ANY($1::text[])
     AND m.node_name <> '' AND m.gpu_model_name <> ''
  UNION
  SELECT t.cluster_uuid, t.node_name, t.gpu_model
    FROM node_gpu_timeslicing_recommendations t
   WHERE t.org_id = $2 AND t.cluster_uuid::text = ANY($1::text[])
     AND t.node_name <> '' AND t.gpu_model <> ''
) devices`
	if err := pool.QueryRow(ctx, qTriples, clusterUUIDs, orgID).Scan(&distinctTriples); err != nil {
		return 0, 0, fmt.Errorf("count org GPU inventory devices: %w", err)
	}
	return distinctClusters, distinctTriples, nil
}
