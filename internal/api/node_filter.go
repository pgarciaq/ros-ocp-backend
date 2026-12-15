package api

import (
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
)

// nodeSelection is the resolved node-name filter of a list request.
//
// A node name is an exact, case-sensitive identifier (#958). Every spelling the
// query vocabulary accepts for `node` therefore means the same thing:
//
//	filter[node]=a,b        include a and b
//	filter[node_name]=a     same filter, its documented alias
//	filter[exact:node]=a    the exact spelling of the same selection
//	exclude[node]=c         subtract c
//
// Before #1172 each node surface read queryparams.FirstFilter(c, "node") —
// include, first value only — so the other three spellings passed the query
// gate and then changed nothing: a caller asking to exclude a node received
// every node, including the one it excluded.
type nodeSelection struct {
	Include []string
	Exclude []string
}

// Active reports whether the request named any node at all.
func (s nodeSelection) Active() bool {
	return len(s.Include) > 0 || len(s.Exclude) > 0
}

// resolveNodeSelection reads all three modes over both spellings of the node
// filter. Values are identifiers, so they are trimmed and deduplicated but not
// case-folded; an empty value is not a name and is dropped.
func resolveNodeSelection(c echo.Context) nodeSelection {
	include := mergeNodeNames(
		queryparams.IncludeValues(c, "node"),
		queryparams.ExactValues(c, "node"),
	)
	exclude := mergeNodeNames(queryparams.ExcludeValues(c, "node"))
	return nodeSelection{Include: include, Exclude: exclude}
}

func mergeNodeNames(groups ...[]string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, group := range groups {
		for _, raw := range group {
			name := strings.TrimSpace(raw)
			if name == "" {
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

// nodePredicateSQL writes the node-name predicate for column (a fixed internal
// identifier, never user input): rows whose node is in Include when the set is
// non-empty, and not in Exclude. An empty set contributes no clause.
func nodePredicateSQL(column string, sel nodeSelection, argIdx int) (string, []any, int) {
	var sql string
	var args []any
	if len(sel.Include) > 0 {
		sql += " AND " + column + " = ANY($" + strconv.Itoa(argIdx) + ")"
		args = append(args, sel.Include)
		argIdx++
	}
	if len(sel.Exclude) > 0 {
		sql += " AND " + column + " <> ALL($" + strconv.Itoa(argIdx) + ")"
		args = append(args, sel.Exclude)
		argIdx++
	}
	return sql, args, argIdx
}

// databaseNodeSelection is a single path-identity node (the detail route's
// :node_name) expressed as a selection.
func databaseNodeSelection(name string) nodeSelection {
	if strings.TrimSpace(name) == "" {
		return nodeSelection{}
	}
	return nodeSelection{Include: []string{name}}
}
