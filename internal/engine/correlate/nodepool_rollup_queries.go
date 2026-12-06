package correlate

// The NodePool rollup readers. Both filter by (org_id, hc_cluster_id, ...) —
// the predicate migrations/000233_hosted_nodepool_rollup_read_index.up.sql
// serves (#1077). 000209's primary key puts cluster_uuid between org_id and
// hc_cluster_id, so the PK cannot use hc_cluster_id as an index condition and
// these queries would scan every org row inside the pruned partitions, once per
// HC per evaluation cycle.
//
// Package-level so the index contract test EXPLAINs the same statements the
// evaluators run — a transcribed copy could drift from production SQL.
const (
	// poolDayStatesQuery reads per-day pool snapshots for one HC in range.
	poolDayStatesQuery = `
		SELECT window_start, pool_name, spec_replicas, status_replicas
		FROM hosted_nodepool_rollups
		WHERE org_id = $1 AND hc_cluster_id = $2
		  AND window_start >= $3 AND window_end <= $4
		ORDER BY window_start ASC`

	// hcWorkerNodesQuery sums the latest spec_replicas per pool for the HC —
	// authoritative pool counts for the reclaim estimate.
	hcWorkerNodesQuery = `
		SELECT COALESCE(SUM(spec_replicas), 0) FROM (
			SELECT DISTINCT ON (pool_name) pool_name, spec_replicas
			FROM hosted_nodepool_rollups
			WHERE org_id = $1 AND hc_cluster_id = $2
			ORDER BY pool_name, collected_at DESC
		) latest`
)
