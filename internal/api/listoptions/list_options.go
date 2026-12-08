package listoptions

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

const (
	DefaultLimit  = 100
	MaxLimit      = 1000
	DefaultOffset = 0

	OrderAsc           = "asc"
	OrderDesc          = "desc"
	ResponseFormatJSON = "json"
	ResponseFormatCSV  = "csv"

	// Default DB columns for OrderBy.
	DefaultContainerRecsDBColumn = "recommendation_sets.updated_at"
	DefaultNsRecsDBColumn        = "clusters.last_reported_at"
	DefaultNodeRecsOrderBy       = "node_name"
	DefaultGpuMigOrderBy         = "cluster_uuid"
	// DefaultClustersOrderBy is the alias sort (#978). The cluster keys are
	// sort identifiers resolved in Go, not SQL columns: the aggregate is a
	// per-cluster GROUP BY whose sort value is computed there.
	DefaultClustersOrderBy = "cluster"
)

type ListOptions struct {
	Limit    int
	Offset   int
	OrderBy  string
	OrderHow string
	Format   string

	// Keyset pagination (after query param). When HasCursor is true, Offset is ignored.
	HasCursor          bool
	AfterNamespace     string
	AfterWorkload      string
	AfterWorkloadType  string
	AfterContainer     string
	AfterNSClusterUUID string
	AfterNamespaceName string
	AfterNSSortPresent bool        // true when cursor includes primary sort key (new cursors)
	AfterNSSortValue   interface{} // decoded sort key; only valid when AfterNSSortPresent

	AfterContainerClusterUUID string
	AfterContainerSortPresent bool        // true when cursor includes primary sort key (new cursors)
	AfterContainerSortValue   interface{} // decoded sort key; only valid when AfterContainerSortPresent

	// Cluster list keyset state (#978). Sort values are Go-side (the cluster
	// aggregate is sorted in memory), so only the decoded value and the
	// tiebreak UUID are carried here.
	AfterClusterUUID        string
	AfterClusterSortPresent bool        // true when cursor includes primary sort key
	AfterClusterSortValue   interface{} // decoded sort key; only valid when AfterClusterSortPresent
}

// OrderByMap maps allowed JSON keys to DB columns.
type OrderByMap map[string]string

// SQLOrderByFragment builds an ORDER BY clause fragment.
// NULLS LAST is appended for both ASC and DESC so that NULL values in nullable
// sort columns (e.g. estimated_savings_cents, variation *_pct) always sort last.
//
// Safety: orderByColumnSQL is interpolated directly into SQL without quoting.
// Callers MUST resolve it through ParseOrderBy (which validates against a
// hardcoded OrderByMap); never pass user-controlled input directly.
func SQLOrderByFragment(orderByColumnSQL, orderHow string) string {
	return orderByColumnSQL + " " + orderHow + " NULLS LAST"
}

// API-specific maps and defaults.
var ContainerAllowedOrderBy = OrderByMap{
	// #600: denormalized recommendation_sets columns (workloads/clusters
	// JOINs are gone from the compat container query). Native remaps these
	// to rs.* via remapNativeContainerOrderBy; namespace compat keeps its
	// own NsAllowedOrderBy below.
	"cluster":       "recommendation_sets.cluster_uuid::text",
	"workload_type": "recommendation_sets.workload_type",
	"workload":      "recommendation_sets.workload",
	"project":       "recommendation_sets.namespace",
	"container":     "recommendation_sets.container_name",
	"last_reported": "recommendation_sets.updated_at",
	// Current request amounts
	"cpu_request_current":    "recommendation_sets.cpu_request_current",
	"memory_request_current": "recommendation_sets.memory_request_current",
	// Per-term, per-engine variation (values are percent of current request; DB columns use _pct suffix)
	"cpu_variation_short_cost":            "recommendation_sets.cpu_variation_short_cost_pct",
	"cpu_variation_short_performance":     "recommendation_sets.cpu_variation_short_performance_pct",
	"cpu_variation_medium_cost":           "recommendation_sets.cpu_variation_medium_cost_pct",
	"cpu_variation_medium_performance":    "recommendation_sets.cpu_variation_medium_performance_pct",
	"cpu_variation_long_cost":             "recommendation_sets.cpu_variation_long_cost_pct",
	"cpu_variation_long_performance":      "recommendation_sets.cpu_variation_long_performance_pct",
	"memory_variation_short_cost":         "recommendation_sets.memory_variation_short_cost_pct",
	"memory_variation_short_performance":  "recommendation_sets.memory_variation_short_performance_pct",
	"memory_variation_medium_cost":        "recommendation_sets.memory_variation_medium_cost_pct",
	"memory_variation_medium_performance": "recommendation_sets.memory_variation_medium_performance_pct",
	"memory_variation_long_cost":          "recommendation_sets.memory_variation_long_cost_pct",
	"memory_variation_long_performance":   "recommendation_sets.memory_variation_long_performance_pct",
	"idle_state":                          "recommendation_sets.idle_state",
	"idle_duration_days":                  "recommendation_sets.idle_duration_days",
	"estimated_monthly_waste":             "recommendation_sets.estimated_waste_cents",
	"estimated_monthly_savings":           "recommendation_sets.estimated_savings_cents",
	"category":                            "recommendation_sets.category",
}

