// Package queryparams parses HTTP query parameters using Koku-aligned bracket
// notation (filter[field], order_by[field]) and legacy flat ROS params (?project=).
//
// TODO(GA): Before GA, decide whether to deprecate flat query syntax or keep both permanently.
// Supporting both doubles the parameter parsing surface and test matrix.
package queryparams

import (
	"fmt"
	"strings"

	"github.com/labstack/echo/v4"
)

const (
	// FilterPrefix is the Koku filter bracket prefix, e.g. filter[project].
	FilterPrefix = "filter["
	// FilterExactPrefix is the exact-match filter prefix, e.g. filter[exact:project].
	FilterExactPrefix = "filter[exact:"
	// ExcludePrefix is the exclude filter prefix, e.g. exclude[project].
	ExcludePrefix = "exclude["
	// OrderByPrefix is the Koku order bracket prefix, e.g. order_by[cost].
	OrderByPrefix = "order_by["
	// TagFilterPrefix is the Koku tag filter prefix, e.g. filter[tag:team].
	TagFilterPrefix = "filter[tag:"
	// GroupByPrefix is the Koku group_by bracket prefix, e.g. group_by[cluster].
	GroupByPrefix = "group_by["
	// GroupByTagPrefix is tag grouping, e.g. group_by[tag:environment].
	GroupByTagPrefix = "group_by[tag:"
)

