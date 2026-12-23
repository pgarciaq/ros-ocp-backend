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
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #978: the cluster list and detail are one aggregate over the five
// recommendation tables. These tests drive the real SQL, so a placeholder
// drift, a dropped stale predicate, or a fan-out from the clusters join fails
// here rather than as a duplicated row in production.

type clusterListFixture struct {
	orgID    string
	foreign  string
	prodEast string
	prodWest string
	recOnly  string
	dupA     string
	dupAlias string
}

const clusterListBase = "/api/cost-management/v1/recommendations/openshift/clusters"

func seedClusterListFixture(t *testing.T) (clusterListFixture, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	database.DB = testutil.OpenTestGORM(pool)
	clustercache.ResetForTest()
	fleetheatmap.ResetForTest()
	fleetsummary.ResetForTest()
	t.Cleanup(func() {
		database.Pool = nil
		database.DB = nil
		clustercache.ResetForTest()
		fleetheatmap.ResetForTest()
		fleetsummary.ResetForTest()
	})

	ctx := context.Background()
	fx := clusterListFixture{
		// Numeric orgs: the tag-filter builder rejects a non-numeric org_id, and
		// the tag leg needs a real clause rather than the muted fallback.
		orgID:    testutil.TestOrgID,
		foreign:  "7654321",
		prodEast: uuid.New().String(),
		prodWest: uuid.New().String(),
		recOnly:  uuid.New().String(),
		dupA:     uuid.New().String(),
		dupAlias: uuid.New().String(),
	}

	for _, org := range []string{fx.orgID, fx.foreign} {
		_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, org)
		require.NoError(t, err)
		// The second org reuses tenant id 1 only to satisfy the trigger; the
		// explicit org_id on each clusters row is what scopes the fixture.
		_, err = pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (2, $1) ON CONFLICT DO NOTHING`, org)
		require.NoError(t, err)
	}

	seedClusterRow := func(orgID, id, alias, age string) {
		t.Helper()
		_, err := pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES (1, $2, $1::uuid, $3, 'src-'||$3, now() - $4::interval)`,
			id, orgID, alias, age)
		require.NoError(t, err)
	}
	seedClusterRow(fx.orgID, fx.prodEast, "prod-east", "0 seconds")
	// The same UUID under a second source must not fan the list row out, and
	// the newest alias must be the one shown. It sits on prod-west because the
	// namespace count under C2 is served by the shared namespace list, whose
	// clusters join predates this route: a duplicated clusters row there would
	// inflate namespaces_total for a reason this issue does not own.
	seedClusterRow(fx.orgID, fx.prodWest, "prod-west-old", "2 hours")
	seedClusterRow(fx.orgID, fx.prodWest, "prod-west", "0 seconds")
	seedClusterRow(fx.orgID, fx.dupA, "dup-alias", "0 seconds")
	seedClusterRow(fx.orgID, fx.dupAlias, "dup-alias", "0 seconds")
	// A foreign-org alias for the same UUID must never be displayed.
	seedClusterRow(fx.foreign, fx.prodEast, "foreign-alias", "0 seconds")

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (2, $1) ON CONFLICT DO NOTHING`, fx.orgID)
	require.NoError(t, err)

	insertContainer := func(orgID, cluster, ns, workload string, stale bool, codes []int16, cents int64) {
		t.Helper()
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine, stale, notification_codes, estimated_savings_cents, updated_at)
			VALUES ($1, $2::uuid, $3, $4, 'Deployment', $5, 'medium', 'cost', $6, $7, $8, now())`,
			orgID, cluster, ns, workload, "c-"+workload, stale, codes, cents)
		require.NoError(t, err)
	}

	// prod-east: six live rows across the five tables plus one stale row and one
	// performance row that the defaults must exclude.
	insertContainer(fx.orgID, fx.prodEast, "ns-high", "w1", false, []int16{}, 6000)
	insertContainer(fx.orgID, fx.prodEast, "ns-low", "w2", false, []int16{engine.NotifNoCostData}, 4000)
	insertContainer(fx.orgID, fx.prodEast, "ns-high", "w3", true, []int16{}, 99999)
	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine, stale, notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2::uuid, 'ns-high', 'w4', 'Deployment', 'c-w4', 'medium', 'performance', false, '{}', 88888, now())`,
		fx.orgID, fx.prodEast)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO node_recommendations (org_id, cluster_uuid, node, term, engine, notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2::uuid, 'node-a', 'medium', 'cost', $3, 2000, now())`,
		fx.orgID, fx.prodEast, []int16{engine.NotifNoCostData})
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO pvc_recommendation_sets (org_id, cluster_uuid, namespace, persistentvolumeclaim, term, notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2::uuid, 'ns-high', 'data-vol', 'medium', '{}', 1500, now())`,
		fx.orgID, fx.prodEast)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO snapshot_recommendation_sets (org_id, cluster_uuid, namespace, snapshot_name, creation_timestamp, estimated_cost_cents, notification_codes, updated_at)
		VALUES ($1, $2::uuid, 'ns-high', 'snap-old', now(), 500, '{}', now())`,
		fx.orgID, fx.prodEast)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO vm_recommendations (
			org_id, cluster_uuid, vm_name, namespace, guest_os,
			current_vcpu, current_memory_gib, recommended_vcpu, recommended_memory_gib,
			guest_agent_detected, confidence, term, engine,
			category, estimated_savings_cents, savings_currency, last_recommended_at
		) VALUES ($1, $2::uuid, 'vm-a', 'ns-high', 'linux', 4, 16, 2, 8, true, 'high', 'medium_term', 'cost', 'idle', 2500, 'USD', now())`,
		fx.orgID, fx.prodEast)
	require.NoError(t, err)

	// prod-west: one container.
	insertContainer(fx.orgID, fx.prodWest, "ns-west", "w1", false, []int16{}, 5000)

	// recOnly: recommendations but no clusters row: alias falls back to the UUID
	// and last_reported is null.
	insertContainer(fx.orgID, fx.recOnly, "ns-only", "w1", false, []int16{engine.NotifNoCostData}, 7000)

	// The other org's row shares prodEast's UUID; it must not leak or shift the
	// org's savings.
	insertContainer(fx.foreign, fx.prodEast, "ns-foreign", "w1", false, []int16{}, 123456)

	// Two namespaces on prod-east: distinct idle states and categories so the
	// rollup has a real majority and C2's top-N ordering is observable.
	for _, ns := range []struct {
		name     string
		idle     string
		category string
		cents    int64
	}{
		{"ns-high", "idle", "optimized", 5000},
		{"ns-low", "active", "undersized", 1000},
	} {
		_, err = pool.Exec(ctx, `
			INSERT INTO namespace_recommendation_sets
				(org_id, cluster_uuid, namespace_name, namespace_id, term, engine, stale, idle_state, category,
				 rec_cpu_request_millicores, rec_cpu_limit_millicores, rec_memory_request_kib, rec_memory_limit_kib,
				 current_cpu_request_millicores, current_cpu_limit_millicores, current_memory_request_kib, current_memory_limit_kib,
				 confidence_level, notification_codes, estimated_savings_cents,
				 monitoring_start_time, monitoring_end_time, updated_at)
			VALUES ($1, $2::uuid, $3, $4::uuid, 'medium', 'cost', false, $5, $6,
				 4000, 8000, 8388608, 16777216, 5000, 10000, 10485760, 20971520,
				 0.9, '{}', $7, now() - 7 * interval '1 day', now() - interval '1 minute', now())`,
			fx.orgID, fx.prodEast, ns.name, uuid.New().String(), ns.idle, ns.category, ns.cents)
		require.NoError(t, err)
		// Ingestion always populates the org namespace catalog; the default
		// namespace list (and therefore C2) reads it to choose the page.
		_, err = pool.Exec(ctx, `
			INSERT INTO org_namespace_keys (org_id, cluster_uuid, namespace_name, last_reported, resolved_tags)
			VALUES ($1, $2::uuid, $3, now(), '{}')`,
			fx.orgID, fx.prodEast, ns.name)
		require.NoError(t, err)
	}

	// A second cluster with a namespace catalog row and recommendation: C2's
	// namespaces[] and namespaces_total must stay on the path's cluster, so an
	// unpinned namespace query (no c.cluster_uuid predicate) surfaces this row.
	_, err = pool.Exec(ctx, `
		INSERT INTO namespace_recommendation_sets
			(org_id, cluster_uuid, namespace_name, namespace_id, term, engine, stale, idle_state, category,
			 rec_cpu_request_millicores, rec_cpu_limit_millicores, rec_memory_request_kib, rec_memory_limit_kib,
			 current_cpu_request_millicores, current_cpu_limit_millicores, current_memory_request_kib, current_memory_limit_kib,
			 confidence_level, notification_codes, estimated_savings_cents,
			 monitoring_start_time, monitoring_end_time, updated_at)
		VALUES ($1, $2::uuid, 'ns-west', $3::uuid, 'medium', 'cost', false, 'active', 'optimized',
			 4000, 8000, 8388608, 16777216, 5000, 10000, 10485760, 20971520,
			 0.9, '{}', 5000, now() - 7 * interval '1 day', now() - interval '1 minute', now())`,
		fx.orgID, fx.prodWest, uuid.New().String())
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO org_namespace_keys (org_id, cluster_uuid, namespace_name, last_reported, resolved_tags)
		VALUES ($1, $2::uuid, 'ns-west', now(), '{}')`,
		fx.orgID, fx.prodWest)
	require.NoError(t, err)

	return fx, pool
}

