package model

import (
	"fmt"
	"strings"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
	"gorm.io/gorm"
)

// nativeNSKeysFilterAtoms maps namespace_recommendation_sets (ns) / clusters (c)
// filter clauses to their org_namespace_keys (onk) equivalents.
var nativeNSKeysFilterAtoms = map[string]string{
	"c.cluster_uuid = ?":                    "onk.cluster_uuid = ?",
	"c.cluster_uuid != ?":                   "onk.cluster_uuid != ?",
	"c.cluster_alias ILIKE ? ESCAPE '\\'":   "c.cluster_alias ILIKE ? ESCAPE '\\'",
	"LOWER(c.cluster_alias) = LOWER(?)":     "LOWER(c.cluster_alias) = LOWER(?)",
	"LOWER(c.cluster_alias) != LOWER(?)":    "LOWER(c.cluster_alias) != LOWER(?)",
	"ns.namespace_name ILIKE ? ESCAPE '\\'": "onk.namespace_name ILIKE ? ESCAPE '\\'",
	"ns.namespace_name = ?":                 "onk.namespace_name = ?",
	"ns.namespace_name != ?":                "onk.namespace_name != ?",
}

// nativeNSDetailOnlyQueryKeys are filters that can only apply on the detail
// (namespace_recommendation_sets) leg, not on org_namespace_keys.
var nativeNSDetailOnlyQueryKeys = map[string]struct{}{
	"ns.monitoring_end_time >= ?": {},
	"ns.monitoring_end_time < ?":  {},
	"ns.stale = ?":                {},
	"ns.engine IN ?":              {},
	"ns.term IN ?":                {},
	"ns.term NOT IN ?":            {},
	"ns.idle_state IN ?":          {},
	// #841 (branch review): accepted-but-dropped — detail-only under
	// #842's eligibility machinery.
	"ns.category IN ?": {},
}

// usesOrgNamespaceKeys returns true when the query should route through
// the org_namespace_keys path.
func usesOrgNamespaceKeys(queryParams map[string]interface{}) bool {
	stale, ok := queryParams["ns.stale = ?"]
	if !ok {
		return false
	}
	b, ok := stale.(bool)
	return ok && !b
}

// splitNativeNSListQueryParams divides query parameters into those that can
// filter org_namespace_keys (keysParams) and those that must filter the detail
// namespace_recommendation_sets rows (detailParams).
func splitNativeNSListQueryParams(queryParams map[string]interface{}) (keysParams, detailParams map[string]interface{}) {
	keysParams = make(map[string]interface{})
	detailParams = make(map[string]interface{})
	for key, values := range queryParams {
		if key == TagFiltersQueryKey {
			continue
		}
		if _, ok := nativeNSDetailOnlyQueryKeys[key]; ok {
			detailParams[key] = values
			continue
		}
		if isCompositeOfAtoms(key, nativeNSDetailOnlyQueryKeys, []string{" OR ", " AND "}) {
			detailParams[key] = values
			continue
		}
		if isAllowedNativeNamespaceQueryKey(key) {
			keysParams[key] = values
			if _, isAtom := nativeNSFilterAtoms[key]; isAtom ||
				isCompositeOfAtoms(key, nativeNSFilterAtoms, []string{" OR ", " AND "}) {
				detailParams[key] = values
			}
		}
	}
	return keysParams, detailParams
}

func remapNativeNSKeysQueryKey(key string) (string, bool) {
	if mapped, ok := nativeNSKeysFilterAtoms[key]; ok {
		return mapped, true
	}
	return remapCompositeNativeNSKeysQueryKey(key)
}

func remapCompositeNativeNSKeysQueryKey(key string) (string, bool) {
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
				mappedChunk, ok := remapNativeNSKeysQueryKey(chunk)
				if !ok {
					return "", false
				}
				remapped = append(remapped, mappedChunk)
			}
			return strings.Join(remapped, sep), true
		}
	}
	mapped, ok := nativeNSKeysFilterAtoms[k]
	return mapped, ok
}

