package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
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

	// signature is a cache key fragment: a digest of the three raw value sets
	// (sorted, so parameter order does not split entries). Entries are keyed per
	// spelling, not per resolved set: two spellings for the same clusters can
	// carry different currency labels, so sharing would risk serving one
	// request's currency under the other's. Distinct filters never share a
	// signature (#984).
	//
	// It is over the value *set*, while label below is order-sensitive, so the
	// two must not be paired: a cache keyed by signature must derive anything
	// order-dependent from the resolved set, as the fleet heatmap does via
	// resolveFleetCurrency. Label stays request-ordered on purpose — changing
	// which value wins changes the displayed currency on the six uncached
	// surfaces that read it, which is a behaviour change of its own.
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
	includeVals, exactVals, excludeVals, err := clusterFilterFamilies(c)
	if err != nil {
		return clusterFilterScope{}, err
	}
	return resolveClusterFilterScopeValues(ctx, pool, orgID, includeVals, exactVals, excludeVals)
}

// clusterFilterFamilies reads and cleans the three client cluster filter
// families for a request. Reading them in one place is what keeps the list
// readers, the aggregate readers and the single-object readers on the same
// input validation.
func clusterFilterFamilies(c echo.Context) (includeVals, exactVals, excludeVals []string, err error) {
	includeVals, err = cleanClusterFilterValues(queryparams.IncludeValues(c, "cluster"))
	if err != nil {
		return nil, nil, nil, err
	}
	exactVals, err = cleanClusterFilterValues(queryparams.ExactValues(c, "cluster"))
	if err != nil {
		return nil, nil, nil, err
	}
	excludeVals, err = cleanClusterFilterValues(queryparams.ExcludeValues(c, "cluster"))
	if err != nil {
		return nil, nil, nil, err
	}
	return includeVals, exactVals, excludeVals, nil
}

