package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gorm.io/datatypes"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	kruizeplugin "github.com/redhatinsights/ros-ocp-backend/internal/plugins/kruize"
	"github.com/redhatinsights/ros-ocp-backend/internal/sqlutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types/kruizePayload"
)

// escapeILIKE escapes ILIKE wildcard characters so user input is matched
// literally. The implementation lives in sqlutil so the engine packages share
// the same construction point (#957).
func escapeILIKE(s string) string { return sqlutil.EscapeILIKE(s) }

// containsPattern is the single construction point for an ILIKE
// contains-pattern: the value is escaped so user input matches literally
// (#956). Postgres ILIKE defaults to backslash as the escape character, so
// callers bind the result without an ESCAPE clause. The implementation lives
// in sqlutil so the engine packages share it (#957).
func containsPattern(s string) string { return sqlutil.ContainsPattern(s) }

// normalizedTermFilter returns the first filter[term] value in its normalised
// bare spelling (short, medium, long), or "" when absent or invalid.
// Request boundaries reject an invalid value with a 400; this helper exists
// for meta fields such as min_data_days, which must agree with the rows the
// same value filters — passing the raw value would make an accepted spelling
// like "SHORT" fall through to the widest window (#959).
func normalizedTermFilter(c echo.Context) string {
	terms, err := queryparams.NormalizeTermFilterValues(c)
	if err != nil || len(terms) == 0 {
		return ""
	}
	return terms[0]
}

func CollectionResponse[T any](collection []T, req *http.Request, count, limit, offset int) *Collection[T] {
	var first, previous, next, last string
	q := req.URL.Query()
	// Offset links are not cursor links; a request's after cursor must not
	// leak into first/previous/last (#1100).
	q.Del("after")

	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(0))
	params, _ := url.PathUnescape(q.Encode())
	first = fmt.Sprintf("%v?%v", req.URL.Path, params)

	lastOffset := 0
	if count > 0 && limit > 0 {
		lastOffset = ((count - 1) / limit) * limit
	}
	q.Set("offset", strconv.Itoa(lastOffset))
	params, _ = url.PathUnescape(q.Encode())
	last = fmt.Sprintf("%v?%v", req.URL.Path, params)

	if offset-limit >= 0 {
		q.Set("offset", strconv.Itoa(offset-limit))
		params, _ = url.PathUnescape(q.Encode())
		previous = fmt.Sprintf("%v?%v", req.URL.Path, params)
	}

	if offset+limit < count {
		q.Set("offset", strconv.Itoa(offset+limit))
		params, _ = url.PathUnescape(q.Encode())
		next = fmt.Sprintf("%v?%v", req.URL.Path, params)
	}

	// set offset based on limit size aka page size
	links := Links{
		First:    first,
		Previous: previous,
		Next:     next,
		Last:     last,
	}

	return &Collection[T]{
		Data: collection,
		Meta: Metadata{
			Count:  count,
			Limit:  limit,
			Offset: offset,
		},
		Links: links,
	}
}

// PaginatedCollectionResponse builds a list response with has_next and optional cursor metadata.
func PaginatedCollectionResponse[T any](collection []T, req *http.Request, count, limit, offset int, hasNext bool, nextCursor string) *Collection[T] {
	resp := CollectionResponse(collection, req, count, limit, offset)
	resp.Meta.HasNext = hasNext
	if nextCursor != "" {
		resp.Meta.NextCursor = nextCursor
		if hasNext {
			q := req.URL.Query()
			q.Set("limit", strconv.Itoa(limit))
			q.Del("offset")
			q.Set("after", nextCursor)
			params, _ := url.PathUnescape(q.Encode())
			resp.Links.Next = fmt.Sprintf("%v?%v", req.URL.Path, params)
		}
	}
	// A final page must not advertise the offset builder's next link: it
	// carries the request's cursor and an offset, so following it re-serves
	// rows already delivered (#1100).
	if !hasNext {
		resp.Links.Next = ""
	}
	return resp
}

func buildLinks(req *http.Request, count, limit, offset int) Links {
	q := req.URL.Query()
	q.Set("limit", strconv.Itoa(limit))
	// Offset links are not cursor links: carrying a request's after cursor
	// into them produced hybrid URLs (cursor + offset) whose "first"/"last"
	// did not mean what they say (#1100).
	q.Del("after")

	q.Set("offset", strconv.Itoa(0))
	params, _ := url.PathUnescape(q.Encode())
	first := fmt.Sprintf("%v?%v", req.URL.Path, params)

	lastOffset := 0
	if count > 0 && limit > 0 {
		lastOffset = ((count - 1) / limit) * limit
	}
	q.Set("offset", strconv.Itoa(lastOffset))
	params, _ = url.PathUnescape(q.Encode())
	last := fmt.Sprintf("%v?%v", req.URL.Path, params)

	var previous, next string
	if offset-limit >= 0 {
		q.Set("offset", strconv.Itoa(offset-limit))
		params, _ = url.PathUnescape(q.Encode())
		previous = fmt.Sprintf("%v?%v", req.URL.Path, params)
	}
	if offset+limit < count {
		q.Set("offset", strconv.Itoa(offset+limit))
		params, _ = url.PathUnescape(q.Encode())
		next = fmt.Sprintf("%v?%v", req.URL.Path, params)
	}

	return Links{
		First:    first,
		Previous: previous,
		Next:     next,
		Last:     last,
	}
}

func MapQueryParameters(c echo.Context) (map[string]interface{}, error) {
	return mapContainerQueryParameters(c, "recommendation_sets.monitoring_end_time", false)
}

// MapNativeCompatQueryParameters uses the native list's updated_at date window
// while retaining the compatibility query's denormalized filter columns.
func MapNativeCompatQueryParameters(c echo.Context) (map[string]interface{}, error) {
	return mapContainerQueryParameters(c, "recommendation_sets.updated_at", true)
}

