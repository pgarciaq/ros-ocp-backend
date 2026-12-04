package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedFallbackGPUNode seeds one node × GPU model whose three containers sit at
// smAvg. Replicas — and therefore savings — follow the peak utilization, so two
// nodes seeded at different utilization earn different sums.
func seedFallbackGPUNode(t *testing.T, pool *pgxpool.Pool, start time.Time, nodeName string, smAvg float64) {
	t.Helper()
	const days = 7
	containers := []string{"worker-a", "worker-b", "worker-c"}
	for _, container := range containers {
		// The digest's unique key does not include node_name, so a per-node
		// container name is what keeps two nodes' fixtures from collapsing.
		name := nodeName + "-" + container
		for i := 0; i < days; i++ {
			testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
				OrgID:               testutil.TestOrgID,
				IntervalStart:       start.AddDate(0, 0, i),
				ClusterUUID:         testutil.TestClusterUUID,
				Namespace:           "ml-team",
				Workload:            nodeName,
				WorkloadType:        "deployment",
				ContainerName:       name,
				GPUModelName:        "NVIDIA T4",
				NodeName:            nodeName,
				FBUsageMinMiB:       500,
				FBUsageMaxMiB:       2000,
				FBUsageAvgMiB:       1200,
				TensorPipeActiveMin: 0.01,
				TensorPipeActiveMax: 0.10,
				TensorPipeActiveAvg: 0.05,
				DRAMActiveMin:       0.02,
				DRAMActiveMax:       0.08,
				DRAMActiveAvg:       0.05,
				SMActiveMin:         smAvg - 0.03,
				SMActiveMax:         smAvg + 0.05,
				SMActiveAvg:         smAvg,
			})
		}
	}
}

func nodeGPUSavingsUSD(t *testing.T, rec model.NodeGPURecommendation) float64 {
	t.Helper()
	require.NotNil(t, rec.EstimatedMonthlySavings, "row %s carries no savings", rec.NodeName)
	v, err := strconv.ParseFloat(rec.EstimatedMonthlySavings.Value, 64)
	require.NoError(t, err)
	return v
}

// #1111: the compute-at-read fallback used to answer 400 for the savings key the
// GPU time-slicing table advertises ("cannot be paginated at scale"), so the
// header replaced the list with its error state. The fallback now orders the
// computed rows in Go.
//
// The fixture is adversarial to the triple scan's own order: the node that earns
// more ("zeta", lower utilization → more replicas → larger saving) sorts after
// the cheaper one alphabetically, so a list left in node_name order fails.
func TestGetNodeRecommendations_SortBySavingsOnComputeFallback(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'gpu-fallback-sort', 'src-gfs', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	api.InstallGPURateForTest(t, 1000)

	start := testutil.RecentStart()
	// replicas = int(1 / peak SM): 0.20 → 5 → $800; 0.05 → 8 (cap) → $875.
	seedFallbackGPUNode(t, pool, start, "alpha-gpu-worker", 0.20)
	seedFallbackGPUNode(t, pool, start, "zeta-gpu-worker", 0.05)

	app := setupNodeRecsEcho()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?order_by=estimated_monthly_savings&order_how=desc&limit=10", nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp model.NodeRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.GreaterOrEqual(t, len(resp.Data), 2, "need both nodes to observe the order")

	names := make([]string, 0, len(resp.Data))
	values := make([]float64, 0, len(resp.Data))
	for _, row := range resp.Data {
		names = append(names, row.NodeName)
		values = append(values, nodeGPUSavingsUSD(t, row))
	}
	for i := 1; i < len(values); i++ {
		assert.GreaterOrEqual(t, values[i-1], values[i],
			"order_by=estimated_monthly_savings desc must be non-increasing, got %v for %v", values, names)
	}
	assert.Equal(t, "zeta-gpu-worker", names[0],
		"the higher-saving node must lead a desc savings sort; node_name order would put alpha first (got %v)", names)
	assert.Greater(t, values[0], values[len(values)-1],
		"the fixture must produce distinct savings, otherwise the order is the tiebreak and proves nothing: %v", values)
}

// #1111 cursor leg: the savings sort must keep `after` honest across pages.
// Counts and node multiset are asserted against the unpaged list so a cursor
// that silently collapsed to its tie-break cannot pass.
func TestGetNodeRecommendations_SavingsSortCursorWalksPages(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'gpu-fallback-cursor', 'src-gfc', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	api.InstallGPURateForTest(t, 1000)

	start := testutil.RecentStart()
	seedFallbackGPUNode(t, pool, start, "alpha-gpu-worker", 0.20)
	seedFallbackGPUNode(t, pool, start, "zeta-gpu-worker", 0.05)

	app := setupNodeRecsEcho()
	get := func(query string) model.NodeRecommendationListResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/gpu/timeslicing?"+query, nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp model.NodeRecommendationListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp
	}

	all := get("order_by=estimated_monthly_savings&order_how=desc&limit=10")
	require.GreaterOrEqual(t, len(all.Data), 2)

	var walked []string
	query := "order_by=estimated_monthly_savings&order_how=desc&limit=1"
	for page := 0; page <= len(all.Data); page++ {
		resp := get(query)
		for _, row := range resp.Data {
			walked = append(walked, row.NodeName)
		}
		if resp.Meta.NextCursor == "" {
			break
		}
		query = fmt.Sprintf("order_by=estimated_monthly_savings&order_how=desc&limit=1&after=%s", resp.Meta.NextCursor)
	}

	var want []string
	for _, row := range all.Data {
		want = append(want, row.NodeName)
	}
	assert.Equal(t, want, walked, "cursor-walked savings order must match the unpaged savings order")
}
