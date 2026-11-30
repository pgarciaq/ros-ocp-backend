package model_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestGetNativeRecommendations_KeysetPagination(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'test-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:       start,
		OrgID:            testutil.TestOrgID,
		ClusterUUID:      testutil.TestClusterUUID,
		Namespace:        testutil.TestNamespace,
		Workload:         "workload-b",
		WorkloadType:     testutil.TestWorkloadType,
		ContainerName:    "container-b",
		CPURequestP50MC:  180,
		CPURequestP95MC:  210,
		CPUUsageP50MC:    170,
		CPUUsageP95MC:    200,
		MemRequestP50KiB: 512000,
		MemRequestP95KiB: 524288,
		MemUsageP50KiB:   500000,
		MemUsageP95KiB:   520000,
	})
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	opts := listoptions.ListOptions{
		Limit:    1,
		OrderBy:  listoptions.DefaultContainerRecsDBColumn,
		OrderHow: listoptions.OrderDesc,
	}
	page1, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page1.Results, 1)
	assert.GreaterOrEqual(t, page1.Count, 2)
	assert.True(t, page1.HasNext)

	opts.HasCursor = true
	opts.AfterNamespace = page1.LastAnchor.Namespace
	opts.AfterWorkload = page1.LastAnchor.Workload
	opts.AfterWorkloadType = page1.LastAnchor.WorkloadType
	opts.AfterContainer = page1.LastAnchor.ContainerName
	opts.AfterContainerClusterUUID = page1.LastAnchor.ClusterUUID
	opts.AfterContainerSortPresent = true
	opts.AfterContainerSortValue = page1.LastAnchor.SortValue
	page2, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page2.Results, 1)
	assert.NotEqual(t, page1.Results[0].ID, page2.Results[0].ID)
}

func TestGetNativeRecommendations_OffsetPaginationCountConsistent(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	const pageNamespace = "offset-page-ns"
	start := testutil.RecentStart()
	for i, name := range []string{"container-a", "container-b", "container-c"} {
		testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
			BucketDate:       start,
			OrgID:            testutil.TestOrgID,
			ClusterUUID:      testutil.TestClusterUUID,
			Namespace:        pageNamespace,
			Workload:         "workload-page",
			WorkloadType:     testutil.TestWorkloadType,
			ContainerName:    name,
			CPURequestP50MC:  int64(180 + i*10),
			CPURequestP95MC:  int64(210 + i*10),
			CPUUsageP50MC:    int64(170 + i*10),
			CPUUsageP95MC:    int64(200 + i*10),
			MemRequestP50KiB: 512000,
			MemRequestP95KiB: 524288,
			MemUsageP50KiB:   500000,
			MemUsageP95KiB:   520000,
		})
	}
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	queryParams := map[string]interface{}{
		"rs.stale = ?":     false,
		"rs.namespace = ?": pageNamespace,
	}
	page1, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{
		Limit:  2,
		Offset: 0,
	}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page1.Results, 2)
	assert.Equal(t, 3, page1.Count)
	assert.True(t, page1.HasNext)

	page2, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{
		Limit:  2,
		Offset: 2,
	}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page2.Results, 1)
	assert.Equal(t, page1.Count, page2.Count)
	assert.False(t, page2.HasNext)

	seen := map[string]struct{}{}
	for _, r := range append(page1.Results, page2.Results...) {
		seen[r.Container] = struct{}{}
	}
	assert.Len(t, seen, 3)
}

func setupNativeListGormDB(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })
}

func seedNativeListCluster(t *testing.T, pool *pgxpool.Pool, clusterUUID, alias string) {
	const tenantID = 1 // all fixtures share one tenant
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tenantID, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES ($1, $2, $3, 'src-1', now()) ON CONFLICT DO NOTHING`, tenantID, clusterUUID, alias)
	require.NoError(t, err)
}

func TestGetNativeRecommendations_UsesOrgContainerKeys(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	var keyCount int
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM org_container_keys WHERE org_id = $1`, testutil.TestOrgID).Scan(&keyCount)
	require.NoError(t, err)
	require.Equal(t, 1, keyCount)

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{Limit: 10}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, testutil.TestContainer, page.Results[0].Container)
}

