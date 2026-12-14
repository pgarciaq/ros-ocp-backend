package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// A short/cost request must answer only the projection it named, even though the
// org holds performance and longer-term siblings for the same namespace.
//
// This is a contract pin, not proof of the fix: the native path already narrows
// both the SQL (`rs.term IN ?`) and the payload (`buildListRecommendationTerms`)
// to the requested pair, so it passes on the pre-#1169 tree too. What #1169
// retired is the zero-row fallback, whose sibling fetch loaded every term and
// engine for the page keys and synthesised the body from all of them — the
// leak V21-LEG5-API-A-06 reported. This test guards the surviving surface: if a
// reader ever starts assembling namespace list bodies from unfiltered siblings
// again, the request named here goes red.
func TestNamespaceList_ShortCostProjection_NoSiblings(t *testing.T) {
	// The pre-fix fallback reached the legacy reader, whose RBAC layer denies a
	// caller with no project grants. Disable RBAC so the fixture is about the
	// projection, not the permission.
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)

	ctx := context.Background()
	orgID := "org-ns-proj-" + uuid.New().String()[:8]
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	initNamespaceTestGORM(t, pool)
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'ns-proj-cluster', 1, NOW()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	// Every sibling family the request excludes exists in the table.
	for _, row := range []struct{ term, engine string }{
		{"short", "cost"},
		{"short", "performance"},
		{"medium", "cost"},
		{"long", "cost"},
	} {
		insertNamespaceRecTerm(t, orgID, "ns-proj-a", row.term, row.engine, false)
	}
	// A second namespace with no short/cost row at all: the projection filter
	// must drop it rather than answer with whatever sibling it does have.
	insertNamespaceRecTerm(t, orgID, "ns-proj-b", "medium", "performance", false)
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, orgID))

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/namespaces?filter[term]=short_term&filter[engine]=cost", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	setupNamespaceListEcho().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body struct {
		Data []struct {
			Project         string `json:"project"`
			Recommendations struct {
				RecommendationTerms map[string]struct {
					RecommendationEngines map[string]json.RawMessage `json:"recommendation_engines"`
				} `json:"recommendation_terms"`
			} `json:"recommendations"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))

	var projects []string
	for _, row := range body.Data {
		projects = append(projects, row.Project)
	}
	assert.Equal(t, []string{"ns-proj-a"}, projects,
		"a namespace with no short/cost row must be dropped, not answered from a sibling")

	require.Len(t, body.Data, 1)
	terms := body.Data[0].Recommendations.RecommendationTerms
	require.Contains(t, terms, "short_term")
	for _, excluded := range []string{"medium_term", "long_term"} {
		assert.NotContains(t, terms, excluded, "the request named short_term only: %s must not be served", excluded)
	}

	engines := terms["short_term"].RecommendationEngines
	require.Contains(t, engines, "cost", "the named projection must be present")
	assert.NotContains(t, engines, "performance", "the request named cost only: performance must not be served")

	// And the excluded block must be absent from the whole body, not merely
	// reshaped: a caller keying on engine names anywhere would still see it.
	var raw map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	data, _ := raw["data"].([]any)
	require.Len(t, data, 1)
	row, _ := data[0].(map[string]any)
	recs, _ := row["recommendations"].(map[string]any)
	serialized, err := json.Marshal(recs)
	require.NoError(t, err)
	assert.NotContains(t, string(serialized), fmt.Sprintf("%q", "medium_term"))
	assert.NotContains(t, string(serialized), fmt.Sprintf("%q", "long_term"))
}
