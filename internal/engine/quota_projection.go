package engine

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/core"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// Current-state and repair types are shared with the API reprojection path so
// missing/no-hard rows use exactly the same T4 fail-closed builders as normal
// persistence and reconciliation.
type NamespaceQuotaCurrentState = quota.NamespaceQuotaCurrentState
type ClusterQuotaCurrentState = quota.ClusterQuotaCurrentState

var (
	RepairNamespaceQuotaMissingAuthority = quota.RepairNamespaceQuotaMissingAuthority
	RepairNamespaceQuotaNoHard           = quota.RepairNamespaceQuotaNoHard
	RepairClusterQuotaMissingAuthority   = quota.RepairClusterQuotaMissingAuthority
	RepairClusterQuotaNoHard             = quota.RepairClusterQuotaNoHard
)

// DefaultQuotaContainerTerm is the term used when quota recommendations are persisted.
func DefaultQuotaContainerTerm() string { return quota.QuotaContainerTerm }

// DefaultQuotaContainerEngine is the engine used when quota recommendations are persisted.
func DefaultQuotaContainerEngine() string { return quota.QuotaContainerEngine }

// NeedsQuotaReprojection reports whether list/detail should recompute from container aggregates.
func NeedsQuotaReprojection(term, engine string) bool {
	if term == "" {
		term = DefaultQuotaContainerTerm()
	}
	if engine == "" {
		engine = DefaultQuotaContainerEngine()
	}
	return term != DefaultQuotaContainerTerm() || engine != DefaultQuotaContainerEngine()
}

// ComputeQuotaRecommendation exposes quota recommendation math for API reprojection.
func ComputeQuotaRecommendation(
	orgID, clusterUUID string,
	snap quota.NamespaceQuotaSnapshot,
	agg quota.ContainerQuotaAggregate,
	cfg quota.QuotaRecConfig,
) quota.QuotaRec {
	return quota.ComputeQuotaRecommendation(orgID, clusterUUID, snap, agg, cfg)
}

// ComputeClusterQuotaRecommendation exposes cluster-quota recommendation math for API reprojection.
func ComputeClusterQuotaRecommendation(
	orgID, clusterUUID string,
	snap quota.ClusterQuotaSnapshot,
	nsAgg quota.NamespaceQuotaClusterAggregate,
	cfg quota.QuotaRecConfig,
) quota.ClusterQuotaRec {
	return quota.ComputeClusterQuotaRecommendation(orgID, clusterUUID, snap, nsAgg, cfg)
}

// ReprojectQuotaRec applies savings when cost data is available.
func ReprojectQuotaRec(
	orgID, clusterUUID string,
	snap quota.NamespaceQuotaSnapshot,
	agg quota.ContainerQuotaAggregate,
	cfg quota.QuotaRecConfig,
	costData *costdata.ClusterCostData,
) quota.QuotaRec {
	rec := quota.ComputeQuotaRecommendation(orgID, clusterUUID, snap, agg, cfg)
	if costData != nil {
		now := time.Now().UTC()
		recs := []quota.QuotaRec{rec}
		quota.ApplyQuotaSavings(recs, costData, core.HoursInMonth(now.UTC().Year(), now.UTC().Month()))
		rec = recs[0]
	}
	return rec
}

// ReprojectClusterQuotaRec applies savings when cost data is available.
func ReprojectClusterQuotaRec(
	orgID, clusterUUID string,
	snap quota.ClusterQuotaSnapshot,
	nsAgg quota.NamespaceQuotaClusterAggregate,
	cfg quota.QuotaRecConfig,
	costData *costdata.ClusterCostData,
) quota.ClusterQuotaRec {
	rec := quota.ComputeClusterQuotaRecommendation(orgID, clusterUUID, snap, nsAgg, cfg)
	if costData != nil {
		now := time.Now().UTC()
		recs := []quota.ClusterQuotaRec{rec}
		quota.ApplyClusterQuotaSavings(recs, costData, core.HoursInMonth(now.UTC().Year(), now.UTC().Month()))
		rec = recs[0]
	}
	return rec
}

// QueryLatestNamespaceQuotaSnapshots returns the latest authoritative digest
// snapshot per namespace/quota for a cluster.
func QueryLatestNamespaceQuotaSnapshots(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]quota.NamespaceQuotaSnapshot, error) {
	return quota.QueryLatestNamespaceQuotaSnapshots(ctx, pool, orgID, clusterUUID)
}

// QueryLatestClusterQuotaSnapshots returns the latest authoritative digest
// snapshot per ClusterResourceQuota for a cluster.
func QueryLatestClusterQuotaSnapshots(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]quota.ClusterQuotaSnapshot, error) {
	return quota.QueryLatestClusterQuotaSnapshots(ctx, pool, orgID, clusterUUID)
}

// QueryNamespaceQuotaSnapshotsForNamespaces loads authoritative digest
// snapshots for the roster. It deliberately does not read the derived
// recommendation table: stale or partial recommendation rows cannot become
// reprojection inputs.
func QueryNamespaceQuotaSnapshotsForNamespaces(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
) ([]quota.NamespaceQuotaSnapshot, error) {
	return quota.QueryNamespaceQuotaSnapshotsForNamespaces(ctx, pool, orgID, clusterUUID, roster)
}

// QueryReprojectedNamespaceQuotaAggregateForNamespaces recomputes namespace
// member recommendations with the requested term/engine and returns the same
// initialized/per-resource-known aggregate as normal cluster execution.
func QueryReprojectedNamespaceQuotaAggregateForNamespaces(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	roster libquota.NamespaceRoster,
	term, engine string,
	cfg quota.QuotaRecConfig,
) (quota.NamespaceQuotaClusterAggregate, error) {
	return quota.QueryNamespaceQuotaAggregateForRoster(ctx, pool, orgID, clusterUUID, roster, term, engine, cfg)
}

// FetchRecommendationCostData loads cluster cost rates for on-the-fly savings estimates.
func FetchRecommendationCostData(ctx context.Context, orgID, clusterUUID string) *costdata.ClusterCostData {
	appCfg := config.GetConfig()
	if appCfg == nil || !appCfg.SavingsEstimatesEnabled {
		return nil
	}
	now := time.Now().UTC()
	start := now.AddDate(0, 0, -appCfg.MaxLookbackDays)
	return FetchRecalcCostData(ctx, orgID, clusterUUID, start, now)
}