// mapContainerQueryParameters shares the container compatibility filters while
// allowing the native-mode alias to match the canonical list's date semantics.
// dateColumn is a static internal SQL fragment, never user-controlled input.
func mapContainerQueryParameters(c echo.Context, dateColumn string, nativeDateWindow bool) (map[string]interface{}, error) {
	log := logging.GetLogger()
	queryParams := make(map[string]interface{})
	var startTimestamp, endTimestamp time.Time

	now := time.Now().UTC()
	if !nativeDateWindow {
		now = now.Truncate(time.Second)
	}
	firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	startDateStr := c.QueryParam("start_date")

	if startDateStr == "" {
		startTimestamp = firstOfMonth
	} else {
		var err error
		startTimestamp, err = time.Parse(timeLayout, startDateStr)
		if err != nil {
			log.Error("error parsing start_date:", err)
			return queryParams, err
		}
	}
	queryParams[dateColumn+" >= ?"] = startTimestamp

	endDateStr := c.QueryParam("end_date")
	if endDateStr == "" {
		endTimestamp = now
		if nativeDateWindow {
			endTimestamp = now.Add(time.Second)
		}
	} else {
		var err error
		endTimestamp, err = time.Parse(timeLayout, endDateStr)
		if err != nil {
			log.Error("error parsing end_date:", err)
			return queryParams, err
		}
		// Inclusive user-provided end_date timestamp
		endTimestamp = endTimestamp.Add(24 * time.Hour)
	}
	queryParams[dateColumn+" < ?"] = endTimestamp

	// #874: the legacy list layer is reachable from four surfaces (namespace
	// fallback, Kruize-mode container list, /container compatibility list, HCP
	// list and its grouped views), and every one of them funnels its WHERE map
	// through this function or MapNamespaceQueryParameters. Without this
	// predicate an org whose rows are all stale — the state right after the
	// sweep marks an abandoned cluster and prunes its catalog entries — gets
	// them back from the fallback, and filter[stale]=only becomes
	// indistinguishable from the default view.
	var errs []error
	if err := applyRecommendationStaleFilter(c, queryParams, "recommendation_sets"); err != nil {
		errs = append(errs, err)
	}
	if err := applyParamFilter(c, queryParams, "cluster", "recommendation_sets.cluster_uuid", model.ClusterMaxLen, true, SkipSanitizationForContainer); err != nil {
		errs = append(errs, err)
	}
	if err := applyParamFilter(c, queryParams, "project", "recommendation_sets.namespace", model.NamespaceMaxLen, false, SkipSanitizationForContainer); err != nil {
		errs = append(errs, err)
	}
	if err := applyParamFilter(c, queryParams, "workload", "recommendation_sets.workload", model.ClusterMaxLen, true, SkipSanitizationForContainer); err != nil {
		errs = append(errs, err)
	}
	workloadTypeVals := queryparams.AllFilterValues(c, "workload_type")
	if err := validateWorkloadTypeValues(workloadTypeVals); err != nil {
		errs = append(errs, err)
	} else if err := applyParamFilter(c, queryParams, "workload_type", "recommendation_sets.workload_type", model.NamespaceMaxLen, false, SkipSanitizationForContainer, true); err != nil {
		errs = append(errs, err)
	}
	if err := applyParamFilter(c, queryParams, "container", "recommendation_sets.container_name", model.NamespaceMaxLen, false, SkipSanitizationForContainer); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return queryParams, errors.Join(errs...)
	}

	return queryParams, nil
}

func ParseUnitParams(c echo.Context, defaultCPU, defaultMemory string) (map[string]string, bool, error) {
	unitChoices := make(map[string]string)

	cpuUnitParam := c.QueryParam("cpu-unit")
	cpuUnitOptions := map[string]bool{
		"millicores": true,
		"cores":      true,
	}

	if cpuUnitParam != "" {
		if !cpuUnitOptions[cpuUnitParam] {
			return nil, false, fmt.Errorf("invalid cpu unit")
		}
		unitChoices["cpu"] = cpuUnitParam
	} else {
		unitChoices["cpu"] = defaultCPU
	}

	memoryUnitParam := c.QueryParam("memory-unit")
	memoryUnitOptions := map[string]bool{
		"bytes": true,
		"MiB":   true,
		"GiB":   true,
	}

	if memoryUnitParam != "" {
		if !memoryUnitOptions[memoryUnitParam] {
			return nil, false, fmt.Errorf("invalid memory unit")
		}
		unitChoices["memory"] = memoryUnitParam
	} else {
		unitChoices["memory"] = defaultMemory
	}

	trueUnitsStr := c.QueryParam("true-units")
	var trueUnits bool
	if trueUnitsStr != "" {
		var err error
		trueUnits, err = strconv.ParseBool(trueUnitsStr)
		if err != nil {
			return nil, false, fmt.Errorf("invalid value for true-units")
		}
	}

	return unitChoices, !trueUnits, nil
}

// isCharSafeRFC1123 returns true for chars valid in RFC 1123 DNS labels/subdomains, plus underscore.
// allowDot: true for subdomains (cluster alias), false for single labels (namespace).
// Additionally, isCharSafeRFC1123 aims to provide necessary defense from SQL injection attacks.
// Ref - https://kubernetes.io/docs/concepts/overview/working-with-objects/names/
func isCharSafeRFC1123(c rune, allowDot bool) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		return true
	case c >= '0' && c <= '9':
		return true
	case c == '-', c == '_':
		return true
	case allowDot && c == '.':
		return true
	default:
		return false
	}
}

func sanitizeParamValue(paramName, s string, paramMaxLen int, allowDot bool, skipSanitize bool) (string, error) {
	if skipSanitize {
		return s, nil
	}
	if s == "" {
		return "", namespaceAPIErrf(EnableUserAPIErr, "empty value for %s", paramName)
	}
	if len(s) > paramMaxLen {
		return "", namespaceAPIErrf(EnableUserAPIErr, "%s exceeds max length %d", paramName, paramMaxLen)
	}
	for _, c := range s {
		if !isCharSafeRFC1123(c, allowDot) {
			return "", namespaceAPIErrf(EnableUserAPIErr, "invalid character in %s value", paramName)
		}
	}
	return s, nil
}

func parseClusterParams(value string, mode string, uuidColumn string, orgID string) ([]string, []string, error) {
	if value == "" {
		return nil, nil, nil
	}
	modeClause := FilterModeClause[mode]
	if modeClause.Suffix == "" {
		return nil, nil, namespaceAPIErrf(EnableUserAPIErr, "unknown cluster filter mode: %s", mode)
	}
	// #601: uuidColumn carries the caller's outer uuid column
	// (recommendation_sets.cluster_uuid on the container path). Empty means
	// legacy clusters.* keys (namespace compat — byte-identical to before).
	uuidCol := uuidColumn
	if uuidCol == "" {
		uuidCol = "clusters.cluster_uuid"
	}
	if _, err := uuid.Parse(value); err == nil {
		suffix := modeClause.Suffix
		// for cluster_uuid exact is set for includes
		if mode == FilterModeInclude {
			suffix = FilterModeClause[FilterModeExact].Suffix
		}
		return []string{uuidCol + suffix}, []string{value}, nil
	}
	s := value
	if modeClause.Wrap {
		s = containsPattern(s)
	}
	if uuidColumn == "" {
		// #973: exclude is the exact alias, case-insensitively. An alias is a
		// display string the UI hands back, and the include form is already
		// case-insensitive, so a copied alias in another case used to be a
		// silent no-op — indistinguishable from "the cluster has no rows". It
		// stays exact (no substring): excluding by substring would hide more
		// clusters than the caller named.
		if mode == FilterModeExclude {
			return []string{"LOWER(clusters.cluster_alias) != LOWER(?)"}, []string{value}, nil
		}
		if mode == FilterModeExact {
			// #970: one rule for both literal spellings. Exact binds the whole
			// alias case-insensitively, like exclude (#973): an alias is a
			// display string the UI hands back, and a copied alias in another
			// case used to filter to that exact byte spelling and answer
			// 200 + empty — indistinguishable from a cluster with no rows.
			return []string{"LOWER(clusters.cluster_alias) = LOWER(?)"}, []string{value}, nil
		}
		return []string{"clusters.cluster_alias" + modeClause.Suffix}, []string{s}, nil
	}
	// Alias resolves via the populated clusters table — no workload linkage
	// needed (uuids are globally unique; the outer query stays org-scoped).
	// Exclude negates the membership (NOT IN with the positive condition):
	// pushing != inside would keep uuids carrying any other alias, voiding the
	// exclusion on multi-alias clusters.
	// #797: the subquery is org-scoped — an unscoped alias resolution
	// crosses tenant boundaries when the same cluster_uuid is registered
	// under two tenants (the #552 colliding-UUID shape), revealing the
	// other tenant's alias existence. The org predicate is a no-op for
	// this org's own aliases; an empty orgID (identity-less unit-test
	// contexts) fails closed — no rows.
	if mode == FilterModeExclude {
		// #973: the alias comparison is case-insensitive; it stays an exact
		// match (no substring). See the uuidColumn == "" branch above.
		return []string{uuidCol + " NOT IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND LOWER(cluster_alias) = LOWER(?))"},
			[]string{orgID, value}, nil
	}
	if mode == FilterModeExact {
		// #970: same whole-alias, case-insensitive rule as the legacy branch.
		return []string{uuidCol + " IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND LOWER(cluster_alias) = LOWER(?))"},
			[]string{orgID, value}, nil
	}
	return []string{uuidCol + " IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND cluster_alias" + modeClause.Suffix + ")"},
		[]string{orgID, s}, nil
}

