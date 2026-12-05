package api

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryvocab"
)

// namespaceListVocabPath is the canonical namespace-list route. The two alias
// spellings (`/recommendations/openshift/namespace` and the legacy
// `/openshift/namespace/recommendations`) publish the same filter vocabulary.
const namespaceListVocabPath = "/api/cost-management/v1/recommendations/openshift/namespaces"

// namespaceLegacyFilters are the namespace-list filters the legacy Kruize mapper
// honours through the same include/exact/exclude readers as the native mapper:
// MapNamespaceQueryParameters (internal/api/utils.go) reads cluster and project
// (and its namespace alias) with applyParamFilter. It has no reader for
// category or idle_state (#1029).
//
// A filter outside the honoured families makes the fallback unsafe: the legacy
// path would answer 200 with rows the request excluded, exactly when the native
// query returned its honest empty answer (#1029).
var namespaceLegacyFilters = map[string]bool{
	"cluster": true,
	"project": true,
}

// namespaceLegacyIncludeOnlyFilters are honoured only in their include spelling.
// The legacy mapper reads these through FirstFilter, which is IncludeValues, so
// exclude[<name>] and filter[exact:<name>] pass the gate and are dropped there.
var namespaceLegacyIncludeOnlyFilters = map[string]bool{
	"stale": true,
}

// namespaceLegacyProjection is the (term, engine) pair the legacy Kruize path
// pins unconditionally: GetNamespaceRecommendationSetList narrows every query to
// term IN ('short','short_term') AND engine = 'cost' (#607/#599). A request for
// that projection is therefore one the fallback honours — and the list UI sends
// term=short_term&engine=cost on every request, so treating term and engine as
// native-only would have retired the #874 fallback in practice (#1029 review).
var namespaceLegacyProjection = map[string]map[string]bool{
	"term":   {"short": true, "short_term": true},
	"engine": {"cost": true},
}

// shouldFallbackToLegacyNamespace is the namespace list's fallback decision. The
// native query is authoritative; the legacy Kruize path exists for orgs whose
// rows only live in the legacy tables (#874), so it may only answer requests it
// can actually honour. A filter-induced zero is not "no data": falling back
// there contradicts the request (#1029).
func shouldFallbackToLegacyNamespace(c echo.Context, nativeCount int, hasTagFilters bool) bool {
	if nativeCount > 0 || hasTagFilters {
		return false
	}
	return namespaceFallbackAllowed(c)
}

// namespaceFallbackAllowed reports whether the legacy path can honour every
// filter the route vocabulary names. The list comes from the vocabulary, so a
// filter added there blocks the fallback until the legacy mapper learns it.
func namespaceFallbackAllowed(c echo.Context) bool {
	rule, ok := queryvocab.Lookup(http.MethodGet, namespaceListVocabPath)
	if !ok {
		// The vocabulary is the contract between the gate and the readers; with
		// no rule there is no way to prove the legacy path honours the request.
		return false
	}
	for _, name := range rule.Filters {
		switch {
		case namespaceLegacyFilters[name]:
			// Honoured in every spelling the gate accepts.
		case namespaceLegacyIncludeOnlyFilters[name]:
			if len(queryparams.ExactValues(c, name)) > 0 || len(queryparams.ExcludeValues(c, name)) > 0 {
				return false
			}
		case namespaceLegacyProjection[name] != nil:
			if !namespaceProjectionHonoured(c, name) {
				return false
			}
		default:
			if filterCarriesValue(c, name) {
				return false
			}
		}
	}
	return true
}

// namespaceProjectionHonoured reports whether every requested value for the
// term/engine filter lies inside the projection the legacy path pins, and that
// the request uses only the include spelling the legacy mapper reads. Exact and
// exclude values are accepted by the gate but dropped by FirstFilter, so they
// must not buy the fallback.
func namespaceProjectionHonoured(c echo.Context, name string) bool {
	if len(queryparams.ExactValues(c, name)) > 0 || len(queryparams.ExcludeValues(c, name)) > 0 {
		return false
	}
	allowed := namespaceLegacyProjection[name]
	for _, v := range queryparams.IncludeValues(c, name) {
		if !allowed[strings.ToLower(strings.TrimSpace(v))] {
			return false
		}
	}
	return true
}

// filterCarriesValue reports whether any accepted spelling of the logical filter
// carries a value: flat, filter[...], exclude[...] or filter[exact:...], over
// every alias. The readers are the source of truth for "the gate accepted it",
// so this stays in step with #1030's symmetric alias handling.
func filterCarriesValue(c echo.Context, name string) bool {
	return len(queryparams.IncludeValues(c, name)) > 0 ||
		len(queryparams.ExcludeValues(c, name)) > 0 ||
		len(queryparams.ExactValues(c, name)) > 0
}
