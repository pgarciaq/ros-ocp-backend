// Package clusterquota implements OpenShift ClusterResourceQuota recommendations.
package clusterquota

import (
	"context"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	rosapi "github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// ClusterQuotaPlugin produces cluster-level ResourceQuota recommendations.
type ClusterQuotaPlugin struct {
	plugin.BasePlugin
}

func init() {
	plugin.Register(&ClusterQuotaPlugin{})
}

func (p *ClusterQuotaPlugin) Name() string { return "cluster-quota" }

func (p *ClusterQuotaPlugin) Enabled() bool { return plugin.EnabledFor(p.Name()) }

func (p *ClusterQuotaPlugin) Priority() int { return 36 }

func (p *ClusterQuotaPlugin) SupportedCSVTypes() []string {
	return []string{string(types.PayloadTypeClusterQuota)}
}

func (p *ClusterQuotaPlugin) IngestCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) (plugin.IngestResult, error) {
	if err := ingestion.ProcessClusterQuotaCSV(ctx, pool, r, orgID, clusterUUID); err != nil {
		return plugin.IngestResult{}, err
	}
	return plugin.IngestResult{}, nil
}

func (p *ClusterQuotaPlugin) RegisterRoutes(g *echo.Group) {
	if plugin.EnabledFor(plugin.KruizePluginName) {
		return
	}
	g.GET("/recommendations/openshift/cluster-quota", rosapi.GetClusterQuotaRecommendations)
	g.GET("/recommendations/openshift/cluster-quota/detail", rosapi.GetClusterQuotaRecommendationDetail)
}

func (p *ClusterQuotaPlugin) RetentionTables() []string {
	return []string{
		"cluster_quota_recommendation_sets",
		"cluster_quota_recommendation_history",
		"daily_cluster_quota_digests",
	}
}

func (p *ClusterQuotaPlugin) SweepRetention(ctx context.Context, pool *pgxpool.Pool, olderThan time.Time) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Retention is a post-activation writer too. One transaction proves the
	// fence, attests it transaction-locally, and deletes all three tables
	// atomically; there is deliberately no pool-level/session attestation
	// fallback.
	if err := pgfence.RequireActiveTx(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM cluster_quota_recommendation_sets WHERE updated_at < $1`,
		olderThan,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM cluster_quota_recommendation_history WHERE recorded_at < $1`,
		olderThan,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM daily_cluster_quota_digests WHERE created_at < $1`,
		olderThan,
	); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
