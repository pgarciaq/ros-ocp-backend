package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// clusterFilterScope is a client cluster filter resolved to cluster UUIDs
// (#970).
//
// The ORM path (applyNativeClusterFilter, utils.go:750) has the three-mode
// contract: filter[cluster] unions every match, filter[exact:cluster] binds the
// alias literally, exclude[cluster] subtracts, and repeated values are OR'd.
// The list and aggregate readers could not reuse that mapper — they run
// hand-written SQL or hand an engine a set of UUIDs — so they read only one
// plain value: exclude/exact answered 200 with the unfiltered page, and repeats
// kept the first. This type is the same resolution in a form those readers can
// apply, so the contract stops depending on which query mechanism a surface
// happens to use.
type clusterFilterScope struct {
	// Include is the union of filter[cluster] (and its flat aliases) and
	// filter[exact:cluster], resolved to org-scoped cluster UUIDs, sorted and
	// deduplicated.
	Include []string
	// IncludeGiven reports whether the request carried either family at all.
	// It is deliberately distinct from len(Include) == 0, which means the
	// filter matched no readable cluster and the caller must render its empty
	// outcome rather than the unfiltered page.
	IncludeGiven bool
	// Exclude is exclude[cluster], resolved the same way.
	Exclude []string
	// ExcludeGiven reports whether exclude[cluster] was present. An exclude
	// that matches no cluster subtracts nothing — that is the expected
	// outcome, not an empty page.
	ExcludeGiven bool

	// signature is a cache key fragment built from the raw values (sorted, so
	// parameter order does not split entries). Entries are keyed per spelling,
	// not per resolved set: two spellings for the same clusters can carry
	// different currency labels, so sharing would risk serving one request's
	// currency under the other's. Two different filters never share.
	signature string
	// label is the value handed to the display-currency resolver: the first
	// plain filter[cluster] value, else the first exact one. An exclude-only
	// request spans clusters and keeps the org default.
	label string
}

// Signature returns the cache key fragment; "" when nothing was filtered.
func (s clusterFilterScope) Signature() string { return s.signature }

// Label returns the value for resolveDisplayCurrency ("" => org default).
func (s clusterFilterScope) Label() string { return s.label }

// Active reports whether the request carried any cluster filter mode.
func (s clusterFilterScope) Active() bool { return s.IncludeGiven || s.ExcludeGiven }

// resolveClusterFilterScope reads filter[cluster], filter[exact:cluster] and
// exclude[cluster] and resolves them against the org's clusters. It mirrors
// buildNativeSQLClauseWithFilterType: the per-family count cap and the
// include/exclude collision are the same 400s the container list answers, so
// the two mechanisms cannot drift apart on input validation.
//
// Resolution: a UUID binds itself; filter[cluster] aliases are an org-scoped
// case-insensitive substring (the #947 union); exact and exclude aliases are
// the whole alias, case-insensitively — one rule for both, matching #973's
// exclude behavior (pinned by TestClusterFilterModes_EveryListSurface and
// TestClusterFilterModes_ORMListCaseInsensitive).
//
// A lookup failure is returned, never flattened into "no match" (#953).
func resolveClusterFilterScope(ctx context.Context, pool *pgxpool.Pool, orgID string, c echo.Context) (clusterFilterScope, error) {
	includeVals, err := cleanClusterFilterValues(queryparams.IncludeValues(c, "cluster"))
	if err != nil {
		return clusterFilterScope{}, err
	}
	exactVals, err := cleanClusterFilterValues(queryparams.ExactValues(c, "cluster"))
	if err != nil {
		return clusterFilterScope{}, err
	}
	excludeVals, err := cleanClusterFilterValues(queryparams.ExcludeValues(c, "cluster"))
	if err != nil {
		return clusterFilterScope{}, err
	}

	var scope clusterFilterScope
	if len(includeVals)+len(exactVals)+len(excludeVals) == 0 {
		return scope, nil
	}

	cfg := config.GetConfig()
	for _, family := range [][]string{includeVals, exactVals, excludeVals} {
		if len(family) > cfg.MaxCountPerQueryParam {
			return scope, namespaceAPIErrf(true, "too many cluster parameters, a maximum of %d is allowed", cfg.MaxCountPerQueryParam)
		}
	}
	// The ORM path refuses a value that is both kept and dropped: a 200 with
	// rows minus themselves is indistinguishable from a filter bug.
	for _, ev := range excludeVals {
		if filterValuesCollide("cluster", exactVals, ev) {
			return scope, namespaceAPIErrf(true, "exclude and exact cannot share values for cluster")
		}
		if filterValuesCollide("cluster", includeVals, ev) {
			return scope, namespaceAPIErrf(true, "exclude and include cannot share values for cluster")
		}
	}

	if len(includeVals)+len(exactVals) > 0 {
		scope.IncludeGiven = true
		substr, resolveErr := resolveClusterFilterValues(ctx, pool, orgID, includeVals, false)
		if resolveErr != nil {
			return scope, resolveErr
		}
		literal, resolveErr := resolveClusterFilterValues(ctx, pool, orgID, exactVals, true)
		if resolveErr != nil {
			return scope, resolveErr
		}
		scope.Include = mergeClusterUUIDs(substr, literal)
	}
	if len(excludeVals) > 0 {
		scope.ExcludeGiven = true
		excluded, resolveErr := resolveClusterFilterValues(ctx, pool, orgID, excludeVals, true)
		if resolveErr != nil {
			return scope, resolveErr
		}
		scope.Exclude = excluded
	}

	scope.signature = clusterFilterSignature(includeVals, exactVals, excludeVals)
	if len(includeVals) > 0 {
		scope.label = includeVals[0]
	} else if len(exactVals) > 0 {
		scope.label = exactVals[0]
	}
	return scope, nil
}

