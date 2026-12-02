package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedTiedNodeRecommendations writes one zero-savings row per (cluster, node).
// Zero savings is the common production case under the default
// estimated_monthly_savings desc order, so every row in this fixture ties on
// the sort value and the page order is decided entirely by the tie-break.
func seedTiedNodeRecommendations(t *testing.T, pool *pgxpool.Pool, tenantID int64, orgID string, perCluster map[string][]string) {
	t.Helper()
	ctx := context.Background()
	// clusters.org_id is filled from rh_accounts by tenant_id (trigger), so
	// the account row must exist before the cluster rows.
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tenantID, orgID)
	require.NoError(t, err)
	for clusterUUID, nodes := range perCluster {
		_, err := pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES ($1, $2, $3::uuid, 'tie-cluster', 'tie-src', NOW())
			ON CONFLICT DO NOTHING`, tenantID, orgID, clusterUUID)
		require.NoError(t, err)
		for _, node := range nodes {
			_, err = pool.Exec(ctx, `
				INSERT INTO node_recommendations (
					org_id, cluster_uuid, node, term, engine,
					category, estimated_savings_cents, notification_codes, updated_at
				) VALUES ($1, $2::uuid, $3, 'medium', 'cost', 'underutilized', 0, '{}', NOW())
				ON CONFLICT DO NOTHING`, orgID, clusterUUID, node)
			require.NoError(t, err)
		}
	}
}

func walkNodeUtilization(t *testing.T, app *echo.Echo, orgID, orderBy, orderHow string) (keys []string, pages, count int) {
	t.Helper()
	after := ""
	for pages = 0; pages < 50; pages++ {
		target := "/api/cost-management/v1/recommendations/openshift/nodes?limit=2"
		if orderBy != "" {
			target += "&order_by=" + url.QueryEscape(orderBy) + "&order_how=" + url.QueryEscape(orderHow)
		}
		if after != "" {
			target += "&after=" + url.QueryEscape(after)
		}

		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "page %d body: %s", pages+1, rec.Body.String())

		var page model.NodeUtilizationListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		count = page.Meta.Count
		for _, r := range page.Data {
			keys = append(keys, r.ClusterUUID+"|"+r.Node)
		}
		if !page.Meta.HasNext {
			return keys, pages + 1, count
		}
		require.NotEmpty(t, page.Meta.NextCursor, "page %d has_next=true but carries no cursor", pages+1)
		after = page.Meta.NextCursor
	}
	t.Fatalf("cursor walk did not terminate after 50 pages")
	return nil, 0, 0
}

// A cursor walk must serve every (cluster_uuid, node) exactly once when the
// sort value ties and node names repeat across clusters. The page ORDER BY
// ended at nk.node while the seek compared (cluster_uuid, node), so the two
// total orders disagreed and the walk duplicated one key and dropped another
// (#1099).
func TestGetNodeUtilizationRecs_KeysetTieAcrossClusters(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := "org1099001"
	clusterA := "aaaaaaaa-0000-4000-8000-000000000109"
	clusterB := "bbbbbbbb-0000-4000-8000-000000000109"
	// node-A exists in both clusters; node-B only in A; node-Z only in B.
	// Node-ascending order is A/a, A/b, B/a, Z/b while the seek tuple order
	// is a/A, a/B, b/A, b/Z — the two disagree exactly where the bug lives.
	seedTiedNodeRecommendations(t, pool, 1099, orgID, map[string][]string{
		clusterA: {"node-A", "node-B"},
		clusterB: {"node-A", "node-Z"},
	})
	expected := map[string]bool{
		clusterA + "|node-A": true,
		clusterA + "|node-B": true,
		clusterB + "|node-A": true,
		clusterB + "|node-Z": true,
	}

	app := setupNodeUtilEcho()

	cases := []struct{ orderBy, orderHow string }{
		{"", ""},
		{"node", "asc"},
		{"node", "desc"},
	}
	for _, tc := range cases {
		name := tc.orderBy + "-" + tc.orderHow
		if tc.orderBy == "" {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			keys, pages, count := walkNodeUtilization(t, app, orgID, tc.orderBy, tc.orderHow)

			served := map[string]int{}
			for _, k := range keys {
				served[k]++
			}
			var duplicates, missing []string
			for k, n := range served {
				if n > 1 {
					duplicates = append(duplicates, k)
				}
			}
			for k := range expected {
				if served[k] == 0 {
					missing = append(missing, k)
				}
			}

			assert.Empty(t, duplicates, "keys served more than once: %v", duplicates)
			assert.Empty(t, missing, "keys never served: %v", missing)
			assert.Equal(t, len(expected), count, "meta.count must describe the full key set")
			assert.Len(t, keys, len(expected), "walk must serve exactly the full key set (pages=%d)", pages)
		})
	}
}