func TestGetNativeRecommendations_RBACClusterFilter(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)

	cfg := config.GetConfig()
	origRBAC := cfg.RBACEnabled
	cfg.RBACEnabled = true
	t.Cleanup(func() { cfg.RBACEnabled = origRBAC })

	clusterAllowed := "11111111-1111-1111-1111-111111111111"
	clusterDenied := "22222222-2222-2222-2222-222222222222"
	seedNativeListCluster(t, pool, clusterAllowed, "allowed")
	seedNativeListCluster(t, pool, clusterDenied, "denied")

	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 6)
	for i := 0; i < 7; i++ {
		for _, spec := range []struct {
			clusterUUID, namespace string
		}{
			{clusterAllowed, "allowed-namespace"},
			{clusterDenied, "denied-namespace"},
		} {
			testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
				BucketDate:       start.AddDate(0, 0, i),
				OrgID:            testutil.TestOrgID,
				ClusterUUID:      spec.clusterUUID,
				Namespace:        spec.namespace,
				Workload:         testutil.TestWorkload,
				WorkloadType:     testutil.TestWorkloadType,
				ContainerName:    testutil.TestContainer,
				CPURequestP50MC:  180,
				CPURequestP95MC:  210,
				CPUUsageP50MC:    170,
				CPUUsageP95MC:    200,
				MemRequestP50KiB: 512000,
				MemRequestP95KiB: 524288,
				MemUsageP50KiB:   500000,
				MemUsageP95KiB:   520000,
			})
		}
	}
	for _, spec := range []struct {
		clusterUUID, namespace string
	}{
		{clusterAllowed, "allowed-namespace"},
		{clusterDenied, "denied-namespace"},
	} {
		recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, spec.clusterUUID, start, end, engine.OOMConfig{})
		require.NoError(t, err)
		require.NotEmpty(t, recs)
		require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))
	}

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	perms := map[string][]string{"openshift.cluster": {clusterAllowed}}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{Limit: 10}, queryParams, perms, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, clusterAllowed, page.Results[0].ClusterUUID)
}