func buildModeClause(param, column, mode string, vals []string, maxLen int, allowDot bool, skipSanitize bool, orgID string) (map[string]any, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	modeClause := FilterModeClause[mode]
	if modeClause.Suffix == "" {
		return nil, namespaceAPIErrf(EnableUserAPIErr, "unknown filter mode: %s", mode)
	}

	allSQLClauses := make([]string, 0, len(vals))
	allParamVals := make([]string, 0, len(vals))
	for _, val := range vals {
		if val == "" {
			continue
		}
		switch param {
		case "cluster":
			sqlClauses, paramVals, err := parseClusterParams(val, mode, column, orgID)
			if err != nil {
				return nil, err
			}
			allSQLClauses = append(allSQLClauses, sqlClauses...)
			allParamVals = append(allParamVals, paramVals...)
		default:
			s, err := sanitizeParamValue(param, val, maxLen, allowDot, skipSanitize)
			if err != nil {
				return nil, err
			}
			if param == "workload_type" {
				s = strings.ToLower(s)
			}
			if modeClause.Wrap {
				s = containsPattern(s)
			}
			allParamVals = append(allParamVals, s)
			allSQLClauses = append(allSQLClauses, workloadTypeSQLColumn(param, column, modeClause.Suffix))
		}
	}
	if len(allSQLClauses) == 0 {
		return nil, nil
	}
	joinedSQLClause := strings.Join(allSQLClauses, modeClause.Join)
	return map[string]any{joinedSQLClause: allParamVals}, nil
}

func workloadTypeSQLColumn(param, column, suffix string) string {
	if param == "workload_type" {
		return "LOWER(" + column + ")" + suffix
	}
	return column + suffix
}

// filterValuesCollide reports whether an exclude value names the same value as
// one of vals. The comparison is case-insensitive for `cluster` only: exclude
// matches the alias case-insensitively (#973), so "DEMO" and "demo" name the
// same cluster and excluding one the other selected would empty the page with
// no explanation. Other parameters keep the exact comparison their matching
// uses.
func filterValuesCollide(param string, vals []string, value string) bool {
	for _, v := range vals {
		if param == "cluster" {
			if strings.EqualFold(v, value) {
				return true
			}
			continue
		}
		if v == value {
			return true
		}
	}
	return false
}

// parsing of string params based on mode -> include, exclude, exact.
func buildSQLClauseWithFilterType(
	param string,
	includeVals,
	exactVals,
	excludeVals []string,
	column string,
	maxLen int,
	allowDot bool,
	skipSanitize bool,
	orgID string,
) (map[string]any, error) {
	hasExclude, hasExact, hasInclude := len(excludeVals) > 0, len(exactVals) > 0, len(includeVals) > 0

	if !hasExclude && !hasExact {
		if !hasInclude {
			return nil, nil
		}
		// early exit as default is includes i.e. param=value
		return buildModeClause(param, column, FilterModeInclude, includeVals, maxLen, allowDot, skipSanitize, orgID)
	}

	if hasExclude {
		for _, ev := range excludeVals {
			if filterValuesCollide(param, exactVals, ev) {
				return nil, namespaceAPIErrf(EnableUserAPIErr, "exclude and exact cannot share values for %s", param)
			}
			if filterValuesCollide(param, includeVals, ev) {
				return nil, namespaceAPIErrf(EnableUserAPIErr, "exclude and include cannot share values for %s", param)
			}
		}
	}

	clauseMap := make(map[string]any)
	if len(excludeVals) > 0 {
		clause, err := buildModeClause(param, column, FilterModeExclude, excludeVals, maxLen, allowDot, skipSanitize, orgID)
		if err != nil {
			return nil, err
		}
		if clause != nil {
			maps.Copy(clauseMap, clause)
		}
	}
	if len(exactVals) > 0 {
		clause, err := buildModeClause(param, column, FilterModeExact, exactVals, maxLen, allowDot, skipSanitize, orgID)
		if err != nil {
			return nil, err
		}
		if clause != nil {
			maps.Copy(clauseMap, clause)
		}
	}
	// exact is priority when present with includes for the same value
	var includeValsFiltered []string
	if hasExact && hasInclude {
		exactSet := make(map[string]bool)
		for _, v := range exactVals {
			exactSet[v] = true
		}
		for _, v := range includeVals {
			if !exactSet[v] {
				includeValsFiltered = append(includeValsFiltered, v)
			}
		}
	} else {
		includeValsFiltered = includeVals
	}
	if len(includeValsFiltered) > 0 {
		clause, err := buildModeClause(param, column, FilterModeInclude, includeValsFiltered, maxLen, allowDot, skipSanitize, orgID)
		if err != nil {
			return nil, err
		}
		if clause != nil {
			maps.Copy(clauseMap, clause)
		}
	}
	return clauseMap, nil
}

func applyParamFilter(
	c echo.Context,
	queryParams map[string]any,
	param, column string,
	maxLen int,
	allowDot bool,
	skipSanitize bool, //nolint:unparam
	treatIncludeAsExact ...bool,
) error {
	cfg := config.GetConfig()
	useExactForInclude := len(treatIncludeAsExact) > 0 && treatIncludeAsExact[0]
	var includeVals, excludeVals, exactVals []string
	excludeVals = queryparams.ExcludeValues(c, param)
	exactFromBracket := queryparams.ExactValues(c, param)
	if useExactForInclude {
		exactVals = append(queryparams.IncludeValues(c, param), exactFromBracket...)
	} else {
		includeVals = queryparams.IncludeValues(c, param)
		exactVals = exactFromBracket
	}

	if len(includeVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(EnableUserAPIErr, "too many %s parameters, a maximum of %d is allowed", param, cfg.MaxCountPerQueryParam)
	}

	if len(excludeVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(EnableUserAPIErr, "too many %s parameters, a maximum of %d is allowed", param, cfg.MaxCountPerQueryParam)
	}

	if len(exactVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(EnableUserAPIErr, "too many %s parameters, a maximum of %d is allowed", param, cfg.MaxCountPerQueryParam)
	}

	if len(includeVals) == 0 && len(excludeVals) == 0 && len(exactVals) == 0 {
		return nil
	}
	clauseMap, err := buildSQLClauseWithFilterType(param, includeVals, exactVals, excludeVals, column, maxLen, allowDot, skipSanitize, orgIDFromContext(c))
	if err != nil {
		return err
	}
	if clauseMap != nil {
		maps.Copy(queryParams, clauseMap)
	}
	return nil
}

