// Package tags is the single, dependency-free implementation of ROS tag-filter
// semantics: how a tag filter is spelled, how filters combine, and whether a
// label set matches.
//
// It exists because those rules currently live in two places that cannot see
// each other: the query-parameter parsers in internal/model, and SQL JSONB
// operators (resolved_tags ? key, resolved_tags @> payload). A CLI or an
// operator that wanted tag filtering would otherwise grow a second and third
// reading of the same rules. The production server may keep using SQL — it
// pushes the predicate down — but the shared parity matrix
// (librobne/tags/tagstest) runs both implementations over the same fixtures, so
// a divergence fails a test instead of surfacing as different results.
//
// The package deliberately holds no database, config, Koku or internal/
// imports (ADR-0303); import_guard_test.go enforces that.
package tags

import (
	"fmt"
	"strings"
)

// TagFilter is one tag predicate. Values within a filter are any-of; separate
// filters are ANDed. Exclude flips the predicate: rows carrying one of the
// values are dropped, while rows without the key at all are kept (koku's
// exclude[tag:key] contract). A wildcard value ("*") means key existence in
// the include direction and is a no-op in the exclude direction.
type TagFilter struct {
	Key     string
	Values  []string
	Exclude bool
}

// Wildcard is the tag value meaning "the key is present, whatever its value".
const Wildcard = "*"

// ParseLegacy parses repeated legacy tag= query values of the form key:value
// or key:*. The key is everything before the first colon; the value is
// everything after it, so a value may contain further colons.
func ParseLegacy(raw []string) ([]TagFilter, error) {
	filters := make([]TagFilter, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		idx := strings.Index(item, ":")
		if idx <= 0 {
			return nil, fmt.Errorf("invalid tag filter %q: expected key:value", item)
		}
		key := strings.TrimSpace(item[:idx])
		value := strings.TrimSpace(item[idx+1:])
		if key == "" {
			return nil, fmt.Errorf("invalid tag filter %q: expected key:value", item)
		}
		filters = append(filters, TagFilter{Key: key, Values: []string{value}})
	}
	return Merge(filters), nil
}

// tagFilterKeyForms lists the query-key spellings the API gate accepts (ADR-0227
// keeps the gate lenient about tag keys and their spellings) with the direction
// each carries. `exact:` does not change tag semantics — tag values are matched
// exactly already — so it folds into its base direction; only the `exclude[`
// family turns the predicate subtractive.
var tagFilterKeyForms = []struct {
	prefix  string
	exclude bool
}{
	{"filter[tag:", false},
	{"filter[exact:tag:", false},
	{"exclude[tag:", true},
	{"exclude[exact:tag:", true},
}

// splitQueryKey resolves one query key to its direction and tag key. ok is
// false for keys outside every accepted spelling.
func splitQueryKey(key string) (exclude bool, tagKey string, ok bool) {
	if !strings.HasSuffix(key, "]") {
		return false, "", false
	}
	inner := key[:len(key)-1]
	for _, form := range tagFilterKeyForms {
		if strings.HasPrefix(inner, form.prefix) {
			return form.exclude, strings.TrimSpace(inner[len(form.prefix):]), true
		}
	}
	return false, "", false
}

// ParseQueryParams parses the tag family in every spelling the API gate
// accepts: filter[tag:key]=value1,value2 (include), filter[exact:tag:key]=…
// (same; equality is the tag matcher's only mode), and their exclude[
// counterparts. Values are comma-separated within one parameter; a value that
// itself contains a comma cannot be expressed in this syntax (the legacy
// key:value form carries it through unchanged).
func ParseQueryParams(queryParams map[string][]string) ([]TagFilter, error) {
	filters := make([]TagFilter, 0)
	for key, values := range queryParams {
		exclude, tagKey, ok := splitQueryKey(key)
		if !ok {
			continue
		}
		if tagKey == "" {
			return nil, fmt.Errorf("invalid tag filter key %q", key)
		}
		var tagValues []string
		for _, rawValue := range values {
			for _, part := range strings.Split(rawValue, ",") {
				part = strings.TrimSpace(part)
				if part != "" {
					tagValues = append(tagValues, part)
				}
			}
		}
		if len(tagValues) == 0 {
			return nil, fmt.Errorf("tag filter %q requires at least one value", key)
		}
		filters = append(filters, TagFilter{Key: tagKey, Values: tagValues, Exclude: exclude})
	}
	return Merge(filters), nil
}