// resolveClusterFilterScopeValues is the resolution half, taking already-cleaned
// values: the list readers pass the three families, the single-object readers
// (#977) pass the request's cluster identity merged into the include family.
func resolveClusterFilterScopeValues(ctx context.Context, pool *pgxpool.Pool, orgID string, includeVals, exactVals, excludeVals []string) (clusterFilterScope, error) {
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

// clusterFilterSignature builds the cache key fragment for a client cluster
// filter, or "" when nothing was filtered.
//
// The three families are hashed rather than concatenated (#984): a delimiter
// join cannot separate its own delimiters from characters inside a value, so
// filter[cluster]=a&exclude[cluster]=b and filter[cluster]=a|exclude=b produced
// one key, and the second request could be served the first's cached payload.
// Encoding the families as a struct and hashing it removes that ambiguity
// without adding a character policy on cluster values — cleanClusterFilterValues
// deliberately keeps its permissive policy, because the ORM path owns the
// RFC1123 rule and tightening it here would 400 requests that work today.
//
// Values are sorted so parameter order does not split entries: the key is over
// the value *set*, not the request order. That is why a cache must not pair
// this signature with Label(), which is order-sensitive (see the field comment).
//
// The full digest is used, not a truncated prefix like fleetsummary.CacheKey's
// sum[:8]: there is no key-length pressure here (entries are in-process, 253
// bytes at most per value), and injectivity over (include, exact, exclude) is
// the property this function is supposed to have — a 64-bit prefix would trade
// it for a birthday bound nothing asked for.
func clusterFilterSignature(include, exact, exclude []string) string {
	if len(include)+len(exact)+len(exclude) == 0 {
		return ""
	}
	families := struct {
		Include []string `json:"include,omitempty"`
		Exact   []string `json:"exact,omitempty"`
		Exclude []string `json:"exclude,omitempty"`
	}{
		Include: sortedClone(include),
		Exact:   sortedClone(exact),
		Exclude: sortedClone(exclude),
	}
	b, _ := json.Marshal(families) // cannot fail for a struct of []string; same handling as fleetsummary.CacheKey
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sortedClone returns a sorted copy, leaving the caller's slice untouched.
func sortedClone(vals []string) []string {
	if len(vals) == 0 {
		return nil
	}
	out := append([]string(nil), vals...)
	sort.Strings(out)
	return out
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

// detailClusterScope is the effective cluster set of a request that names ONE
// object (#977).
//
// The ten single-object and per-cluster-history routes read a single cluster
// spelling and ignored the other two modes, so filter[exact:cluster] and
// exclude[cluster] answered 200 with the unfiltered object — the query gate
// accepts both keys, which made the silence worse than a rejection.
type detailClusterScope struct {
	// Clusters is the effective set: the identity, filter[cluster] and
	// filter[exact:cluster] resolved and narrowed by the caller's grant, minus
	// exclude[cluster]. Empty means the request named nothing readable; the
	// caller renders its own empty outcome.
	Clusters []string
	// Label is the value the display-currency resolver takes: the first plain
	// include, else the first exact value, else the identity — the same rule
	// the list readers use (clusterFilterScope.label).
	Label string
	// Active reports whether the request named a cluster at all. False means
	// "no cluster filter", which is NOT the same as an empty Clusters.
	Active bool
}

// clusterIdentityValue returns the first cluster spelling the request used, in
// the order the routes document: cluster_uuid, cluster, filter[cluster_uuid],
// filter[cluster]. Routes call it for their required-parameter check, and the
// detail resolver takes it as an include — so `cluster_uuid` and
// filter[cluster] naming two different clusters is an ambiguous request, not a
// silent preference for one of them.
func clusterIdentityValue(c echo.Context) string {
	for _, name := range []string{"cluster_uuid", "cluster"} {
		if v := strings.TrimSpace(c.QueryParam(name)); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(queryparams.FirstFilter(c, "cluster_uuid")); v != "" {
		return v
	}
	return strings.TrimSpace(queryparams.FirstFilter(c, "cluster"))
}

// clusterNamed reports whether the request named a cluster to read through its
// identity spelling, filter[cluster] or filter[exact:cluster]. The routes that
// require a cluster use this for their 400, so a request that names it with
// filter[exact:cluster] is not told the parameter is missing — exact is an
// include, not a second-class spelling (#977).
//
// exclude[cluster] alone names nothing to read, so it does not satisfy the
// requirement: "every cluster except X" does not identify the object.
func clusterNamed(c echo.Context, identity string) bool {
	if identity != "" {
		return true
	}
	includeVals, exactVals, _, err := clusterFilterFamilies(c)
	if err != nil {
		// A malformed family is the resolver's 400 to report, not "missing".
		return true
	}
	return len(includeVals)+len(exactVals) > 0
}

// resolveDetailClusterScope resolves a single-object request's cluster identity
// together with the three filter modes into the set of clusters it may read.
//
// allowed/unrestricted carry the caller's grant: an unrestricted caller needs
// no cluster-list lookup, so a UUID for a cluster whose `clusters` row is not
// registered still binds.
//
// The identity is an include for the collision rule (#977 D3): naming a cluster
// and excluding it is the kept-and-dropped bug class, not an empty object. An
// exclude set that merely OVERLAPS the identity is subtraction, so it empties
// the scope and the caller renders its empty outcome.
func resolveDetailClusterScope(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	allowed []string,
	unrestricted bool,
	identity []string,
	c echo.Context,
) (detailClusterScope, error) {
	includeVals, exactVals, excludeVals, err := clusterFilterFamilies(c)
	if err != nil {
		return detailClusterScope{}, err
	}
	identityVals, err := cleanClusterFilterValues(identity)
	if err != nil {
		return detailClusterScope{}, err
	}

	var scope detailClusterScope
	if len(identityVals)+len(includeVals)+len(exactVals)+len(excludeVals) == 0 {
		return scope, nil
	}
	scope.Active = true

	cfg := config.GetConfig()
	for _, family := range [][]string{identityVals, includeVals, exactVals, excludeVals} {
		if len(family) > cfg.MaxCountPerQueryParam {
			return detailClusterScope{}, namespaceAPIErrf(true, "too many cluster parameters, a maximum of %d is allowed", cfg.MaxCountPerQueryParam)
		}
	}
	for _, ev := range excludeVals {
		if filterValuesCollide("cluster", exactVals, ev) {
			return detailClusterScope{}, namespaceAPIErrf(true, "exclude and exact cannot share values for cluster")
		}
		if filterValuesCollide("cluster", includeVals, ev) || filterValuesCollide("cluster", identityVals, ev) {
			return detailClusterScope{}, namespaceAPIErrf(true, "exclude and include cannot share values for cluster")
		}
	}

	fromIdentity, err := resolveClusterFilterValues(ctx, pool, orgID, identityVals, false)
	if err != nil {
		return detailClusterScope{}, err
	}
	fromInclude, err := resolveClusterFilterValues(ctx, pool, orgID, includeVals, false)
	if err != nil {
		return detailClusterScope{}, err
	}
	fromExact, err := resolveClusterFilterValues(ctx, pool, orgID, exactVals, true)
	if err != nil {
		return detailClusterScope{}, err
	}
	effective := mergeClusterUUIDs(fromIdentity, fromInclude, fromExact)
	if !unrestricted {
		// An absent grant is not unrestricted access (#753): intersect with the
		// empty slice and the request reads nothing.
		effective = intersectClusterUUIDs(allowed, effective)
	}

	excluded, err := resolveClusterFilterValues(ctx, pool, orgID, excludeVals, true)
	if err != nil {
		return detailClusterScope{}, err
	}
	scope.Clusters = subtractClusterUUIDs(effective, excluded)
	scope.Label = firstClusterValue(includeVals)
	if scope.Label == "" {
		scope.Label = firstClusterValue(exactVals)
	}
	if scope.Label == "" {
		scope.Label = firstClusterValue(identityVals)
	}
	return scope, nil
}

// detailScopeForRequest is the RBAC-aware entry point: it fetches the org's
// clusters only when the grant actually narrows them, then delegates.
func detailScopeForRequest(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	userPerms map[string][]string,
	c echo.Context,
) (detailClusterScope, error) {
	return detailScopeForIdentity(ctx, pool, orgID, userPerms, clusterIdentityValue(c), c)
}

// detailScopeForIdentity is detailScopeForRequest with an explicit identity,
// for the per-cluster history routes: they also accept the legacy cluster_id
// spelling, which no other route reads.
//
// The question here is "which cluster does this row live on", so the answer is
// the cluster BOUND (Scope.Clusters), not cluster grain: a project-only
// identity holds the unqualified cluster bound and may still resolve its own
// namespace's quota, PVC or VM on any cluster (#998). What it may not do is
// read a row that IS the cluster; those routes deny through clusterGrainDenied
// themselves (the cluster detail, cluster-quota) because grain is per surface,
// not per resolver (#1162).
//
// #1119: a caller with no namespace grant — node-only, settings-only, or an
// explicitly empty project grant — resolves to not-found, since every row this
// resolves is container- or namespace-grain. The empty allowed set still runs
// the full resolution so an invalid filter value keeps its 400 before the
// empty-scope answer, the #977 precedence. Node-grain history surfaces opt out
// through the node-grain variants below.
func detailScopeForIdentity(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	userPerms map[string][]string,
	identity string,
	c echo.Context,
) (detailClusterScope, error) {
	if rbac.ResolveScope(userPerms).Namespaces.Mode == rbac.ModeNone {
		return resolveDetailClusterScope(ctx, pool, orgID, []string{}, false, []string{identity}, c)
	}
	return detailScopeForNodeGrainIdentity(ctx, pool, orgID, userPerms, identity, c)
}

// detailScopeForNodeGrainRequest is detailScopeForRequest for the node-grain
// surfaces (a per-node series): a node-only grant keeps reading them (#1020).
func detailScopeForNodeGrainRequest(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	userPerms map[string][]string,
	c echo.Context,
) (detailClusterScope, error) {
	return detailScopeForNodeGrainIdentity(ctx, pool, orgID, userPerms, clusterIdentityValue(c), c)
}

// detailScopeForNodeGrainIdentity is the unconditional resolution shared by the
// node-grain detail/history routes.
func detailScopeForNodeGrainIdentity(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	userPerms map[string][]string,
	identity string,
	c echo.Context,
) (detailClusterScope, error) {
	unrestricted := !rbac.ResolveScope(userPerms).Clusters.Narrowed()
	var allowed []string
	if !unrestricted {
		all, err := getClustersForOrg(ctx, orgID)
		if err != nil {
			return detailClusterScope{}, err
		}
		allowed = filterClustersByRBAC(all, userPerms)
	}
	return resolveDetailClusterScope(ctx, pool, orgID, allowed, unrestricted, []string{identity}, c)
}

func firstClusterValue(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// subtractClusterUUIDs returns set minus drop, preserving set's order.
func subtractClusterUUIDs(set, drop []string) []string {
	if len(drop) == 0 {
		return set
	}
	dropped := make(map[string]struct{}, len(drop))
	for _, id := range drop {
		dropped[id] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for _, id := range set {
		if _, gone := dropped[id]; !gone {
			out = append(out, id)
		}
	}
	return out
}
