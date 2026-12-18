package model

import (
	"fmt"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"gorm.io/gorm"
)

// compatVariationSort is one ordering for a compat list: the SQL expression to
// order by and, for per-term variation keys, the sibling row the order value
// must come from. Shared by the container and namespace compat surfaces.
type compatVariationSort struct {
	expr string
	pin  *compatVariationPin
}

// compatVariationPin names the stored row a variation sort reads. terms is a
// vocabulary list, not a single value: the compat pin is bilingual
// (term IN ('short','short_term')) because the kruize poller wrote
// short_term/medium_term/long_term while the native engine emits
// short/medium/long (#844, #852). A container carries six rows: three terms by
// two engines, one per (container_id, term, engine).
//
// That one-row-per-term property is NOT enforced by 000028's primary key: the
// PK is the eight payload columns and does not include container_id.
// (org_id, container_id, term, engine) is unique only because container_id is
// a v5 digest of those same columns (librobne/pgrec/id.go). A container
// carrying both 'medium' and 'medium_term' would match the join twice; no
// writer produces that state today — native writes short/medium/long, and
// legacy *_term rows keep the NULL container_id that 000030 left unbackfilled,
// so NULL = NULL never joins. The namespace surface guards the same key with a
// real unique index (idx_ns_recs_native_key).
type compatVariationPin struct {
	terms  []string
	engine string
	column string
}

// compatTermVocabulary lists the spellings a stored term may carry. Fixed
// table: never built from request input.
var compatTermVocabulary = map[string][]string{
	"short":  {"short", "short_term"},
	"medium": {"medium", "medium_term"},
	"long":   {"long", "long_term"},
}

// compatContainerOrderBy translates an allowlisted container sort column into
// the expression that holds the value the compat list serves.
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
// #1174 / V21-LEG1-S13-01: both compat list paths collapse to the short/cost
// representative row (#607), but the response is synthesized from every
// sibling row. The twelve per-term keys therefore cannot all resolve to the
// pinned row's variation: ordering by cpu_variation_medium_performance read
// the short/cost value while the client could see the medium/performance one.
// Each key now reads the row it names, through a LEFT JOIN on
// (org_id, container_id, term, engine); COALESCE keeps a container without
// that sibling sorted by its pinned value instead of dropping it. The native
// list has its own per-term pin (nativeContainerSortExpr) and must not use
// this mapping.
//
// Known divergence, deliberately not fixed here: the sort reads the stored
// INTEGER variation (librobne/types/quality_utils.go ComputeVariation) while
// the compat response clears stored pcts and displays a recomputed float
// (recommendation_set.go's StoredVariationPcts reset), so a sub-1pp
// disagreement between sort key and displayed value remains possible. Ties
// resolve on the container_id secondary order (#1174 tracker row).
func compatContainerOrderBy(dbCol string) compatVariationSort {
	switch dbCol {
	case listoptions.ContainerAllowedOrderBy["cpu_request_current"]:
		return compatVariationSort{expr: "recommendation_sets.current_cpu_request_millicores"}
	case listoptions.ContainerAllowedOrderBy["memory_request_current"]:
		return compatVariationSort{expr: "recommendation_sets.current_memory_request_kib"}
	}
	if pin, ok := compatContainerVariationPinFor[dbCol]; ok {
		return compatVariationSort{
			expr: fmt.Sprintf("COALESCE(sort_sibling.%s, recommendation_sets.%s)", pin.column, pin.column),
			pin:  pin,
		}
	}
	return compatVariationSort{expr: dbCol}
}

// compatContainerVariationPinFor maps each per-term/per-engine variation DB
// column to the sibling row that carries its value.
var compatContainerVariationPinFor = compatVariationPinsFor(listoptions.ContainerAllowedOrderBy)

// compatVariationPinsFor builds the DB-column → sibling-pin map for one
// allowlist. Both compat surfaces carry the twelve keys in the same shape
// (cpu_/memory_variation_<term>_<engine>), so one parser serves the container
// and namespace maps; only the DB column prefix differs.
func compatVariationPinsFor(allow listoptions.OrderByMap) map[string]*compatVariationPin {
	out := make(map[string]*compatVariationPin, len(allow))
	for apiKey, dbCol := range allow {
		m := containerVariationOrderByRe.FindStringSubmatch(apiKey)
		if m == nil {
			continue
		}
		column := "variation_cpu_request_pct"
		if m[1] == "memory" {
			column = "variation_memory_request_pct"
		}
		out[dbCol] = &compatVariationPin{
			terms:  compatTermVocabulary[containerVariationTermSuffix[m[2]]],
			engine: m[3],
			column: column,
		}
	}
	return out
}

// compatTermLiterals renders a term vocabulary as SQL string literals. The
// list comes from the fixed compatTermVocabulary table above — never from
// request input.
func compatTermLiterals(terms []string) string {
	quoted := make([]string, len(terms))
	for i, term := range terms {
		quoted[i] = "'" + strings.ReplaceAll(term, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}

// compatSiblingJoinTemplate is the join applyCompatSiblingJoin adds. The term
// list is interpolated; the engine stays a bind parameter.
const compatSiblingJoinTemplate = "LEFT JOIN recommendation_sets AS sort_sibling" +
	" ON sort_sibling.org_id = recommendation_sets.org_id" +
	" AND sort_sibling.container_id = recommendation_sets.container_id" +
	" AND sort_sibling.term IN (%s)" +
	" AND sort_sibling.engine = ?"

// applyCompatSiblingJoin adds the LEFT JOIN a per-term variation sort needs.
// It must stay off the count queries: the join adds at most one row per pinned
// row (see compatVariationPin for the invariant and its one loose edge), so
// counts would survive it, but keeping the two concerns apart is what makes
// that property obvious.
//
// The term list is rendered as literals because it comes from the fixed
// compatTermVocabulary table above — never from the request; the engine is a
// bind parameter. The org_id predicate is mandatory: container_id does not
// encode the org and cluster_uuid is not globally unique, so without it a
// co-registered org's row could satisfy the join and multiply rows.
func applyCompatSiblingJoin(query *gorm.DB, sort compatVariationSort) *gorm.DB {
	if sort.pin == nil {
		return query
	}
	return query.Joins(fmt.Sprintf(compatSiblingJoinTemplate, compatTermLiterals(sort.pin.terms)), sort.pin.engine)
}
