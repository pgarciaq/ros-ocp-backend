package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func seedCategoryNodeRecommendations(t *testing.T, pool *pgxpool.Pool, tenantID int64, orgID string, rows map[string]map[string]string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tenantID, orgID)
	require.NoError(t, err)
	for clusterUUID, nodes := range rows {
		_, err := pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES ($1, $2, $3::uuid, 'category-cluster', 'category-src', NOW())
			ON CONFLICT DO NOTHING`, tenantID, orgID, clusterUUID)
		require.NoError(t, err)
		for node, category := range nodes {
			// medium/cost is the primary term/engine the list SQL sorts on.
			_, err = pool.Exec(ctx, `
				INSERT INTO node_recommendations (
					org_id, cluster_uuid, node, term, engine,
					category, estimated_savings_cents, notification_codes, updated_at
				) VALUES ($1, $2::uuid, $3, 'medium', 'cost', $4, 0, '{}', NOW())
				ON CONFLICT DO NOTHING`, orgID, clusterUUID, node, category)
			require.NoError(t, err)
		}
	}
}

// order_by=category is a documented sort (docs-site/features/node-recommendations.md)
// but the allowlist carried an f. prefix the keys CTE cannot resolve, so every
// request returned 503 with "column nk.category does not exist" (#1104). The
// walk also pins that the cursor carries the displayed category, not the
// savings value the default branch would return.
func TestGetNodeUtilizationRecs_OrdersByCategory(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := "org1104001"
	tenantID := int64(1104)
	clusterA := "aaaaaaaa-0000-4000-8000-000000001104"
	clusterB := "bbbbbbbb-0000-4000-8000-000000001104"
	seedCategoryNodeRecommendations(t, pool, tenantID, orgID, map[string]map[string]string{
		clusterA: {"node-a": "overprovisioned", "node-b": "optimized"},
		clusterB: {"node-c": "underutilized", "node-d": "idle"},
	})
	// Lexicographic order of the seeded vocabulary, per direction.
	expectedAsc := []string{"idle", "optimized", "overprovisioned", "underutilized"}

	app := setupNodeUtilEcho()

	for _, how := range []string{"asc", "desc"} {
		t.Run(how, func(t *testing.T) {
			var (
				keys       []string
				categories []string
				after      string
				pages      int
			)
			for pages = 0; pages < 20; pages++ {
				target := "/api/cost-management/v1/recommendations/openshift/nodes?limit=2&order_by=category&order_how=" + how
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
				require.Equal(t, 4, page.Meta.Count)

				for _, r := range page.Data {
					keys = append(keys, r.ClusterUUID+"|"+r.Node)
					categories = append(categories, r.Classification.Category)
				}
				if !page.Meta.HasNext {
					break
				}
				require.NotEmpty(t, page.Meta.NextCursor)
				cursor, err := api.DecodeNodeUtilCursor(page.Meta.NextCursor)
				require.NoError(t, err)
				assert.Equal(t, "sort_category", cursor.OrderBy,
					"the cursor must record the column the page ordered by")

				last := page.Data[len(page.Data)-1]
				var sv string
				require.NoError(t, json.Unmarshal(cursor.SortValue, &sv))
				assert.Equal(t, last.Classification.Category, sv,
					"the cursor must carry the displayed category of the boundary row")
				after = page.Meta.NextCursor
			}

			assert.Len(t, keys, 4, "every key must be served once (pages=%d)", pages)
			assert.Len(t, map[string]struct{}{keys[0]: {}, keys[1]: {}, keys[2]: {}, keys[3]: {}}, 4,
				"no key may repeat: %v", keys)

			if how == "asc" {
				assert.Equal(t, expectedAsc, categories)
			} else {
				rev := make([]string, len(expectedAsc))
				for i, c := range expectedAsc {
					rev[len(expectedAsc)-1-i] = c
				}
				assert.Equal(t, rev, categories)
			}
		})
	}
}
