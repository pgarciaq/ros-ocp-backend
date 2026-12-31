package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costgroups"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

type internalFaultPools struct {
	good   *pgxpool.Pool
	dead   *pgxpool.Pool
	badSQL *pgxpool.Pool
}

// setupInternalFaultPools gives each route a real pgx pool for each failure
// class. The dead pool produces a pgconn.ConnectError wrapping a net.Error;
// badSQL connects successfully but its unqualified relation lookups fail with
// SQLSTATE 42P01, a non-dependency error.
func setupInternalFaultPools(t *testing.T, tagsSource string) internalFaultPools {
	t.Helper()

	good := testutil.SetupTestDB(t)

	// This cleanup is registered before t.Setenv below, so environment
	// restoration runs first and the config reset sees the restored values.
	t.Cleanup(func() {
		database.SetForceTestPool(good)
		tags.ResetProviderForTest()
		config.ResetTagsForTest()
	})

	t.Setenv("ROS_TAGS_ENABLED", "true")
	t.Setenv("ROS_TAGS_SOURCE", tagsSource)
	t.Setenv("ROS_TAGS_DEV_TOKEN", "dev-token")
	t.Setenv("ROS_INTERNAL_TAGS_AUTH_REQUIRED", "true")
	t.Setenv("ROS_INTERNAL_ALLOWED_ORGS", "")
	config.ResetTagsForTest()
	tags.ResetProviderForTest()

	dead, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db?connect_timeout=1")
	require.NoError(t, err)
	t.Cleanup(dead.Close)

	badCfg := good.Config().Copy()
	if badCfg.ConnConfig.RuntimeParams == nil {
		badCfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	badCfg.ConnConfig.RuntimeParams["search_path"] = "missing_schema_1197"
	badSQL, err := pgxpool.NewWithConfig(context.Background(), badCfg)
	require.NoError(t, err)
	t.Cleanup(badSQL.Close)

	return internalFaultPools{good: good, dead: dead, badSQL: badSQL}
}

func serveInternalRequest(e *echo.Echo, method, target string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	req.Header.Set(echo.HeaderAuthorization, "Bearer dev-token")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func requireInternalJSONError(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantMessage string) {
	t.Helper()
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())

	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	require.Len(t, body, 2, "error body must contain exactly status and message: %s", rec.Body.String())
	assert.Equal(t, "error", body["status"])
	assert.Equal(t, wantMessage, body["message"])
}

// TestGetTagsStatus_DBReadDistinguishesDependencyFromNonDependencyFailures
// pins the first of the two independent reads in GetTagsStatus. A dead pool
// must be retryable; a missing tenant schema is a real SQL/configuration
// failure and must remain 500.
func TestGetTagsStatus_DBReadDistinguishesDependencyFromNonDependencyFailures(t *testing.T) {
	pools := setupInternalFaultPools(t, "db")
	e := echo.New()
	e.GET("/internal/tags/status", api.GetTagsStatus)

	t.Run("dependency failure answers 503", func(t *testing.T) {
		database.SetForceTestPool(pools.dead)
		tags.ResetProviderForTest()

		rec := serveInternalRequest(e, http.MethodGet,
			"/internal/tags/status?org_id="+testutil.TestOrgID, nil)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "failed to read tag status")
	})

	t.Run("non-dependency SQL failure answers 500", func(t *testing.T) {
		database.SetForceTestPool(pools.good)
		tags.ResetProviderForTest()

		rec := serveInternalRequest(e, http.MethodGet,
			"/internal/tags/status?org_id=99999999", nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to read tag status")
	})

	t.Run("nil provider configuration remains 500", func(t *testing.T) {
		restore := database.SuspendForceTestPool()
		t.Cleanup(restore)
		tags.ResetProviderForTest()
		t.Cleanup(tags.ResetProviderForTest)

		rec := serveInternalRequest(e, http.MethodGet,
			"/internal/tags/status?org_id="+testutil.TestOrgID, nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to read tag status")
	})
}

// TestGetTagsStatus_SyncReadDistinguishesDependencyFromNonDependencyFailures
// pins the second read in GetTagsStatus. Priming the provider on the healthy
// pool lets the catalog read succeed, so only GetSyncStatus sees the failing
// pool. A blanket all-500 implementation fails the first case; a blanket
// all-503 conversion fails the second.
func TestGetTagsStatus_SyncReadDistinguishesDependencyFromNonDependencyFailures(t *testing.T) {
	pools := setupInternalFaultPools(t, "api")
	e := echo.New()
	e.GET("/internal/tags/status", api.GetTagsStatus)

	primeCatalogProvider := func(t *testing.T) {
		t.Helper()
		database.SetForceTestPool(pools.good)
		tags.ResetProviderForTest()
		_ = tags.GetProvider()
	}

	t.Run("dependency failure answers 503", func(t *testing.T) {
		primeCatalogProvider(t)
		database.SetForceTestPool(pools.dead)

		rec := serveInternalRequest(e, http.MethodGet,
			"/internal/tags/status?org_id="+testutil.TestOrgID, nil)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "failed to read tag sync status")
	})

	t.Run("non-dependency SQL failure answers 500", func(t *testing.T) {
		primeCatalogProvider(t)
		database.SetForceTestPool(pools.badSQL)

		rec := serveInternalRequest(e, http.MethodGet,
			"/internal/tags/status?org_id="+testutil.TestOrgID, nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to read tag sync status")
	})

	t.Run("nil sync service configuration remains 500", func(t *testing.T) {
		primeCatalogProvider(t)
		restore := database.SuspendForceTestPool()
		t.Cleanup(restore)

		rec := serveInternalRequest(e, http.MethodGet,
			"/internal/tags/status?org_id="+testutil.TestOrgID, nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to read tag sync status")
	})
}

func TestPostTagsSync_DistinguishesDependencyFromNonDependencyFailures(t *testing.T) {
	pools := setupInternalFaultPools(t, "api")
	e := echo.New()
	e.POST("/internal/tags/sync", api.PostTagsSync)

	body, err := json.Marshal(tags.SyncRequest{
		OrgID:    testutil.TestOrgID,
		SyncedAt: "2026-05-25T12:00:00Z",
		TagKeys: []tags.TagKeyCatalog{
			{Key: "environment", Values: []string{"prod"}},
		},
		NamespaceTags: []tags.NamespaceTags{
			{
				ClusterUUID: testutil.TestClusterUUID,
				Namespace:   "ns",
				Tags:        map[string]tags.TagValue{"environment": {"prod"}},
			},
		},
	})
	require.NoError(t, err)

	t.Run("dependency failure answers 503", func(t *testing.T) {
		database.SetForceTestPool(pools.dead)

		rec := serveInternalRequest(e, http.MethodPost, "/internal/tags/sync", body)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "failed to sync tags")
	})

	t.Run("non-dependency SQL failure answers 500", func(t *testing.T) {
		database.SetForceTestPool(pools.badSQL)

		rec := serveInternalRequest(e, http.MethodPost, "/internal/tags/sync", body)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to sync tags")
	})

	t.Run("nil sync service configuration remains 500", func(t *testing.T) {
		restore := database.SuspendForceTestPool()
		t.Cleanup(restore)

		rec := serveInternalRequest(e, http.MethodPost, "/internal/tags/sync", body)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to sync tags")
	})
}

func TestPostCostGroupsSync_DistinguishesDependencyFromNonDependencyFailures(t *testing.T) {
	pools := setupInternalFaultPools(t, "db")
	e := echo.New()
	e.POST("/internal/cost-groups/sync", api.PostCostGroupsSync)

	body, err := json.Marshal(costgroups.SyncRequest{
		OrgID:    testutil.TestOrgID,
		SyncedAt: "2026-10-07T12:00:00Z",
		Entries:  []costgroups.SyncEntry{{Namespace: "acme-team"}},
	})
	require.NoError(t, err)

	t.Run("dependency failure answers 503", func(t *testing.T) {
		database.SetForceTestPool(pools.dead)

		rec := serveInternalRequest(e, http.MethodPost, "/internal/cost-groups/sync", body)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "failed to sync cost groups")
	})

	t.Run("non-dependency SQL failure answers 500", func(t *testing.T) {
		database.SetForceTestPool(pools.badSQL)

		rec := serveInternalRequest(e, http.MethodPost, "/internal/cost-groups/sync", body)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to sync cost groups")
	})

	t.Run("nil sync service configuration remains 500", func(t *testing.T) {
		restore := database.SuspendForceTestPool()
		t.Cleanup(restore)

		rec := serveInternalRequest(e, http.MethodPost, "/internal/cost-groups/sync", body)
		requireInternalJSONError(t, rec, http.StatusInternalServerError, "failed to sync cost groups")
	})
}

func TestPostBackfillGPUTimeslicing_DistinguishesHandlerVisibleFailures(t *testing.T) {
	pools := setupInternalFaultPools(t, "db")
	e := echo.New()
	e.POST("/internal/backfill-gpu-timeslicing", api.PostBackfillGPUTimeslicing)

	t.Run("cluster discovery dependency failure answers 503 and logs cause", func(t *testing.T) {
		var logs bytes.Buffer
		prev := logging.GetLogger().Logger.Out
		if prev == nil {
			prev = os.Stderr
		}
		logging.SetOutput(&logs)
		t.Cleanup(func() { logging.SetOutput(prev) })
		database.SetForceTestPool(pools.dead)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=7654321", nil)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "database connection unavailable")
		assert.Contains(t, logs.String(), "GPU time-slicing backfill dependency failure")
		assert.Contains(t, logs.String(), "connection refused")
	})

	t.Run("cluster discovery non-dependency SQL failure answers 500 generic", func(t *testing.T) {
		database.SetForceTestPool(pools.badSQL)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=7654321", nil)
		// SQL errors are DB-family (#1252): the body stays generic; the
		// SQLSTATE and schema detail live in the operator log only.
		requireInternalJSONError(t, rec, http.StatusInternalServerError,
			"internal error while processing the request")
	})

	t.Run("org discovery non-dependency SQL failure answers 500 generic", func(t *testing.T) {
		database.SetForceTestPool(pools.badSQL)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing", nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError,
			"internal error while processing the request")
	})

	t.Run("non-DB failure answers 500 with the operation-prefixed cause", func(t *testing.T) {
		// Caller cancellation is deliberately not a dependency outage
		// (dependencyUnavailable), and it is not DB-family: the wrapped
		// leg surfaces the operation and the cause (koku #6521-style),
		// while the specific error is also logged.
		database.SetForceTestPool(pools.good)
		restore := api.SetGPUTimeslicingBackfillRunnerForTest(
			func(context.Context, *pgxpool.Pool, string, string) (engine.GPUTimeslicingBackfillResult, error) {
				return engine.GPUTimeslicingBackfillResult{}, context.Canceled
			})
		t.Cleanup(restore)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=7654321", nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError,
			"GPU time-slicing backfill failed: context canceled")
	})

	t.Run("non-DB failure logs the specific error before the generic shape is chosen", func(t *testing.T) {
		var logs bytes.Buffer
		prev := logging.GetLogger().Logger.Out
		if prev == nil {
			prev = os.Stderr
		}
		logging.SetOutput(&logs)
		t.Cleanup(func() { logging.SetOutput(prev) })
		database.SetForceTestPool(pools.good)
		restore := api.SetGPUTimeslicingBackfillRunnerForTest(
			func(context.Context, *pgxpool.Pool, string, string) (engine.GPUTimeslicingBackfillResult, error) {
				return engine.GPUTimeslicingBackfillResult{}, context.Canceled
			})
		t.Cleanup(restore)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=7654321", nil)
		requireInternalJSONError(t, rec, http.StatusInternalServerError,
			"GPU time-slicing backfill failed: context canceled")
		assert.Contains(t, logs.String(), "GPU time-slicing backfill failed")
	})

	t.Run("org discovery dependency failure answers 503", func(t *testing.T) {
		database.SetForceTestPool(pools.dead)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing", nil)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "database connection unavailable")
	})

	t.Run("nil pool keeps the existing 503", func(t *testing.T) {
		restore := database.SuspendForceTestPool()
		t.Cleanup(restore)

		rec := serveInternalRequest(e, http.MethodPost,
			"/internal/backfill-gpu-timeslicing?org_id=7654321", nil)
		requireInternalJSONError(t, rec, http.StatusServiceUnavailable, "database connection unavailable")
	})
}