// cleanClusterFilterValues trims values, drops empty ones, deduplicates and
// enforces the cluster length cap. The character policy stays where it was: the
// ORM path rejects non-RFC1123 characters, the raw readers never did, and
// tightening that here would turn working requests into 400s beyond this fix.
func cleanClusterFilterValues(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if len(v) > model.ClusterMaxLen {
			return nil, namespaceAPIErrf(true, "cluster exceeds max length %d", model.ClusterMaxLen)
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

// resolveClusterFilterValues resolves client values to org-scoped cluster
// UUIDs. literal selects whole-alias, case-insensitive equality (exact and
// exclude, matching #973); otherwise the include contract applies — UUID binds
// itself, any other value is a case-insensitive alias substring whose matches
// are all returned (#947).
func resolveClusterFilterValues(ctx context.Context, pool *pgxpool.Pool, orgID string, values []string, literal bool) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(values))
	aliases := make([]string, 0, len(values))
	for _, v := range values {
		if canon, ok := canonicalClusterUUID(v); ok {
			out = append(out, canon)
			continue
		}
		if literal {
			aliases = append(aliases, strings.ToLower(v))
			continue
		}
		ids, err := resolveClusterFilterUUIDs(ctx, pool, orgID, v)
		if err != nil {
			return nil, err
		}
		out = append(out, ids...)
	}
	if len(aliases) > 0 {
		rows, err := pool.Query(ctx, `
			SELECT cluster_uuid::text FROM clusters
			WHERE org_id = $1 AND LOWER(cluster_alias) = ANY($2)`, orgID, aliases)
		if err != nil {
			return nil, fmt.Errorf("resolve cluster filter aliases %v: %w", aliases, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, fmt.Errorf("scan cluster uuid for aliases %v: %w", aliases, err)
			}
			out = append(out, id)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("iterate cluster matches for aliases %v: %w", aliases, err)
		}
	}
	return mergeClusterUUIDs(out), nil
}

// mergeClusterUUIDs unions the sets, deduplicated and sorted for a stable order
// (cache keys and cursor values must not depend on map iteration).
func mergeClusterUUIDs(sets ...[]string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, set := range sets {
		for _, id := range set {
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func clusterFilterSignature(include, exact, exclude []string) string {
	var b strings.Builder
	write := func(tag string, vals []string) {
		if len(vals) == 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('|')
		}
		sorted := append([]string(nil), vals...)
		sort.Strings(sorted)
		b.WriteString(tag)
		b.WriteByte('=')
		b.WriteString(strings.Join(sorted, ","))
	}
	write("include", include)
	write("exact", exact)
	write("exclude", exclude)
	return b.String()
}

// applyClusterFilterScope narrows an RBAC-resolved cluster set: intersect the
// include set when one was given (an empty include set means the filter matched
// nothing, so the result is empty), then subtract the excluded clusters. RBAC
// composition is unchanged — the scope can only narrow the grant.
func applyClusterFilterScope(allowed []string, scope clusterFilterScope) []string {
	if !scope.Active() {
		return allowed
	}
	out := allowed
	if scope.IncludeGiven {
		out = intersectClusterUUIDs(out, scope.Include)
	}
	if scope.ExcludeGiven && len(scope.Exclude) > 0 {
		excluded := make(map[string]struct{}, len(scope.Exclude))
		for _, id := range scope.Exclude {
			excluded[id] = struct{}{}
		}
		kept := make([]string, 0, len(out))
		for _, id := range out {
			if _, drop := excluded[id]; !drop {
				kept = append(kept, id)
			}
		}
		out = kept
	}
	return out
}

// clusterFilterScopeSQL appends the equivalent predicate for the readers that
// run hand-written SQL. column is the uuid column the reader scopes on
// (cluster_uuid, nr.cluster_uuid); the resolved UUIDs bind as a uuid[] so the
// comparison stays index-friendly (a ::text cast would defeat the index).
//
// An include that matched no cluster renders as AND FALSE — the empty page the
// contract asks for — while an exclude that matched nothing adds no clause.
func clusterFilterScopeSQL(scope clusterFilterScope, column string, argIdx int) (sql string, args []any, nextIdx int) {
	nextIdx = argIdx
	if !scope.Active() {
		return "", nil, nextIdx
	}
	if scope.IncludeGiven {
		if len(scope.Include) == 0 {
			sql += " AND FALSE"
		} else {
			sql += " AND " + column + " = ANY($" + strconv.Itoa(nextIdx) + "::uuid[])"
			args = append(args, scope.Include)
			nextIdx++
		}
	}
	if scope.ExcludeGiven && len(scope.Exclude) > 0 {
		sql += " AND NOT (" + column + " = ANY($" + strconv.Itoa(nextIdx) + "::uuid[]))"
		args = append(args, scope.Exclude)
		nextIdx++
	}
	return sql, args, nextIdx
}

// respondClusterFilterScopeError renders a scope-resolution failure. A client
// value error (too many values, a collision, an over-long value) is the 400
// naming it; a lookup failure is a 503 — never an empty page, which would be
// indistinguishable from a filter that legitimately matched nothing (#953).
func respondClusterFilterScopeError(c echo.Context, err error, serverMsg string) error {
	var pe *ParamError
	if errors.As(err, &pe) && pe.UserErr {
		return c.JSON(http.StatusBadRequest, echo.Map{"status": "error", "message": err.Error()})
	}
	log.Errorf("%s: %v", serverMsg, err)
	return c.JSON(http.StatusServiceUnavailable, echo.Map{"status": "error", "message": serverMsg})
}