// ApplyQueryParamsToNSKeys adds org_namespace_keys WHERE clauses from parsed query parameters.
func ApplyQueryParamsToNSKeys(query *gorm.DB, queryParams map[string]interface{}) *gorm.DB {
	for key, values := range queryParams {
		mappedKey, ok := remapNativeNSKeysQueryKey(key)
		if !ok {
			log.Warnf("ApplyQueryParamsToNSKeys: skipping unknown query key %q", key)
			continue
		}
		query = query.Where(mappedKey, bindQueryParamValues(mappedKey, values)...)
	}
	return query
}

// ApplyTagFiltersToNSKeys adds tag predicates on org_namespace_keys.
func ApplyTagFiltersToNSKeys(query *gorm.DB, orgID string, filters []TagFilter) *gorm.DB {
	if config.TagsSource() == "api" {
		return applyAPITagFiltersToNSKeys(query, filters)
	}
	return applyDBTagFiltersToNSKeys(query, orgID, filters)
}

func applyAPITagFiltersToNSKeys(query *gorm.DB, filters []TagFilter) *gorm.DB {
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		if len(f.Values) == 1 && f.Values[0] == "*" {
			query = query.Where(tagKeyExistsGorm("onk.resolved_tags"), f.Key)
			continue
		}
		pred, args := tagValueContainmentGorm("onk.resolved_tags", f)
		if pred == "" {
			continue
		}
		query = query.Where(pred, args...)
	}
	return query
}

func applyDBTagFiltersToNSKeys(query *gorm.DB, orgID string, filters []TagFilter) *gorm.DB {
	schema, err := tags.TenantSchema(orgID)
	if err != nil {
		log.Warnf("ApplyTagFiltersToNSKeys: invalid org_id %q: %v", orgID, err)
		return query
	}
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		// Same source, window and key-enabled check as every other db-mode
		// filter site (#815). The catalog's cluster/namespace arrays are
		// rebuilt over the whole reporting window, so unnest() pairs a
		// cluster with a namespace it may not own (#867).
		b := newGormTagFragmentBuilder()
		query = query.Where(b.labelSummaryTagMatch(schema, "onk.cluster_uuid::text", "onk.namespace_name", f), b.args...)
	}
	return query
}

// isNumericNSSort reports whether the namespace sort expression targets a
// numeric DB column whose text representation does not sort
// lexicographically the same as the numeric value (#843 — the same
// suffix-detection the container path uses).
func isNumericNSSort(sortExpr string) bool {
	numericSuffixes := []string{
		"_cents", "_millicores", "_kib", "_bytes", "_days", "_pct",
	}
	for _, s := range numericSuffixes {
		if strings.HasSuffix(sortExpr, s) {
			return true
		}
	}
	return false
}

// nsPageSortCol returns the SQL expression for ordering by
// ros_ns_page_sort, applying a numeric cast when the underlying column
// is numeric (#843 — mirrors the container's pageSortCol).
func nsPageSortCol(alias string, numericSort bool) string {
	col := alias + ".ros_ns_page_sort"
	if numericSort {
		return "(" + col + ")::numeric"
	}
	return col
}

// nativeNSSortUsesOrgKeysOnly reports whether sortExpr only references onk/c columns.
func nativeNSSortUsesOrgKeysOnly(sortExpr string) bool {
	return !strings.Contains(sortExpr, "ns.")
}

// remapNSSortExprToOrgKeys translates ns.* sort columns to org_namespace_keys (onk) aliases.
func remapNSSortExprToOrgKeys(sortExpr string) string {
	s := sortExpr
	s = strings.ReplaceAll(s, "ns.namespace_name", "onk.namespace_name")
	s = strings.ReplaceAll(s, "ns.cluster_uuid", "onk.cluster_uuid")
	return s
}

// remapNSSortExprToNRS translates ns.* sort columns to the nrs alias used
// when the keys path joins namespace_recommendation_sets.
func remapNSSortExprToNRS(sortExpr string) string {
	return strings.ReplaceAll(sortExpr, "ns.", "nrs.")
}

