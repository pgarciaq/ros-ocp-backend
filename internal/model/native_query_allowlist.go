package model

import "strings"

// ADR-0169: compile-time allowlist for ApplyQueryParams SQL fragment keys.
// Keys produced by MapNativeQueryParameters (handlers.go) for recommendation_sets / rs alias queries,
// plus quality (q.*) and history (h.*) date-range and filter keys that also pass through ApplyQueryParams.
var nativeRecFixedQueryKeys = map[string]struct{}{
	"rs.updated_at >= ?":         {},
	"rs.updated_at < ?":          {},
	"rs.stale = ?":               {},
	"rs.has_gpu = ?":             {},
	"rs.gpu_classification IN ?": {},
	"rs.idle_state IN ?":         {},
	"rs.gpu_idle_state IN ?":     {},
	"rs.engine IN ?":             {},
	"rs.term IN ?":               {},
	"rs.term NOT IN ?":           {},
	"rs.category IN ?":           {},

	// recommendation_quality / recommendation_history cluster filter emits the
	// c.* atoms in nativeRecFilterAtoms (c.cluster_uuid = ? /
	// c.cluster_alias ILIKE ? ESCAPE '\' and their OR composites) via
	// applyNativeClusterFilter (#968). The former exact `c.cluster_alias IN ?`
	// key is gone: it made a UUID — and any alias substring — match nothing.
	// Exact is now LOWER(c.cluster_alias) = LOWER(?) (#970): the whole alias,
	// case-insensitively, one rule with exclude.

	// recommendation_quality (handlers_quality.go)
	"q.measured_at >= ?":    {},
	"q.measured_at < ?":     {},
	"q.namespace IN ?":      {},
	"q.workload IN ?":       {},
	"q.container_name IN ?": {},
	"q.engine = ?":          {},

	// recommendation_history (handlers_history.go)
	"h.recorded_at >= ?":       {},
	"h.recorded_at < ?":        {},
	"h.namespace IN ?":         {},
	"h.workload IN ?":          {},
	"h.container_name IN ?":    {},
	"h.term IN ?":              {},
	"h.engine IN ?":            {},
	"h.hosted_cluster_id IN ?": {},
}

// Filter fragments from buildNativeModeClause for native container listings (c.* / rs.* columns).
var nativeRecFilterAtoms = map[string]struct{}{
	"c.cluster_uuid = ?":                    {},
	"c.cluster_uuid != ?":                   {},
	"c.cluster_alias ILIKE ? ESCAPE '\\'":   {},
	"LOWER(c.cluster_alias) = LOWER(?)":     {},
	"LOWER(c.cluster_alias) != LOWER(?)":    {},
	"rs.namespace ILIKE ? ESCAPE '\\'":      {},
	"rs.namespace = ?":                      {},
	"rs.namespace != ?":                     {},
	"rs.workload ILIKE ? ESCAPE '\\'":       {},
	"rs.workload = ?":                       {},
	"rs.workload != ?":                      {},
	"rs.workload_type ILIKE ? ESCAPE '\\'":  {},
	"rs.workload_type = ?":                  {},
	"rs.workload_type != ?":                 {},
	"LOWER(rs.workload_type) = ?":           {},
	"LOWER(rs.workload_type) != ?":          {},
	"rs.container_name ILIKE ? ESCAPE '\\'": {},
	"rs.container_name = ?":                 {},
	"rs.container_name != ?":                {},
}

// GPU model filters apply only on recommendation_sets (rs) queries, not org_container_keys counts.
var nativeRecDetailOnlyFilterAtoms = map[string]struct{}{
	"rs.gpu_model_name ILIKE ? ESCAPE '\\'": {},
}

