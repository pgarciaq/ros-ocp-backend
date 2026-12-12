package api_test

import (
	"net/url"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestFlatAliasAnswersTheBracketFilter is #1193's acceptance case 5: the flat
// spelling of a filter is the same request as its bracket spelling.
//
// #1193 restored the flat rows #1136 deleted from the document, on the reading
// that they were never removed from the API — the resolvers read ?container=
// exactly like filter[container]. That reading is only true if the served
// response agrees, which no document-side guard can prove: guards A and B join
// the document to the vocabulary and to the handler's read set, and a handler
// that kept the bracket key and dropped the flat one would pass both.
//
// Per dimension three things are asserted:
//
//  1. both spellings answer 200;
//  2. data and meta are identical — links are excluded because they echo the
//     request query, so they differ by construction (?container= vs
//     ?filter[container]=);
//  3. the filter had a visible effect, so two ignored spellings cannot agree
//     vacuously. Narrowing dimensions must return fewer rows than the
//     unfiltered request; the engine dimension pins a row per container and
//     therefore keeps the count, so it proves its effect in the served
//     recommendation_engines instead.
//
// The fixture needs two workloads or nothing can narrow: the contract-test
// fixture seeds exactly one. A second container digest series is generated, a
// real recommendation run writes it, and its project and GPU model are stamped
// on both tables that carry them (recommendation_sets and org_container_keys
// join on namespace, so moving only one breaks the join rather than testing a
// filter).
//
// Mutation: make a resolver read only its bracket spelling (drop the flat
// fallback in applyNativeParamFilter for "project") — the flat request keeps
// both workloads, (2) and (3) name the dimension. Stop filtering on engine
// while still parsing it — the served recommendation_engines stops matching
// (3) and the test names the engine dimension.
func TestFlatAliasAnswersTheBracketFilter(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	pool := database.Pool
	require.NotNil(t, pool)

	const base = "/api/cost-management/v1/recommendations/openshift"
	const otherContainer = "alias-container"
	const otherProject = "alias-project"
	const otherGPUModel = "A100-alias"

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesForContainer(t, pool, start, 7, otherContainer, 200, 10, 524288, 1024)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID,
		start, start.AddDate(0, 0, 6), engine.OOMConfig{})
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	// Move the second workload's identity onto values only it carries. Both
	// tables hold the project: the list paginates org_container_keys and joins
	// recommendation_sets on it, so a one-sided move would drop the row from
	// every page instead of exercising the filter.
	_, err = pool.Exec(ctx, `
		UPDATE recommendation_sets
		SET namespace = $1, gpu_model_name = $2
		WHERE org_id = $3 AND cluster_uuid = $4 AND container_name = $5`,
		otherProject, otherGPUModel, testutil.TestOrgID, testutil.TestClusterUUID, otherContainer)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		UPDATE org_container_keys
		SET namespace = $1
		WHERE org_id = $2 AND cluster_uuid = $3 AND container_name = $4`,
		otherProject, testutil.TestOrgID, testutil.TestClusterUUID, otherContainer)
	require.NoError(t, err)
	var workloadsInProject int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(DISTINCT container_name) FROM org_container_keys
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		testutil.TestOrgID, testutil.TestClusterUUID, otherProject).Scan(&workloadsInProject))
	require.Equal(t, int64(1), workloadsInProject,
		"the second workload must be the only one in its project, or project= cannot narrow anything")

	// payload is what both spellings must agree on. links echo the request
	// query, so they are excluded: they differ by construction and carry no
	// answer.
	payload := func(body map[string]interface{}) map[string]interface{} {
		out := make(map[string]interface{}, 2)
		for _, key := range []string{"data", "meta"} {
			if value, ok := body[key]; ok {
				out[key] = value
			}
		}
		return out
	}
	count := func(body map[string]interface{}) int {
		meta, _ := body["meta"].(map[string]interface{})
		n, _ := meta["count"].(float64)
		return int(n)
	}
	servedEngines := func(body map[string]interface{}) []string {
		seen := map[string]bool{}
		rows, _ := body["data"].([]interface{})
		for _, row := range rows {
			r, _ := row.(map[string]interface{})
			recs, _ := r["recommendations"].(map[string]interface{})
			terms, _ := recs["recommendation_terms"].(map[string]interface{})
			for _, term := range terms {
				termMap, _ := term.(map[string]interface{})
				engines, _ := termMap["recommendation_engines"].(map[string]interface{})
				for name := range engines {
					seen[name] = true
				}
			}
		}
		out := make([]string, 0, len(seen))
		for name := range seen {
			out = append(out, name)
		}
		sort.Strings(out)
		return out
	}

	unfilteredCode, unfiltered := contractGET(t, app, identityHeader, base+"?limit=100")
	require.Equal(t, 200, unfilteredCode)
	require.GreaterOrEqual(t, count(unfiltered), 2,
		"the fixture must serve both workloads, or a filter cannot narrow anything")

	dimensions := []struct {
		name    string
		value   string
		flat    string
		bracket string
		// narrowed is true when the filter selects workloads, so it must
		// return fewer rows than the unfiltered request. The engine filter
		// pins one row per workload instead, so it keeps the count.
		narrowed bool
	}{
		{"container", otherContainer, "container", "filter[container]", true},
		{"project", otherProject, "project", "filter[project]", true},
		{"gpu_model", otherGPUModel, "gpu_model", "filter[gpu_model]", true},
		{"engine", "performance", "engine", "filter[engine]", false},
	}
	for _, dim := range dimensions {
		t.Run(dim.name, func(t *testing.T) {
			flatPath := base + "?limit=100&" + dim.flat + "=" + url.QueryEscape(dim.value)
			bracketPath := base + "?limit=100&" + dim.bracket + "=" + url.QueryEscape(dim.value)

			flatCode, flat := contractGET(t, app, identityHeader, flatPath)
			require.Equal(t, 200, flatCode, "flat spelling %s", dim.flat)
			bracketCode, bracket := contractGET(t, app, identityHeader, bracketPath)
			require.Equal(t, 200, bracketCode, "bracket spelling %s", dim.bracket)

			require.NotZero(t, count(flat), "%s=%s matched nothing, so equality below proves nothing",
				dim.flat, dim.value)
			assert.Equal(t, payload(bracket), payload(flat),
				"%s= and %s= served different data/meta", dim.flat, dim.bracket)

			if dim.narrowed {
				assert.Less(t, count(flat), count(unfiltered),
					"%s=%s did not narrow the set: the filter was ignored, and two ignored spellings agree",
					dim.flat, dim.value)
				return
			}

			// A pin keeps every workload, so the effect has to be visible in
			// what was served rather than in how much.
			assert.Equal(t, []string{dim.value}, servedEngines(flat),
				"%s=%s served recommendation_engines other than the requested one",
				dim.flat, dim.value)
			assert.NotEqual(t, payload(unfiltered)["data"], payload(flat)["data"],
				"%s=%s served exactly the default projection: the pin was ignored, and two ignored spellings agree",
				dim.flat, dim.value)
		})
	}
}