// applyNativeNamespaceKeysRBAC adds RBAC-based WHERE clauses for namespace keys queries.
func applyNativeNamespaceKeysRBAC(query *gorm.DB, userPerms map[string][]string) *gorm.DB {
	cfg := config.GetConfig()
	if !cfg.RBACEnabled {
		return query
	}
	if _, ok := userPerms["*"]; ok {
		return query
	}

	// #753: absent OpenShift grants are not unrestricted access.
	if !rbac.OpenShiftDataAccessEligible(userPerms) {
		return query.Where("1 = 0")
	}

	clusterPerms, hasCluster := userPerms["openshift.cluster"]
	projectPerms, hasProject := userPerms["openshift.project"]
	clusterAll := hasCluster && utils.StringInSlice("*", clusterPerms)
	projectAll := hasProject && utils.StringInSlice("*", projectPerms)

	if hasCluster && !clusterAll {
		query = query.Where("c.cluster_uuid IN (?)", clusterPerms)
	}
	if hasProject && !projectAll {
		query = query.Where("onk.namespace_name IN (?)", projectPerms)
	}
	return query
}

const nativeNSKeysNRSJoin = `JOIN namespace_recommendation_sets nrs ON nrs.org_id = onk.org_id
		AND nrs.cluster_uuid = onk.cluster_uuid
		AND nrs.namespace_name = onk.namespace_name
		AND nrs.term IS NOT NULL`

