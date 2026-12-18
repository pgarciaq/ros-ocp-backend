package model

import (
	"fmt"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"gorm.io/gorm"
)

// compatNamespaceVariationPinFor maps each per-term/per-engine variation
// namespace sort column to the sibling row that carries its value.
var compatNamespaceVariationPinFor = compatVariationPinsFor(listoptions.NsAllowedOrderBy)

// compatNamespaceOrderBy translates an allowlisted namespace sort column into
// the expression that holds the value the compat list serves.
//
// #1174 / V21-LEG1-S13-01, namespace surface: the compat namespace list
// collapses to the short/cost representative row (#607) and synthesizes its
// response blob from every term/engine sibling, exactly like the container
// collapse. The twelve per-term sort keys nevertheless pointed at
// namespace_recommendation_sets.<term>_<engine>_pct, which native ingestion
// never writes (librobne/pgrec/namespace.go populates only the generic
// variation_cpu_request_pct / variation_memory_request_pct). For native data
// the sort was therefore a silent no-op on all twelve keys — the #1112 class,
// the list came back in tiebreak order whatever header was clicked — and for
// legacy blob rows it read the pinned short/cost value while the client saw
// another term (#1174's mismatch).
//
// Each key now reads the sibling row it names through a LEFT JOIN on
// (org_id, cluster_uuid, namespace_name, term, engine); COALESCE keeps a
// namespace without that sibling sorted by its pinned value instead of
// dropping it. The join is 1:0..1 under idx_ns_recs_native_key, the partial
// unique index on exactly that key.
//
// The container surface needs the same sibling read (compatContainerOrderBy);
// both are exercised by the *_1174_test.go fixtures.
func compatNamespaceOrderBy(dbCol string) compatVariationSort {
	if pin, ok := compatNamespaceVariationPinFor[dbCol]; ok {
		return compatVariationSort{
			expr: fmt.Sprintf("COALESCE(sort_sibling.%s, namespace_recommendation_sets.%s)", pin.column, pin.column),
			pin:  pin,
		}
	}
	return compatVariationSort{expr: dbCol}
}

// namespaceCompatSiblingJoinTemplate is the join applyNamespaceCompatSiblingJoin
// adds. The term list is interpolated from the fixed vocabulary; the engine
// stays a bind parameter.
const namespaceCompatSiblingJoinTemplate = "LEFT JOIN namespace_recommendation_sets AS sort_sibling" +
	" ON sort_sibling.org_id = namespace_recommendation_sets.org_id" +
	" AND sort_sibling.cluster_uuid = namespace_recommendation_sets.cluster_uuid" +
	" AND sort_sibling.namespace_name = namespace_recommendation_sets.namespace_name" +
	" AND sort_sibling.term IN (%s)" +
	" AND sort_sibling.engine = ?"

// applyNamespaceCompatSiblingJoin adds the LEFT JOIN a per-term namespace
// variation sort needs. Like its container twin it must stay off the count
// queries. The org_id predicate is mandatory: cluster_uuid plus namespace_name
// is not globally unique, so without it a co-registered org's namespace row
// could satisfy the join and duplicate every page row.
func applyNamespaceCompatSiblingJoin(query *gorm.DB, sort compatVariationSort) *gorm.DB {
	if sort.pin == nil {
		return query
	}
	return query.Joins(fmt.Sprintf(namespaceCompatSiblingJoinTemplate, compatTermLiterals(sort.pin.terms)), sort.pin.engine)
}
