package model

import "fmt"

// ClusterAliasExpr returns the display label for a row's cluster: the farm
// alias when the ingest row exists, the UUID text otherwise (#692, #1003,
// #1090).
//
// The same expression must be used for the returned field, the ORDER BY and
// any keyset seek over the label, so a client's next page is cut on the value
// it actually displays.
func ClusterAliasExpr(aliasRef, fallbackRef string) string {
	return fmt.Sprintf("COALESCE(%s, %s)", aliasRef, fallbackRef)
}

// ClusterAliasJoin returns the LEFT JOIN LATERAL clause that supplies the alias
// referenced by ClusterAliasExpr.
//
// LATERAL with LIMIT 1, not a plain JOIN: clusters has no
// UNIQUE(org_id, cluster_uuid), so a JOIN can multiply the base rows and
// corrupt meta.count. idx_clusters_org_id_uuid covers the probe and clusters is
// small (migration 000191), so this is one index lookup per returned row on a
// paginated page. The ORDER BY makes the pick deterministic when a UUID has
// more than one clusters row.
//
// Every argument is a SQL fragment spliced into the query. Callers pass
// constants or internal column references only — never a request value.
func ClusterAliasJoin(orgRef, uuidRef, aliasRef string) string {
	return fmt.Sprintf(`
		LEFT JOIN LATERAL (
			SELECT c.cluster_alias
			FROM clusters c
			WHERE c.org_id = %s
			  AND c.cluster_uuid = %s
			ORDER BY c.last_reported_at DESC NULLS LAST
			LIMIT 1
		) %s ON true`, orgRef, uuidRef, aliasRef)
}