// getNativeNamespaceRecommendationsFromOrgKeys uses org_namespace_keys for count
// and page selection, then joins namespace_recommendation_sets for full detail.
func getNativeNamespaceRecommendationsFromOrgKeys(
	gdb *gorm.DB,
	orgID string,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	userPerms map[string][]string,
	currency string,
) (NativeNamespaceListPage, error) {
	db := gdb
	keysParams, detailParams := splitNativeNSListQueryParams(queryParams)

	limit := opts.Limit
	if opts.Format == "csv" {
		limit = config.GetConfig().RecordLimitCSV
	}
	pageLimit := limit + 1

	sortExpr, nsSortFilter := nativeNSSortExpr(opts.OrderBy)
	orderHow := opts.OrderHow
	if orderHow == "" {
		orderHow = listoptions.OrderDesc
	}

	// 1. Count query on org_namespace_keys
	countQuery := db.Table("org_namespace_keys onk").
		Select("onk.cluster_uuid, onk.namespace_name").
		Joins("JOIN clusters c ON c.cluster_uuid = onk.cluster_uuid AND c.org_id = ?", orgID).
		Where("onk.org_id = ?", orgID)
	countQuery = applyNativeNamespaceKeysRBAC(countQuery, userPerms)
	countQuery = ApplyQueryParamsToNSKeys(countQuery, keysParams)
	if tagFilters := TagFiltersFromParams(queryParams); len(tagFilters) > 0 {
		countQuery = ApplyTagFiltersToNSKeys(countQuery, orgID, tagFilters)
	}
	// #842 (branch review): detail-only predicates gate ELIGIBILITY — counts
	// and page selection — not merely rows after the page is chosen.
	countQuery = applyNativeNSDetailEligibility(countQuery, detailParams)

	// 2. Page keys query
	pageKeys := db.Table("org_namespace_keys onk").
		Joins("JOIN clusters c ON c.cluster_uuid = onk.cluster_uuid AND c.org_id = ?", orgID).
		Where("onk.org_id = ?", orgID)
	pageKeys = applyNativeNamespaceKeysRBAC(pageKeys, userPerms)
	pageKeys = ApplyQueryParamsToNSKeys(pageKeys, keysParams)
	if tagFilters := TagFiltersFromParams(queryParams); len(tagFilters) > 0 {
		pageKeys = ApplyTagFiltersToNSKeys(pageKeys, orgID, tagFilters)
	}
	pageKeys = applyNativeNSDetailEligibility(pageKeys, detailParams)

	keysOnlySort := nativeNSSortUsesOrgKeysOnly(sortExpr)
	var pageSortExpr string
	if keysOnlySort {
		pageSortExpr = remapNSSortExprToOrgKeys(sortExpr)
	} else {
		if nsSortFilter != "" {
			// #844: the variation aliases encode a term/engine — the
			// sort value comes from the matching row. A LEFT JOIN keeps
			// namespaces lacking the selected term (sorted as NULL —
			// the review's P2: the engine legitimately skips terms with
			// insufficient data; an inner join would drop them while
			// the count includes them).
			leftJoin := strings.Replace(nativeNSKeysNRSJoin, "JOIN", "LEFT JOIN", 1)
			pageKeys = pageKeys.Joins(leftJoin)
			pageKeys = pageKeys.Where(nsSortFilter)
		} else {
			pageKeys = pageKeys.Joins(nativeNSKeysNRSJoin)
			pageKeys = applyNSProjectionToSortJoin(pageKeys, queryParams)
		}
		pageSortExpr = remapNSSortExprToNRS(sortExpr)
	}

	selectPrefix := ""
	if !keysOnlySort {
		selectPrefix = "DISTINCT ON (onk.cluster_uuid, onk.namespace_name) "
	}
	pageKeys = pageKeys.Select(fmt.Sprintf(
		"%sonk.cluster_uuid, onk.namespace_name, %s AS ros_ns_page_sort",
		selectPrefix, pageSortTextExpr(pageSortExpr),
	))

	if keysOnlySort {
		pageKeys = pageKeys.Order(nativeNSKeysPageOrder("onk", pageSortExpr, orderHow))
		pageKeys = applyNativeNSKeysPageSeek(pageKeys, opts, pageSortExpr, orderHow)
	} else {
		pageKeys = pageKeys.Order(nativeNSKeysDistinctOnOrder())
	}

	numSort := isNumericNSSort(sortExpr)
	pageSubquery := db.Table("(?) AS page", pageKeys).
		Select("page.cluster_uuid, page.namespace_name, page.ros_ns_page_sort").
		Order(nativeNSKeysSubqueryPageOrder(orderHow, numSort))
	pageSubquery = applyNativeNSPageSeekOnPageKeys(pageSubquery, opts, orderHow, numSort)
	if !opts.HasCursor {
		pageSubquery = pageSubquery.Offset(opts.Offset)
	}
	pageSubquery = pageSubquery.Limit(pageLimit)

	// 3. Detail query
	t0 := time.Now().UTC()

	detailQuery := db.Table("namespace_recommendation_sets ns").
		Select(nativeNSSelect+", page.ros_ns_page_sort").
		Joins(`JOIN clusters c ON c.cluster_uuid = ns.cluster_uuid AND c.org_id = ?`, orgID).
		Joins(`JOIN (?) page ON page.cluster_uuid = ns.cluster_uuid AND page.namespace_name = ns.namespace_name`, pageSubquery).
		Where("ns.org_id = ?", orgID).
		Where("ns.term IS NOT NULL")
	detailQuery = applyNSQueryParams(detailQuery, detailParams)
	sqlRows, err := detailQuery.Order(nativeNSKeysDetailOrder(orderHow, numSort)).Rows()
	if err != nil {
		return NativeNamespaceListPage{}, err
	}
	defer func() { _ = sqlRows.Close() }()
	rows, err := scanNativeNamespaceRows(sqlRows, pageLimit*6)
	if err != nil {
		return NativeNamespaceListPage{}, err
	}

	results := assembleNativeNamespaceResults(rows, sortExpr, false, currency)

	hasNext := len(results) > limit
	var lastAnchor *NamespacePaginationAnchor
	if hasNext {
		last := results[limit-1]
		lastAnchor = &NamespacePaginationAnchor{
			SortValue:   last.PaginationSort,
			ClusterUUID: last.ClusterUUID,
			Namespace:   last.Project,
		}
		results = results[:limit]
	}

	totalNamespaces, err := resolveOrgNamespaceCount(orgID, db, countQuery)
	if err != nil {
		return NativeNamespaceListPage{}, err
	}
	log.Infof("native namespace list query (keys path): %dms (%d namespaces)", time.Since(t0).Milliseconds(), totalNamespaces)

	return NativeNamespaceListPage{
		Results:    results,
		Count:      int(totalNamespaces),
		HasNext:    hasNext,
		LastAnchor: lastAnchor,
	}, nil
}