var NodeRecsAllowedOrderBy = OrderByMap{
	"node_name":                 "node_name",
	"cluster_uuid":              "cluster_uuid",
	"gpu_model":                 "gpu_model",
	"recommended_replicas":      "recommended_replicas",
	"confidence":                "confidence",
	"estimated_monthly_savings": "estimated_monthly_savings",
	"total_node_savings":        "estimated_monthly_savings",
	"total_node_savings_usd":    "estimated_monthly_savings",
}

// GpuMigAllowedOrderBy defines sort keys for GET .../gpu/mig (SQL-backed pagination).
var GpuMigAllowedOrderBy = OrderByMap{
	"cluster_uuid":   "cluster_uuid",
	"namespace":      "namespace",
	"workload":       "workload",
	"container":      "container",
	"term":           "term",
	"gpu_model":      "gpu_model",
	"confidence":     "confidence",
	"gpu_idle_state": "gpu_idle_state",
}

var NsAllowedOrderBy = OrderByMap{
	"cluster":       "clusters.cluster_alias",
	"project":       "namespace_recommendation_sets.namespace_name",
	"last_reported": "clusters.last_reported_at",
	// Backward-compatible: keep current columns for order-by
	"cpu_request_current":    "namespace_recommendation_sets.cpu_request_current",
	"memory_request_current": "namespace_recommendation_sets.memory_request_current",
	// Per-term, per-engine variation (values are percent of current request; DB columns use _pct suffix)
	"cpu_variation_short_cost":            "namespace_recommendation_sets.cpu_variation_short_cost_pct",
	"cpu_variation_short_performance":     "namespace_recommendation_sets.cpu_variation_short_performance_pct",
	"cpu_variation_medium_cost":           "namespace_recommendation_sets.cpu_variation_medium_cost_pct",
	"cpu_variation_medium_performance":    "namespace_recommendation_sets.cpu_variation_medium_performance_pct",
	"cpu_variation_long_cost":             "namespace_recommendation_sets.cpu_variation_long_cost_pct",
	"cpu_variation_long_performance":      "namespace_recommendation_sets.cpu_variation_long_performance_pct",
	"memory_variation_short_cost":         "namespace_recommendation_sets.memory_variation_short_cost_pct",
	"memory_variation_short_performance":  "namespace_recommendation_sets.memory_variation_short_performance_pct",
	"memory_variation_medium_cost":        "namespace_recommendation_sets.memory_variation_medium_cost_pct",
	"memory_variation_medium_performance": "namespace_recommendation_sets.memory_variation_medium_performance_pct",
	"memory_variation_long_cost":          "namespace_recommendation_sets.memory_variation_long_cost_pct",
	"memory_variation_long_performance":   "namespace_recommendation_sets.memory_variation_long_performance_pct",
	"estimated_monthly_savings":           "namespace_recommendation_sets.estimated_savings_cents",
	"idle_state":                          "namespace_recommendation_sets.idle_state",
	"idle_duration_days":                  "namespace_recommendation_sets.idle_duration_days",
	"estimated_monthly_waste":             "namespace_recommendation_sets.estimated_waste_cents",
	"category":                            "namespace_recommendation_sets.category",
}

// ClustersAllowedOrderBy defines the sort keys of GET .../clusters (#978).
// The values are sort identifiers, not SQL columns: the cluster aggregate is
// grouped per cluster and sorted in Go, so the map only has to reject
// unknown keys and resolve the default. Never interpolated into SQL.
var ClustersAllowedOrderBy = OrderByMap{
	"cluster":                   "cluster",
	"estimated_monthly_savings": "estimated_monthly_savings",
	"stale":                     "stale",
	"idle_state":                "idle_state",
	"category":                  "category",
	"no_cost":                   "no_cost",
	"last_reported":             "last_reported",
}

func parseOffset(val string, maxOffset int) (int, error) {
	if val == "" {
		return DefaultOffset, nil
	}
	i, err := strconv.Atoi(val)
	if err != nil {
		// Syntax errors and negatives fall back silently (locked #531
		// contract), but an unrepresentable value is a client bug that
		// must not masquerade as page 1 (#555).
		var numErr *strconv.NumError
		if errors.As(err, &numErr) && numErr.Err == strconv.ErrRange {
			if maxOffset > 0 {
				return 0, fmt.Errorf("offset exceeds maximum allowed value of %d; use cursor/keyset pagination for deeper result sets", maxOffset)
			}
			return 0, fmt.Errorf("offset is too large to represent; use cursor/keyset pagination for deeper result sets")
		}
		return DefaultOffset, nil
	}
	if i < 0 {
		return DefaultOffset, nil
	}
	if maxOffset > 0 && i > maxOffset {
		return 0, fmt.Errorf("offset exceeds maximum allowed value of %d; use cursor/keyset pagination for deeper result sets", maxOffset)
	}
	return i, nil
}