func MapNamespaceQueryParameters(c echo.Context) (map[string]any, error) {
	log := logging.GetLogger()
	queryParams := make(map[string]any)
	var startTimestamp, endTimestamp time.Time

	now := time.Now().UTC().Truncate(time.Second)
	firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	startDateStr := c.QueryParam("start_date")
	if startDateStr == "" {
		startTimestamp = firstOfMonth
	} else {
		var err error
		startTimestamp, err = time.Parse(timeLayout, startDateStr)
		if err != nil {
			log.Error("error parsing start_date:", err)
			return queryParams, namespaceAPIErrf(EnableUserAPIErr, "invalid start_date format, use YYYY-MM-DD")
		}
	}
	queryParams["namespace_recommendation_sets.monitoring_end_time >= ?"] = startTimestamp

	endDateStr := c.QueryParam("end_date")
	if endDateStr == "" {
		endTimestamp = now
	} else {
		var err error
		endTimestamp, err = time.Parse(timeLayout, endDateStr)
		if err != nil {
			log.Error("error parsing end_date:", err)
			return queryParams, namespaceAPIErrf(EnableUserAPIErr, "invalid end_date format, use YYYY-MM-DD")
		}
		endTimestamp = endTimestamp.Add(24 * time.Hour)
	}
	queryParams["namespace_recommendation_sets.monitoring_end_time < ?"] = endTimestamp

	// #874: this mapper is the whole query surface of the legacy namespace list,
	// which the native list falls back to whenever its key catalog has nothing
	// left to page (an org whose namespaces are all stale). See
	// mapContainerQueryParameters for the full rationale.
	var errs []error
	if err := applyRecommendationStaleFilter(c, queryParams, "namespace_recommendation_sets"); err != nil {
		errs = append(errs, err)
	}
	if err := applyParamFilter(c, queryParams, "cluster", "", model.ClusterMaxLen, true, SkipSanitizationForNamespace); err != nil {
		errs = append(errs, err)
	}
	if err := applyParamFilter(c, queryParams, "project", "namespace_recommendation_sets.namespace_name", model.NamespaceMaxLen, false, SkipSanitizationForNamespace, true); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return queryParams, errors.Join(errs...)
	}
	if err := attachTagFiltersToQueryParams(c, queryParams); err != nil {
		return queryParams, err
	}

	return queryParams, nil
}

// parseNativeClusterParams handles cluster filter with mode support for native
// queries that use the "c." table alias instead of "clusters.".
func parseNativeClusterParams(value string, mode string) ([]string, []string, error) {
	if value == "" {
		return nil, nil, nil
	}
	modeClause := FilterModeClause[mode]
	if modeClause.Suffix == "" {
		return nil, nil, namespaceAPIErrf(false, "unknown cluster filter mode: %s", mode)
	}
	if _, err := uuid.Parse(value); err == nil {
		suffix := modeClause.Suffix
		if mode == FilterModeInclude {
			suffix = FilterModeClause[FilterModeExact].Suffix
		}
		return []string{"c.cluster_uuid" + suffix}, []string{value}, nil
	}
	s, err := sanitizeParamValue("cluster", value, model.ClusterMaxLen, true, false)
	if err != nil {
		return nil, nil, err
	}
	if mode == FilterModeExclude {
		// #973: exact, case-insensitive alias — see parseClusterParams.
		return []string{"LOWER(c.cluster_alias) != LOWER(?)"}, []string{s}, nil
	}
	if mode == FilterModeExact {
		// #970: exact is the whole alias, case-insensitively, matching
		// exclude — see parseClusterParams.
		return []string{"LOWER(c.cluster_alias) = LOWER(?)"}, []string{s}, nil
	}
	if modeClause.Wrap {
		s = containsPattern(s)
	}
	return []string{"c.cluster_alias" + modeClause.Suffix}, []string{s}, nil
}

// buildNativeModeClause builds SQL clause with mode support for native queries.
// Uses parseNativeClusterParams for cluster params, standard logic for others.
func buildNativeModeClause(param, column, mode string, vals []string, maxLen int, allowDot bool, skipSanitize bool) (map[string]any, error) {
	if len(vals) == 0 {
		return nil, nil
	}
	modeClause := FilterModeClause[mode]
	if modeClause.Suffix == "" {
		return nil, namespaceAPIErrf(false, "unknown filter mode: %s", mode)
	}

	allSQLClauses := make([]string, 0, len(vals))
	allParamVals := make([]string, 0, len(vals))
	for _, val := range vals {
		if val == "" {
			continue
		}
		switch param {
		case "cluster":
			sqlClauses, paramVals, err := parseNativeClusterParams(val, mode)
			if err != nil {
				return nil, err
			}
			allSQLClauses = append(allSQLClauses, sqlClauses...)
			allParamVals = append(allParamVals, paramVals...)
		default:
			s, err := sanitizeParamValue(param, val, maxLen, allowDot, skipSanitize)
			if err != nil {
				return nil, err
			}
			if param == "workload_type" {
				s = strings.ToLower(s)
			}
			if modeClause.Wrap {
				s = containsPattern(s)
			}
			allParamVals = append(allParamVals, s)
			allSQLClauses = append(allSQLClauses, workloadTypeSQLColumn(param, column, modeClause.Suffix))
		}
	}
	if len(allSQLClauses) == 0 {
		return nil, nil
	}
	joinedSQLClause := strings.Join(allSQLClauses, modeClause.Join)
	return map[string]any{joinedSQLClause: allParamVals}, nil
}

// applyNativeClusterFilter maps filter[cluster] onto the native c.* atoms for
// the ORM query paths (recommendation history and the quality families). Those
// mappers used to emit a single `c.cluster_alias IN (...)` key (#968), which
// compared the client value to the alias EXACTLY: a cluster UUID — the shape
// every other surface binds — matched nothing, and so did an alias substring.
// The only working input was the full alias spelled byte-for-byte, the one
// shape the docs never describe.
//
// It reuses parseNativeClusterParams, so the resolution is the one the
// container list already applies: a UUID is an exact uuid comparison, any other
// value is a case-insensitive alias substring, and several values are OR'd into
// a union. Exclude negates the membership and exact binds the whole alias
// case-insensitively (#970), the modes the container list supports and the
// documented table promises. The clauses this produces (`c.cluster_uuid = ?`,
// `c.cluster_alias ILIKE ? ESCAPE '\'`, `LOWER(c.cluster_alias) = LOWER(?)`,
// their negations and OR composites) are on the ADR-0169 allowlist by
// construction — which is why this is a mapping change and not a new SQL key.
//
// Union and RBAC compose: ApplyNativeRBAC bounds the same query independently,
// so a wider match set can never widen a grant.
func applyNativeClusterFilter(c echo.Context, queryParams map[string]interface{}) error {
	includeVals := queryparams.IncludeValues(c, "cluster")
	excludeVals := queryparams.ExcludeValues(c, "cluster")
	exactVals := queryparams.ExactValues(c, "cluster")
	if len(includeVals) == 0 && len(excludeVals) == 0 && len(exactVals) == 0 {
		return nil
	}
	cfg := config.GetConfig()
	if len(includeVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(true, "too many cluster parameters, a maximum of %d is allowed", cfg.MaxCountPerQueryParam)
	}
	if len(excludeVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(true, "too many cluster parameters, a maximum of %d is allowed", cfg.MaxCountPerQueryParam)
	}
	if len(exactVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(true, "too many cluster parameters, a maximum of %d is allowed", cfg.MaxCountPerQueryParam)
	}
	clause, err := buildNativeSQLClauseWithFilterType("cluster", includeVals, exactVals, excludeVals, "", model.ClusterMaxLen, true, false, false)
	if err != nil {
		return err
	}
	for key, value := range clause {
		queryParams[key] = value
	}
	return nil
}