// Keys from MapNativeNamespaceQueryParameters for namespace_recommendation_sets (ns alias).
var nativeNSFixedQueryKeys = map[string]struct{}{
	"ns.monitoring_end_time >= ?": {},
	"ns.monitoring_end_time < ?":  {},
	"ns.stale = ?":                {},
	"ns.engine IN ?":              {},
	"ns.term IN ?":                {},
	"ns.term NOT IN ?":            {},
	"ns.idle_state IN ?":          {},
	"ns.category IN ?":            {},
}

var nativeNSFilterAtoms = map[string]struct{}{
	"c.cluster_uuid = ?":                    {},
	"c.cluster_uuid != ?":                   {},
	"c.cluster_alias ILIKE ? ESCAPE '\\'":   {},
	"LOWER(c.cluster_alias) = LOWER(?)":     {},
	"LOWER(c.cluster_alias) != LOWER(?)":    {},
	"ns.namespace_name ILIKE ? ESCAPE '\\'": {},
	"ns.namespace_name = ?":                 {},
	"ns.namespace_name != ?":                {},
}

func splitAtTopLevelSep(s, sep string) []string {
	if s == "" {
		return nil
	}
	depth := 0
	start := 0
	var parts []string
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
		if depth == 0 && i+len(sep) <= len(s) && s[i:i+len(sep)] == sep {
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + len(sep)
			i += len(sep) - 1
		}
	}
	parts = append(parts, strings.TrimSpace(s[start:]))
	return parts
}

func isCompositeOfAtoms(key string, atoms map[string]struct{}, seps []string) bool {
	k := strings.TrimSpace(key)
	if k == "" {
		return false
	}
	for len(k) >= 2 && k[0] == '(' && k[len(k)-1] == ')' {
		k = strings.TrimSpace(k[1 : len(k)-1])
	}
	for _, sep := range seps {
		chunks := splitAtTopLevelSep(k, sep)
		if len(chunks) > 1 {
			for _, c := range chunks {
				if !isCompositeOfAtoms(c, atoms, seps) {
					return false
				}
			}
			return true
		}
	}
	_, ok := atoms[k]
	return ok
}

func isAllowedNativeRecommendationQueryKey(key string) bool {
	if _, ok := nativeRecFixedQueryKeys[key]; ok {
		return true
	}
	if isCompositeOfAtoms(key, nativeRecDetailOnlyFilterAtoms, []string{" OR ", " AND "}) {
		return true
	}
	return isCompositeOfAtoms(key, nativeRecFilterAtoms, []string{" OR ", " AND "})
}

func isAllowedNativeNamespaceQueryKey(key string) bool {
	if _, ok := nativeNSFixedQueryKeys[key]; ok {
		return true
	}
	return isCompositeOfAtoms(key, nativeNSFilterAtoms, []string{" OR ", " AND "})
}

// bindQueryParamValues distributes a query parameter's values across its
// SQL placeholders the way GORM expects (#841, inherited from #842's
// review): a key containing `IN ?` takes the slice as ONE argument
// (GORM expands it into the IN list); a key with MULTIPLE positional
// placeholders takes the flat slice distributed positionally (each `?`
// gets one value — the shape handlers produce for OR-composites like
// gpu_model_name); a single-placeholder scalar key takes the value
// directly. The previous uniform Where(key, values) bound multi-
// placeholder keys' flat slices as a single record argument
// (like_escape(record) errors).
func bindQueryParamValues(key string, values interface{}) []interface{} {
	if values == nil {
		return nil
	}

	// IN ? keys: the slice is the IN list — one argument.
	if strings.Contains(key, "IN ?") {
		return []interface{}{values}
	}
	// Positional keys: count top-level placeholders and distribute.
	placeholders := strings.Count(key, "?")
	if placeholders <= 1 {
		return []interface{}{values}
	}
	switch v := values.(type) {
	case []string:
		if len(v) == placeholders {
			args := make([]interface{}, placeholders)
			for i, s := range v {
				args[i] = s
			}
			return args
		}
		// Length mismatch: fall through to the single-arg binding and
		// let the database report it — never silently redistribute.
	}
	return []interface{}{values}
}