// SplitCommaValues expands repeated query values and comma-separated lists.
// Koku clients often send ?filter[project]=a,b as a single value.
func SplitCommaValues(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		for _, part := range strings.Split(v, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// BracketKey returns the Koku filter key for name, e.g. filter[cluster].
func BracketKey(name string) string {
	return FilterPrefix + name + "]"
}

// FilterParamNames returns the flat and bracket aliases of a logical filter.
//
// It is exported because the route vocabulary (#961, internal/api/queryvocab)
// must accept exactly the names this resolver reads: a gate that knew only the
// canonical spelling would reject filter[cluster_uuid] on every route that
// accepts filter[cluster].
func FilterParamNames(name string) []string {
	switch name {
	case "cluster":
		return []string{"cluster", "cluster_uuid"}
	case "project":
		// Canonical API name is project; flat/bracket namespace params are backward-compatible aliases.
		return []string{"project", "namespace"}
	case "node":
		return []string{"node", "node_name"}
	default:
		return []string{name}
	}
}

func mergeQueryValues(c echo.Context, names []string, useBracket bool) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	appendVals := func(vals []string) {
		for _, v := range vals {
			if _, ok := seen[v]; ok {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	for _, name := range names {
		appendVals(SplitCommaValues(c.QueryParams()[name]))
		if useBracket {
			appendVals(SplitCommaValues(c.QueryParams()[BracketKey(name)]))
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IncludeValues returns include-filter values from flat params and Koku bracket syntax.
func IncludeValues(c echo.Context, name string) []string {
	return mergeQueryValues(c, FilterParamNames(name), true)
}

// mergeAliasValues collects comma-split values for every alias of name, reading
// each spelling keysFor returns (for example exclude[<alias>]).
//
// The three value readers must agree on the alias set: queryvocab accepts a
// filter under every spelling FilterParamNames returns, so a reader that knows
// only the canonical name turns "the gate understood this key" into "nothing
// was filtered" (#1030).
func mergeAliasValues(c echo.Context, name string, keysFor func(alias string) []string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, alias := range FilterParamNames(name) {
		for _, key := range keysFor(alias) {
			for _, v := range SplitCommaValues(c.QueryParams()[key]) {
				if _, ok := seen[v]; ok {
					continue
				}
				seen[v] = struct{}{}
				out = append(out, v)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExcludeValues returns exclude-filter values from exclude[<name>] bracket syntax,
// including every alias of name (#1030). Exclude has no flat spelling: the
// documented form is bracket-only.
func ExcludeValues(c echo.Context, name string) []string {
	return mergeAliasValues(c, name, func(alias string) []string {
		return []string{ExcludePrefix + alias + "]"}
	})
}

// ExactValues returns exact-match values from filter[exact:<name>] syntax and its
// flat legacy spelling exact:<name>, including every alias of name (#1030).
func ExactValues(c echo.Context, name string) []string {
	return mergeAliasValues(c, name, func(alias string) []string {
		return []string{FilterExactPrefix + alias + "]", "exact:" + alias}
	})
}

// AllFilterValues merges include, exact, and exclude values for whole-family
// validation only (e.g. accepting every spelling of an enum). Never bind the
// result as a predicate: an excluded value must stay subtractive (#997).
//
// Deprecated for term: use NormalizeTermFilters, which returns the selecting
// and subtracting families separately.
func AllFilterValues(c echo.Context, name string) []string {
	return append(append(IncludeValues(c, name), ExactValues(c, name)...), ExcludeValues(c, name)...)
}

// FirstValue returns the first non-empty value from IncludeValues for the given filter names.
func FirstValue(c echo.Context, names ...string) string {
	for _, name := range names {
		if vals := IncludeValues(c, name); len(vals) > 0 {
			return vals[0]
		}
	}
	return ""
}

// FirstFilter is shorthand for FirstValue with a single logical filter name.
func FirstFilter(c echo.Context, name string) string {
	return FirstValue(c, name)
}

// GroupByTagKey returns the tag key from group_by[tag:key] or flat group_by=tag:key.
// The bracket value (e.g. *) is ignored; only the key name matters.
func GroupByTagKey(c echo.Context) string {
	for key := range c.QueryParams() {
		if !strings.HasPrefix(key, GroupByTagPrefix) || !strings.HasSuffix(key, "]") {
			continue
		}
		tagKey := strings.TrimSpace(key[len(GroupByTagPrefix) : len(key)-1])
		if tagKey != "" {
			return tagKey
		}
	}
	for _, raw := range c.QueryParams()["group_by"] {
		for _, part := range SplitCommaValues([]string{raw}) {
			part = strings.TrimSpace(part)
			if !strings.HasPrefix(part, "tag:") {
				continue
			}
			tagKey := strings.TrimSpace(strings.TrimPrefix(part, "tag:"))
			if tagKey != "" {
				return tagKey
			}
		}
	}
	return ""
}

// GroupByFields returns every group_by field the request names, from both
// the bracket form (group_by[cluster]=true) and the flat comma-separated
// form (?group_by=cluster,project). The forms are unioned and deduplicated.
func GroupByFields(c echo.Context) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		if _, dup := seen[v]; dup {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	for key := range c.QueryParams() {
		if strings.HasPrefix(key, GroupByPrefix) && strings.HasSuffix(key, "]") {
			add(strings.TrimSuffix(strings.TrimPrefix(key, GroupByPrefix), "]"))
		}
	}
	for _, raw := range c.QueryParams()["group_by"] {
		for _, part := range SplitCommaValues([]string{raw}) {
			add(part)
		}
	}
	return out
}

// ValidateGroupBy rejects out-of-vocabulary group_by values (#922, the
// #841 mechanism on the group_by dimension): an unknown field must fail
// with the valid set named, never silently fall through to the ungrouped
// list.
func ValidateGroupBy(c echo.Context, allowed ...string) error {
	fields := GroupByFields(c)
	if len(fields) == 0 {
		return nil
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, a := range allowed {
		allowedSet[a] = struct{}{}
	}
	for _, f := range fields {
		if _, ok := allowedSet[f]; !ok {
			return fmt.Errorf("invalid group_by value: %q (valid: %s)", f, strings.Join(allowed, ", "))
		}
	}
	return nil
}

// GroupByField reports whether group_by[field] was requested (value is ignored).
func GroupByField(c echo.Context, name string) bool {
	bracketKey := GroupByPrefix + name + "]"
	for key := range c.QueryParams() {
		if key == bracketKey {
			return true
		}
	}
	for _, raw := range c.QueryParams()["group_by"] {
		for _, part := range SplitCommaValues([]string{raw}) {
			if strings.TrimSpace(part) == name {
				return true
			}
		}
	}
	return false
}

// GroupByIdleState reports whether group_by[idle_state] was requested (value is ignored).
func GroupByIdleState(c echo.Context) bool {
	for key := range c.QueryParams() {
		if key == GroupByPrefix+"idle_state]" {
			return true
		}
	}
	for _, raw := range c.QueryParams()["group_by"] {
		for _, part := range SplitCommaValues([]string{raw}) {
			if strings.TrimSpace(part) == "idle_state" {
				return true
			}
		}
	}
	return false
}

// ParseOrderBy resolves ordering from Koku order_by[field]=asc|desc or legacy order_by/order_how.
// cpu_variation and memory_variation aliases expand using filter[term] and filter[engine]
// (defaults: short_term + cost).
func ParseOrderBy(c echo.Context, allowedFields map[string]string, defaultField, defaultDirection string) (dbColumn, direction string, err error) {
	apiField, direction, err := ParseOrderByAPIKey(c, allowedFields, defaultField, defaultDirection)
	if err != nil {
		return "", "", err
	}
	if apiField == "" {
		return "", defaultDirection, nil
	}
	if resolved, ok := ResolveVariationOrderByKey(c, apiField); ok {
		apiField = resolved
	}
	dbCol, ok := allowedFields[apiField]
	if !ok {
		return "", "", fmt.Errorf("invalid order_by value: %s", apiField)
	}
	return dbCol, direction, nil
}

// ParseOrderByAPIKey is like ParseOrderBy but returns the API field name (not DB column).
func ParseOrderByAPIKey(c echo.Context, allowedFields map[string]string, defaultField, defaultDirection string) (apiField, direction string, err error) {
	if field, dir, bracketErr := bracketOrderByAPIKey(c, allowedFields); bracketErr != nil {
		return "", "", bracketErr
	} else if field != "" {
		if resolved, aliasOK := ResolveVariationOrderByKey(c, field); aliasOK {
			field = resolved
		}
		return field, dir, nil
	}

	if field, dir, ok, flatErr := flatOrderByAPIKey(c, allowedFields); flatErr != nil {
		return "", "", flatErr
	} else if ok {
		if resolved, aliasOK := ResolveVariationOrderByKey(c, field); aliasOK {
			field = resolved
		}
		return field, dir, nil
	}

	if defaultField == "" {
		return defaultField, defaultDirection, nil
	}
	if _, ok := allowedFields[defaultField]; !ok {
		return "", "", fmt.Errorf("invalid default order_by: %s", defaultField)
	}
	return defaultField, defaultDirection, nil
}

func flatOrderByAPIKey(c echo.Context, allowedFields map[string]string) (apiField, direction string, ok bool, err error) {
	field := strings.TrimSpace(c.QueryParam("order_by"))
	if field == "" {
		return "", "", false, nil
	}
	if !isAllowedOrderByAPIField(field, allowedFields) {
		return "", "", false, fmt.Errorf("invalid order_by value: %s", field)
	}
	dir := strings.ToLower(strings.TrimSpace(c.QueryParam("order_how")))
	if dir == "" {
		dir = "desc"
	}
	switch dir {
	case "asc", "desc":
	default:
		return "", "", false, fmt.Errorf("invalid order direction for %s: %s", field, dir)
	}
	return field, dir, true, nil
}

// NormalizeRecommendationTermFilter maps filter[term] API values to DB term names
// (short, medium, long). Canonical API values are short_term, medium_term, long_term;
// legacy short, medium, long are also accepted for backward compatibility.
func NormalizeRecommendationTermFilter(raw string) (dbTerm string, err error) {
	original := strings.TrimSpace(raw)
	normalized := strings.ToLower(original)
	if normalized == "" {
		return "", nil
	}
	normalized = strings.TrimSuffix(normalized, "_term")
	switch normalized {
	case "short", "medium", "long":
		return normalized, nil
	default:
		return "", fmt.Errorf("invalid filter[term] value: %q (valid: short_term, medium_term, long_term)", original)
	}
}

// TermFilterValues returns the selecting filter[term] values — flat, bracket
// and exact forms — trimmed and de-duplicated by IncludeValues/ExactValues.
// It does not validate; use NormalizeTermFilterValues at a request boundary.
//
// Exclude values are deliberately absent: an excluded term must never become
// a positive selection (#997). Use TermExcludeFilterValues for the
// subtractive family.
func TermFilterValues(c echo.Context) []string {
	return append(IncludeValues(c, "term"), ExactValues(c, "term")...)
}

// TermExcludeFilterValues returns the subtractive exclude[term] values.
func TermExcludeFilterValues(c echo.Context) []string { return ExcludeValues(c, "term") }

// IncludeTermFilterValues returns the include-form filter[term] values only
// (flat and bracket, no exact/exclude). Projection and ordering read this
// shape: an excluded term must never become a positive selection.
func IncludeTermFilterValues(c echo.Context) []string { return IncludeValues(c, "term") }

// NormalizeTermFilters validates every filter[term] family and returns the
// distinct DB spellings (short, medium, long) of the selecting family
// (include + exact) and the subtracting family (exclude), each in request
// order. Empty results mean that family was not supplied.
//
// Callers bind the two families separately — `term IN ?` and `term NOT IN ?`.
// Returning them together is deliberate: merging them is the #997 defect, and
// a caller that needs one family cannot get the other by accident.
func NormalizeTermFilters(c echo.Context) (selecting, excluded []string, err error) {
	selecting, err = NormalizeTermFilterValuesFrom(TermFilterValues(c))
	if err != nil {
		return nil, nil, err
	}
	excluded, err = NormalizeTermFilterValuesFrom(TermExcludeFilterValues(c))
	if err != nil {
		return nil, nil, err
	}
	return selecting, excluded, nil
}

// NormalizeTermFilterValues validates every filter[term] value on the request
// (including exclude, so an unknown value is still a 400) and returns the
// distinct DB spellings of the *selecting* family in request order. An empty
// result means no term filter selects a term.
//
// Every surface that accepts filter[term] must call this (or
// NormalizeRecommendationTermFilter for its single-value form): an unknown
// term must be a 400 with the shared message, not a silent empty list (#959).
func NormalizeTermFilterValues(c echo.Context) ([]string, error) {
	selecting, _, err := NormalizeTermFilters(c)
	return selecting, err
}

// NormalizeTermFilterValuesFrom validates and normalises an explicit list of
// raw term values. Surfaces that read only the include form (flat + bracket)
// pass IncludeValues; the shared validator covers include, exact and exclude.
func NormalizeTermFilterValuesFrom(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, value := range raw {
		dbTerm, err := NormalizeRecommendationTermFilter(value)
		if err != nil {
			return nil, err
		}
		if dbTerm == "" {
			continue
		}
		if _, ok := seen[dbTerm]; ok {
			continue
		}
		seen[dbTerm] = struct{}{}
		out = append(out, dbTerm)
	}
	return out, nil
}

// TermStorageName maps a normalised term to the spelling the plugin's term
// column stores. The per-plugin name is the published contract (the settings
// API and IQE pin container-family terms as short|medium|long and VM terms as
// short_term|medium_term|long_term), so filters accept both spellings
// everywhere and only the bind point translates (#959).
func TermStorageName(plugin, dbTerm string) string {
	if dbTerm == "" {
		return ""
	}
	if plugin == "vm" {
		return dbTerm + "_term"
	}
	return dbTerm
}

// RecommendationCategories is the served classification vocabulary for
// filter[category]: zombie and idle are activity states; undersized, oversized
// and optimized are the sizing classes (librobne/types/category.go).
var RecommendationCategories = []string{"zombie", "idle", "undersized", "oversized", "optimized"}

// RecommendationCategoryFilter validates filter[category] values and returns
// the deduplicated list. Invalid values are an error — the #841 mechanism on
// the category dimension: reject, never silently drop to the unfiltered set.
func RecommendationCategoryFilter(c echo.Context) ([]string, error) {
	vals := IncludeValues(c, "category")
	if len(vals) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(vals))
	var cats []string
	for _, cv := range vals {
		valid := false
		for _, allowed := range RecommendationCategories {
			if cv == allowed {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("invalid filter[category] value: %q (valid: %s)",
				cv, strings.Join(RecommendationCategories, ", "))
		}
		if _, dup := seen[cv]; dup {
			continue
		}
		seen[cv] = struct{}{}
		cats = append(cats, cv)
	}
	return cats, nil
}

// ClassificationFilterValues collects filter[classification] values (bracket
// and flat comma-separated forms) and validates them against the entity's
// recommendation-type vocabulary — the storage tabs' UI-facing filter
// (#915 Wave B): invalid values are rejected with the valid set named, never
// silently dropped to the unfiltered list.
func ClassificationFilterValues(c echo.Context, valid []string) ([]string, error) {
	raw := IncludeValues(c, "classification")
	if len(raw) == 0 {
		return nil, nil
	}
	validSet := make(map[string]struct{}, len(valid))
	for _, v := range valid {
		validSet[v] = struct{}{}
	}
	seen := make(map[string]struct{}, len(raw))
	var out []string
	for _, rv := range raw {
		for _, part := range SplitCommaValues([]string{rv}) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if _, ok := validSet[part]; !ok {
				return nil, fmt.Errorf("invalid filter[classification] value: %q (valid: %s)",
					part, strings.Join(valid, ", "))
			}
			if _, dup := seen[part]; dup {
				continue
			}
			seen[part] = struct{}{}
			out = append(out, part)
		}
	}
	return out, nil
}

func bracketOrderByAPIKey(c echo.Context, allowedFields map[string]string) (apiField, direction string, err error) {
	for key, values := range c.QueryParams() {
		if !strings.HasPrefix(key, OrderByPrefix) || !strings.HasSuffix(key, "]") {
			continue
		}
		field := strings.TrimSpace(key[len(OrderByPrefix) : len(key)-1])
		if field == "" {
			return "", "", fmt.Errorf("invalid order_by bracket key: %q", key)
		}
		if !isAllowedOrderByAPIField(field, allowedFields) {
			return "", "", fmt.Errorf("invalid order_by value: %s", field)
		}
		dir := "desc"
		if len(values) > 0 {
			d := strings.ToLower(strings.TrimSpace(values[0]))
			switch d {
			case "asc", "desc":
				dir = d
			case "":
			default:
				return "", "", fmt.Errorf("invalid order direction for %s: %s", field, values[0])
			}
		}
		return field, dir, nil
	}
	return "", "", nil
}
