package model

import (
	"fmt"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"gorm.io/gorm"
)

// nativeContainerPageSortExpr returns the ORDER BY expression for container list pagination.
func nativeContainerPageSortExpr(orderByDBCol string) (sortExpr string, pin *variationPin) {
	return nativeContainerSortExpr(orderByDBCol)
}

// nativeContainerDistinctOnOrder is the ORDER BY required by PostgreSQL DISTINCT ON for container pages.
//
// #1025: term/engine order FIRST, then the sort expression. DISTINCT ON keeps
// the first row of each key, and the detail query's collapse
// (nativeContainerDetailOrder ends with rs.term, rs.engine) displays
// rowGroup[0] — the term/engine-ASC-first row. Selecting the same row here
// makes ros_container_page_sort the value the response actually shows. With
// the sort expression first, the page key came from whichever sibling row had
// the extreme value and reordered/dropped containers relative to the value
// they displayed.
func nativeContainerDistinctOnOrder(sortExpr, orderHow string) string {
	return fmt.Sprintf(
		"rs.cluster_uuid, rs.namespace, rs.workload, rs.workload_type, rs.container_name, rs.term ASC, rs.engine ASC, %s %s NULLS LAST",
		sortExpr, orderHow,
	)
}

// remapSortExprToOrgKeys translates rs.* sort columns to org_container_keys (ock) aliases.
func remapSortExprToOrgKeys(sortExpr string) string {
	s := sortExpr
	s = strings.ReplaceAll(s, "rs.namespace", "ock.namespace")
	s = strings.ReplaceAll(s, "rs.workload", "ock.workload")
	s = strings.ReplaceAll(s, "rs.workload_type", "ock.workload_type")
	s = strings.ReplaceAll(s, "rs.container_name", "ock.container_name")
	return s
}

// nativeContainerKeysDistinctOnOrder is DISTINCT ON order when paging ock joined to rs for rs-only sorts.
// #1025: same row-selection rule as nativeContainerDistinctOnOrder — term/engine
// first so the page key carries the displayed row's value.
func nativeContainerKeysDistinctOnOrder(sortExpr, orderHow string) string {
	return fmt.Sprintf(
		"ock.cluster_uuid, ock.namespace, ock.workload, ock.workload_type, ock.container_name, rs.term ASC, rs.engine ASC, %s %s NULLS LAST",
		sortExpr, orderHow,
	)
}

// applyNativeContainerProjectionToSortJoin constrains the page-key
// sort-value join to the request's term/engine projection (#1025). The sort
// key must come from the same rows the detail query serves, or a
// term-projected list orders by a sibling row the response never shows.
// Containers without a projected row are already excluded by the detail
// eligibility gating (#842), so this inner-join predicate drops nothing that
// is counted.
func applyNativeContainerProjectionToSortJoin(pageKeys *gorm.DB, queryParams map[string]interface{}) *gorm.DB {
	if terms, ok := queryParams["rs.term IN ?"].([]string); ok && len(terms) > 0 {
		pageKeys = pageKeys.Where("rs.term IN ?", terms)
	}
	if terms, ok := queryParams["rs.term NOT IN ?"].([]string); ok && len(terms) > 0 {
		pageKeys = pageKeys.Where("rs.term NOT IN ?", terms)
	}
	if engines, ok := queryParams["rs.engine IN ?"].([]string); ok && len(engines) > 0 {
		pageKeys = pageKeys.Where("rs.engine IN ?", engines)
	}
	return pageKeys
}

// nativeContainerKeysPageOrder orders org_container_keys page selection (must match keyset seek).
func nativeContainerKeysPageOrder(sortExpr, orderHow string) string {
	return fmt.Sprintf(
		"%s %s NULLS LAST, ock.cluster_uuid, ock.namespace, ock.workload, ock.workload_type, ock.container_name",
		sortExpr, orderHow,
	)
}