// Merge combines filters with the same key and direction by unioning values,
// preserving first-seen order. An exclude never merges into an include: the two
// carry opposite predicates.
func Merge(filters []TagFilter) []TagFilter {
	if len(filters) == 0 {
		return nil
	}
	type mergeKey struct {
		key     string
		exclude bool
	}
	merged := make(map[mergeKey][]string, len(filters))
	order := make([]mergeKey, 0, len(filters))
	for _, filter := range filters {
		if filter.Key == "" || len(filter.Values) == 0 {
			continue
		}
		mk := mergeKey{key: filter.Key, exclude: filter.Exclude}
		if _, ok := merged[mk]; !ok {
			order = append(order, mk)
		}
		merged[mk] = appendUnique(merged[mk], filter.Values...)
	}
	out := make([]TagFilter, 0, len(order))
	for _, mk := range order {
		out = append(out, TagFilter{Key: mk.key, Values: merged[mk], Exclude: mk.exclude})
	}
	return out
}

// SplitDirections separates include from exclude filters. Filters with no key
// or no values are dropped, and a wildcard exclude is dropped too: "exclude
// every row carrying the key" has no defined meaning in koku, which skips it.
func SplitDirections(filters []TagFilter) (include, exclude []TagFilter) {
	for _, f := range filters {
		if f.Key == "" || len(f.Values) == 0 {
			continue
		}
		if !f.Exclude {
			include = append(include, f)
			continue
		}
		if len(f.Values) == 1 && f.Values[0] == Wildcard {
			continue
		}
		exclude = append(exclude, f)
	}
	return include, exclude
}

// Match reports whether a label set satisfies every filter.
//
// Rules, matching the JSONB predicate the server pushes down:
//
//   - Key existence is the key being present with any value, including null or
//     an empty array (jsonb ?).
//   - A value matches when the stored value is that exact string, or an array
//     containing it (the #814 D2 / ADR-0353 both-shapes rule). Comparison is
//     case-sensitive.
//   - Values within one filter are any-of; separate filters are ANDed.
//   - An exclude drops a row that matches its positive predicate; a row without
//     the key (or with null) is kept. A wildcard exclude is a no-op.
//
// labels are decoded JSON values: string, nil, []any, or a non-string scalar.
// Missing labels behave as an empty object.
func Match(labels map[string]any, filters []TagFilter) bool {
	include, exclude := SplitDirections(filters)
	for _, f := range include {
		if !matchesOne(labels, f) {
			return false
		}
	}
	for _, f := range exclude {
		if matchesOne(labels, f) {
			return false
		}
	}
	return true
}

// matchesOne evaluates the positive form of one filter.
func matchesOne(labels map[string]any, f TagFilter) bool {
	raw, ok := labels[f.Key]
	if !ok {
		return false
	}
	if len(f.Values) == 1 && f.Values[0] == Wildcard {
		return true
	}
	for _, want := range f.Values {
		if valueContains(raw, want) {
			return true
		}
	}
	return false
}

// valueContains implements JSONB containment for the two storage shapes: a
// scalar string equal to want, or an array holding want. Non-string scalars and
// null never match a string value, because JSONB @> is type-strict.
func valueContains(raw any, want string) bool {
	switch val := raw.(type) {
	case string:
		return val == want
	case []any:
		for _, item := range val {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	case []string:
		for _, s := range val {
			if s == want {
				return true
			}
		}
	}
	return false
}

func appendUnique(existing []string, values ...string) []string {
	seen := make(map[string]struct{}, len(existing))
	for _, value := range existing {
		seen[value] = struct{}{}
	}
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		existing = append(existing, value)
	}
	return existing
}