// nativeNSKeysDetailOrder preserves page order for the keys path detail query.
// Uses ros_ns_page_sort (text cast) instead of ros_ns_page_sort_raw (typed) because
// the keys path page subquery only selects ros_ns_page_sort.
func nativeNSKeysDetailOrder(orderHow string, numericSort bool) string {
	nulls := "NULLS FIRST"
	if orderHow == listoptions.OrderDesc {
		nulls = "NULLS LAST"
	}
	return fmt.Sprintf("%s %s %s, page.cluster_uuid, page.namespace_name, ns.term, ns.engine", nsPageSortCol("page", numericSort), orderHow, nulls)
}

// nativeNSKeysPageOrder orders org_namespace_keys rows for direct pagination (identity sorts).
func nativeNSKeysPageOrder(alias, sortExpr, orderHow string) string {
	nulls := "NULLS FIRST"
	if orderHow == listoptions.OrderDesc {
		nulls = "NULLS LAST"
	}
	return fmt.Sprintf("%s %s %s, %s.cluster_uuid, %s.namespace_name",
		sortExpr, orderHow, nulls, alias, alias)
}

// nativeNSKeysDistinctOnOrder is the ORDER BY required by DISTINCT ON when the
// sort expression requires a JOIN to namespace_recommendation_sets. #923: the
// row selection picks the same row the detail collapse displays — the
// term/engine-ASC-first row among the projection-filtered rows — so the sort
// key is the value the response shows, not the extreme across all rows. The
// variation-alias branch pins its term/engine via nsSortFilter; the plain
// branch is constrained by applyNSProjectionToSortJoin.
func nativeNSKeysDistinctOnOrder() string {
	return "onk.cluster_uuid, onk.namespace_name, nrs.term ASC, nrs.engine ASC"
}

// applyNSProjectionToSortJoin constrains the page-key sort-value join to the
// request's term/engine projection (#923): the sort key must come from the
// same rows the detail query serves, so the served order matches the served
// column. Namespaces lacking the projected term are already excluded by the
// detail eligibility gating (#842), so the inner join drops nothing.
func applyNSProjectionToSortJoin(pageKeys *gorm.DB, queryParams map[string]interface{}) *gorm.DB {
	if terms, ok := queryParams["ns.term IN ?"].([]string); ok && len(terms) > 0 {
		pageKeys = pageKeys.Where("nrs.term IN ?", terms)
	}
	if engines, ok := queryParams["ns.engine IN ?"].([]string); ok && len(engines) > 0 {
		pageKeys = pageKeys.Where("nrs.engine IN ?", engines)
	}
	return pageKeys
}

// nativeNSKeysSubqueryPageOrder orders the page subquery after DISTINCT ON deduplication.
func nativeNSKeysSubqueryPageOrder(orderHow string, numericSort bool) string {
	nulls := "NULLS FIRST"
	if orderHow == listoptions.OrderDesc {
		nulls = "NULLS LAST"
	}
	return fmt.Sprintf(
		"%s %s %s, page.cluster_uuid, page.namespace_name",
		nsPageSortCol("page", numericSort), orderHow, nulls,
	)
}

// applyNativeNSKeysPageSeek applies cursor-based seek on org_namespace_keys for identity sorts.
func applyNativeNSKeysPageSeek(query *gorm.DB, opts listoptions.ListOptions, sortExpr, orderHow string) *gorm.DB {
	if !opts.HasCursor {
		return query
	}
	// #851: the anchor is stable UTC text — compare the timestamp as naive
	// UTC so PostgreSQL does not parse the offset-less anchor in the
	// session timezone.
	sortExpr = timestampSeekExpr(sortExpr)
	if opts.AfterNSSortPresent {
		tie := "(onk.cluster_uuid, onk.namespace_name)"
		sortValue := opts.AfterNSSortValue
		clusterUUID := opts.AfterNSClusterUUID
		namespace := opts.AfterNamespaceName

		var clause string
		var args []interface{}
		if orderHow == listoptions.OrderDesc {
			if sortValue == nil {
				clause = fmt.Sprintf("((%s) IS NULL AND %s > (?, ?))", sortExpr, tie)
				args = []interface{}{clusterUUID, namespace}
			} else {
				clause = fmt.Sprintf(
					"((%s) < ? OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?)))",
					sortExpr, sortExpr, sortExpr, tie,
				)
				args = []interface{}{sortValue, sortValue, clusterUUID, namespace}
			}
		} else {
			if sortValue == nil {
				clause = fmt.Sprintf(
					"((%s) IS NULL AND %s > (?, ?)) OR (%s) IS NOT NULL",
					sortExpr, tie, sortExpr,
				)
				args = []interface{}{clusterUUID, namespace}
			} else {
				clause = fmt.Sprintf(
					"((%s) > ? OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?)))",
					sortExpr, sortExpr, tie,
				)
				args = []interface{}{sortValue, sortValue, clusterUUID, namespace}
			}
		}
		return query.Where(clause, args...)
	}
	return query.Where("(onk.namespace_name, onk.cluster_uuid) > (?, ?)", opts.AfterNamespaceName, opts.AfterNSClusterUUID)
}

