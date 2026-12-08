// Package tagstest provides the parity fixtures for ROS tag-filter semantics.
//
// The same cases run against the Go predicate (librobne/tags.Match) and against
// the server's SQL predicate (internal/model, api source), so the two
// implementations cannot drift without a test failing. Fixtures are plain data
// with no database imports, so the CGO-free library can own them.
package tagstest

import "github.com/redhatinsights/ros-ocp-backend/librobne/tags"

// Case is one (labels, filters, expected match) row. Labels are decode-shaped:
// a string, nil, []any or a non-string scalar, exactly as encoding/json decodes
// a resolved_tags value.
type Case struct {
	Name    string
	Labels  map[string]any
	Filters []tags.TagFilter
	Want    bool
}

// Matrix is the shared parity table. Every rule in the issue's semantics list
// has at least one case, and the names say which rule, so a failure reads as
// the rule that broke rather than as an anonymous mismatch.
func Matrix() []Case {
	scalar := func(v string) tags.TagFilter { return tags.TagFilter{Key: "env", Values: []string{v}} }
	exclude := func(v string) tags.TagFilter {
		return tags.TagFilter{Key: "env", Values: []string{v}, Exclude: true}
	}
	wildcard := tags.TagFilter{Key: "env", Values: []string{tags.Wildcard}}
	excludeWildcard := tags.TagFilter{Key: "env", Values: []string{tags.Wildcard}, Exclude: true}

	return []Case{
		// Key absence and wildcard existence.
		{
			Name:    "absent-key-does-not-match-value",
			Labels:  map[string]any{"team": "platform"},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},
		{
			Name:    "absent-key-does-not-satisfy-wildcard",
			Labels:  map[string]any{"team": "platform"},
			Filters: []tags.TagFilter{wildcard},
			Want:    false,
		},
		{
			Name:    "empty-labels-do-not-satisfy-wildcard",
			Labels:  map[string]any{},
			Filters: []tags.TagFilter{wildcard},
			Want:    false,
		},
		{
			Name:    "nil-labels-do-not-satisfy-wildcard",
			Labels:  nil,
			Filters: []tags.TagFilter{wildcard},
			Want:    false,
		},

		// Null value: present for existence, not for a value match.
		{
			Name:    "null-value-satisfies-wildcard",
			Labels:  map[string]any{"env": nil},
			Filters: []tags.TagFilter{wildcard},
			Want:    true,
		},
		{
			Name:    "null-value-does-not-match-a-value",
			Labels:  map[string]any{"env": nil},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},

		// Scalar string: the pre-#814 storage shape.
		{
			Name:    "scalar-string-matches",
			Labels:  map[string]any{"env": "prod"},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    true,
		},
		{
			Name:    "scalar-string-is-case-sensitive",
			Labels:  map[string]any{"env": "Prod"},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},
		{
			Name:    "empty-string-scalar-matches-empty-value",
			Labels:  map[string]any{"env": ""},
			Filters: []tags.TagFilter{scalar("")},
			Want:    true,
		},

		// Arrays: the post-#814 storage shape.
		{
			Name:    "single-element-array-matches",
			Labels:  map[string]any{"env": []any{"prod"}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    true,
		},
		{
			Name:    "multi-element-array-matches-any-member",
			Labels:  map[string]any{"env": []any{"stage", "prod"}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    true,
		},
		{
			Name:    "multi-element-array-misses-when-member-absent",
			Labels:  map[string]any{"env": []any{"stage", "dev"}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},
		{
			Name:    "empty-array-satisfies-wildcard",
			Labels:  map[string]any{"env": []any{}},
			Filters: []tags.TagFilter{wildcard},
			Want:    true,
		},
		{
			Name:    "empty-array-does-not-match-a-value",
			Labels:  map[string]any{"env": []any{}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},
		{
			Name:    "array-containing-null-and-value-matches-the-value",
			Labels:  map[string]any{"env": []any{nil, "prod"}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    true,
		},
		{
			Name:    "array-null-element-does-not-match-a-value",
			Labels:  map[string]any{"env": []any{nil}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},

		// Non-string scalars are type-strict: 42 is not the string "42".
		{
			Name:    "number-value-satisfies-wildcard",
			Labels:  map[string]any{"env": float64(42)},
			Filters: []tags.TagFilter{wildcard},
			Want:    true,
		},
		{
			Name:    "number-value-does-not-match-its-string-form",
			Labels:  map[string]any{"env": float64(42)},
			Filters: []tags.TagFilter{scalar("42")},
			Want:    false,
		},
		{
			Name:    "bool-value-does-not-match-its-string-form",
			Labels:  map[string]any{"env": true},
			Filters: []tags.TagFilter{scalar("true")},
			Want:    false,
		},
		{
			Name:    "array-number-member-does-not-match-its-string-form",
			Labels:  map[string]any{"env": []any{float64(42)}},
			Filters: []tags.TagFilter{scalar("42")},
			Want:    false,
		},
		{
			Name:    "nested-object-value-does-not-match",
			Labels:  map[string]any{"env": map[string]any{"name": "prod"}},
			Filters: []tags.TagFilter{scalar("prod")},
			Want:    false,
		},

		// Exact, case-sensitive strings, including unicode.
		{
			Name:    "unicode-value-matches-exactly",
			Labels:  map[string]any{"team": "équipe-ñ"},
			Filters: []tags.TagFilter{{Key: "team", Values: []string{"équipe-ñ"}}},
			Want:    true,
		},
		{
			Name:    "unicode-value-is-case-sensitive",
			Labels:  map[string]any{"team": "Équipe"},
			Filters: []tags.TagFilter{{Key: "team", Values: []string{"équipe"}}},
			Want:    false,
		},

		// Keys and values the syntaxes make awkward.
		{
			Name:    "key-containing-colon-matches",
			Labels:  map[string]any{"a:b": "v"},
			Filters: []tags.TagFilter{{Key: "a:b", Values: []string{"v"}}},
			Want:    true,
		},
		{
			Name:    "value-containing-comma-matches-as-one-value",
			Labels:  map[string]any{"env": "prod,staging"},
			Filters: []tags.TagFilter{{Key: "env", Values: []string{"prod,staging"}}},
			Want:    true,
		},
		{
			Name:    "comma-split-values-do-not-match-a-comma-string",
			Labels:  map[string]any{"env": "prod,staging"},
			Filters: []tags.TagFilter{{Key: "env", Values: []string{"prod", "staging"}}},
			Want:    false,
		},

		// Any-of within a filter, AND across filters.
		{
			Name:    "any-of-values-matches-the-second",
			Labels:  map[string]any{"env": "stage"},
			Filters: []tags.TagFilter{{Key: "env", Values: []string{"prod", "stage"}}},
			Want:    true,
		},
		{
			Name:    "and-across-keys-matches-when-both-present",
			Labels:  map[string]any{"env": "prod", "team": "payments"},
			Filters: []tags.TagFilter{scalar("prod"), {Key: "team", Values: []string{"payments"}}},
			Want:    true,
		},
		{
			Name:    "and-across-keys-fails-when-one-absent",
			Labels:  map[string]any{"env": "prod"},
			Filters: []tags.TagFilter{scalar("prod"), {Key: "team", Values: []string{"payments"}}},
			Want:    false,
		},
		{
			Name:    "two-filters-on-one-key-are-anded",
			Labels:  map[string]any{"env": "prod"},
			Filters: []tags.TagFilter{scalar("prod"), scalar("stage")},
			Want:    false,
		},

		// Exclude keeps rows that never carried the key.
		{
			Name:    "exclude-drops-a-matching-value",
			Labels:  map[string]any{"env": "prod"},
			Filters: []tags.TagFilter{exclude("prod")},
			Want:    false,
		},
		{
			Name:    "exclude-keeps-a-different-value",
			Labels:  map[string]any{"env": "stage"},
			Filters: []tags.TagFilter{exclude("prod")},
			Want:    true,
		},
		{
			Name:    "exclude-keeps-a-row-without-the-key",
			Labels:  map[string]any{"team": "platform"},
			Filters: []tags.TagFilter{exclude("prod")},
			Want:    true,
		},
		{
			Name:    "wildcard-exclude-is-a-no-op",
			Labels:  map[string]any{"env": "prod"},
			Filters: []tags.TagFilter{excludeWildcard},
			Want:    true,
		},
		{
			Name:    "include-and-exclude-combine",
			Labels:  map[string]any{"env": "prod", "team": "payments"},
			Filters: []tags.TagFilter{scalar("prod"), {Key: "team", Values: []string{"payments"}, Exclude: true}},
			Want:    false,
		},
	}
}