func TestGetNativeRecommendations_WorkloadTypeFilter(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// Use different workloads so that org_container_keys (which collapses
	// workload_type out of the PK) creates distinct key rows.
	for _, spec := range []struct {
		workload, workloadType, container string
	}{
		{"api-deploy", "deployment", "main"},
		{"api-sts", "statefulset", "main"},
	} {
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type, container_name,
				term, engine, stale, notification_codes, estimated_savings_cents, updated_at
			) VALUES ($1, $2, 'shared-ns', $3, $4, $5, 'short', 'cost', false, '{}', 0, now())`,
			testutil.TestOrgID, testutil.TestClusterUUID,
			spec.workload, spec.workloadType, spec.container,
		)
		require.NoError(t, err)
	}

	require.NoError(t, model.RefreshOrgContainerKeys(ctx, pool, testutil.TestOrgID))

	queryParams := map[string]interface{}{
		"rs.stale = ?":                false,
		"LOWER(rs.workload_type) = ?": []string{"deployment"},
	}
	page, err := model.GetNativeRecommendations(
		testutil.TestOrgID,
		listoptions.ListOptions{Limit: 10},
		queryParams,
		map[string][]string{"*": {}},
		money.DefaultCurrency,
	)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, "deployment", page.Results[0].WorkloadType)
}

func TestGetNativeRecommendations_NamespaceFilter(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:       start,
		OrgID:            testutil.TestOrgID,
		ClusterUUID:      testutil.TestClusterUUID,
		Namespace:        "other-namespace",
		Workload:         "workload-b",
		WorkloadType:     testutil.TestWorkloadType,
		ContainerName:    "container-b",
		CPURequestP50MC:  180,
		CPURequestP95MC:  210,
		CPUUsageP50MC:    170,
		CPUUsageP95MC:    200,
		MemRequestP50KiB: 512000,
		MemRequestP95KiB: 524288,
		MemUsageP50KiB:   500000,
		MemUsageP95KiB:   520000,
	})
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	queryParams := map[string]interface{}{
		"rs.stale = ?":     false,
		"rs.namespace = ?": testutil.TestNamespace,
	}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{Limit: 10}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, testutil.TestNamespace, page.Results[0].Project)
}

func TestRefreshOrgRecommendationStats(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'test-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	count, ok, err := model.GetOrgContainerCount(testutil.TestOrgID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, int64(1), count)
}

func TestGetNativeRecommendations_TagFilter(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ENABLED", "true")
	t.Setenv("ROS_TAGS_SOURCE", "api")
	require.True(t, config.TagsFeatureEnabled())

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	testutil.SeedContainerDigest(t, pool, testutil.ContainerDigestRow{
		BucketDate:       start,
		OrgID:            testutil.TestOrgID,
		ClusterUUID:      testutil.TestClusterUUID,
		Namespace:        "other-namespace",
		Workload:         "workload-b",
		WorkloadType:     testutil.TestWorkloadType,
		ContainerName:    "container-b",
		CPURequestP50MC:  180,
		CPURequestP95MC:  210,
		CPUUsageP50MC:    170,
		CPUUsageP95MC:    200,
		MemRequestP50KiB: 512000,
		MemRequestP95KiB: 524288,
		MemUsageP50KiB:   500000,
		MemUsageP95KiB:   520000,
	})
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	svc := tags.NewSyncService(pool)
	updated, err := svc.SyncOrgTags(ctx, tags.SyncRequest{
		OrgID: testutil.TestOrgID,
		NamespaceTags: []tags.NamespaceTags{
			{
				ClusterUUID: testutil.TestClusterUUID,
				Namespace:   testutil.TestNamespace,
				Tags:        map[string]tags.TagValue{"environment": {"production"}},
			},
			{
				ClusterUUID: testutil.TestClusterUUID,
				Namespace:   "other-namespace",
				Tags:        map[string]tags.TagValue{"environment": {"staging"}},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, 2, updated)

	queryParams := map[string]interface{}{
		"rs.stale = ?":           false,
		model.TagFiltersQueryKey: []model.TagFilter{{Key: "environment", Values: []string{"production"}}},
	}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{Limit: 10}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, testutil.TestNamespace, page.Results[0].Project)
}

func TestGetNativeRecommendations_TagFilterIgnoredWhenDisabled(t *testing.T) {
	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_ENABLED", "false")
	require.False(t, config.TagsFeatureEnabled())

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	_, err = pool.Exec(ctx, `
		UPDATE org_container_keys SET resolved_tags = '{"environment":"production"}'::jsonb
		WHERE org_id = $1`, testutil.TestOrgID)
	require.NoError(t, err)

	queryParams := map[string]interface{}{
		"rs.stale = ?":           false,
		model.TagFiltersQueryKey: []model.TagFilter{{Key: "environment", Values: []string{"production"}}},
	}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{Limit: 10}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
}

func TestGetNativeRecommendations_StaleFilter_DefaultExcludesStale(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
		"deploy-a", "ctr-fresh", "short", false, now)
	insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
		"deploy-b", "ctr-stale", "short", true, now)
	require.NoError(t, model.RefreshOrgContainerKeys(ctx, pool, testutil.TestOrgID))

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	page, err := model.GetNativeRecommendations(
		testutil.TestOrgID, listoptions.ListOptions{Limit: 10},
		queryParams, map[string][]string{"*": {}}, money.DefaultCurrency,
	)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, "ctr-fresh", page.Results[0].Container)
	assert.Equal(t, 1, page.Count)
}

func TestGetNativeRecommendations_StaleFilter_Only(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
		"deploy-a", "ctr-fresh", "short", false, now)
	insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
		"deploy-b", "ctr-stale", "short", true, now)
	require.NoError(t, model.RefreshOrgContainerKeys(ctx, pool, testutil.TestOrgID))

	queryParams := map[string]interface{}{"rs.stale = ?": true}
	page, err := model.GetNativeRecommendations(
		testutil.TestOrgID, listoptions.ListOptions{Limit: 10},
		queryParams, map[string][]string{"*": {}}, money.DefaultCurrency,
	)
	require.NoError(t, err)
	require.Len(t, page.Results, 1)
	assert.Equal(t, "ctr-stale", page.Results[0].Container)
	assert.Equal(t, 1, page.Count)
}

func TestGetNativeRecommendations_StaleFilter_Both(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
		"deploy-a", "ctr-fresh", "short", false, now)
	insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
		"deploy-b", "ctr-stale", "short", true, now)
	require.NoError(t, model.RefreshOrgContainerKeys(ctx, pool, testutil.TestOrgID))

	// filter[stale]=true means no stale key in queryParams (show both).
	queryParams := map[string]interface{}{}
	page, err := model.GetNativeRecommendations(
		testutil.TestOrgID, listoptions.ListOptions{Limit: 10},
		queryParams, map[string][]string{"*": {}}, money.DefaultCurrency,
	)
	require.NoError(t, err)
	require.Len(t, page.Results, 2)
	assert.Equal(t, 2, page.Count)
}

func TestGetNativeRecommendations_StaleFilter_CountConsistency(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	now := time.Now().UTC()
	for i, stale := range []bool{false, false, false, true, true} {
		ctr := "ctr-" + string(rune('a'+i))
		wl := "deploy-" + string(rune('a'+i))
		insertRecommendationSetRow(t, ctx, pool, testutil.TestOrgID,
			wl, ctr, "short", stale, now)
	}
	require.NoError(t, model.RefreshOrgContainerKeys(ctx, pool, testutil.TestOrgID))

	tests := []struct {
		name        string
		queryParams map[string]interface{}
		wantCount   int
	}{
		{"default_excludes_stale", map[string]interface{}{"rs.stale = ?": false}, 3},
		{"only_stale", map[string]interface{}{"rs.stale = ?": true}, 2},
		{"both", map[string]interface{}{}, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			page, err := model.GetNativeRecommendations(
				testutil.TestOrgID, listoptions.ListOptions{Limit: 100},
				tt.queryParams, map[string][]string{"*": {}}, money.DefaultCurrency,
			)
			require.NoError(t, err)
			assert.Len(t, page.Results, tt.wantCount)
			assert.Equal(t, tt.wantCount, page.Count)
		})
	}
}

// TestGetNativeRecommendations_DetailExpansionScopesByOrgID is #840's
// regression (branch-review finding 1): the container-list detail expansion
// joined recommendation_sets through the CLUSTERS row's org — never
// rs.org_id — so org B's rows for a cluster UUID also registered by org A
// (cluster_uuid is not globally unique, migration 191) leaked into org A's
// expansion. The existing org-scope test covers single-record detail
// builders, not the list expansion: that is how the bug lived under a green
// suite.
func TestGetNativeRecommendations_DetailExpansionScopesByOrgID(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// Org B registers the SAME cluster UUID under its own tenant — the
	// schema permits it (the clusters unique key is tenant-scoped).
	orgB := testutil.TestOrgID + "-b"
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (2, $1) ON CONFLICT DO NOTHING`, orgB)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (2, $1, 'org-b-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	// Org A's real pipeline: digests -> recommendations -> org keys.
	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))
	require.NotEmpty(t, recs)
	first := recs[0]

	// Org B's row: the SAME cluster UUID and container identity, a term
	// org A's pipeline never produces, through the production writer. The
	// rogue_term key appearing in org A's result IS the leak —
	// unambiguous and order-independent (A's own long/performance rows
	// legitimately exist and must not be conflated with it).
	rogue := first
	rogue.OrgID = orgB
	rogue.Term = "rogue"
	rogue.Engine = "cost"
	rogue.RecCPURequestMC = 9000
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, []engine.ContainerRec{rogue}))

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, listoptions.ListOptions{Limit: 10}, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.NotEmpty(t, page.Results, "org A's own recommendation must be present (control)")

	for _, r := range page.Results {
		_, hasRogue := r.Recommendations["rogue_term"]
		assert.False(t, hasRogue,
			"org B's rogue_term variant must not appear in org A's list — the detail expansion must scope rs by org_id (#840)")
		short, hasShort := r.Recommendations["short_term"]
		if assert.True(t, hasShort, "org A's own short-term variant must be present (control)") {
			assert.NotNil(t, short.Cost, "org A's own cost-engine variant must be present (control)")
		}
	}
}

