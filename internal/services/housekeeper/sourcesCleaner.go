package housekeeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	k "github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"gorm.io/gorm"

	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/kafka"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils/kruize"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils/sources"
)

// analyticsCleanupBatchSize caps how many rows each DELETE removes per transaction when cleaning up a
// cluster. Large tenants can accumulate millions of digest rows; batching avoids a single huge transaction
// (WAL growth, long locks) on a shared PostgreSQL instance.
const analyticsCleanupBatchSize = 5000

var cost_app_id int

// deleteMatchingInBatches deletes rows matching whereClause using repeated batched DELETEs. Table must be
// a trusted identifier (literal from cleanupClusterAnalytics only).
//
// PK-based batching is used instead of ctid so deletes behave correctly on partitioned tables (partition
// pruning-friendly, stable row identity) and remain portable across PostgreSQL versions.
func deleteMatchingInBatches(db *gorm.DB, stepName, table string, pkColumns []string, whereClause string, args []any, orgID, clusterUUID string) error {
	if len(pkColumns) == 0 {
		return fmt.Errorf("%s: pkColumns required", stepName)
	}
	pkList := strings.Join(pkColumns, ", ")
	var total int64
	for {
		sql := fmt.Sprintf(
			`DELETE FROM %s WHERE (%s) IN (SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT ?)`,
			table, pkList, pkList, table, whereClause, pkList,
		)
		qArgs := append(append([]any{}, args...), analyticsCleanupBatchSize)
		res := db.Exec(sql, qArgs...)
		if res.Error != nil {
			return fmt.Errorf("%s: %w", stepName, res.Error)
		}
		if res.RowsAffected == 0 {
			break
		}
		total += res.RowsAffected
		if res.RowsAffected < int64(analyticsCleanupBatchSize) {
			break
		}
	}
	logging.ForOrg(orgID, clusterUUID).Infof("sources cleanup: %s deleted %d rows total", stepName, total)
	return nil
}