// isNumericPageSort returns true when the sort expression targets a numeric DB
// column whose text representation does not sort lexicographically the same as
// the numeric value (e.g. "9" > "10" in text but 9 < 10 as integers).
func isNumericPageSort(sortExpr string) bool {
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

// pageSortCol returns the SQL expression for ordering by ros_container_page_sort,
// applying a numeric cast when the underlying column is numeric.
func pageSortCol(alias string, numericSort bool) string {
	col := alias + ".ros_container_page_sort"
	if numericSort {
		return fmt.Sprintf("(%s)::bigint", col)
	}
	return col
}

// nativeContainerPageOrder orders the paginated container key subquery (must match keyset seek).
func nativeContainerPageOrder(orderHow string, numericSort bool) string {
	const pageAlias = "page" // sole caller orders the page subquery
	return fmt.Sprintf(
		"%s %s NULLS LAST, %s.cluster_uuid, %s.namespace, %s.workload, %s.workload_type, %s.container_name",
		pageSortCol(pageAlias, numericSort), orderHow, pageAlias, pageAlias, pageAlias, pageAlias, pageAlias,
	)
}

// nativeContainerDetailOrder preserves page order when expanding term/engine rows for assembly.
func nativeContainerDetailOrder(orderHow string, numericSort bool) string {
	return fmt.Sprintf(
		"%s %s NULLS LAST, page.cluster_uuid, page.namespace, page.workload, page.workload_type, page.container_name, rs.term, rs.engine",
		pageSortCol("page", numericSort), orderHow,
	)
}

// nativeContainerSeekClause builds the keyset seek predicate for a sort
// expression and tie-break tuple. Shared by the pre-dedup seeks (rs/ock
// aliases) and the post-dedup page seek (#1025).
func nativeContainerSeekClause(sortExpr, tie, orderHow string, sortValue interface{}, clusterUUID, namespace, workload, workloadType, container string) (string, []interface{}) {
	tieArgs := []interface{}{clusterUUID, namespace, workload, workloadType, container}
	if sortValue == nil {
		return fmt.Sprintf(
			"((%s) IS NULL AND %s > (?, ?, ?, ?, ?))",
			sortExpr, tie,
		), tieArgs
	}
	if orderHow == listoptions.OrderDesc {
		return fmt.Sprintf(
			"((%s) < ? OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?, ?, ?, ?)))",
			sortExpr, sortExpr, sortExpr, tie,
		), append([]interface{}{sortValue, sortValue}, tieArgs...)
	}
	return fmt.Sprintf(
		"((%s) > ? OR (%s) IS NULL OR ((%s) IS NOT DISTINCT FROM ? AND %s > (?, ?, ?, ?, ?)))",
		sortExpr, sortExpr, sortExpr, tie,
	), append([]interface{}{sortValue, sortValue}, tieArgs...)
}

// nativeContainerKeysSeekAfter returns keyset seek predicates for org_container_keys pagination.
func nativeContainerKeysSeekAfter(sortExpr, orderHow string, sortValue interface{}, clusterUUID, namespace, workload, workloadType, container string) (string, []interface{}) {
	return nativeContainerSeekClause(
		sortExpr,
		"(ock.cluster_uuid, ock.namespace, ock.workload, ock.workload_type, ock.container_name)",
		orderHow, sortValue, clusterUUID, namespace, workload, workloadType, container,
	)
}

func nativeContainerKeysSeekAfterLegacy(namespace, workload, workloadType, container string) (string, []interface{}) {
	return "(ock.namespace, ock.workload, ock.workload_type, ock.container_name) > (?, ?, ?, ?)",
		[]interface{}{namespace, workload, workloadType, container}
}

func applyNativeContainerKeysPageSeek(query *gorm.DB, opts listoptions.ListOptions, sortExpr string) *gorm.DB {
	if !opts.HasCursor {
		return query
	}
	if opts.AfterContainerSortPresent {
		clause, args := nativeContainerKeysSeekAfter(
			sortExpr, opts.OrderHow, opts.AfterContainerSortValue,
			opts.AfterContainerClusterUUID, opts.AfterNamespace, opts.AfterWorkload, opts.AfterWorkloadType, opts.AfterContainer,
		)
		return query.Where(clause, args...)
	}
	clause, args := nativeContainerKeysSeekAfterLegacy(opts.AfterNamespace, opts.AfterWorkload, opts.AfterWorkloadType, opts.AfterContainer)
	return query.Where(clause, args...)
}

// applyNativeContainerPageSeekOnPage applies the keyset seek to the page
// subquery, AFTER DISTINCT ON deduplication (#1025). Seeking on the pre-dedup
// recommendation_sets rows let a sibling term/engine row outside the served
// projection pass the predicate, revive a key already served on the previous
// page, and push real rows past the page limit. The page subquery carries one
// row per container, so the comparison is the one the cursor encodes.
// The sort column is the projected text value (numeric casts applied for
// numeric sorts), matching nativeContainerPageOrder.
func applyNativeContainerPageSeekOnPage(query *gorm.DB, opts listoptions.ListOptions, orderHow string, numericSort bool) *gorm.DB {
	if !opts.HasCursor {
		return query
	}
	const tie = "(page.cluster_uuid, page.namespace, page.workload, page.workload_type, page.container_name)"
	if opts.AfterContainerSortPresent {
		clause, args := nativeContainerSeekClause(
			pageSortCol("page", numericSort), tie, orderHow,
			opts.AfterContainerSortValue,
			opts.AfterContainerClusterUUID, opts.AfterNamespace, opts.AfterWorkload, opts.AfterWorkloadType, opts.AfterContainer,
		)
		return query.Where(clause, args...)
	}
	return query.Where(
		"(page.namespace, page.workload, page.workload_type, page.container_name) > (?, ?, ?, ?)",
		opts.AfterNamespace, opts.AfterWorkload, opts.AfterWorkloadType, opts.AfterContainer,
	)
}

// ContainerPaginationAnchor holds the sort position of the last row on a container list page.
type ContainerPaginationAnchor struct {
	SortValue     interface{}
	ClusterUUID   string
	Namespace     string
	Workload      string
	WorkloadType  string
	ContainerName string
}

// nativeContainerParseSortText converts a text sort key from the page subquery into a SQL bind value.
func nativeContainerParseSortText(sortExpr string, text *string) interface{} {
	return nativeNSParseSortText(sortExpr, text)
}