// TestGetNativeRecommendations_DetailFilterEligibility is #842's RED
// (branch-review finding 3): detail-only predicates applied AFTER
// pagination make counts and HasNext lie. Three identities sorted a, b, c —
// a carries only short-term rows, b and c only long-term. Filtering
// term=long with limit 1 must count 2, return b, and report HasNext (c
// remains); the baseline counts 3, selects key a, returns nothing, and
// reports HasNext=false while matches exist beyond the selected keys.
func TestGetNativeRecommendations_DetailFilterEligibility(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	var recs []engine.ContainerRec
	for _, spec := range []struct {
		ns   string
		term string
	}{
		{"ns-a", "short"},
		{"ns-b", "long"},
		{"ns-c", "long"},
	} {
		recs = append(recs, engine.ContainerRec{
			OrgID:           testutil.TestOrgID,
			ClusterUUID:     testutil.TestClusterUUID,
			Namespace:       spec.ns,
			Workload:        "web",
			WorkloadType:    testutil.TestWorkloadType,
			ContainerName:   "c0",
			Term:            spec.term,
			Engine:          "cost",
			RecCPURequestMC: 100,
		})
	}
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	queryParams := map[string]interface{}{
		"rs.stale = ?": false,
		"rs.term IN ?": []string{"long"},
	}
	opts := listoptions.ListOptions{
		Limit:    1,
		OrderBy:  "recommendation_sets.namespace",
		OrderHow: listoptions.OrderAsc,
	}
	page1, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)

	assert.Equal(t, 2, page1.Count,
		"the count must apply the term filter — only b and c carry long-term rows (#842)")
	require.Len(t, page1.Results, 1,
		"the page must select an ELIGIBLE key — b, not the nonmatching a (#842)")
	assert.Equal(t, "ns-b", page1.Results[0].Project)
	assert.True(t, page1.HasNext,
		"HasNext must be true — c's long-term row remains beyond the page (#842)")

	// The cursor continuation must reach c — the traversal does not end on
	// the nonmatching key.
	opts.HasCursor = true
	opts.AfterNamespace = page1.LastAnchor.Namespace
	opts.AfterWorkload = page1.LastAnchor.Workload
	opts.AfterWorkloadType = page1.LastAnchor.WorkloadType
	opts.AfterContainer = page1.LastAnchor.ContainerName
	opts.AfterContainerClusterUUID = page1.LastAnchor.ClusterUUID
	opts.AfterContainerSortPresent = true
	opts.AfterContainerSortValue = page1.LastAnchor.SortValue
	page2, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.Len(t, page2.Results, 1)
	assert.Equal(t, "ns-c", page2.Results[0].Project,
		"the cursor continuation must reach ns-c — eligibility must not truncate traversal (#842)")
	assert.False(t, page2.HasNext)
}