func clusterApp(perms map[string][]string) *echo.Echo {
	return permsApp(perms, func(v1 *echo.Group) {
		v1.GET("/recommendations/openshift/clusters", api.GetClusterList)
		v1.GET("/recommendations/openshift/clusters/:cluster", api.GetClusterDetail)
	})
}

func clusterGET(t *testing.T, app *echo.Echo, orgID, target string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func decodeClusterList(t *testing.T, body []byte) (map[string]api.ClusterListItem, api.Metadata) {
	t.Helper()
	var resp struct {
		Data []api.ClusterListItem `json:"data"`
		Meta api.Metadata          `json:"meta"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	rows := make(map[string]api.ClusterListItem, len(resp.Data))
	for _, row := range resp.Data {
		rows[row.ClusterUUID] = row
	}
	return rows, resp.Meta
}

func TestClusterList_Integration(t *testing.T) {
	fx, _ := seedClusterListFixture(t)
	app := clusterApp(nil)

	t.Run("row values aggregate the five tables", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase)
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, meta := decodeClusterList(t, body)
		require.Len(t, rows, 3, "one row per cluster; duplicate clusters rows must not fan out")
		assert.Equal(t, 3, meta.Count)

		east := rows[fx.prodEast]
		assert.Equal(t, "prod-east", east.ClusterAlias, "the foreign org's alias is never used")
		require.NotNil(t, east.LastReported)
		assert.Equal(t, 6, east.RecommendationCount, "two live containers + node + pvc + snapshot + vm; the stale and performance rows are excluded")
		assert.Equal(t, 1, east.StaleCount, "stale_count counts stale container rows even when filter[stale] excludes them")
		assert.Equal(t, 2, east.NoCostCount, "one container and one node carry the no-cost code")
		assert.True(t, east.HasCostData)
		assert.Equal(t, "165.00", east.EstimatedMonthlySavings.Value)
		assert.Equal(t, "USD", east.EstimatedMonthlySavings.Units)
		assert.Equal(t, "idle", east.IdleState, "active=1 idle=1 ties break to idle, not the severity order")
		assert.Equal(t, "undersized", east.Category)

		west := rows[fx.prodWest]
		assert.Equal(t, "prod-west", west.ClusterAlias, "the newest alias wins and the duplicate clusters row does not fan the list out")
		assert.Equal(t, 1, west.RecommendationCount)
		assert.Equal(t, "50.00", west.EstimatedMonthlySavings.Value)

		only := rows[fx.recOnly]
		assert.Equal(t, fx.recOnly, only.ClusterAlias, "a cluster without a clusters row falls back to its UUID")
		assert.Nil(t, only.LastReported)
		assert.Equal(t, 1, only.NoCostCount)
		assert.False(t, only.HasCostData, "every recommendation lacks cost data")

		_, leaked := rows[fx.foreign]
		assert.False(t, leaked, "another org's row must not appear")
	})

	t.Run("stale modes", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"?filter[stale]=true")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, _ := decodeClusterList(t, body)
		assert.Equal(t, 7, rows[fx.prodEast].RecommendationCount)
		assert.Equal(t, "1164.99", rows[fx.prodEast].EstimatedMonthlySavings.Value)

		code, body = clusterGET(t, app, fx.orgID, clusterListBase+"?filter[stale]=only")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, meta := decodeClusterList(t, body)
		require.Len(t, rows, 1, "only prod-east has a stale row")
		assert.Equal(t, 1, meta.Count)
		assert.Equal(t, 1, rows[fx.prodEast].RecommendationCount)
		assert.Equal(t, "999.99", rows[fx.prodEast].EstimatedMonthlySavings.Value,
			"stale-only drops the tables that cannot express staleness")
	})

	t.Run("engine projection", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"?filter[engine]=performance")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, _ := decodeClusterList(t, body)
		require.Len(t, rows, 1)
		// PVC and snapshot carry no engine column, so they stay in every
		// projection exactly as they do in the by-plugin fleet rollup; the
		// engine-scoped container, node and VM rows are the ones that drop.
		assert.Equal(t, 3, rows[fx.prodEast].RecommendationCount,
			"one performance container plus the engine-less PVC and snapshot")
		assert.Equal(t, "908.88", rows[fx.prodEast].EstimatedMonthlySavings.Value,
			"888.88 performance container + 15.00 PVC + 5.00 snapshot")
	})

	t.Run("idle_state and category filters narrow the set", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"?filter[idle_state]=idle")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, _ := decodeClusterList(t, body)
		require.Len(t, rows, 1)
		_, ok := rows[fx.prodEast]
		assert.True(t, ok)

		code, body = clusterGET(t, app, fx.orgID, clusterListBase+"?filter[category]=undersized")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, _ = decodeClusterList(t, body)
		require.Len(t, rows, 1)
		_, ok = rows[fx.prodEast]
		assert.True(t, ok)
	})

	t.Run("sort and cursor walk", func(t *testing.T) {
		seen := map[string]bool{}
		target := clusterListBase + "?limit=2&order_by[estimated_monthly_savings]=asc"
		for page := 0; page < 5; page++ {
			code, body := clusterGET(t, app, fx.orgID, target)
			require.Equal(t, http.StatusOK, code, "body: %s", body)
			rows, meta := decodeClusterList(t, body)
			assert.Equal(t, 3, meta.Count, "count is the whole filtered set on every page")
			for id := range rows {
				assert.False(t, seen[id], "cluster %s delivered twice", id)
				seen[id] = true
			}
			if meta.NextCursor == "" {
				break
			}
			target = clusterListBase + "?limit=2&order_by[estimated_monthly_savings]=asc&after=" + url.QueryEscape(meta.NextCursor)
		}
		assert.Len(t, seen, 3)
	})
}

func TestClusterList_RBACAndTags_Integration(t *testing.T) {
	fx, pool := seedClusterListFixture(t)
	t.Setenv("RBAC_ENABLE", "true")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	require.True(t, config.GetConfig().RBACEnabled)

	t.Run("a cluster grant sees only its clusters", func(t *testing.T) {
		app := clusterApp(map[string][]string{"openshift.cluster": {fx.prodWest}})
		code, body := clusterGET(t, app, fx.orgID, clusterListBase)
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, _ := decodeClusterList(t, body)
		require.Len(t, rows, 1)
		_, ok := rows[fx.prodWest]
		assert.True(t, ok)
	})

	t.Run("a grant matching nothing renders the empty page", func(t *testing.T) {
		app := clusterApp(map[string][]string{"openshift.cluster": {uuid.New().String()}})
		code, body := clusterGET(t, app, fx.orgID, clusterListBase)
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, meta := decodeClusterList(t, body)
		assert.Empty(t, rows)
		assert.Equal(t, 0, meta.Count)
	})

	t.Run("a tag filter keeps clusters with matching containers", func(t *testing.T) {
		ctx := context.Background()
		for _, row := range []struct{ cluster, ns string }{
			{fx.prodEast, "ns-high"},
			{fx.prodWest, "ns-west"},
		} {
			_, err := pool.Exec(ctx, `
				INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
				VALUES ($1, $2::uuid, $3, 'w1', 'Deployment', 'c-w1', $4::jsonb)
				ON CONFLICT (org_id, namespace, workload, container_name) DO UPDATE SET resolved_tags = EXCLUDED.resolved_tags`,
				fx.orgID, row.cluster, row.ns, `{"environment":["production"]}`)
			require.NoError(t, err)
		}

		config.ResetTagsForTest()
		t.Setenv("ROS_TAGS_ENABLED", "true")
		// The api source reads org_container_keys directly; the db source
		// reads Koku's label summary tables, which this database does not carry.
		t.Setenv("ROS_TAGS_SOURCE", "api")
		config.ResetForTest()
		app := clusterApp(map[string][]string{"*": {"*"}})
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"?filter[tag:environment]=production")
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		rows, _ := decodeClusterList(t, body)
		assert.Len(t, rows, 2, "both tagged clusters survive even though neither tag differs")
		assert.NotContains(t, rows, fx.recOnly, "an untagged cluster is dropped")
	})
}

func TestClusterDetail_Integration(t *testing.T) {
	fx, _ := seedClusterListFixture(t)
	app := clusterApp(nil)

	t.Run("alias resolves and the payload carries the row, plugins and namespaces", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/prod-east?namespaces_limit=1")
		require.Equal(t, http.StatusOK, code, "body: %s", body)

		var detail api.ClusterDetailResponse
		require.NoError(t, json.Unmarshal(body, &detail))
		assert.Equal(t, fx.prodEast, detail.ClusterUUID)
		assert.Equal(t, "prod-east", detail.ClusterAlias)
		assert.Equal(t, 6, detail.RecommendationCount)
		assert.Equal(t, "165.00", detail.EstimatedMonthlySavings.Value)
		assert.Equal(t, "100.00", detail.ByPlugin.Container.Value)
		assert.Equal(t, "20.00", detail.ByPlugin.Node.Value)
		assert.Equal(t, "15.00", detail.ByPlugin.PVC.Value)
		assert.Equal(t, "5.00", detail.ByPlugin.Snapshot.Value)
		assert.Equal(t, "25.00", detail.ByPlugin.VM.Value)
		assert.Equal(t, "0.00", detail.ByPlugin.GPU.Value)
		assert.NotEmpty(t, detail.GPUSavingsNote)
		assert.Equal(t, 1, detail.ByStatus.Namespaces.Idle)
		assert.Equal(t, 1, detail.ByStatus.Namespaces.Active)
		assert.Equal(t, 6, detail.ByStatus.Recommendations.Total)
		assert.Equal(t, 1, detail.ByStatus.Recommendations.Stale)
		assert.Equal(t, 2, detail.ByStatus.Recommendations.NoCost)
		assert.Equal(t, 2, detail.NamespacesTotal)
		require.Len(t, detail.Namespaces, 1, "namespaces_limit=1")
		assert.Equal(t, "ns-high", detail.Namespaces[0].Project)
		met := detail.Namespaces[0].Recommendations.MonitoringEndTime
		require.NotEmpty(t, met, "C2's embedded full namespace list must not emit an empty timestamp (#1241)")
		_, metErr := time.Parse(time.RFC3339, met)
		require.NoError(t, metErr, "C2 monitoring_end_time must be RFC3339, got %q", met)
	})

	t.Run("a UUID with no clusters row still resolves", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/"+fx.recOnly)
		require.Equal(t, http.StatusOK, code, "body: %s", body)
		var detail api.ClusterDetailResponse
		require.NoError(t, json.Unmarshal(body, &detail))
		assert.Equal(t, fx.recOnly, detail.ClusterAlias)
		assert.Equal(t, 1, detail.RecommendationCount)
	})

	t.Run("unknown alias is 404", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/does-not-exist")
		require.Equal(t, http.StatusNotFound, code, "body: %s", body)
	})

	t.Run("an ambiguous alias is 400", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/dup-alias")
		require.Equal(t, http.StatusBadRequest, code, "body: %s", body)
		assert.Contains(t, string(body), "resolves to 2 clusters")
	})

	t.Run("a second cluster filter is an ambiguous request", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/prod-east?filter[cluster]=prod-west")
		require.Equal(t, http.StatusBadRequest, code, "body: %s", body)
		assert.Contains(t, string(body), "resolves to 2 clusters")
	})

	t.Run("naming and excluding the same cluster is rejected", func(t *testing.T) {
		code, body := clusterGET(t, app, fx.orgID, clusterListBase+"/prod-east?exclude[cluster]=prod-east")
		require.Equal(t, http.StatusBadRequest, code, "body: %s", body)
		assert.Contains(t, string(body), "exclude and include cannot share values for cluster")
	})
}