// buildNativeSQLClauseWithFilterType handles include/exclude/exact for native queries.
func buildNativeSQLClauseWithFilterType(param string, includeVals, exactVals, excludeVals []string, column string, maxLen int, allowDot bool, skipSanitize bool, treatIncludeAsExact bool) (map[string]any, error) {
	hasExclude, hasExact, hasInclude := len(excludeVals) > 0, len(exactVals) > 0, len(includeVals) > 0

	if treatIncludeAsExact {
		exactVals = append(includeVals, exactVals...)
		includeVals = nil
		hasInclude = false
		hasExact = len(exactVals) > 0
	}

	if !hasExclude && !hasExact {
		if !hasInclude {
			return nil, nil
		}
		return buildNativeModeClause(param, column, FilterModeInclude, includeVals, maxLen, allowDot, skipSanitize)
	}

	if hasExclude {
		for _, ev := range excludeVals {
			if filterValuesCollide(param, exactVals, ev) {
				return nil, namespaceAPIErrf(true, "exclude and exact cannot share values for %s", param)
			}
			if filterValuesCollide(param, includeVals, ev) {
				return nil, namespaceAPIErrf(true, "exclude and include cannot share values for %s", param)
			}
		}
	}

	clauseMap := make(map[string]any)
	if len(excludeVals) > 0 {
		clause, err := buildNativeModeClause(param, column, FilterModeExclude, excludeVals, maxLen, allowDot, skipSanitize)
		if err != nil {
			return nil, err
		}
		if clause != nil {
			maps.Copy(clauseMap, clause)
		}
	}
	if len(exactVals) > 0 {
		clause, err := buildNativeModeClause(param, column, FilterModeExact, exactVals, maxLen, allowDot, skipSanitize)
		if err != nil {
			return nil, err
		}
		if clause != nil {
			maps.Copy(clauseMap, clause)
		}
	}
	var includeValsFiltered []string
	if hasExact && hasInclude {
		exactSet := make(map[string]bool)
		for _, v := range exactVals {
			exactSet[v] = true
		}
		for _, v := range includeVals {
			if !exactSet[v] {
				includeValsFiltered = append(includeValsFiltered, v)
			}
		}
	} else {
		includeValsFiltered = includeVals
	}
	if len(includeValsFiltered) > 0 {
		clause, err := buildNativeModeClause(param, column, FilterModeInclude, includeValsFiltered, maxLen, allowDot, skipSanitize)
		if err != nil {
			return nil, err
		}
		if clause != nil {
			maps.Copy(clauseMap, clause)
		}
	}
	return clauseMap, nil
}

func applyNativeParamFilter(
	c echo.Context,
	queryParams map[string]any,
	param, column string,
	maxLen int,
	allowDot bool,
	skipSanitize bool,
	treatIncludeAsExact ...bool,
) error {
	cfg := config.GetConfig()
	includeVals := queryparams.IncludeValues(c, param)
	excludeVals := queryparams.ExcludeValues(c, param)
	exactVals := queryparams.ExactValues(c, param)
	if len(includeVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(true, "too many %s parameters, a maximum of %d is allowed", param, cfg.MaxCountPerQueryParam)
	}
	if len(excludeVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(true, "too many %s parameters, a maximum of %d is allowed", param, cfg.MaxCountPerQueryParam)
	}
	if len(exactVals) > cfg.MaxCountPerQueryParam {
		return namespaceAPIErrf(true, "too many %s parameters, a maximum of %d is allowed", param, cfg.MaxCountPerQueryParam)
	}
	if len(includeVals) == 0 && len(excludeVals) == 0 && len(exactVals) == 0 {
		return nil
	}
	useExactForInclude := len(treatIncludeAsExact) > 0 && treatIncludeAsExact[0]
	clauseMap, err := buildNativeSQLClauseWithFilterType(param, includeVals, exactVals, excludeVals, column, maxLen, allowDot, skipSanitize, useExactForInclude)
	if err != nil {
		return err
	}
	if clauseMap != nil {
		maps.Copy(queryParams, clauseMap)
	}
	return nil
}

// MapNativeNamespaceQueryParameters parses namespace query params using the
// native schema's column names (ns.* aliases from namespace_recommendation_sets).
// Supports include, exclude, and exact filter modes for cluster and project params.
func MapNativeNamespaceQueryParameters(c echo.Context) (map[string]interface{}, error) {
	queryParams := make(map[string]interface{})
	var startTimestamp, endTimestamp time.Time

	now := time.Now().UTC()
	firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)

	startDateStr := c.QueryParam("start_date")
	if startDateStr == "" {
		startTimestamp = firstOfMonth
	} else {
		var err error
		startTimestamp, err = time.Parse(timeLayout, startDateStr)
		if err != nil {
			return queryParams, namespaceAPIErrf(true, "invalid start_date format, use YYYY-MM-DD")
		}
	}
	queryParams["ns.monitoring_end_time >= ?"] = startTimestamp

	endDateStr := c.QueryParam("end_date")
	if endDateStr == "" {
		endTimestamp = now.Add(time.Second)
	} else {
		var err error
		endTimestamp, err = time.Parse(timeLayout, endDateStr)
		if err != nil {
			return queryParams, namespaceAPIErrf(true, "invalid end_date format, use YYYY-MM-DD")
		}
		endTimestamp = endTimestamp.Add(24 * time.Hour)
	}
	queryParams["ns.monitoring_end_time < ?"] = endTimestamp

	var errs []error
	if err := applyNativeParamFilter(c, queryParams, "cluster", "", model.ClusterMaxLen, true, false); err != nil {
		errs = append(errs, err)
	}
	// The namespace page documents filter[project] as exact, comma-separated OR
	// (docs-site/features/namespace-recommendations.md); include mode was an
	// ILIKE substring, so filter[project]=prod also matched "production"
	// (#1065). The container list keeps partial matching — its page documents
	// that. Legacy namespace mapper below gets the same treatment.
	if err := applyNativeParamFilter(c, queryParams, "project", "ns.namespace_name", model.NamespaceMaxLen, false, false, true); err != nil {
		errs = append(errs, err)
	}
	if err := attachTagFiltersToQueryParams(c, queryParams); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return queryParams, errors.Join(errs...)
	}

	if err := applyRecommendationStaleFilter(c, queryParams, "ns"); err != nil {
		errs = append(errs, err)
	}

	if idleVals := queryparams.IncludeValues(c, "idle_state"); len(idleVals) > 0 {
		states, err := model.IdleStateFilterValues(strings.Join(idleVals, ","))
		if err != nil {
			errs = append(errs, err)
		} else if len(states) > 0 {
			queryParams["ns.idle_state IN ?"] = states
		}
	}

	if err := applyNativeEngineQueryFilter(c, queryParams, "ns.engine"); err != nil {
		errs = append(errs, err)
	}

	// Term filter: selecting and subtracting families bind separately (#997).
	terms, excludedTerms, termErr := queryparams.NormalizeTermFilters(c)
	if termErr != nil {
		// User input: mark it so the fallback handler surfaces the shared
		// message instead of the generic parse error (#959).
		errs = append(errs, namespaceAPIErrf(true, "%v", termErr))
	} else {
		if len(terms) > 0 {
			queryParams["ns.term IN ?"] = terms
		}
		if len(excludedTerms) > 0 {
			queryParams["ns.term NOT IN ?"] = excludedTerms
		}
	}

	// Category filter (includes activity states: zombie, idle)
	cats, catErr := queryparams.RecommendationCategoryFilter(c)
	if catErr != nil {
		errs = append(errs, catErr)
	} else if len(cats) > 0 {
		queryParams["ns.category IN ?"] = cats
	}

	if len(errs) > 0 {
		return queryParams, errors.Join(errs...)
	}

	return queryParams, nil
}

