package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
)

// Package-level note (#970): the raw-SQL readers' client cluster predicate now
// lives in cluster_filter_scope.go. resolveClusterFilterScope resolves the
// three modes once (filter[cluster] union, filter[exact:cluster],
// exclude[cluster], repeats OR'd) and clusterFilterScopeSQL appends it, so a
// reader must not re-read the raw filter on its own — doing that narrowed the
// resolved set a second time and turned a repeated include back into its first
// value.

// canonicalClusterUUID returns the canonical lowercase dashed form of a UUID
// input and whether it parses as one (#951). Every comparison that compares
// cluster UUIDs as strings must go through it: Postgres compares uuid values
// canonically, Go compares strings byte-wise, so an uppercase or undashed
// input would otherwise match nothing against the lowercase cluster_uuid::text
// the cluster set is built from. The SQL predicate does not need it — it binds
// against a uuid column, which Postgres parses case-insensitively.
func canonicalClusterUUID(value string) (string, bool) {
	u, err := uuid.Parse(value)
	if err != nil {
		return "", false
	}
	return u.String(), true
}

// resolveClusterFilterUUIDs resolves a client cluster filter to EVERY
// org-scoped matching cluster UUID (#947: union semantics for substring
// aliases), canonicalized (#951). A UUID filter returns itself; an empty or
// no-match filter returns nil with a nil error — the #790 contract, where "no
// match" is 200 + empty at the caller.
//
// A lookup FAILURE is returned as an error (#953): both callers scope rows
// with this set, and "I could not look" must never render as "nothing
// matched". resolveClusterFilterUUID, which only labels the display currency,
// deliberately keeps the best-effort contract instead — the two resolvers are
// different contracts, not one contract in two arities.
func resolveClusterFilterUUIDs(ctx context.Context, pool *pgxpool.Pool, orgID, value string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	if canon, ok := canonicalClusterUUID(value); ok {
		return []string{canon}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT cluster_uuid::text FROM clusters
		WHERE org_id = $1 AND cluster_alias ILIKE $2`, orgID, containsPattern(value))
	if err != nil {
		return nil, fmt.Errorf("resolve cluster filter %q: %w", value, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan cluster uuid for filter %q: %w", value, err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate cluster matches for filter %q: %w", value, err)
	}
	return out, nil
}

// intersectClusterUUIDs returns the members of allowed that appear in match,
// preserving allowed's order. An empty match yields an empty result.
func intersectClusterUUIDs(allowed, match []string) []string {
	set := make(map[string]struct{}, len(match))
	for _, m := range match {
		set[m] = struct{}{}
	}
	out := make([]string, 0, len(allowed))
	for _, a := range allowed {
		if _, ok := set[a]; ok {
			out = append(out, a)
		}
	}
	return out
}

// clusterFilterAmbiguousMessage is the shared 400 body for surfaces that can
// render only one cluster — a single-object detail, or a per-cluster series
// whose rows carry no cluster column. On those, an alias resolving to several
// clusters has no truthful answer: picking one merges or hides another
// cluster's data, which is the failure mode the alias contract exists to
// remove. The caller is told the count and the way out.
//
// Union surfaces (lists whose rows carry the cluster, and aggregates) never
// reach this: they return every match.
func clusterFilterAmbiguousMessage(filter string, matches int) string {
	return fmt.Sprintf(
		"filter[cluster] %q resolves to %d clusters; this surface returns one cluster — pass a cluster UUID or a narrower alias",
		filter, matches,
	)
}

// resolveClusterFilterUUID resolves a client cluster filter to the UUID the
// currency layer keys on (#790 review: fetchClusterCurrency receives the
// raw filter value; an alias fails the Koku cluster lookup and silently
// falls back to USD, mislabeling non-USD savings). A UUID filter passes
// through unchanged; an alias resolves to its org-scoped ILIKE match (the
// same semantics as clusterFilterPredicate); no match or an empty filter
// resolves to "" (org-level default — the same behavior as an absent
// filter, since a filter that matches nothing has no rows to price).
//
// This resolver is best-effort on purpose: it only LABELS the display
// currency, so a lookup failure degrades to the org default with a warning
// rather than failing the request. Contrast resolveClusterFilterUUIDs, which
// scopes rows and therefore must report failure (#953).
func resolveClusterFilterUUID(ctx context.Context, pool *pgxpool.Pool, orgID, value string) string {
	if value == "" {
		return ""
	}
	if canon, ok := canonicalClusterUUID(value); ok {
		return canon
	}
	var resolved string
	// A substring alias may match several clusters; the first match's
	// currency is used (single-cluster semantics, matching the UUID form's
	// behavior for one cluster; multi-match filters span clusters whose
	// currencies may differ — org-level default would lose information for
	// the common single-match case). "First" is the lowest canonical cluster
	// UUID, not heap order, so the label is stable across calls and replicas
	// (#954a). Preferring an exact alias over a substring match is a separate
	// question, out of scope here.
	err := pool.QueryRow(ctx, `
		SELECT cluster_uuid::text FROM clusters
		WHERE org_id = $1 AND cluster_alias ILIKE $2
		ORDER BY cluster_uuid
		LIMIT 1`, orgID, containsPattern(value)).Scan(&resolved)
	if err != nil {
		// No match is not a failure — an unknown alias legitimately has no
		// rows to price. Neither is a client that hung up: the query is
		// canceled, the response goes nowhere, and clients disconnect often
		// enough that warning on it would bury the real degradations.
		// Anything else is: it degrades the label to the default, and an
		// unlogged degradation is indistinguishable from "no filter" the next
		// time someone debugs a wrong currency (#953).
		if !errors.Is(err, pgx.ErrNoRows) &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, context.DeadlineExceeded) {
			logging.ForOrgOnly(orgID).Warnf(
				"cluster filter %q did not resolve for the display currency: %v (falling back to the default currency label)",
				value, err)
		}
		return ""
	}
	return resolved
}
