package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestPostBackfillGPUTimeslicing_AuthAndProcessing(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_DEV_TOKEN", "dev-token")

	e := echo.New()
	e.POST("/internal/backfill-gpu-timeslicing", api.PostBackfillGPUTimeslicing)

	t.Run("missing token returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id="+testutil.TestOrgID, nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("with dev token processes cluster", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=org-no-such-gpu-data", nil)
		req.Header.Set(echo.HeaderAuthorization, "Bearer dev-token")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		// Zero attempted clusters is job-level success, not partial (#1242):
		// completed, zero counts, and a JSON array (never null, never omitted).
		assert.JSONEq(t, `{
			"status": "completed",
			"org_id": "org-no-such-gpu-data",
			"orgs_processed": 0,
			"clusters_attempted": 0,
			"clusters_processed": 0,
			"failed_clusters": []
		}`, rec.Body.String())
	})
}

// TestPostBackfillGPUTimeslicing_ResponseContract pins the #1242 mapping from
// the engine result to the HTTP response: `partial` iff any attempted cluster
// failed, HTTP 200 for partial (per-cluster outcomes are body data, not a
// handler-level failure), `failed_clusters` always a JSON array, and no
// per-cluster error strings anywhere in the body. The runner seam injects
// deterministic outcomes; the 503/500 discovery classifications and the
// nil-pool 503 stay pinned by
// TestPostBackfillGPUTimeslicing_DistinguishesHandlerVisibleFailures.
func TestPostBackfillGPUTimeslicing_ResponseContract(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	config.ResetTagsForTest()
	t.Setenv("ROS_TAGS_DEV_TOKEN", "dev-token")

	e := echo.New()
	e.POST("/internal/backfill-gpu-timeslicing", api.PostBackfillGPUTimeslicing)

	post := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=org-contract&cluster_uuid="+testutil.TestClusterUUID, nil)
		req.Header.Set(echo.HeaderAuthorization, "Bearer dev-token")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	inject := func(t *testing.T, result engine.GPUTimeslicingBackfillResult) {
		t.Helper()
		restore := api.SetGPUTimeslicingBackfillRunnerForTest(
			func(context.Context, *pgxpool.Pool, string, string) (engine.GPUTimeslicingBackfillResult, error) {
				return result, nil
			})
		t.Cleanup(restore)
	}

	t.Run("all attempted clusters succeed maps completed", func(t *testing.T) {
		inject(t, engine.GPUTimeslicingBackfillResult{
			OrgsProcessed:     2,
			ClustersAttempted: 3,
			ClustersProcessed: 3,
			FailedClusters:    []engine.OrgCluster{},
		})

		rec := post(t)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{
			"status": "completed",
			"org_id": "org-contract",
			"cluster_uuid": "`+testutil.TestClusterUUID+`",
			"orgs_processed": 2,
			"clusters_attempted": 3,
			"clusters_processed": 3,
			"failed_clusters": []
		}`, rec.Body.String())
	})

	t.Run("some attempted clusters fail maps 200 partial with exact pairs", func(t *testing.T) {
		const failedUUID = "55555555-5555-5555-5555-555555555552"
		// Per-cluster failure detail lives in the engine's Warn logs; fabricate
		// a realistic one and pin that its text never reaches the response.
		const leakedDetail = "INJECTED-PER-CLUSTER-FAILURE-DETAIL"
		_ = fmt.Errorf("store GPU classifications: %s", leakedDetail)

		inject(t, engine.GPUTimeslicingBackfillResult{
			OrgsProcessed:     1,
			ClustersAttempted: 3,
			ClustersProcessed: 2,
			FailedClusters: []engine.OrgCluster{
				{OrgID: "org-contract", ClusterUUID: failedUUID},
			},
		})

		rec := post(t)
		// Partial is job-level success: 200, never a 5xx (#1242).
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{
			"status": "partial",
			"org_id": "org-contract",
			"cluster_uuid": "`+testutil.TestClusterUUID+`",
			"orgs_processed": 1,
			"clusters_attempted": 3,
			"clusters_processed": 2,
			"failed_clusters": [
				{"org_id": "org-contract", "cluster_uuid": "`+failedUUID+`"}
			]
		}`, rec.Body.String())
		assert.NotContains(t, rec.Body.String(), leakedDetail,
			"per-cluster failure detail must stay in the Warn logs, not the response")
	})

	t.Run("all attempted clusters fail maps 200 partial with processed zero", func(t *testing.T) {
		inject(t, engine.GPUTimeslicingBackfillResult{
			OrgsProcessed:     1,
			ClustersAttempted: 2,
			ClustersProcessed: 0,
			FailedClusters: []engine.OrgCluster{
				{OrgID: "org-contract", ClusterUUID: "66666666-6666-6666-6666-666666666661"},
				{OrgID: "org-contract", ClusterUUID: "66666666-6666-6666-6666-666666666662"},
			},
		})

		rec := post(t)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{
			"status": "partial",
			"org_id": "org-contract",
			"cluster_uuid": "`+testutil.TestClusterUUID+`",
			"orgs_processed": 1,
			"clusters_attempted": 2,
			"clusters_processed": 0,
			"failed_clusters": [
				{"org_id": "org-contract", "cluster_uuid": "66666666-6666-6666-6666-666666666661"},
				{"org_id": "org-contract", "cluster_uuid": "66666666-6666-6666-6666-666666666662"}
			]
		}`, rec.Body.String())
	})

	t.Run("nil failed slice still emits an empty array", func(t *testing.T) {
		// The engine contract promises a non-nil FailedClusters, but the wire
		// contract ("[]", never null) is defended at the mapping, not
		// delegated: a nil slice must not serialize as null.
		inject(t, engine.GPUTimeslicingBackfillResult{
			OrgsProcessed:     1,
			ClustersAttempted: 1,
			ClustersProcessed: 1,
			FailedClusters:    nil,
		})

		rec := post(t)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"failed_clusters":[]`,
			"a nil failed list must marshal as [], never null or omitted")
	})
}

// TestPostBackfillGPUTimeslicing_DisabledPluginReturns404 pins the plugin
// gate's response shape: 404 before any auth or DB access.
func TestPostBackfillGPUTimeslicing_DisabledPluginReturns404(t *testing.T) {
	// Registered before Setenv so the cache reset runs after the env restore
	// (cleanups are LIFO): the next test re-reads a clean environment.
	t.Cleanup(func() {
		config.ResetForTest()
		_ = config.GetConfig()
	})
	t.Setenv("ROS_ENABLED_PLUGINS", "container")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	e.POST("/internal/backfill-gpu-timeslicing", api.PostBackfillGPUTimeslicing)

	req := httptest.NewRequest(http.MethodPost,
		"/internal/backfill-gpu-timeslicing?org_id="+testutil.TestOrgID, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"status": "not_found", "message": "gpu plugin is disabled"}`, rec.Body.String())
}