// applyRecommendationStaleFilter adds a stale column predicate from the
// filter[stale] family. columnPrefix is the SQL table alias (rs or ns).
//
// The value set is validated (#1065): filter[stale] used to accept anything and
// treat the unknown as "false", so a typo answered 200 with a silently
// different question than the one asked. Its siblings (term, category, engine,
// idle_state) have answered 400 naming the valid set since #841/#959.
//
// #1172: the family is read in all three modes. The query gate accepts
// filter[exact:stale] and exclude[stale] because the vocabulary declares
// `stale`, and the handler read FirstFilter — so `filter[exact:stale]=true`
// answered as "stale excluded" and `exclude[stale]=false` answered as
// "non-stale", each the opposite of the request. `filter[stale]=true,only`
// answered 200 on the first value.
//
// stale is a boolean, so each mode maps onto "must be stale", "must not be
// stale" or "no requirement":
//
//	form            false        true          only
//	filter[stale]   not stale    no clause     stale
//	filter[exact]   not stale    stale         400 (not a boolean)
//	exclude[stale]  stale        not stale     not stale
//
// Two modes that disagree are a 400 naming both, matching the include/exclude
// collision rule for the other parameters.
func applyRecommendationStaleFilter(c echo.Context, queryParams map[string]interface{}, columnPrefix string) error {
	requireStale, err := staleRequirement(c)
	if err != nil {
		return err
	}
	if requireStale == nil {
		return nil
	}
	queryParams[columnPrefix+".stale = ?"] = *requireStale
	return nil
}

// staleRequirement resolves the three stale spellings into one boolean
// requirement, or nil when the request asks for both stale and non-stale rows.
//
// A mode that states no requirement (filter[stale]=true) contributes nothing
// but still counts as specified, so it widens the answer instead of falling
// back to the default. A nil return means "no clause".
func staleRequirement(c echo.Context) (*bool, error) {
	var requirements []*bool // nil entries are explicit "no requirement"
	specified := false

	includes := queryparams.IncludeValues(c, "stale")
	if len(includes) > 1 {
		return nil, namespaceAPIErrf(true, "filter[stale] takes one value, got %d", len(includes))
	}
	if len(includes) == 1 {
		specified = true
		switch includes[0] {
		case "false":
			requirements = append(requirements, boolPtr(false))
		case "true":
			requirements = append(requirements, nil)
		case "only":
			requirements = append(requirements, boolPtr(true))
		default:
			return nil, invalidStaleValue("filter[stale]", includes[0], "true, false, only")
		}
	}

	exacts := queryparams.ExactValues(c, "stale")
	if len(exacts) > 1 {
		return nil, namespaceAPIErrf(true, "filter[exact:stale] takes one value, got %d", len(exacts))
	}
	if len(exacts) == 1 {
		specified = true
		switch exacts[0] {
		case "true":
			requirements = append(requirements, boolPtr(true))
		case "false":
			requirements = append(requirements, boolPtr(false))
		default:
			return nil, invalidStaleValue("filter[exact:stale]", exacts[0], "true, false")
		}
	}

	excludes := queryparams.ExcludeValues(c, "stale")
	if len(excludes) > 1 {
		return nil, namespaceAPIErrf(true, "exclude[stale] takes one value, got %d", len(excludes))
	}
	if len(excludes) == 1 {
		specified = true
		switch excludes[0] {
		case "true", "only":
			// Excluding stale (or the stale-only set) leaves the fresh rows.
			requirements = append(requirements, boolPtr(false))
		case "false":
			requirements = append(requirements, boolPtr(true))
		default:
			return nil, invalidStaleValue("exclude[stale]", excludes[0], "true, false")
		}
	}

	// Backward-compatible default: an unset stale filter excludes stale rows.
	if !specified {
		return boolPtr(false), nil
	}

	var mustBeStale, mustBeFresh bool
	seen := false
	for _, req := range requirements {
		if req == nil {
			continue
		}
		if *req {
			mustBeStale = true
		} else {
			mustBeFresh = true
		}
		seen = true
	}
	if mustBeStale && mustBeFresh {
		return nil, namespaceAPIErrf(true, "conflicting stale filters: the request requires both stale and non-stale rows")
	}
	if !seen {
		return nil, nil
	}
	return boolPtr(mustBeStale), nil
}

func invalidStaleValue(form, value, valid string) error {
	return namespaceAPIErrf(true, "invalid %s value: %q (valid: %s)", form, value, valid)
}

func boolPtr(v bool) *bool { return &v }

func get_user_permissions(c echo.Context) map[string][]string {
	var user_permissions map[string][]string
	switch t := c.Get("user.permissions").(type) {
	case map[string][]string:
		user_permissions = t
	default:
		user_permissions = map[string][]string{}
	}
	return user_permissions
}

func UpdateRecommendationJSON(handlerName string, recommendationID string, clusterUUID string, unitsToTransform map[string]string, updateUnitsk8s bool, jsonData datatypes.JSON, storedPcts *model.StoredVariationPcts) map[string]interface{} {
	return kruizeplugin.UpdateRecommendationJSON(handlerName, recommendationID, clusterUUID, unitsToTransform, updateUnitsk8s, jsonData, storedPcts)
}

// populateDetailRecommendations sets a compat detail row's display blob
// (#599 Phase 3a). Stored blobs win (legacy/Kruize rows, including mixed
// history where native overwrote typed columns but left the blob);
// blob-empty native rows synthesize from sibling typed rows. Native rows
// carry no legacy *_pct columns, so the reader recompute path applies
// (skipRequests off) and percentages come out exact. Sibling-fetch
// failure degrades to hollow rather than failing the detail call.
func populateDetailRecommendations(recSet *model.RecommendationSetResult, siblings []model.RecommendationSetResult) {
	if len(recSet.Recommendations) != 0 {
		return
	}
	dbs := make([]kruizeplugin.SynthDBRow, 0, len(siblings))
	for _, s := range siblings {
		dbs = append(dbs, s.SynthDBRow)
	}
	inputs := kruizeplugin.SynthInputsFromRows(dbs)
	blob := kruizeplugin.SynthesizeKruizeJSON(inputs)
	if len(blob) == 0 {
		return
	}
	raw, err := json.Marshal(blob)
	if err != nil {
		logging.GetLogger().Error("populateDetailRecommendations: unable to marshal synthesized blob: ", err)
		return
	}
	recSet.Recommendations = datatypes.JSON(raw)
	// #616: the blob carries absolute deltas, so the row's stored pcts must
	// not reach UpdateRecommendationJSON (skipRequests would serve them
	// unconverted). Native rows carry none; this clears stray ones too.
	recSet.StoredVariationPcts = model.StoredVariationPcts{}
}

