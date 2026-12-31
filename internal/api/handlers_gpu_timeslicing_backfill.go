package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// runGPUTimeslicingBackfill is the engine entry PostBackfillGPUTimeslicing
// calls. It is a package-level variable so handler tests can substitute
// deterministic per-cluster outcomes (#1242) — the same seam idea as the
// engine's injectable per-cluster runner, one level up, because the shared
// integration DB cannot produce a deterministic one-succeeds-one-fails
// fixture without mutating DDL other tests depend on.
var runGPUTimeslicingBackfill = engine.BackfillNodeGPUTimeslicingRecs

// SetGPUTimeslicingBackfillRunnerForTest substitutes the engine backfill
// entry the handler invokes and returns the restore function. Test-only.
func SetGPUTimeslicingBackfillRunnerForTest(
	fn func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (engine.GPUTimeslicingBackfillResult, error),
) (restore func()) {
	prev := runGPUTimeslicingBackfill
	runGPUTimeslicingBackfill = fn
	return func() { runGPUTimeslicingBackfill = prev }
}

// BackfillGPUTimeslicingResponse acknowledges a GPU time-slicing backfill
// job. Per #1242, a run in which any attempted cluster failed answers 200
// with status `partial` and the failed org/cluster pairs; `failed_clusters`
// is always a JSON array (empty on success) and never carries error strings
// — per-cluster failure detail stays in the engine's Warn logs.
type BackfillGPUTimeslicingResponse struct {
	Status            string              `json:"status"`
	OrgID             string              `json:"org_id,omitempty"`
	ClusterUUID       string              `json:"cluster_uuid,omitempty"`
	OrgsProcessed     int                 `json:"orgs_processed"`
	ClustersAttempted int                 `json:"clusters_attempted"`
	ClustersProcessed int                 `json:"clusters_processed"`
	FailedClusters    []engine.OrgCluster `json:"failed_clusters"`
}

// PostBackfillGPUTimeslicing triggers recomputation and persistence of node GPU
// time-slicing recommendations. Query params: org_id (optional), cluster_uuid (optional).
// Requires a valid service account bearer token (same auth as tag sync).
func PostBackfillGPUTimeslicing(c echo.Context) error {
	if !plugin.EnabledFor("gpu") {
		return c.JSON(http.StatusNotFound, echo.Map{
			"status":  "not_found",
			"message": "gpu plugin is disabled",
		})
	}

	saName, authErr := authenticateInternalCaller(c)
	if authErr != nil {
		return c.JSON(http.StatusUnauthorized, echo.Map{
			"status":  "unauthorized",
			"message": "invalid or missing service account token",
		})
	}

	orgID := strings.TrimSpace(c.QueryParam("org_id"))
	clusterUUID := strings.TrimSpace(c.QueryParam("cluster_uuid"))
	if orgID != "" {
		if orgErr := validateInternalOrgTarget(orgID); orgErr != nil {
			return orgErr
		}
	}

	pool := database.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	auditInternalEndpoint(c, "POST /internal/backfill-gpu-timeslicing", orgID, saName, "backfill_gpu_timeslicing")

	ctx := c.Request().Context()
	result, err := runGPUTimeslicingBackfill(ctx, pool, orgID, clusterUUID)
	if err != nil {
		if dependencyUnavailable(err) {
			requestLogger(c, orgID).WithError(err).Error("GPU time-slicing backfill dependency failure")
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "database connection unavailable",
			})
		}
		// #1252: the specific error reaches the operator log in both legs.
		// DB-family errors answer with a fixed generic message (driver
		// chains can carry connection detail — the #1233 activation rule);
		// non-DB errors keep koku's wrapped pattern for the trusted caller.
		requestLogger(c, orgID).WithError(err).Error("GPU time-slicing backfill failed")
		if dbFamilyError(err) {
			return c.JSON(http.StatusInternalServerError, echo.Map{
				"status":  "error",
				"message": "internal error while processing the request",
			})
		}
		return c.JSON(http.StatusInternalServerError, echo.Map{
			"status":  "error",
			"message": fmt.Sprintf("GPU time-slicing backfill failed: %v", err),
		})
	}

	// Per-cluster failures are body data, not a handler-level failure (#1242):
	// any failed attempted cluster downgrades status to `partial`, still 200.
	// A zero-attempted run has no failures and stays `completed`.
	status := "completed"
	if len(result.FailedClusters) > 0 {
		status = "partial"
	}
	failedClusters := result.FailedClusters
	if failedClusters == nil {
		// The engine contract promises non-nil, but the wire contract ("[]",
		// never null) is defended here, not delegated.
		failedClusters = []engine.OrgCluster{}
	}

	return c.JSON(http.StatusOK, BackfillGPUTimeslicingResponse{
		Status:            status,
		OrgID:             orgID,
		ClusterUUID:       clusterUUID,
		OrgsProcessed:     result.OrgsProcessed,
		ClustersAttempted: result.ClustersAttempted,
		ClustersProcessed: result.ClustersProcessed,
		FailedClusters:    failedClusters,
	})
}
