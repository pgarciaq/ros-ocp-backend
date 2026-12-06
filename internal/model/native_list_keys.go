package model

import (
	"sort"
	"strings"

	"gorm.io/gorm"
)

var nativeRecKeysFilterAtoms = map[string]string{
	"c.cluster_uuid = ?":                    "ock.cluster_uuid = ?",
	"c.cluster_uuid != ?":                   "ock.cluster_uuid != ?",
	"c.cluster_alias ILIKE ? ESCAPE '\\'":   "c.cluster_alias ILIKE ? ESCAPE '\\'",
	"LOWER(c.cluster_alias) = LOWER(?)":     "LOWER(c.cluster_alias) = LOWER(?)",
	"LOWER(c.cluster_alias) != LOWER(?)":    "LOWER(c.cluster_alias) != LOWER(?)",
	"rs.namespace ILIKE ? ESCAPE '\\'":      "ock.namespace ILIKE ? ESCAPE '\\'",
	"rs.namespace = ?":                      "ock.namespace = ?",
	"rs.namespace != ?":                     "ock.namespace != ?",
	"rs.workload ILIKE ? ESCAPE '\\'":       "ock.workload ILIKE ? ESCAPE '\\'",
	"rs.workload = ?":                       "ock.workload = ?",
	"rs.workload != ?":                      "ock.workload != ?",
	"rs.workload_type ILIKE ? ESCAPE '\\'":  "ock.workload_type ILIKE ? ESCAPE '\\'",
	"rs.workload_type = ?":                  "ock.workload_type = ?",
	"rs.workload_type != ?":                 "ock.workload_type != ?",
	"LOWER(rs.workload_type) = ?":           "LOWER(ock.workload_type) = ?",
	"LOWER(rs.workload_type) != ?":          "LOWER(ock.workload_type) != ?",
	"rs.container_name ILIKE ? ESCAPE '\\'": "ock.container_name ILIKE ? ESCAPE '\\'",
	"rs.container_name = ?":                 "ock.container_name = ?",
	"rs.container_name != ?":                "ock.container_name != ?",
	"rs.stale = ?":                          "ock.is_stale = ?",
}

var nativeRecDetailOnlyQueryKeys = map[string]struct{}{
	"rs.updated_at >= ?":         {},
	"rs.updated_at < ?":          {},
	"rs.has_gpu = ?":             {},
	"rs.gpu_classification IN ?": {},
	"rs.idle_state IN ?":         {},
	"rs.gpu_idle_state IN ?":     {},
	"rs.term IN ?":               {},
	"rs.term NOT IN ?":           {},
	// #841 (branch review): accepted-but-dropped filters — these are
	// recommendation-dependent predicates and were classified into NEITHER
	// leg, so the keys remapper logged "skipping unknown query key" and
	// the filter silently disappeared. Detail-only classification puts
	// them under #842's eligibility machinery.
	"rs.engine IN ?":   {},
	"rs.category IN ?": {},
}

func usesOrgContainerKeys(_ map[string]interface{}) bool {
	return true
}

func splitNativeListQueryParams(queryParams map[string]interface{}) (keysParams, detailParams map[string]interface{}) {
	keysParams = make(map[string]interface{})
	detailParams = make(map[string]interface{})
	for key, values := range queryParams {
		if key == TagFiltersQueryKey {
			continue
		}
		if _, ok := nativeRecDetailOnlyQueryKeys[key]; ok {
			detailParams[key] = values
			continue
		}
		if isCompositeOfAtoms(key, nativeRecDetailOnlyFilterAtoms, []string{" OR ", " AND "}) {
			detailParams[key] = values
			continue
		}
		if isAllowedNativeRecommendationQueryKey(key) {
			keysParams[key] = values
			// Identity filters must also constrain recommendation_sets rows. The org_keys
			// leg alone is insufficient when org_container_keys collapses workload_type
			// (and cluster) across tenants of the same namespace/workload/container tuple.
			if _, isAtom := nativeRecFilterAtoms[key]; isAtom ||
				isCompositeOfAtoms(key, nativeRecFilterAtoms, []string{" OR ", " AND "}) {
				detailParams[key] = values
			}
			// Stale filter must also constrain the detail join so that the
			// recommendation_sets rows matched are consistent with the keys page.
			if key == "rs.stale = ?" {
				detailParams[key] = values
			}
		}
	}
	return keysParams, detailParams
}