// populateNamespaceDetailRecommendations sets a compat namespace detail
// row's display blob (#599 Phase 5). Mirror of the container helper (Phase
// 3a): stored blobs win (legacy/Kruize rows, including mixed history where
// native overwrote typed columns but left the blob); blob-empty native rows
// synthesize from sibling typed rows. Native rows carry no legacy *_pct
// columns, so the reader recompute path applies (skipRequests off) and
// percentages come out exact. Sibling-fetch failure degrades to hollow
// rather than failing the detail call.
func populateNamespaceDetailRecommendations(recSet *model.NamespaceRecommendationSetResult, siblings []model.NamespaceRecommendationSetResult) {
	if len(recSet.Recommendations) != 0 {
		return
	}
	dbs := make([]kruizeplugin.SynthDBRow, 0, len(siblings))
	for _, s := range siblings {
		dbs = append(dbs, s.SynthDBRow)
	}
	inputs := kruizeplugin.SynthInputsFromRows(dbs)
	blob := kruizeplugin.SynthesizeKruizeJSON(inputs)
	if len(blob) == 0 {
		return
	}
	raw, err := json.Marshal(blob)
	if err != nil {
		logging.GetLogger().Error("populateNamespaceDetailRecommendations: unable to marshal synthesized blob: ", err)
		return
	}
	recSet.Recommendations = datatypes.JSON(raw)
	// #616: same absolute-delta guarantee as the container helper — clear
	// stored pcts so the reader recompute path applies (skipRequests off).
	recSet.StoredVariationPcts = model.StoredVariationPcts{}
}

func GenerateCSVRows(recommendationSet model.RecommendationSetResult) ([][]string, error) {
	rows := [][]string{}
	variationFormat := "percent"
	var recommendationObj kruizePayload.RecommendationData

	if recommendationSet.RecommendationsJSON == nil {
		return nil, fmt.Errorf("RecommendationsJSON not set for %s: call UpdateRecommendationJSON first", recommendationSet.ID)
	}
	b, err := json.Marshal(recommendationSet.RecommendationsJSON)
	if err != nil {
		return nil, fmt.Errorf("unable to marshal RecommendationsJSON %s: %w", recommendationSet.ID, err)
	}
	if err := json.Unmarshal(b, &recommendationObj); err != nil {
		return nil, fmt.Errorf("unable to unmarshall recommendation %s: %w", recommendationSet.ID, err)
	}

	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

	type namedTerm struct {
		name string
		term kruizePayload.RecommendationTerm
	}
	orderedTerms := []namedTerm{
		{KruizeShortTerm, recommendationObj.RecommendationTerms.Short_term},
		{KruizeMediumTerm, recommendationObj.RecommendationTerms.Medium_term},
		{KruizeLongTerm, recommendationObj.RecommendationTerms.Long_term},
	}

	type namedEngine struct {
		name   string
		engine kruizePayload.RecommendationEngineObject
	}

	for _, nt := range orderedTerms {
		termName := nt.name
		recommendationTerm := nt.term
		if recommendationTerm.RecommendationEngines == nil {
			continue
		}
		orderedEngines := []namedEngine{
			{KruizeEngineCost, recommendationTerm.RecommendationEngines.Cost},
			{KruizeEnginePerformance, recommendationTerm.RecommendationEngines.Performance},
		}
		for _, ne := range orderedEngines {
			recommendationType := ne.name
			recommendationEngine := ne.engine
			rows = append(rows, sanitizeCSVRow([]string{
				recommendationSet.ID,
				recommendationSet.ClusterUUID,
				recommendationSet.ClusterAlias,
				recommendationSet.Container,
				recommendationSet.Project,
				recommendationSet.Workload,
				recommendationSet.WorkloadType,
				recommendationSet.LastReported,
				recommendationSet.SourceID,
				f(kruizeplugin.ConvertCPUUnit("cores", recommendationObj.Current.Limits.Cpu.Amount)),
				recommendationObj.Current.Limits.Cpu.Format,
				f(recommendationObj.Current.Limits.Memory.Amount),
				recommendationObj.Current.Limits.Memory.Format,
				f(kruizeplugin.ConvertCPUUnit("cores", recommendationObj.Current.Requests.Cpu.Amount)),
				recommendationObj.Current.Requests.Cpu.Format,
				f(recommendationObj.Current.Requests.Memory.Amount),
				recommendationObj.Current.Requests.Memory.Format,
				recommendationObj.MonitoringEndTime.Format(time.RFC3339),
				termName,
				fmt.Sprint(recommendationTerm.DurationInHours),
				recommendationTerm.MonitoringStartTime.Format(time.RFC3339),
				recommendationType,
				f(kruizeplugin.ConvertCPUUnit("cores", recommendationEngine.Config.Limits.Cpu.Amount)),
				recommendationEngine.Config.Limits.Cpu.Format,
				f(recommendationEngine.Config.Limits.Memory.Amount),
				recommendationEngine.Config.Limits.Memory.Format,
				f(kruizeplugin.ConvertCPUUnit("cores", recommendationEngine.Config.Requests.Cpu.Amount)),
				recommendationEngine.Config.Requests.Cpu.Format,
				f(recommendationEngine.Config.Requests.Memory.Amount),
				recommendationEngine.Config.Requests.Memory.Format,
				f(recommendationEngine.Variation.Limits.Cpu.Amount),
				variationFormat,
				f(recommendationEngine.Variation.Limits.Memory.Amount),
				variationFormat,
				f(recommendationEngine.Variation.Requests.Cpu.Amount),
				variationFormat,
				f(recommendationEngine.Variation.Requests.Memory.Amount),
				variationFormat,
				recommendationSet.HostedClusterID,
				formatManagementFlag(recommendationSet.Management),
				strconv.FormatBool(recommendationSet.Incomplete),
			}))
		}
	}
	return rows, nil
}

// formatManagementFlag renders the #695 pointer fact for CSV rows: fetched
// facts print their boolean; surfaces that never fetch facts (classic
// legacy list sharing this generator) print false so the column is always
// aligned with the header.
func formatManagementFlag(v *bool) string {
	if v == nil {
		return "false"
	}
	return strconv.FormatBool(*v)
}

// GenerateNativeCSV writes native recommendation results as CSV.
func GenerateNativeCSV(ctx context.Context, w io.Writer, results []model.NativeContainerResult) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(NativeCSVHeader); err != nil {
		return fmt.Errorf("unable to write header: %w", err)
	}

	for _, r := range results {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, termName := range []string{"short_term", "medium_term", "long_term"} {
			term, ok := r.Recommendations[termName]
			if !ok {
				continue
			}
			for _, eng := range []struct {
				name string
				rec  *model.EngineRecommendation
			}{
				{"cost", term.Cost},
				{"performance", term.Performance},
			} {
				if eng.rec == nil {
					continue
				}
				pcMin, pcMax, pcAvg := "", "", ""
				if r.Replicas != nil {
					pcMin = strconv.Itoa(r.Replicas.Min)
					pcMax = strconv.Itoa(r.Replicas.Max)
					pcAvg = strconv.Itoa(r.Replicas.Avg)
				}
				row := sanitizeCSVRow([]string{
					r.ClusterUUID,
					r.ClusterAlias,
					r.Container,
					r.Project,
					r.Workload,
					r.WorkloadType,
					r.LastReported,
					r.SourceID,
					pcMin,
					pcMax,
					pcAvg,
					optionalSavingsStr(r.EstimatedMonthlySavings),
					optionalSavingsStr(r.CPUSavings),
					optionalSavingsStr(r.MemorySavings),
					optionalSavingsStr(r.EstimatedMonthlyWaste),
					optionalSavingsCurrencyStr(r.EstimatedMonthlyWaste, r.Currency),
					optionalSavingsCurrencyStr(r.EstimatedMonthlySavings, r.Currency),
					r.IdleState,
					optionalIdleSinceStr(r.IdleSince),
					optionalIntCSV(r.IdleDurationDays),
					optionalInt64CSV(r.PeakCPUMillicores),
					optionalInt64CSV(r.PeakMemoryBytes),
					termName,
					eng.name,
					optionalInt64CSV(eng.rec.CPURequestMillicores),
					optionalInt64CSV(eng.rec.CPULimitMillicores),
					optionalInt64CSV(eng.rec.MemRequestKiB),
					optionalInt64CSV(eng.rec.MemLimitKiB),
					optionalInt64CSV(eng.rec.CurrentCPURequestMC),
					optionalInt64CSV(eng.rec.CurrentCPULimitMC),
					optionalInt64CSV(eng.rec.CurrentMemRequestKiB),
					optionalInt64CSV(eng.rec.CurrentMemLimitKiB),
					optionalInt32CSV(eng.rec.VariationCPURequestPct),
					optionalInt32CSV(eng.rec.VariationCPULimitPct),
					optionalInt32CSV(eng.rec.VariationMemRequestPct),
					optionalInt32CSV(eng.rec.VariationMemLimitPct),
					optionalFloat32Str(eng.rec.ConfidenceLevel),
					int16SliceStr(eng.rec.NotificationCodes),
				})
				if err := writer.Write(row); err != nil {
					return fmt.Errorf("unable to write row: %w", err)
				}
			}
		}
	}

	writer.Flush()
	return writer.Error()
}