// TestGetNativeRecommendations_CategoryFilterWorks is #841's RED
// (branch-review finding 2): filter[category] is accepted by the API
// layer (utils.go builds "rs.category IN ?") but classified into NEITHER
// leg — the remapper logs "skipping unknown query key" and the filter is
// silently dropped. Two identities, one zombie-categorized and one not:
// the category filter must actually filter. The engine filter
// ("rs.engine IN ?") shares the defect on the container side.
func TestGetNativeRecommendations_CategoryFilterWorks(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// Two identities; the zombie-category is set post-write (the writer
	// takes Category via ContainerRec — check the field exists).
	zombie := engine.ContainerRec{
		OrgID:           testutil.TestOrgID,
		ClusterUUID:     testutil.TestClusterUUID,
		Namespace:       "ns-zombie",
		Workload:        "web",
		WorkloadType:    testutil.TestWorkloadType,
		ContainerName:   "c0",
		Term:            "short",
		Engine:          "cost",
		RecCPURequestMC: 100,
	}
	optimized := zombie
	optimized.Namespace = "ns-optimized"
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, []engine.ContainerRec{zombie, optimized}))

	// Mark one as zombie directly — the category classification is
	// engine-owned; the model test seeds the terminal state.
	_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET category = 'zombie' WHERE namespace = $1 AND org_id = $2`, "ns-zombie", testutil.TestOrgID)
	require.NoError(t, err)

	queryParams := map[string]interface{}{
		"rs.stale = ?":     false,
		"rs.category IN ?": []string{"zombie"},
	}
	opts := listoptions.ListOptions{Limit: 10, OrderBy: "recommendation_sets.namespace", OrderHow: listoptions.OrderAsc}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)

	assert.Equal(t, 1, page.Count,
		"the category filter must gate the count — only the zombie identity matches (#841)")
	require.Len(t, page.Results, 1,
		"the category filter must actually filter — baseline drops it silently (#841)")
	assert.Equal(t, "ns-zombie", page.Results[0].Project)
}

// TestGetNativeRecommendations_EngineFilterWorks is #841's container
// engine-filter RED: "rs.engine IN ?" is accepted but unclassified — the
// filter is silently dropped (the namespace side's ns.engine is already
// detail-only; the container side's is not).
func TestGetNativeRecommendations_EngineFilterWorks(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	cost := engine.ContainerRec{
		OrgID:           testutil.TestOrgID,
		ClusterUUID:     testutil.TestClusterUUID,
		Namespace:       "ns-a",
		Workload:        "web",
		WorkloadType:    testutil.TestWorkloadType,
		ContainerName:   "c0",
		Term:            "short",
		Engine:          "cost",
		RecCPURequestMC: 100,
	}
	perf := cost
	perf.Namespace = "ns-b"
	perf.Engine = "performance"
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, []engine.ContainerRec{cost, perf}))

	queryParams := map[string]interface{}{
		"rs.stale = ?":   false,
		"rs.engine IN ?": []string{"performance"},
	}
	opts := listoptions.ListOptions{Limit: 10, OrderBy: "recommendation_sets.namespace", OrderHow: listoptions.OrderAsc}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	assert.Equal(t, 1, page.Count, "the engine filter must gate the count (#841)")
	require.Len(t, page.Results, 1, "the engine filter must actually filter — baseline drops it (#841)")
	assert.Equal(t, "ns-b", page.Results[0].Project)
}

// TestGetNativeRecommendations_CompositeDetailFilterEligibility is #841's
// Scope-B RED (inherited from #842's review): the gpu_model_name
// OR-composite (handlers.go:370–381 — multiple placeholders, one flat
// value slice) errors with like_escape(record) in BOTH the detail query
// and the eligibility EXISTS on the baseline — a pre-existing production
// bug (stash-verified during #842's cycle). The binding fix distributes
// positional values across placeholders. The empty-match case pins the
// binding; the positive case pins the filtering.
func TestGetNativeRecommendations_CompositeDetailFilterEligibility(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	gpu := engine.ContainerRec{
		OrgID:           testutil.TestOrgID,
		ClusterUUID:     testutil.TestClusterUUID,
		Namespace:       "ns-gpu",
		Workload:        "web",
		WorkloadType:    testutil.TestWorkloadType,
		ContainerName:   "c0",
		Term:            "short",
		Engine:          "cost",
		RecCPURequestMC: 100,
	}
	plain := gpu
	plain.Namespace = "ns-plain"
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, []engine.ContainerRec{gpu, plain}))
	// GPU model is denormalized metadata (migration 000063) — seed the
	// terminal state directly, as with the category.
	_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET gpu_model_name = 'NVIDIA A100' WHERE namespace = $1 AND org_id = $2`, "ns-gpu", testutil.TestOrgID)
	require.NoError(t, err)

	compositeKey := "(rs.gpu_model_name ILIKE ? ESCAPE '\\' OR rs.gpu_model_name ILIKE ? ESCAPE '\\')"

	// Positive: values matching the seeded GPU model — the composite
	// filter must bind cleanly AND filter to the GPU identity.
	queryParams := map[string]interface{}{
		"rs.stale = ?": false,
		compositeKey:   []string{"%A100%", "%H100%"},
	}
	opts := listoptions.ListOptions{Limit: 10, OrderBy: "recommendation_sets.namespace", OrderHow: listoptions.OrderAsc}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err,
		"the composite detail predicate must bind cleanly — positional distribution across placeholders, never a record argument (#841)")
	_ = err
	assert.Equal(t, 1, page.Count, "the composite filter matching one identity must count 1 (#841)")
	require.Len(t, page.Results, 1)
	assert.Equal(t, "ns-gpu", page.Results[0].Project)

	// Empty-match: values matching nothing — count 0, no error.
	queryParams[compositeKey] = []string{"%zzz-no-such-a%", "%zzz-no-such-b%"}
	page, err = model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	assert.Equal(t, 0, page.Count, "the composite filter matching nothing must zero the count (#841)")
	assert.Empty(t, page.Results)
}

