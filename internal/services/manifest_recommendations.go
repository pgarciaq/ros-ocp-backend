package services

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

var (
	runManifestRecommendationsHook     func(context.Context, *pgxpool.Pool, types.KafkaMsg) error
	runVMRecommendationsHook           func(context.Context, types.KafkaMsg) error
	runClusterQuotaRecommendationsHook func(context.Context, types.KafkaMsg) error
)

// runManifestRecommendations executes recommendation engines after all expected
// manifest files have been ingested successfully (ADR-0166).
//
// The first result reports whether a run actually happened. "No run, no error"
// is a real outcome: a manifest whose files are not all done yet. Callers that
// hold a deferred obligation must keep it in that case (#1183) — treating it as
// success is how a manifest completing after its quiet period lost its run.
func runManifestRecommendations(ctx context.Context, pool *pgxpool.Pool, kafkaMsg types.KafkaMsg) (bool, error) {
	if runManifestRecommendationsHook != nil {
		return true, runManifestRecommendationsHook(ctx, pool, kafkaMsg)
	}
	manifestID := manifestIDFromMsg(kafkaMsg)
	complete, err := model.IsManifestIngestionComplete(ctx, pool, manifestID)
	if err != nil {
		return false, err
	}
	if !complete {
		log := logging.ForOrg(kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid)
		log.Infof("manifest %s incomplete — deferring recommendation engine", manifestID)
		return false, nil
	}

	reportTypes, err := model.CompletedReportTypes(ctx, pool, manifestID)
	if err != nil {
		return false, err
	}
	typeSet := make(map[string]struct{}, len(reportTypes))
	for _, rt := range reportTypes {
		typeSet[rt] = struct{}{}
	}

	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)
	log.Infof("manifest %s complete — running deferred recommendation engines", manifestID)

	for rt := range typeSet {
		payloadType := types.PayloadType(rt)
		if !deferredRecommendationCompiledIn(payloadType) {
			log.Infof("manifest %s: %s plugin is not compiled into this build — skipping deferred recommendations",
				manifestID, rt)
			continue
		}
		switch payloadType {
		case types.PayloadTypeContainer:
			if err := runContainerRecommendations(ctx, kafkaMsg); err != nil {
				return false, err
			}
		case types.PayloadTypeNamespace:
			if err := runNamespaceRecommendations(ctx, kafkaMsg); err != nil {
				return false, err
			}
		case types.PayloadTypeStorage:
			if err := runStorageRecommendations(ctx, kafkaMsg); err != nil {
				return false, err
			}
		case types.PayloadTypeSnapshot:
			if err := runSnapshotRecommendations(ctx, kafkaMsg); err != nil {
				return false, err
			}
		case types.PayloadTypeClusterQuota:
			if err := runClusterQuotaRecommendations(ctx, kafkaMsg); err != nil {
				return false, err
			}
		case types.PayloadTypeVM, types.PayloadTypeVMGPU:
			if plugin.EnabledFor("vm") {
				if err := runVMRecommendations(ctx, kafkaMsg); err != nil {
					return false, err
				}
			}
		}
	}
	return true, nil
}

// deferredRecommendationCompiledIn reports whether the plugin that owns the
// deferred recommendation engine for rt is compiled into this build.
//
// Manifest completion dispatches engines from stored snapshots, so a
// compiled-out plugin must not leave a live engine behind in core. This is the
// ruling-7 gate: registration presence, NOT EnabledFor — a full build with the
// plugin env-disabled still dispatches exactly as before. Container and
// namespace are always compiled in. VM is deliberately absent: its dispatcher
// already gates on EnabledFor, which is registry-aware under aggregator
// linkage and therefore already false for a compiled-out vm.
func deferredRecommendationCompiledIn(rt types.PayloadType) bool {
	switch rt {
	case types.PayloadTypeStorage:
		return plugin.CompiledIn("pvc")
	case types.PayloadTypeSnapshot:
		return plugin.CompiledIn("snapshot")
	case types.PayloadTypeClusterQuota:
		return plugin.CompiledIn("cluster-quota")
	default:
		return true
	}
}

func runClusterQuotaRecommendations(ctx context.Context, kafkaMsg types.KafkaMsg) error {
	if runClusterQuotaRecommendationsHook != nil {
		return runClusterQuotaRecommendationsHook(ctx, kafkaMsg)
	}
	pool := db.GetPool()
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)
	if err := engine.RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID); err != nil {
		log.Errorf("native cluster-quota engine: recommendation failed: %v", err)
		return err
	}
	return nil
}

func runVMRecommendations(ctx context.Context, kafkaMsg types.KafkaMsg) error {
	if runVMRecommendationsHook != nil {
		return runVMRecommendationsHook(ctx, kafkaMsg)
	}
	pool := db.GetPool()
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)
	if !plugin.EnabledFor("vm") {
		return nil
	}
	clusterID, parseErr := uuid.Parse(clusterUUID)
	if parseErr != nil {
		return parseErr
	}
	if recErr := vm.RunVMRecommendations(ctx, pool, orgID, clusterID, vm.VMRecConfigResolved()); recErr != nil {
		log.Errorf("native VM engine: recommendations failed: %v", recErr)
		return recErr
	}
	return nil
}