// GenerateNativeNamespaceCSV writes native namespace recommendation results as CSV.
func GenerateNativeNamespaceCSV(ctx context.Context, w io.Writer, results []model.NativeNamespaceResult) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(NativeNSCSVHeader); err != nil {
		return fmt.Errorf("unable to write header: %w", err)
	}

	for _, r := range results {
		if err := ctx.Err(); err != nil {
			return err
		}
		savingsStr := ""
		if savingsAny, ok := r.Recommendations["estimated_monthly_savings"]; ok {
			if savings, ok := savingsAny.(*money.MoneyAmount); ok {
				savingsStr = optionalSavingsStr(savings)
			}
		}
		idleDurationDays := ""
		if r.IdleDurationDays != nil {
			idleDurationDays = strconv.Itoa(*r.IdleDurationDays)
		}
		for _, termName := range []string{"short_term", "medium_term", "long_term"} {
			termAny, ok := r.Recommendations[termName]
			if !ok {
				continue
			}
			term, ok := termAny.(model.TermRecommendation)
			if !ok {
				continue
			}
			for _, eng := range []struct {
				name string
				rec  *model.EngineRecommendation
			}{
				{"cost", term.Cost},
				{"performance", term.Performance},
			} {
				if eng.rec == nil {
					continue
				}
				row := sanitizeCSVRow([]string{
					r.ClusterUUID,
					r.ClusterAlias,
					r.Project,
					r.LastReported,
					r.SourceID,
					r.IdleState,
					optionalIdleSinceStr(r.IdleSince),
					idleDurationDays,
					optionalSavingsStr(r.EstimatedMonthlyWaste),
					savingsStr,
					termName,
					eng.name,
					optionalInt64CSV(eng.rec.CPURequestMillicores),
					optionalInt64CSV(eng.rec.CPULimitMillicores),
					optionalInt64CSV(eng.rec.MemRequestKiB),
					optionalInt64CSV(eng.rec.MemLimitKiB),
					optionalInt64CSV(eng.rec.CurrentCPURequestMC),
					optionalInt64CSV(eng.rec.CurrentCPULimitMC),
					optionalInt64CSV(eng.rec.CurrentMemRequestKiB),
					optionalInt64CSV(eng.rec.CurrentMemLimitKiB),
					optionalInt32CSV(eng.rec.VariationCPURequestPct),
					optionalInt32CSV(eng.rec.VariationCPULimitPct),
					optionalInt32CSV(eng.rec.VariationMemRequestPct),
					optionalInt32CSV(eng.rec.VariationMemLimitPct),
					optionalFloat32Str(eng.rec.ConfidenceLevel),
					int16SliceStr(eng.rec.NotificationCodes),
				})
				if err := writer.Write(row); err != nil {
					return fmt.Errorf("unable to write row: %w", err)
				}
			}
		}
	}

	writer.Flush()
	return writer.Error()
}

func optionalFloat32Str(v *float32) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(float64(*v), 'f', 3, 32)
}

func optionalSavingsStr(v *money.MoneyAmount) string {
	if v == nil {
		return ""
	}
	return v.Value
}

func optionalIdleSinceStr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func optionalSavingsCurrencyStr(v *money.MoneyAmount, rowCurrency string) string {
	if v == nil {
		return ""
	}
	if v.Units != "" {
		return v.Units
	}
	if rowCurrency != "" {
		return rowCurrency
	}
	return money.DefaultCurrency
}

func GenerateAndStreamCSV(ctx context.Context, w io.Writer, recommendationSets []model.RecommendationSetResult) error {
	writer := csv.NewWriter(w)
	header := FlattenedCSVHeader

	if err := writer.Write(header); err != nil {
		return fmt.Errorf("unable to write header: %w", err)
	}

	for i := range recommendationSets {
		if err := ctx.Err(); err != nil {
			return err
		}
		CSVRows, generateRowErr := GenerateCSVRows(recommendationSets[i])
		if generateRowErr != nil {
			return fmt.Errorf("unable to generate rows: %w", generateRowErr)
		}
		for _, row := range CSVRows {
			if err := writer.Write(row); err != nil {
				return fmt.Errorf("unable to write row: %w", err)
			}
		}

		if (i+1)%config.GetConfig().CSVStreamInterval == 0 { // flush every CSVStreamInterval db records
			writer.Flush()
			if err := writer.Error(); err != nil {
				return fmt.Errorf("periodic flush error at row %d: %w", i+1, err)
			}
		}
	}

	writer.Flush()
	if err := writer.Error(); err != nil {
		return fmt.Errorf("flush error: %w", err)
	}
	return nil
}

// attachTagFiltersToQueryParams parses tag filters from the request when enabled and stores them on queryParams.
func attachTagFiltersToQueryParams(c echo.Context, queryParams map[string]interface{}) error {
	if !config.TagsFeatureEnabled() {
		return nil
	}
	tagFilters, err := parseTagFiltersFromRequest(c)
	if err != nil {
		return err
	}
	if len(tagFilters) > 0 {
		queryParams[model.TagFiltersQueryKey] = tagFilters
	}
	return nil
}

// parseTagFiltersFromRequest parses legacy ?tag=key:value and Koku ?filter[tag:key]=v1,v2 syntax.
func parseTagFiltersFromRequest(c echo.Context) ([]model.TagFilter, error) {
	kokuFilters, err := model.ParseKokuTagFilterParams(c.QueryParams())
	if err != nil {
		return nil, err
	}
	legacyFilters, err := model.ParseTagFilters(c.QueryParams()["tag"])
	if err != nil {
		return nil, err
	}
	return model.MergeTagFilters(append(kokuFilters, legacyFilters...)), nil
}

// apiErrResponse is the single gate for user-facing error responses.
// Always returns the typed `{"status":"error","message":"..."}` shape documented
// in the OpenAPI spec. The HTTP status code conveys severity; the message provides
// actionable context. Logs the full error internally.
func apiErrResponse(c echo.Context, err error, status int, userMsg string) error {
	database.RecordStatementTimeoutCancellation(err)
	log.Error(err.Error())
	return c.JSON(status, echo.Map{"status": "error", "message": userMsg})
}
