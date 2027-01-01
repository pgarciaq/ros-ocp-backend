package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// namespaceListPage is the part of the list response a paging client walks.
type namespaceListPage struct {
	Data []struct {
		Project string `json:"project"`
	} `json:"data"`
	Meta struct {
		Count      int    `json:"count"`
		HasNext    bool   `json:"has_next"`
		NextCursor string `json:"next_cursor"`
	} `json:"meta"`
}

// A cursor that is past the native end must terminate the walk.
//
// The zero-row branch handed such a request to the legacy list, which reads
// limit/offset but never `after` (#1169, V21-LEG1-S07-02), so a client whose
// data was pruned between pages got page 1 again and would duplicate rows for
// as long as it kept walking. The native answer is an empty page.
func TestNamespaceList_ExhaustedCursor_ReturnsEmptyPage(t *testing.T) {
	// The pre-fix fallback reaches the legacy reader, whose RBAC layer denies a
	// caller with no project grants; the native reader does not. Disable RBAC so
	// the fixture exercises the routing question, not the permission question.
	t.Setenv("RBAC_ENABLE", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)

	ctx := context.Background()
	orgID := "org-ns-cursor-" + uuid.New().String()[:8]
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	initNamespaceTestGORM(t, pool)
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'ns-cursor-cluster', 1, NOW()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	insertNamespaceRecTerm(t, orgID, "ns-cursor-a", "short", "cost", false)
	insertNamespaceRecTerm(t, orgID, "ns-cursor-b", "short", "cost", false)
	// The legacy reader bounds monitoring_end_time by "now" truncated to the
	// second, so a fixture anchored at the insert instant can sit microseconds
	// past it. Anchor the window in the past so the pre-fix fallback really
	// serves these rows — otherwise the test would pass on a fixture artefact.
	_, err = pool.Exec(ctx, `
		UPDATE namespace_recommendation_sets
		SET monitoring_end_time = NOW() - INTERVAL '1 hour'
		WHERE org_id = $1`, orgID)
	require.NoError(t, err)
	require.NoError(t, model.RefreshOrgNamespaceKeys(ctx, pool, orgID))

	app := setupNamespaceListEcho()

	// The list's default start_date is the first of the current month
	// (MapNativeNamespaceQueryParameters); the fixture anchors its rows at
	// now-1h, which on the 1st of a month falls outside that default window
	// and fails the baseline. Pass an explicit start_date that always covers
	// the anchor, so the window is deterministic on every day of the year.
	startDate := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")

	get := func(t *testing.T, rawQuery string) namespaceListPage {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/namespaces?"+rawQuery+"&start_date="+startDate, nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var page namespaceListPage
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		return page
	}

	first := get(t, "limit=1")
	require.Equal(t, 2, first.Meta.Count, "baseline: both namespaces are in the count")
	require.Len(t, first.Data, 1, "limit=1 serves one row")
	require.True(t, first.Meta.HasNext, "two namespaces at limit=1 are two pages")
	require.NotEmpty(t, first.Meta.NextCursor)
	served := first.Data[0].Project

	// The sweep prunes the org's namespace catalog (#874's own fixture): the key
	// rows go while the recommendation rows remain, which is the state that
	// drives a default request to the zero-row branch.
	_, err = pool.Exec(ctx, `DELETE FROM org_namespace_keys WHERE org_id = $1`, orgID)
	require.NoError(t, err)

	second := get(t, "limit=1&after="+url.QueryEscape(first.Meta.NextCursor))
	assert.Equal(t, 0, second.Meta.Count,
		"an exhausted cursor must answer an empty page, not the first page again")
	assert.Empty(t, second.Data, "the walk must not repeat rows it already served")
	assert.False(t, second.Meta.HasNext, "an exhausted cursor has no next page")
	assert.Empty(t, second.Meta.NextCursor, "an exhausted cursor has no next cursor")
	for _, row := range second.Data {
		assert.NotEqual(t, served, row.Project, "the first page's row must not come back")
	}
}
