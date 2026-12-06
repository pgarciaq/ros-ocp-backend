// Package vm implements OpenShift Virtualization VM recommendation ingestion.
//
// The plugin ingests ros-openshift-vm-usage CSV reports (15-minute samples),
// aggregates them into daily_vm_digests (all_hours plus business_hours when a
// namespace schedule is enabled). VM recommendations run after manifest ingest
// completes (see services.runManifestRecommendations), not inline here. Nested
// business_hours on GET .../vm/detail is attached by the handler (thin nest);
// this plugin has no API enricher trait.
//
// # Traits Implemented
//
//   - [plugin.CSVIngestor] — parses "vm", "vm-gpu", and "vm-pvc" CSV types
//   - [plugin.RetentionProvider] — sweeps daily_vm_digests and vm_recommendations
//   - [plugin.TermProvider] — short/medium/long term windows for VM sizing
package vm

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	rosapi "github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

// VMPlugin handles VM usage digest ingestion for virtualization right-sizing.
type VMPlugin struct {
	plugin.BasePlugin
}

func init() {
	plugin.Register(&VMPlugin{})
}

func (p *VMPlugin) Name() string { return "vm" }

func (p *VMPlugin) Enabled() bool {
	return plugin.EnabledFor(p.Name())
}

func (p *VMPlugin) Priority() int { return 40 }

func (p *VMPlugin) SupportedCSVTypes() []string {
	return []string{
		string(types.PayloadTypeVM),
		string(types.PayloadTypeVMGPU),
		string(types.PayloadTypeVMPVC),
	}
}

func (p *VMPlugin) IngestCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) (plugin.IngestResult, error) {
	buf := bufio.NewReader(r)
	header, err := buf.ReadString('\n')
	if err != nil && err != io.EOF {
		return plugin.IngestResult{}, fmt.Errorf("reading VM CSV header: %w", err)
	}
	body := io.MultiReader(strings.NewReader(header), buf)
	if isVMGPUDeviceCSVHeader(header) {
		if err := ingestion.IngestVMGPUDeviceCSV(ctx, pool, body, orgID, clusterUUID); err != nil {
			return plugin.IngestResult{}, fmt.Errorf("ingesting VM GPU device CSV: %w", err)
		}
		logging.ForOrg(orgID, clusterUUID).Info("VMPlugin.IngestCSV: upserted VM GPU device rows")
		return plugin.IngestResult{}, nil
	}
	if isVMPVCCSVHeader(header) {
		if err := ingestion.IngestVMPVCCSV(ctx, pool, body, orgID, clusterUUID); err != nil {
			return plugin.IngestResult{}, fmt.Errorf("ingesting VM PVC CSV: %w", err)
		}
		logging.ForOrg(orgID, clusterUUID).Info("VMPlugin.IngestCSV: upserted VM PVC rows")
		return plugin.IngestResult{}, nil
	}

	if err := ingestion.ProcessVMCSV(ctx, pool, body, orgID, clusterUUID); err != nil {
		return plugin.IngestResult{}, fmt.Errorf("ingesting VM usage CSV: %w", err)
	}
	return plugin.IngestResult{}, nil
}

func isVMGPUDeviceCSVHeader(header string) bool { return ingestion.IsVMGPUDeviceCSVHeader(header) }

func isVMPVCCSVHeader(header string) bool { return ingestion.IsVMPVCCSVHeader(header) }

func (p *VMPlugin) RegisterRoutes(g *echo.Group) {
	if plugin.EnabledFor(plugin.KruizePluginName) || !plugin.EnabledFor(p.Name()) {
		return
	}
	g.GET("/recommendations/openshift/vm", rosapi.GetVMRecommendations)
	g.GET("/recommendations/openshift/vm/detail", rosapi.GetVMRecommendationDetail)
	g.GET("/recommendations/openshift/vms/:vm_name/history", rosapi.GetVMRecommendationHistory)
	g.GET("/recommendations/openshift/instance-types", rosapi.GetClusterInstanceTypes)

	if config.VisualInsightsEnabled() && config.HourlyVMDigestsEnabled() {
		g.GET("/recommendations/openshift/vm/hourly-activity", rosapi.GetVMHourlyActivity)
	}
}

func (p *VMPlugin) DefaultTerms() []plugin.TermConfig {
	// Single source (ADR-0346): the VM table in librobne.
	return engine.VMPluginTerms()
}

func (p *VMPlugin) HistoryRetentionTables() []string {
	// #701: swept by the core history sweep at the days cutoff; the core
	// list keeps this entry as the plugin-less fallback (overlap harmless).
	return []string{"vm_recommendation_quality"}
}

func (p *VMPlugin) MaxWindowDays() int { return 90 }

func (p *VMPlugin) RetentionTables() []string {
	return []string{"daily_vm_digests", "vm_recommendations", "vm_recommendation_history", "hourly_vm_digests"}
}

func (p *VMPlugin) SweepRetention(ctx context.Context, pool *pgxpool.Pool, olderThan time.Time) error {
	cutoff := olderThan.Format("2006-01-02")
	_, err := pool.Exec(ctx, `DELETE FROM daily_vm_digests WHERE bucket_date < $1::date`, cutoff)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `DELETE FROM vm_recommendations WHERE last_recommended_at < $1`, olderThan)
	if err != nil {
		return err
	}

	hourlyCutoffYM := time.Now().UTC().AddDate(0, 0, -config.HourlyVMDigestsRetentionDays()).Format("200601")
	if err := engine.SweepPartitionedTables(ctx, pool, []string{"hourly_vm_digests"}, hourlyCutoffYM); err != nil {
		logging.ForOrg("", "").Warnf("SweepRetention: hourly_vm_digests partitions: %v", err)
	}

	return vm.PruneVMRecommendationHistory(ctx, pool)
}
