package middleware

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// QueryKeyGate rejects query keys the matched route does not read (#961).
//
// Scope is the bracket families that name a field: filter[...], exclude[...],
// order_by[...] and group_by[...]. Bare top-level parameters are left alone on
// purpose — ?_=123 cache busters, flat legacy aliases and parameters this table
// does not model stay silent-ignore, which is the behaviour clients have today.
//
// The gate keys on the registered route pattern (c.Path()), so it costs one map
// lookup and no path parsing. A route with no vocabulary row is let through: the
// table describes what is known, and an unlisted route must keep serving rather
// than reject its traffic. The coverage test (internal/api) is what keeps that
// from becoming a hole.
//
// Tag keys are never rejected (ADR-0227, #807): a disabled tag feature ignores
// tag filters, and an unmatched key is an empty result, not a client error.
//
// Register it after the RBAC middleware so an unauthenticated caller still sees
// 403 rather than being told which keys a route accepts.
func QueryKeyGate() echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			rule, ok := queryvocab.Lookup(c.Request().Method, c.Path())
			if !ok {
				return next(c)
			}
			if unknown := unsupportedQueryKeys(rule, c.QueryParams()); len(unknown) > 0 {
				return c.JSON(http.StatusBadRequest, echo.Map{
					"status":  "error",
					"message": unsupportedKeysMessage(rule, unknown),
				})
			}
			return next(c)
		}
	}
}

// unsupportedQueryKeys returns the request's keys that rule does not accept,
// in the spelling the client sent, sorted for a stable message.
func unsupportedQueryKeys(rule queryvocab.Rule, params map[string][]string) []string {
	var unknown []string
	for key := range params {
		switch {
		case strings.HasPrefix(key, "filter["):
			if !ruleAcceptsFilterKey(rule, bracketField(key, "filter[")) {
				unknown = append(unknown, key)
			}
		case strings.HasPrefix(key, "exclude["):
			if !ruleAcceptsFilterKey(rule, bracketField(key, "exclude[")) {
				unknown = append(unknown, key)
			}
		case strings.HasPrefix(key, "order_by["):
			// The vocabulary says whether the route orders at all; the set of
			// allowed fields is the handler's business (it answers 400 for an
			// unknown field with its own message).
			if !rule.AcceptsParam("order_by") {
				unknown = append(unknown, key)
			}
		case strings.HasPrefix(key, "group_by["):
			if !rule.AcceptsGroupBy(bracketField(key, "group_by[")) {
				unknown = append(unknown, key)
			}
		}
	}
	sort.Strings(unknown)
	return unknown
}

// ruleAcceptsFilterKey resolves one bracket payload (the text between the
// prefix and the closing bracket) through the filter aliases and the tag
// carve-out.
func ruleAcceptsFilterKey(rule queryvocab.Rule, field string) bool {
	if field == "" || strings.Contains(field, "[") {
		return false
	}
	field = strings.TrimPrefix(field, "exact:")
	if field == "tag" || strings.HasPrefix(field, "tag:") {
		return true
	}
	return rule.AcceptsFilter(field)
}

// bracketField extracts the payload of key="prefix<payload>]" and reports the
// payload verbatim when the bracket is not closed, so the caller rejects it.
func bracketField(key, prefix string) string {
	return strings.TrimSuffix(strings.TrimPrefix(key, prefix), "]")
}

// unsupportedKeysMessage names every rejected key and the set the route accepts,
// so a client can correct the request without reading the source (#961).
func unsupportedKeysMessage(rule queryvocab.Rule, unknown []string) string {
	quoted := make([]string, len(unknown))
	for i, key := range unknown {
		quoted[i] = strconv.Quote(key)
	}
	var b strings.Builder
	if len(quoted) == 1 {
		b.WriteString("unsupported query key ")
	} else {
		b.WriteString("unsupported query keys ")
	}
	b.WriteString(strings.Join(quoted, ", "))

	accepted := acceptedQueryKeys(rule)
	if accepted == "" {
		b.WriteString("; this route accepts no filter parameters")
		return b.String()
	}
	b.WriteString("; this route accepts: ")
	b.WriteString(accepted)
	return b.String()
}

// acceptedQueryKeys summarizes rule as the spellings a client may send.
func acceptedQueryKeys(rule queryvocab.Rule) string {
	var parts []string
	for _, name := range rule.Filters {
		parts = append(parts, "filter["+name+"]")
	}
	if rule.Tags {
		parts = append(parts, "filter[tag:<key>]")
	}
	if rule.AcceptsParam("order_by") {
		parts = append(parts, "order_by[<field>]")
	}
	if len(rule.GroupBy) > 0 {
		if len(rule.GroupBy) == 1 && rule.GroupBy[0] == "tag:*" {
			parts = append(parts, "group_by[tag:<key>]")
		} else {
			parts = append(parts, "group_by[<field>]")
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
