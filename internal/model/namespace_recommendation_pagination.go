package model

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"gorm.io/gorm"
)

// nsVariationOrderByRe parses variation sort aliases
// (cpu_variation_short_cost → resource=cpu, term=short, engine=cost).
var nsVariationOrderByRe = regexp.MustCompile(
	`^(cpu|memory)_variation_(short|medium|long)_(cost|performance)$`,
)

// nsVariationTermSuffix maps alias term names to the DB term values —
// the engine emits "short", "medium", "long" (librobne/engine/defaults.go),
// NOT the kruizeplugin API constants ("short_term" etc.). The container
// path's variation sorts have the same mismatch (pre-existing, filed).
var nsVariationTermSuffix = map[string]string{
	"short":  "short",
	"medium": "medium",
	"long":   "long",
}

// nativeNSSortExpr returns the ORDER BY expression and, for per-term variation
// sorts, the term/engine row the sort value must come from (#844 mirrors the
// container's nativeContainerSortExpr). The legacy sort aliases
// (cpu_request_current, cpu_variation_short_cost, etc.) target columns
// the native writer never populates; this translates them to the
// native columns, selecting the term/engine row the alias encodes.
func nativeNSSortExpr(orderByDBCol string) (sortExpr string, pin *variationPin) {
	if orderByDBCol == "" {
		orderByDBCol = listoptions.DefaultNsRecsDBColumn
	}
	for apiKey, dbCol := range listoptions.NsAllowedOrderBy {
		if dbCol != orderByDBCol {
			continue
		}
		if term, engine, resource, ok := nsVariationOrderByParts(apiKey); ok {
			pctCol := "ns.variation_cpu_request_pct"
			if resource == "memory" {
				pctCol = "ns.variation_memory_request_pct"
			}
			return pctCol, &variationPin{Term: term, Engine: engine}
		}
		switch apiKey {
		case "cpu_request_current":
			return "ns.current_cpu_request_millicores", nil
		case "memory_request_current":
			return "ns.current_memory_request_kib", nil
		}
		break
	}
	return remapNativeNSOrderBy(orderByDBCol), nil
}

func nsVariationOrderByParts(apiKey string) (term, engine, resource string, ok bool) {
	m := nsVariationOrderByRe.FindStringSubmatch(apiKey)
	if m == nil {
		return "", "", "", false
	}
	resource = m[1]
	term = nsVariationTermSuffix[m[2]]
	engine = m[3]
	return term, engine, resource, true
}

// nativeNSDistinctOnOrder is the ORDER BY required by PostgreSQL DISTINCT ON
// for namespace pages. #923: the DISTINCT ON row selection picks the same row
// the detail collapse displays — the term/engine-ASC-first row among the
// projection-filtered rows — so the sort key is the value the response
// shows, not the extreme across all term/engine rows.
//
// #996: when the order-by names a term/engine (a variation alias), the caller
// passes the pin's CASE expression as sortExpr. Ordering by it first, NULLS
// LAST, puts the pinned row ahead of its siblings on either direction, so
// DISTINCT ON picks it and the namespace's sort value comes from the row the
// alias encodes. A namespace without that row keeps a NULL sort value; it is
// not filtered out. An empty sortExpr keeps the #923 selector unchanged.
func nativeNSDistinctOnOrder(sortExpr, orderHow string) string {
	if sortExpr == "" {
		return "ns.cluster_uuid, ns.namespace_name, ns.term ASC, ns.engine ASC"
	}
	return fmt.Sprintf(
		"ns.cluster_uuid, ns.namespace_name, %s %s NULLS LAST, ns.term ASC, ns.engine ASC",
		sortExpr, orderHow,
	)
}

// nativeNSPageOrder orders the paginated namespace key subquery (must match keyset seek).
func nativeNSPageOrder(pageAlias, orderHow string) string {
	nulls := "NULLS FIRST"
	if orderHow == listoptions.OrderDesc {
		nulls = "NULLS LAST"
	}
	return fmt.Sprintf(
		"%s.ros_ns_page_sort_raw %s %s, %s.cluster_uuid, %s.namespace_name",
		pageAlias, orderHow, nulls, pageAlias, pageAlias,
	)
}

// nativeNSDetailOrder preserves page order when expanding term/engine rows for assembly.
func nativeNSDetailOrder(orderHow string) string {
	nulls := "NULLS FIRST"
	if orderHow == listoptions.OrderDesc {
		nulls = "NULLS LAST"
	}
	return fmt.Sprintf("page.ros_ns_page_sort_raw %s %s, page.cluster_uuid, page.namespace_name, ns.term, ns.engine", orderHow, nulls)
}

