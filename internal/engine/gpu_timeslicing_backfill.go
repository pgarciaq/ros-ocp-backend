package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// OrgCluster identifies one org/cluster pair targeted by the GPU
// time-slicing backfill.
type OrgCluster struct {
	OrgID       string `json:"org_id"`
	ClusterUUID string `json:"cluster_uuid"`
}

// GPUTimeslicingBackfillResult reports per-cluster outcomes of a GPU
// time-slicing backfill run (#1242). ClustersAttempted counts every cluster
// the loop tried; ClustersProcessed counts only successes (a failed cluster
// is never also counted processed). FailedClusters is always non-nil (empty
// when nothing failed) and never carries error strings — failure detail
// stays in the per-cluster Warn logs.
type GPUTimeslicingBackfillResult struct {
	OrgsProcessed     int          `json:"orgs_processed"`
	ClustersAttempted int          `json:"clusters_attempted"`
	ClustersProcessed int          `json:"clusters_processed"`
	FailedClusters    []OrgCluster `json:"failed_clusters"`
}

// gpuTimeslicingClusterRunner runs the backfill for a single org/cluster
// pair. It is the seam backfillNodeGPUTimeslicingRecsWithRun accepts so tests
// can inject deterministic per-cluster outcomes.
type gpuTimeslicingClusterRunner func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error

// BackfillNodeGPUTimeslicingRecs recomputes and persists node GPU time-slicing
// recommendations for matching org/cluster pairs. When orgID is empty, all orgs
// in rh_accounts are processed. Returns a GPUTimeslicingBackfillResult with
// org/cluster counts and the org/cluster pairs whose backfill failed.
func BackfillNodeGPUTimeslicingRecs(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (GPUTimeslicingBackfillResult, error) {
	return backfillNodeGPUTimeslicingRecsWithRun(ctx, pool, orgID, clusterUUID, backfillGPUTimeslicingCluster)
}

func backfillNodeGPUTimeslicingRecsWithRun(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, runCluster gpuTimeslicingClusterRunner) (GPUTimeslicingBackfillResult, error) {
	result := GPUTimeslicingBackfillResult{FailedClusters: []OrgCluster{}}
	if pool == nil {
		return result, fmt.Errorf("database pool is nil")
	}
	if !plugin.EnabledFor("gpu") {
		return result, fmt.Errorf("gpu plugin is disabled")
	}

	orgIDs, err := listOrgIDsForGPUTimeslicingBackfill(ctx, pool, orgID)
	if err != nil {
		return result, err
	}
	if len(orgIDs) == 0 {
		return result, nil
	}

	for _, oid := range orgIDs {
		clusters, listErr := listClustersForGPUTimeslicingBackfill(ctx, pool, oid, clusterUUID)
		if listErr != nil {
			return result, listErr
		}
		if len(clusters) == 0 {
			continue
		}
		result.OrgsProcessed++

		for _, cu := range clusters {
			result.ClustersAttempted++
			if runErr := runCluster(ctx, pool, oid, cu); runErr != nil {
				logging.ForOrg(oid, cu).Warnf("GPU time-slicing backfill failed: %v", runErr)
				metrics.IncGPUTimeslicingBackfillCluster("failed")
				result.FailedClusters = append(result.FailedClusters, OrgCluster{OrgID: oid, ClusterUUID: cu})
				continue
			}
			metrics.IncGPUTimeslicingBackfillCluster("succeeded")
			result.ClustersProcessed++
		}
	}
	return result, nil
}

func backfillGPUTimeslicingCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	log := logging.ForOrg(orgID, clusterUUID)
	start, now := RecalcDateRange()

	gpuTerms, err := LoadTermConfigCached(ctx, pool, orgID, "gpu")
	if err != nil {
		log.Warnf("GPU time-slicing backfill: load term config failed, using defaults: %v", err)
		gpuTerms = DefaultTermsForPlugin("gpu")
	}

	var costData *costdata.ClusterCostData
	if config.GetConfig().SavingsEstimatesEnabled {
		costData = FetchRecalcCostData(ctx, orgID, clusterUUID, start, now)
	}

	if err := MarkContainersWithGPU(ctx, pool, orgID, clusterUUID); err != nil {
		log.Warnf("GPU time-slicing backfill: mark GPU containers failed: %v", err)
	}
	if err := StoreGPUClassifications(ctx, pool, orgID, clusterUUID, gpuTerms, costData); err != nil {
		return fmt.Errorf("store GPU classifications: %w", err)
	}
	if err := ComputeAndPersistNodeGPUTimeSlicingRecs(ctx, pool, orgID, clusterUUID, gpuTerms, costData); err != nil {
		return fmt.Errorf("persist node GPU time-slicing: %w", err)
	}
	log.Infof("GPU time-slicing backfill completed for cluster")
	return nil
}

func listOrgIDsForGPUTimeslicingBackfill(ctx context.Context, pool *pgxpool.Pool, orgID string) ([]string, error) {
	orgID = strings.TrimSpace(orgID)
	if orgID != "" {
		return []string{orgID}, nil
	}
	rows, err := pool.Query(ctx, `SELECT org_id FROM rh_accounts ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list orgs for GPU time-slicing backfill: %w", err)
	}
	defer rows.Close()

	var orgs []string
	for rows.Next() {
		var oid string
		if err := rows.Scan(&oid); err != nil {
			return nil, err
		}
		orgs = append(orgs, oid)
	}
	return orgs, rows.Err()
}

func listClustersForGPUTimeslicingBackfill(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]string, error) {
	clusterUUID = strings.TrimSpace(clusterUUID)
	if clusterUUID != "" {
		return []string{clusterUUID}, nil
	}
	return ListClustersForOrg(ctx, pool, orgID)
}