func cleanupClusterAnalytics(db *gorm.DB, orgID, clusterUUID string) error {
	// Each step commits independently (batched DELETEs per table). On failure mid-run, already-deleted
	// batches stay deleted; callers may need to retry cleanup if the Sources destroy event is not replayed.
	steps := []struct {
		name   string
		table  string
		pkCols []string
		where  string
		args   []any
	}{
		{"daily_container_digests", "daily_container_digests", []string{"org_id", "cluster_uuid", "namespace", "workload", "container_name", "bucket_date"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		// #760 sleep evidence: same cluster-scoped cleanup as the digests.
		{"hcp_sleep_evidence", "hcp_sleep_evidence", []string{"org_id", "cluster_uuid", "namespace", "workload", "workload_type", "container_name", "bucket_date"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"daily_namespace_digests", "daily_namespace_digests", []string{"org_id", "cluster_uuid", "namespace", "bucket_date"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"daily_pvc_digests", "daily_pvc_digests", []string{"id", "bucket_date"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"daily_node_digests", "daily_node_digests", []string{"org_id", "cluster_uuid", "node", "bucket_date", "schedule_type"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"gpu_container_digests", "gpu_container_digests", []string{"id", "interval_start"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"node_gpu_timeslicing_recommendations", "node_gpu_timeslicing_recommendations", []string{"org_id", "cluster_uuid", "node_name", "gpu_model", "term"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"node_gpu_timeslicing_recommendation_history", "node_gpu_timeslicing_recommendation_history", []string{"id"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"recommendation_quality", "recommendation_quality", []string{"org_id", "cluster_uuid", "namespace", "workload", "container_name", "measured_at"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"recommendation_history", "recommendation_history", []string{"org_id", "cluster_uuid", "namespace", "workload", "container_name", "term", "engine", "recorded_at"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"pvc_recommendation_sets", "pvc_recommendation_sets", []string{"id"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"recommendation_sets", "recommendation_sets", []string{"org_id", "cluster_uuid", "namespace", "workload", "container_name", "term", "engine"}, `org_id = ? AND cluster_uuid = ?`, []any{orgID, clusterUUID}},
		{"snapshot_inventory", "snapshot_inventory", []string{"id"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"snapshot_recommendation_sets", "snapshot_recommendation_sets", []string{"id"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		{"node_recommendations", "node_recommendations", []string{"org_id", "cluster_uuid", "node", "term", "engine"}, `org_id = ? AND cluster_uuid = ?::uuid`, []any{orgID, clusterUUID}},
		// Kruize-era tables: delete children before workloads to avoid CASCADE fan-out.
		// workload_metrics and historical_recommendation_sets reference workloads(id).
		{"workload_metrics", "workload_metrics", []string{"id"}, `workload_id IN (SELECT id FROM workloads WHERE cluster_id = (SELECT id FROM clusters WHERE cluster_uuid = ?::uuid LIMIT 1))`, []any{clusterUUID}},
		{"historical_recommendation_sets", "historical_recommendation_sets", []string{"id"}, `workload_id IN (SELECT id FROM workloads WHERE cluster_id = (SELECT id FROM clusters WHERE cluster_uuid = ?::uuid LIMIT 1))`, []any{clusterUUID}},
		// Finally delete workloads themselves so clusters CASCADE is a no-op.
		{"workloads", "workloads", []string{"id"}, `cluster_id = (SELECT id FROM clusters WHERE cluster_uuid = ?::uuid LIMIT 1)`, []any{clusterUUID}},
	}
	for _, step := range steps {
		if err := deleteMatchingInBatches(db, step.name, step.table, step.pkCols, step.where, step.args, orgID, clusterUUID); err != nil {
			return err
		}
	}
	fleetsummary.InvalidateOrg(orgID)
	fleetheatmap.InvalidateOrg(orgID)
	clustercache.InvalidateOrg(orgID)
	return nil
}

type clusterAnalyticsCleanup func(db *gorm.DB, orgID, clusterUUID string) error

// cleanupDestroyedCluster removes a destroyed source's analytics and the Kruize
// experiments that belong to it. Experiment names live on the `workloads` rows,
// and the analytics cleanup's last step deletes exactly those rows, so the names
// are resolved first (#1008): reading them after the cleanup returns nothing and
// the destroyed source's experiments accumulate in Kruize forever.
//
// Resolving first only covers the attempt that resolved them, and each cleanup
// batch commits on its own. A failure partway through the batched deletes, or a
// process death after the cleanup and before the delete loop, used to take the
// names with it — and the replayed destroy event could not resolve them again,
// because the workloads rows were already gone. The names are therefore staged
// durably before the cleanup and read back after it (#1183): the staged rows, not
// the input slice, are what the delete loop consumes.
//
// #65 prep: the whole Kruize leg is gated on plugin enablement. EnabledFor
// defaults kruize to disabled, yet this leg used to run unconditionally: every
// native-only destroy with experiment names staged rows, attempted a real
// DELETE against the default http://localhost:8080 Kruize URL, and let a
// staging failure abort the analytics cleanup itself. The gate covers the whole
// leg, not just the delete loop, because:
//   - gating only the deletes would still Clear the staged rows, destroying
//     the only durable record without deleting anything;
//   - a staging failure must not abort the analytics cleanup in a native-only
//     deployment;
//   - no delete may be attempted while kruize is disabled;
//   - pre-existing staged rows stay untouched: the cluster row is deleted
//     after this cleanup, so replays cannot reach them — they are orphaned
//     until Phase 2 drops the table (owner ruling 2026-12-31).
func cleanupDestroyedCluster(db *gorm.DB, orgID, clusterUUID string, clusterID uint, cleanup clusterAnalyticsCleanup, deleteExperiment func(string)) error {
	kruizeOn := plugin.EnabledFor(plugin.KruizePluginName)
	if !kruizeOn {
		logging.ForOrg(orgID, clusterUUID).Info(
			"kruize plugin disabled; skipping experiment deletions for destroyed source")
	}
	if kruizeOn {
		workloads, err := model.GetWorkloadsByClusterID(clusterID)
		if err != nil {
			return fmt.Errorf("unable to get workloads for cluster: %w", err)
		}
		names := make([]string, 0, len(workloads))
		for _, workload := range workloads {
			names = append(names, workload.ExperimentName)
		}
		if err := model.StageKruizeExperimentDeletions(db, orgID, clusterUUID, names); err != nil {
			return fmt.Errorf("unable to stage Kruize experiment deletions: %w", err)
		}
	}
	if err := cleanup(db, orgID, clusterUUID); err != nil {
		return fmt.Errorf("analytics cleanup failed: %w", err)
	}
	if !kruizeOn {
		return nil
	}
	// Read back rather than reuse `names`: on a replay after a partial attempt
	// the workloads rows are gone, so this is the only place the experiments
	// still owed a delete are named.
	staged, err := model.ListKruizeExperimentDeletions(db, orgID, clusterUUID)
	if err != nil {
		return fmt.Errorf("unable to list staged Kruize experiment deletions: %w", err)
	}
	for _, name := range staged {
		deleteExperiment(name)
	}
	if err := model.ClearKruizeExperimentDeletions(db, orgID, clusterUUID); err != nil {
		return fmt.Errorf("unable to clear staged Kruize experiment deletions: %w", err)
	}
	return nil
}

func StartSourcesListenerService(ctx context.Context) {
	log := logging.GetLogger()
	cfg := config.GetConfig()

	var err error
	cost_app_id, err = sources.GetCostApplicationID()
	if err != nil {
		log.Fatalf("Unable to get cost application id: %v", err)
	}

	kafka.StartConsumer(ctx, cfg.SourcesEventTopic, sourcesListener)

	if ctx.Err() != nil {
		log.Info("shutting down housekeeper gracefully")
		waitHousekeeperShutdownGrace(cfg.HousekeeperShutdownGraceSecs)
	}
}

func waitHousekeeperShutdownGrace(secs int) {
	if secs <= 0 {
		return
	}
	time.Sleep(time.Duration(secs) * time.Second)
}

func sourcesListener(_ context.Context, msg *k.Message, _ *k.Consumer) {
	db := database.GetDB()
	log := logging.GetLogger()
	headers := msg.Headers
	for _, v := range headers {
		if v.Key == "event_type" && string(v.Value) == "Application.destroy" {
			var data types.SourcesEvent
			if !json.Valid([]byte(msg.Value)) {
				log.Errorf("Received message on kafka topic is not valid JSON (len=%d)", len(msg.Value))
				return
			}
			if err := json.Unmarshal(msg.Value, &data); err != nil {
				log.Errorf("Unable to decode kafka message (len=%d): %v", len(msg.Value), err)
				return
			}
			if data.Application_type_id == cost_app_id {
				var cluster model.Cluster
				if err := db.Where("source_id = ?", strconv.Itoa(data.Source_id)).First(&cluster).Error; err != nil {
					if errors.Is(err, gorm.ErrRecordNotFound) {
						log.Infof("no cluster found for source_id=%d; nothing to clean up", data.Source_id)
					} else {
						log.Errorf("unable to look up cluster for source_id=%d: %v", data.Source_id, err)
					}
					return
				}
				var account model.RHAccount
				if err := db.First(&account, cluster.TenantID).Error; err != nil {
					log.Errorf("unable to resolve rh_accounts row for tenant_id=%d: %v", cluster.TenantID, err)
					return
				}
				if err := cleanupDestroyedCluster(db, account.OrgId, cluster.ClusterUUID, cluster.ID, cleanupClusterAnalytics, kruize.DeleteExperimentFromKruize); err != nil {
					log.Errorf("%v", err)
					return
				}

				if err := cluster.DeleteCluster(); err != nil {
					log.Errorf("unable to delete record from clusters table: %v. Error: %v", cluster, err)
				} else {
					log.Infof("Successfully deleted the cluster with Source_id: %v.", cluster.SourceId)
				}
			}

		}
	}
}
