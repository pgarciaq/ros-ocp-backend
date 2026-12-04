package model

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
)

// compatContainerOrderByColumn translates an allowlisted container sort column
// into the column that holds the value the compat list serves.
//
// #1112 / #1114: ContainerAllowedOrderBy still names legacy shapes —
// recommendation_sets.cpu_request_current, memory_request_current and the
// twelve cpu_/memory_variation_<term>_<engine>_pct columns. Native ingestion
// writes the generic columns instead (current_cpu_request_millicores,
// current_memory_request_kib, variation_cpu_request_pct,
// variation_memory_request_pct), so ordering by the legacy name sorted an
// all-NULL column: PostgreSQL appended the container_id tiebreak and the list
// came back in insertion order whatever header the user clicked.
//
// Both compat list paths collapse to the short/cost representative row
// (GetRecommendationSets and GetHCPRecommendationSets pin it), so every
// per-term variation key resolves to that row's variation — the value the
// response displays — and the request pair resolves to the native amounts.
// The native list keeps its own per-term pin (nativeContainerSortExpr); it
// must not use this mapping.
func compatContainerOrderByColumn(dbCol string) string {
	switch dbCol {
	case listoptions.ContainerAllowedOrderBy["cpu_request_current"]:
		return "recommendation_sets.current_cpu_request_millicores"
	case listoptions.ContainerAllowedOrderBy["memory_request_current"]:
		return "recommendation_sets.current_memory_request_kib"
	}
	if col, ok := compatContainerVariationColumn[dbCol]; ok {
		return col
	}
	return dbCol
}

// compatContainerVariationColumn maps each per-term/per-engine variation DB
// column to the generic variation column the compat pinned row carries.
var compatContainerVariationColumn = func() map[string]string {
	out := make(map[string]string, len(listoptions.ContainerAllowedOrderBy))
	for apiKey, dbCol := range listoptions.ContainerAllowedOrderBy {
		m := containerVariationOrderByRe.FindStringSubmatch(apiKey)
		if m == nil {
			continue
		}
		col := "recommendation_sets.variation_cpu_request_pct"
		if m[1] == "memory" {
			col = "recommendation_sets.variation_memory_request_pct"
		}
		out[dbCol] = col
	}
	return out
}()