// detailPredicateClause renders detailParams as ONE parenthesized, AND-ed
// predicate against a page join's alias, with its bind arguments in the same
// order. detailParams are written against the detail query's alias (rs / ns);
// fromAlias and toAlias translate them for a join that renames it (the
// namespace keys page joins namespace_recommendation_sets as nrs).
//
// Keys are sorted so the SQL text and argument order are deterministic.
// Each predicate is wrapped in parentheses: the allowlist accepts composite
// atoms whose top-level OR would otherwise split the surrounding AND (#842).
func detailPredicateClause(detailParams map[string]interface{}, fromAlias, toAlias string) (string, []interface{}) {
	keys := make([]string, 0, len(detailParams))
	for key := range detailParams {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var sb strings.Builder
	var args []interface{}
	for _, key := range keys {
		pred := key
		if fromAlias != toAlias {
			pred = strings.ReplaceAll(pred, fromAlias+".", toAlias+".")
		}
		if sb.Len() > 0 {
			sb.WriteString(" AND ")
		}
		sb.WriteString("(" + pred + ")")
		args = append(args, bindQueryParamValues(pred, detailParams[key])...)
	}
	return sb.String(), args
}

// applyDetailPredicatesToSortJoin constrains a page-key sort-value join to
// every predicate the detail query applies: the term/engine projection
// (#1025) AND the request's window and row filters (#1101).
//
// Both list keys paths keep one row per key with DISTINCT ON ordered
// term/engine first, and assembly displays the term/engine-ASC-first row the
// detail query returns. When the sort join was constrained by the projection
// alone, a sibling row OUTSIDE the window supplied ros_*_page_sort while the
// response displayed a different row: the served order contradicted the served
// column and the cursor's sv carried the hidden value. #1025 fixed the
// projection half; this covers the window/filter half.
//
// Keys without a matching row are already excluded by
// applyNative*DetailEligibility, which counts and pages them, so the inner
// join drops nothing the count includes.
func applyDetailPredicatesToSortJoin(query *gorm.DB, detailParams map[string]interface{}, fromAlias, toAlias string) *gorm.DB {
	clause, args := detailPredicateClause(detailParams, fromAlias, toAlias)
	if clause == "" {
		return query
	}
	return query.Where(clause, args...)
}

// pinnedSortOnClause renders the ON clause of a variation-pinned LEFT JOIN:
// the alias's term/engine (#996) AND every predicate the detail query applies
// (#1106).
//
// The pin alone matched any term/engine row, including rows the request's
// window or row filters exclude, so a pinned variation sort ordered the page
// (and stamped the cursor's sv) from a row the response never displays. With
// the detail predicates in the ON clause the pin can only see rows the detail
// query serves.
//
// The join stays LEFT, so the strict-NULL contract holds: a key without an
// eligible pinned row keeps a NULL sort value, sorts last, and continues by
// key tuple. A pin that conflicts with filter[term]/filter[engine] matches no
// row at all and degenerates to that same key order — recorded on #1106 as the
// chosen semantics, not a silent substitution of another term's value.
func pinnedSortOnClause(pin *variationPin, detailParams map[string]interface{}, pinAlias, fromAlias, toAlias string) (string, []interface{}) {
	clause, args := pin.onClause(pinAlias)
	detailClause, detailArgs := detailPredicateClause(detailParams, fromAlias, toAlias)
	if detailClause != "" {
		clause += " AND " + detailClause
		args = append(args, detailArgs...)
	}
	return clause, args
}

func remapNativeKeysQueryKey(key string) (string, bool) {
	if mapped, ok := nativeRecKeysFilterAtoms[key]; ok {
		return mapped, true
	}
	return remapCompositeNativeKeysQueryKey(key)
}

func remapCompositeNativeKeysQueryKey(key string) (string, bool) {
	k := strings.TrimSpace(key)
	if k == "" {
		return "", false
	}
	for len(k) >= 2 && k[0] == '(' && k[len(k)-1] == ')' {
		k = strings.TrimSpace(k[1 : len(k)-1])
	}
	for _, sep := range []string{" OR ", " AND "} {
		chunks := splitAtTopLevelSep(k, sep)
		if len(chunks) > 1 {
			remapped := make([]string, 0, len(chunks))
			for _, chunk := range chunks {
				mappedChunk, ok := remapNativeKeysQueryKey(chunk)
				if !ok {
					return "", false
				}
				remapped = append(remapped, mappedChunk)
			}
			return strings.Join(remapped, sep), true
		}
	}
	mapped, ok := nativeRecKeysFilterAtoms[k]
	return mapped, ok
}

// ApplyQueryParamsToKeys adds key-table WHERE clauses from parsed query parameters.
func ApplyQueryParamsToKeys(query *gorm.DB, queryParams map[string]interface{}) *gorm.DB {
	for key, values := range queryParams {
		mappedKey, ok := remapNativeKeysQueryKey(key)
		if !ok {
			log.Warnf("ApplyQueryParamsToKeys: skipping unknown query key %q", key)
			continue
		}
		query = query.Where(mappedKey, bindQueryParamValues(mappedKey, values)...)
	}
	return query
}

// applyNativeContainerDetailEligibility gates key-table rows on the
// EXISTENCE of a matching recommendation row carrying the detail-only
// predicates (#842, branch review finding 3): counts and page selection
// must see the same eligibility the detail query enforces, or a page of
// nonmatching keys swallows the limit and HasNext reports no continuation
// while matches remain beyond the selected keys. The identity shape
// mirrors nativeContainerRSJoin. No-op when no detail predicates exist —
// the common unfiltered path pays nothing.
func applyNativeContainerDetailEligibility(query *gorm.DB, detailParams map[string]interface{}) *gorm.DB {
	if len(detailParams) == 0 {
		return query
	}
	prefix := "EXISTS (SELECT 1 FROM recommendation_sets rs WHERE rs.org_id = ock.org_id" +
		" AND rs.cluster_uuid = ock.cluster_uuid AND rs.namespace = ock.namespace" +
		" AND rs.workload = ock.workload AND rs.workload_type = ock.workload_type" +
		" AND rs.container_name = ock.container_name"
	// ONE EXISTS containing ALL detail predicates (#841 review F1):
	// per-predicate EXISTSes could match DIFFERENT rows of the same
	// identity — (engine=cost, category=zombie) and (engine=performance,
	// category=optimized) satisfy engine=performance AND category=zombie
	// across two rows while no single row does — counting and paging the
	// identity but returning no detail. A single EXISTS requires the
	// conjunction on ONE row, exactly what the detail query enforces.
	// Each predicate is PARENTHESIZED: an unparenthesized OR would split
	// the AND and let the second disjunct escape the identity scope
	// (#842 review — a tenant-scope bypass). rs.stale is EXCLUDED — the
	// keys leg already filters ock.is_stale; excluding it keeps the
	// default request from doubling that check.
	//
	// Binding: predicates concatenate with their values in matching
	// order — the distributor's per-key output is flattened into the
	// combined argument list.
	var sb strings.Builder
	sb.WriteString(prefix)
	var args []interface{}
	for key, values := range detailParams {
		if key == "rs.stale = ?" {
			continue
		}
		sb.WriteString(" AND (" + key + ")")
		args = append(args, bindQueryParamValues(key, values)...)
	}
	// Only rs.stale was in detailParams (or nothing was): the keys leg already
	// filters ock.is_stale, so there is no eligibility predicate to add.
	if len(args) == 0 {
		return query
	}
	return query.Where(sb.String()+")", args...)
}