// TestGetNativeRecommendations_SplitRowEligibilityIsHonest is #841 review
// F1's regression: per-predicate EXISTSes could match DIFFERENT rows of
// the same identity — (engine=cost, category=zombie) and
// (engine=performance, category=optimized) satisfy engine=performance AND
// category=zombie across two rows while no single row does — counting the
// identity but returning no detail. A single EXISTS over all predicates
// requires the conjunction on ONE row, matching the detail query.
func TestGetNativeRecommendations_SplitRowEligibilityIsHonest(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// One identity with split predicates across two rows.
	var recs []engine.ContainerRec
	for _, spec := range []struct{ engine string }{
		{"cost"}, {"performance"},
	} {
		recs = append(recs, engine.ContainerRec{
			OrgID:           testutil.TestOrgID,
			ClusterUUID:     testutil.TestClusterUUID,
			Namespace:       "ns-split",
			Workload:        "web",
			WorkloadType:    testutil.TestWorkloadType,
			ContainerName:   "c0",
			Term:            "short",
			Engine:          spec.engine,
			RecCPURequestMC: 100,
		})
	}
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))
	_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET category = 'zombie' WHERE namespace = $1 AND org_id = $2 AND engine = 'cost'`, "ns-split", testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE recommendation_sets SET category = 'optimized' WHERE namespace = $1 AND org_id = $2 AND engine = 'performance'`, "ns-split", testutil.TestOrgID)
	require.NoError(t, err)

	// engine=performance AND category=zombie: no single row satisfies it.
	queryParams := map[string]interface{}{
		"rs.stale = ?":     false,
		"rs.engine IN ?":   []string{"performance"},
		"rs.category IN ?": []string{"zombie"},
	}
	opts := listoptions.ListOptions{Limit: 10, OrderBy: "recommendation_sets.namespace", OrderHow: listoptions.OrderAsc}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	assert.Equal(t, 0, page.Count,
		"split-row satisfaction must not count — the conjunction must hold on ONE row, as the detail query requires (#841 review F1)")
	assert.Empty(t, page.Results)

	// Control: engine=performance AND category=optimized — one row does.
	queryParams["rs.category IN ?"] = []string{"optimized"}
	page, err = model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	assert.Equal(t, 1, page.Count, "the single matching row must count (control)")
	require.Len(t, page.Results, 1)
	short := page.Results[0].Recommendations["short_term"]
	require.NotNil(t, short.Performance, "the performance-engine variant must be returned (control)")
}

