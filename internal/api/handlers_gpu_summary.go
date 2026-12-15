package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/sirupsen/logrus"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

const gpuSummaryAPIBase = "/api/cost-management/v1/recommendations/openshift/gpu"

// GetGPUSummary handles GET /recommendations/openshift/gpu.
// Returns lightweight counts for MIG vs time-slicing strategies and GPU digest coverage stats.
func GetGPUSummary(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgIDStr := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgIDStr)

	pool := database.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()
	now := time.Now().UTC()

	terms, err := engine.LoadTermConfigCached(ctx, pool, orgIDStr, "gpu")
	if err != nil {
		hlog.Warnf("GetGPUSummary: load term config failed: %v", err)
		terms = engine.DefaultTermsForPlugin("gpu")
	}
	start := now.AddDate(0, 0, -engine.MaxWindowDays(terms, 30))

	clusterUUIDs, err := getClustersForOrg(ctx, orgIDStr)
	if err != nil {
		hlog.Errorf("GetGPUSummary: failed to get clusters: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to resolve clusters for organization",
		})
	}
	clusterUUIDs = filterClustersByRBAC(clusterUUIDs, userPerms)

	var tsCount int
	hasPersisted, persistErr := orgHasPersistedNodeGPUTimeslicingRecs(ctx, pool, orgIDStr)
	if persistErr != nil {
		hlog.Warnf("GetGPUSummary: persisted table check failed: %v", persistErr)
	}
	if hasPersisted {
		tsCount, err = countPersistedNodeGPUTimeslicingRecs(ctx, pool, orgIDStr, clusterUUIDs, userPerms)
		if err != nil {
			hlog.Errorf("GetGPUSummary: persisted timeslicing count failed: %v", err)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to load GPU summary",
			})
		}
	} else {
		tsCount, err = engine.CountNodeGPUTriples(ctx, pool, orgIDStr, clusterUUIDs, start, now, now, nil, nil, "")
		if err != nil {
			hlog.Errorf("GetGPUSummary: timeslicing triple count failed: %v", err)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to load GPU summary",
			})
		}
	}

	clustersWithGPU, totalTriples, err := engine.CountOrgGPUInventory(ctx, pool, orgIDStr, clusterUUIDs)
	if err != nil {
		hlog.Errorf("GetGPUSummary: cluster GPU stats failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to load GPU summary",
		})
	}

	migCount, migErr := gpuMIGCountForSummary(ctx, pool, orgIDStr, clusterUUIDs, userPerms, terms, start, now, hlog)
	if migErr != nil {
		hlog.Errorf("GetGPUSummary: persisted MIG count failed: %v", migErr)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to load GPU summary",
		})
	}

	resp := model.GPUSummaryResponse{
		MIG: model.GPUStrategySummary{
			Count: migCount,
			Link:  gpuSummaryAPIBase + "/mig",
		},
		Timeslicing: model.GPUStrategySummary{
			Count: tsCount,
			Link:  gpuSummaryAPIBase + "/timeslicing",
		},
		TotalGPUsAnalyzed:   totalTriples,
		ClustersWithGPUData: clustersWithGPU,
	}
	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, resp)
}

// gpuMIGCountForSummary mirrors the time-slicing switch above: when persisted
// MIG rows exist, count what /gpu/mig serves instead of re-deriving the count
// from the digest tables (#1126). The two tables age out on different keys —
// digests by usage-month partition, persisted recommendations by write
// timestamp (last_reported) — so the digest set empties first for windows the
// engine recomputed, and a digest-derived count falls to zero while the list
// still serves rows.
func gpuMIGCountForSummary(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	clusterUUIDs []string,
	userPerms map[string][]string,
	terms []engine.TermConfig,
	start, now time.Time,
	hlog *logrus.Entry,
) (int, error) {
	hasPersisted, err := orgHasPersistedGPUMIGRecs(ctx, pool, orgID)
	if err != nil {
		hlog.Warnf("GetGPUSummary: persisted MIG table check failed: %v", err)
	}
	if hasPersisted {
		return countPersistedGPUMIGRecs(ctx, pool, orgID, clusterUUIDs, userPerms)
	}
	return countMIGRecommendationsForSummary(ctx, pool, orgID, clusterUUIDs, userPerms, terms, start, now), nil
}

func countMIGRecommendationsForSummary(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID string,
	clusterUUIDs []string,
	userPerms map[string][]string,
	terms []engine.TermConfig,
	start, now time.Time,
) int {
	n := 0
	for _, clusterUUID := range clusterUUIDs {
		gpuRecs, nodeMap, _, err := engine.QueryGPURecommendations(ctx, pool, orgID, clusterUUID, start, now, terms, nil)
		if err != nil || gpuRecs == nil {
			continue
		}
		for key, recs := range gpuRecs {
			nodeName := nodeMap[key]
			for _, rec := range recs {
				if rec == nil || !rec.HasMIGRecommendation() {
					continue
				}
				if !gpuMIGEntryRBACVisible(nodeName, userPerms) {
					continue
				}
				n++
			}
		}
	}
	return n
}