// applyNativeNSPageSeekOnPageKeys applies cursor-based seek on the page subquery for the keys path.
func applyNativeNSPageSeekOnPageKeys(query *gorm.DB, opts listoptions.ListOptions, orderHow string, numericSort bool) *gorm.DB {
	if !opts.HasCursor {
		return query
	}
	if opts.AfterNSSortPresent {
		sortCol := nsPageSortCol("page", numericSort)
		tie := "(page.cluster_uuid, page.namespace_name)"
		sortValue := opts.AfterNSSortValue
		clusterUUID := opts.AfterNSClusterUUID
		namespace := opts.AfterNamespaceName

		var clause string
		var args []interface{}
		if orderHow == listoptions.OrderDesc {
			if sortValue == nil {
				clause = fmt.Sprintf("((%s) IS NULL AND %s > (?, ?))", sortCol, tie)
				args = []interface{}{clusterUUID, namespace}
			} else {
				clause = fmt.Sprintf(
					"((%s) < ? OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?)))",
					sortCol, sortCol, sortCol, tie,
				)
				args = []interface{}{sortValue, sortValue, clusterUUID, namespace}
			}
		} else {
			if sortValue == nil {
				clause = fmt.Sprintf(
					"((%s) IS NULL AND %s > (?, ?)) OR (%s) IS NOT NULL",
					sortCol, tie, sortCol,
				)
				args = []interface{}{clusterUUID, namespace}
			} else {
				clause = fmt.Sprintf(
					"((%s) > ? OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?)))",
					sortCol, sortCol, tie,
				)
				args = []interface{}{sortValue, sortValue, clusterUUID, namespace}
			}
		}
		return query.Where(clause, args...)
	}
	return query.Where("(page.namespace_name, page.cluster_uuid) > (?, ?)", opts.AfterNamespaceName, opts.AfterNSClusterUUID)
}

// applyNativeNSDetailEligibility gates org_namespace_keys rows on the
// EXISTENCE of a matching namespace_recommendation_sets row carrying the
// detail-only predicates (#842, branch review finding 3): counts and page
// selection must see the same eligibility the detail query enforces. The
// identity shape mirrors nativeNSKeysNRSJoin. No-op when no detail
// predicates exist.
func applyNativeNSDetailEligibility(query *gorm.DB, detailParams map[string]interface{}) *gorm.DB {
	if len(detailParams) == 0 {
		return query
	}
	prefix := "EXISTS (SELECT 1 FROM namespace_recommendation_sets ns WHERE ns.org_id = onk.org_id" +
		" AND ns.cluster_uuid = onk.cluster_uuid AND ns.namespace_name = onk.namespace_name" +
		" AND ns.term IS NOT NULL"
	// ONE EXISTS containing ALL detail predicates — the conjunction must
	// hold on ONE row (per-predicate EXISTSes could match different rows
	// of the same identity; see the container helper). Each predicate is
	// parenthesized; ns.stale is excluded (the keys routing already
	// requires it).
	var sb strings.Builder
	sb.WriteString(prefix)
	var args []interface{}
	for key, values := range detailParams {
		if key == "ns.stale = ?" {
			continue
		}
		sb.WriteString(" AND (" + key + ")")
		args = append(args, bindQueryParamValues(key, values)...)
	}
	if len(args) == 0 {
		return query
	}
	return query.Where(sb.String()+")", args...)
}