// TestGetNativeRecommendations_VariationSortProductionTerms is #852's RED:
// the container's variation sort filter uses kruizeplugin term constants
// ("short_term") but the engine emits "short" — all 12 variation sorts
// match zero rows in production. (The namespace side's identical bug was
// fixed in #844.)
func TestGetNativeRecommendations_VariationSortProductionTerms(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// Production term values: "short" (not "short_term").
	var recs []engine.ContainerRec
	for _, spec := range []struct {
		ns  string
		eng string
	}{
		{"ns-low", "cost"}, {"ns-low", "performance"},
		{"ns-high", "cost"}, {"ns-high", "performance"},
	} {
		recs = append(recs, engine.ContainerRec{
			OrgID:           testutil.TestOrgID,
			ClusterUUID:     testutil.TestClusterUUID,
			Namespace:       spec.ns,
			Workload:        "web",
			WorkloadType:    testutil.TestWorkloadType,
			ContainerName:   "c0",
			Term:            "short",
			Engine:          spec.eng,
			RecCPURequestMC: 100,
		})
	}
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	// Variation values: cost rows carry the sort-defining values;
	// performance rows the opposite (the filter must select the cost row).
	_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET variation_cpu_request_pct = 50.0 WHERE namespace = 'ns-low' AND org_id = $1 AND engine = 'cost'`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE recommendation_sets SET variation_cpu_request_pct = 90.0 WHERE namespace = 'ns-high' AND org_id = $1 AND engine = 'cost'`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE recommendation_sets SET variation_cpu_request_pct = 90.0 WHERE namespace = 'ns-low' AND org_id = $1 AND engine = 'performance'`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE recommendation_sets SET variation_cpu_request_pct = 50.0 WHERE namespace = 'ns-high' AND org_id = $1 AND engine = 'performance'`, testutil.TestOrgID)
	require.NoError(t, err)

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	opts := listoptions.ListOptions{
		Limit:    10,
		OrderBy:  "recommendation_sets.cpu_variation_short_cost_pct",
		OrderHow: listoptions.OrderDesc,
	}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)
	require.NotEmpty(t, page.Results,
		"the container variation sort must find rows with production term values ('short') — the kruizeplugin constants ('short_term') match zero rows (#852)")
	assert.Equal(t, "ns-high", page.Results[0].Project,
		"the cost row's variation (90) must sort first — the filter selects the cost row (#852)")
}