// ValidateMaxOffset enforces the configured APIMaxOffset on an offset the
// caller has already parsed strictly. List handlers that answer 400 for a
// non-numeric offset keep their own parsing (they predate #531's lenient
// fallback) but must apply the same cap; ParsePagination and ListAPIOptions
// apply it through parseOffset.
func ValidateMaxOffset(offset int) error {
	maxOffset := config.GetConfig().APIMaxOffset
	if maxOffset > 0 && offset > maxOffset {
		return fmt.Errorf("offset exceeds maximum allowed value of %d; use cursor/keyset pagination for deeper result sets", maxOffset)
	}
	return nil
}

func parseLimit(val string) (int, error) {
	if val == "" {
		return DefaultLimit, nil
	}
	i, err := strconv.Atoi(val)
	if err != nil {
		return 0, fmt.Errorf("invalid limit: %q", val)
	}
	if i < 0 {
		return 0, fmt.Errorf("limit cannot be negative")
	}
	if i == 0 {
		return DefaultLimit, nil
	}
	if i > MaxLimit {
		return MaxLimit, nil
	}
	return i, nil
}

// ParsePagination parses limit/offset query params with a caller-supplied
// default limit, mirroring ListAPIOptions semantics (#531): non-numeric or
// negative limit is an error, limit is capped at MaxLimit, garbage/negative
// offset falls back to DefaultOffset, and offset beyond the configured
// APIMaxOffset is an error. Zero keeps the caller default in every numeric
// spelling ("0", "00", "+0", "-0"); offsets too large to represent error
// instead of silently serving page 1 (#555). Order/format parsing is
// intentionally out of scope — callers with custom order maps keep their
// own parsing.
func ParsePagination(c echo.Context, defaultLimit int) (limit, offset int, err error) {
	limit = defaultLimit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if raw := c.QueryParam("limit"); raw != "" {
		// Numeric zero in any spelling means "no explicit limit": keep the
		// caller default instead of falling through to parseLimit's package
		// default. Anything else parses (and errors) exactly as before —
		// no TrimSpace, matching the ListAPIOptions path.
		if i, atoiErr := strconv.Atoi(raw); atoiErr != nil || i != 0 {
			limit, err = parseLimit(raw)
			if err != nil {
				return 0, 0, err
			}
		}
	}
	offset, err = parseOffset(c.QueryParam("offset"), config.GetConfig().APIMaxOffset)
	if err != nil {
		return 0, 0, err
	}
	return limit, offset, nil
}

func ListAPIOptions(c echo.Context, defaultDBColumn string, allowedOrderBy OrderByMap) (ListOptions, error) {

	limit, err := parseLimit(c.QueryParam("limit"))
	if err != nil {
		return ListOptions{}, err
	}
	offset, err := parseOffset(c.QueryParam("offset"), config.GetConfig().APIMaxOffset)
	if err != nil {
		return ListOptions{}, err
	}

	defaultAPIField := ""
	for apiField, dbCol := range allowedOrderBy {
		if dbCol == defaultDBColumn {
			defaultAPIField = apiField
			break
		}
	}
	orderByCol, orderHow, err := queryparams.ParseOrderBy(c, allowedOrderBy, defaultAPIField, OrderDesc)
	if err != nil {
		return ListOptions{}, err
	}
	orderBy := orderByCol
	if orderBy == "" {
		orderBy = defaultDBColumn
	}

	// Format handling
	acceptHeader := c.Request().Header.Get("Accept")
	formatParam := strings.ToLower(c.QueryParam("format"))

	format, err := resolveResponseFormat(acceptHeader, formatParam)
	if err != nil {
		return ListOptions{}, err
	}

	if offset < 0 {
		offset = DefaultOffset
	}

	return ListOptions{
		Limit:    limit,
		Offset:   offset,
		OrderBy:  orderBy,
		OrderHow: orderHow,
		Format:   format,
	}, nil
}

// ResolveResponseFormat selects JSON or CSV from the Accept header and format query parameter.
func ResolveResponseFormat(acceptHeaderVal string, formatQueryParamVal string) (string, error) {
	return resolveResponseFormat(acceptHeaderVal, strings.ToLower(strings.TrimSpace(formatQueryParamVal)))
}

func resolveResponseFormat(acceptHeaderVal string, formatQueryParamVal string) (string, error) {
	if acceptHeaderVal == "" && formatQueryParamVal == "" {
		return ResponseFormatJSON, nil // default format
	}

	switch acceptHeaderVal {
	case "text/csv":
		return ResponseFormatCSV, nil
	case "application/json":
		return ResponseFormatJSON, nil
	}

	switch formatQueryParamVal {
	case "", "json":
		return ResponseFormatJSON, nil
	case "csv":
		return ResponseFormatCSV, nil
	default:
		return "", fmt.Errorf("invalid value for format: %q", formatQueryParamVal)
	}

}