// applyNativeNSPageSeekOnPage applies cursor-based seek to the page subquery
// (AFTER DISTINCT ON deduplication). Uses page.ros_ns_page_sort_raw for the
// sort comparison and page.cluster_uuid/namespace_name for tie-breakers.
func applyNativeNSPageSeekOnPage(query *gorm.DB, opts listoptions.ListOptions) *gorm.DB {
	if !opts.HasCursor {
		return query
	}
	if opts.AfterNSSortPresent {
		sortCol := "page.ros_ns_page_sort_raw"
		tie := "(page.cluster_uuid, page.namespace_name)"
		orderHow := opts.OrderHow
		sortValue := opts.AfterNSSortValue
		clusterUUID := opts.AfterNSClusterUUID
		namespace := opts.AfterNamespaceName

		var clause string
		var args []interface{}
		if orderHow == listoptions.OrderDesc {
			if sortValue == nil {
				clause = fmt.Sprintf(
					"((%s) IS NULL AND %s > (?, ?))",
					sortCol, tie,
				)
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
				// #850 review: same NULL-anchor fix as the keys-path seeks —
				// ASC with NULLS FIRST, a NULL anchor must jump past the
				// NULL block to the non-NULL rows.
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

// NamespacePaginationAnchor holds the sort position of the last row on a namespace list page.
type NamespacePaginationAnchor struct {
	SortValue   interface{}
	ClusterUUID string
	Namespace   string
}

// PaginationSortValueJSON encodes a sort key for opaque list cursors.
func PaginationSortValueJSON(v interface{}) json.RawMessage {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case time.Time:
		b, _ := json.Marshal(x.UTC().Format(time.RFC3339Nano))
		return b
	case *time.Time:
		if x == nil {
			return nil
		}
		b, _ := json.Marshal(x.UTC().Format(time.RFC3339Nano))
		return b
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		return b
	}
}

// nativeNSParseSortText converts a text sort key from the page subquery into a SQL bind value.
// isTimestampPageSort reports whether the sort expression is a timestamp
// column (the last_reported sorts on both list paths) — #851.
func isTimestampPageSort(sortExpr string) bool {
	return strings.Contains(sortExpr, "updated_at") || strings.Contains(sortExpr, "last_reported_at")
}

// pageSortTextExpr renders a page-sort value as text for the cursor anchor
// and the page-subquery ordering (#851). Timestamp sorts MUST use the stable
// UTC to_char: a bare (ts)::text renders in the SESSION timezone with a
// variable UTC offset, and text ordering across a DST boundary disagrees
// with chronological order (page 1 misorders; the cursor then seeks past
// rows it should return and continuation pages come back empty). The format
// is fixed-width (.US always six digits), so text order == chronological
// order, and to_char is DateStyle-independent (unlike ::text, which also
// breaks under non-ISO DateStyle). It is DELIBERATELY not RFC3339-parseable
// (space separator, no offset): nativeNSParseSortText and
// DecodePaginationSortValue must keep returning the anchor as a verbatim
// string — a parseable format would silently bind time.Time values against
// the text-seek columns. Changing this format requires re-auditing every
// seek bind site and both parse functions.
func pageSortTextExpr(sortExpr string) string {
	if isTimestampPageSort(sortExpr) {
		return fmt.Sprintf("to_char((%s) AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.US')", sortExpr)
	}
	return fmt.Sprintf("(%s)::text", sortExpr)
}

// timestampSeekExpr adapts a typed keyset-seek sort expression to the stable
// UTC text anchor (#851): the anchor string is offset-less UTC text, which
// PostgreSQL would otherwise parse in the SESSION timezone (hours off under
// a DST-observing zone). Casting the timestamptz expression to a naive UTC
// timestamp makes both sides of the comparison naive UTC. Non-timestamp
// sorts pass through unchanged.
func timestampSeekExpr(sortExpr string) string {
	if isTimestampPageSort(sortExpr) {
		return fmt.Sprintf("(%s) AT TIME ZONE 'UTC'", sortExpr)
	}
	return sortExpr
}

func nativeNSParseSortText(sortExpr string, text *string) interface{} {
	if text == nil || *text == "" {
		return nil
	}
	raw := *text
	if strings.Contains(sortExpr, "last_reported") {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return t
		}
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			return t
		}
	}
	if strings.Contains(sortExpr, "_pct") {
		if i, err := strconv.ParseInt(raw, 10, 32); err == nil {
			return int32(i)
		}
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
	}
	if strings.Contains(sortExpr, "estimated_savings") || strings.Contains(sortExpr, "estimated_waste") {
		if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return i
		}
	}
	if isNumericPageSort(sortExpr) {
		if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return i
		}
	}
	return raw
}

// DecodePaginationSortValue decodes a cursor sort key for SQL binding.
//
// Integer JSON literals are decoded as int64 first. Decoding through float64
// rounds values above 2^53 and can move a keyset seek to a different row. Only
// decimal/exponent forms retain the historical float64 behavior; an integer
// outside int64 is rejected rather than silently rounded into a float.
func DecodePaginationSortValue(raw json.RawMessage) (interface{}, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t, nil
		}
		return s, nil
	}

	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, fmt.Errorf("unsupported cursor sort value: %w", err)
	}
	number, ok := decoded.(json.Number)
	if !ok {
		return nil, fmt.Errorf("unsupported cursor sort value")
	}
	literal := number.String()
	if !strings.ContainsAny(literal, ".eE") {
		integer, err := strconv.ParseInt(literal, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid integer cursor sort value %q: %w", literal, err)
		}
		return integer, nil
	}
	floating, err := strconv.ParseFloat(literal, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid numeric cursor sort value %q: %w", literal, err)
	}
	return floating, nil
}