// TestGetNativeRecommendations_VariationSortKeepsTermlessContainers is #996's
// RED: the variation alias pins a term/engine row, but the page query applied
// that pin as a WHERE on LEFT-JOINed recommendation_sets columns — NULL for a
// container without the pinned row, so the LEFT JOIN behaved as an inner join
// and the container vanished from every page while meta.count kept it.
// The sort value must instead be NULL and the container still be served.
func TestGetNativeRecommendations_VariationSortKeepsTermlessContainers(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	setupNativeListGormDB(t, pool)
	seedNativeListCluster(t, pool, testutil.TestClusterUUID, "test-cluster")

	// ns-unpinned has no short/cost row (the engine skips terms with
	// insufficient data); ns-pinned-a's sibling term carries a value that
	// would outrank both pinned containers if the selector read it.
	var recs []engine.ContainerRec
	for _, spec := range []struct{ ns, term string }{
		{"ns-pinned-a", "short"},
		{"ns-pinned-a", "long"},
		{"ns-pinned-b", "short"},
		{"ns-unpinned", "medium"},
	} {
		recs = append(recs, engine.ContainerRec{
			OrgID:           testutil.TestOrgID,
			ClusterUUID:     testutil.TestClusterUUID,
			Namespace:       spec.ns,
			Workload:        "web",
			WorkloadType:    testutil.TestWorkloadType,
			ContainerName:   "c0",
			Term:            spec.term,
			Engine:          "cost",
			RecCPURequestMC: 100,
		})
	}
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	setVariation := func(ns, term string, pct float64) {
		t.Helper()
		_, err := pool.Exec(ctx, `UPDATE recommendation_sets SET variation_cpu_request_pct = $1
			WHERE namespace = $2 AND org_id = $3 AND term = $4 AND engine = 'cost'`,
			pct, ns, testutil.TestOrgID, term)
		require.NoError(t, err)
	}
	setVariation("ns-pinned-a", "short", 50)
	setVariation("ns-pinned-a", "long", 90) // the alias does not name this row
	setVariation("ns-pinned-b", "short", 70)
	setVariation("ns-unpinned", "medium", 60)

	queryParams := map[string]interface{}{"rs.stale = ?": false}
	opts := listoptions.ListOptions{
		Limit:    10,
		OrderBy:  "recommendation_sets.cpu_variation_short_cost_pct",
		OrderHow: listoptions.OrderDesc,
	}
	page, err := model.GetNativeRecommendations(testutil.TestOrgID, opts, queryParams, map[string][]string{"*": {}}, money.DefaultCurrency)
	require.NoError(t, err)

	require.Equal(t, 3, page.Count, "the count keeps every container (control)")
	require.Len(t, page.Results, 3,
		"sorting by short-term variation must not drop the container that has no short/cost row — its sort value is NULL, not a reason to hide it (#996)")
	got := make([]string, 0, len(page.Results))
	for _, r := range page.Results {
		got = append(got, r.Project)
	}
	assert.Equal(t, []string{"ns-pinned-b", "ns-pinned-a", "ns-unpinned"}, got,
		"the short/cost values order the pinned containers (b 70, a 50); reading a's long sibling (90) would put a first, and the container without the pinned row must sort last on NULL (#996)")
	assert.False(t, page.HasNext)
}
