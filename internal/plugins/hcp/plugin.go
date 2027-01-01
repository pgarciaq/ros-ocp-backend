// Package hcp implements the fused HCP (HyperShift hosted control plane) and
// SLO rollup plugin (#630, #1240).
//
// HCP control-plane pods run as ordinary pods in per-hosted-cluster namespaces
// on a management cluster. This plugin observes container CSV ingestion and
// counts HCP-namespace rows plus workload-inventory tripwire misses. It also
// owns both hosted-control-plane CSV payloads: the SLO bucket rollups
// (ros-openshift-slo-) and the W4 fleet-capacity snapshots
// (ros-openshift-hcp-capacity-). Guardrail floors live in librobne/hcp (pure
// helpers) and are applied at recommend time by librobne/engine (CLI) and the
// server container path (#631 owns threading the HCP set server-side).
//
// # Traits Implemented
//
//   - [plugin.IngestHook] — observes "container" rows after ingestion
//   - [plugin.CSVIngestor] — claims "slo" and "hcp-capacity" CSV types;
//     [HCPPlugin.IngestCSVTyped] branches on the classified type, so the
//     payload contract is enforced without header sniffing
//   - [plugin.HistoryRetentionProvider] — declares the two fused history
//     tables (hosted_api_bucket_rollups, hcp_capacity_history)
//   - Term-less by design (ADR-0346): the fleet-capacity advisory is a
//     snapshot-series model — no term windows. The HCP detail's term
//     projection rides the native container-family machinery (the
//     container terms); the advisories use correlator policy windows
//     (#630's design line: "supports_terms:false v1 reusing container
//     windows"). The scaffold's stray TermProvider (#793) made the terms
//     endpoint accept recommendation_type=hcp — a knob no computation
//     read; removed.
//
// HistoryRetentionProvider (#701, #1240): hosted_api_bucket_rollups and
// hcp_capacity_history are swept by the core history sweep at the days
// cutoff via this declaration — by construction, never the digest month
// cutoff. (The pre-#701 refusal note: the RetentionProvider trait's month
// cutoff would have silently delivered the digest retention instead of the
// history retention; the split declaration closed that trap. The retired
// slo plugin's digest-month declaration of hosted_api_bucket_rollups is
// deliberately NOT carried over.) hcp_correlation_advisories is
// deliberately NOT declared: it is unpartitioned and self-cleans by
// expires_at in the correlator job (internal/engine/correlate/job.go), its
// documented lifecycle — there is no housekeeper sweep to join.
package hcp

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	rosapi "github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	hcplib "github.com/redhatinsights/ros-ocp-backend/librobne/hcp"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

// HCPPlugin observes HCP-namespace container ingestion for tripwire telemetry.
type HCPPlugin struct {
	plugin.BasePlugin
}

func init() {
	plugin.Register(&HCPPlugin{})
}

// Name returns the stable plugin identifier used for registry lookups,
// ROS_ENABLED_PLUGINS filtering, capabilities, and log fields.
func (p *HCPPlugin) Name() string { return "hcp" }

// Requires declares the container dependency: the hook reads container CSV
// rows. Validated fail-fast at startup; never auto-enabled.
func (p *HCPPlugin) Requires() []string { return []string{"container"} }

func (p *HCPPlugin) Enabled() bool { return plugin.EnabledFor(p.Name()) }

func (p *HCPPlugin) HookAfterCSVTypes() []string {
	return []string{"container"}
}

// SupportedCSVTypes claims both fused payloads: the SLO bucket rollups
// (#644) and the W4 fleet-capacity snapshot (#392). The registry's collision
// check (validateCSVTypeClaims) guarantees no other plugin claims them.
func (p *HCPPlugin) SupportedCSVTypes() []string {
	return []string{string(types.PayloadTypeSLO), string(types.PayloadTypeHCPCapacity)}
}

// IngestCSV is the backward-compatible default for direct callers: it routes
// through IngestCSVTyped with an empty type, which means the historical
// hcp-capacity behavior. Type-aware dispatch goes through IngestCSVTyped.
func (p *HCPPlugin) IngestCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) (plugin.IngestResult, error) {
	if err := p.IngestCSVTyped(ctx, pool, "", r, orgID, "", clusterUUID); err != nil {
		return plugin.IngestResult{}, err
	}
	return plugin.IngestResult{}, nil
}

// IngestCSVTyped branches on the classified payload type. The CSV prefixes
// are stable (KMO keys on them); the two parsers stay separate. Neither
// parser retains per-file rows, so there is no IngestResult to report.
func (p *HCPPlugin) IngestCSVTyped(ctx context.Context, pool *pgxpool.Pool, csvType string, reader io.Reader, orgID, clusterID, clusterUUID string) error {
	switch csvType {
	case "", string(types.PayloadTypeHCPCapacity):
		// Empty type preserves the pre-fusion IngestCSV default.
		return ingestion.ProcessHCPCapacityCSV(ctx, pool, reader, orgID, clusterUUID)
	case string(types.PayloadTypeSLO):
		return ingestion.ProcessSLOCSV(ctx, pool, reader, orgID, clusterUUID)
	default:
		return fmt.Errorf("hcp: unsupported CSV type %q", csvType)
	}
}

// RegisterRoutes serves the dedicated HCP surface (#638). The no-route guard
// test from #630 retired with this method: routes exist exactly when enabled.
func (p *HCPPlugin) HistoryRetentionTables() []string {
	// Both tables also sit in the core list as the plugin-less fallback
	// (overlap harmless). hcp_correlation_advisories is deliberately not
	// declared: it is unpartitioned and self-cleans by expires_at in the
	// correlator job, so it needs no retention sweep.
	return []string{
		"hosted_api_bucket_rollups",
		"hcp_capacity_history",
	}
}

func (p *HCPPlugin) RegisterRoutes(g *echo.Group) {
	g.GET("/recommendations/openshift/hcp", rosapi.GetHCPRecommendationSetList)
	// W4 fleet-capacity advisory (#392). Static segments win over
	// :recommendation-id in echo's router; registering first keeps that
	// explicit.
	g.GET("/recommendations/openshift/hcp/fleet-capacity", rosapi.GetHCPCapacityLatest)
	g.GET("/recommendations/openshift/hcp/fleet-capacity/history", rosapi.GetHCPCapacityHistory)
	// HCP advisories serving API (#717, ADR-0349) — all correlator verdicts
	// (headroom, api-tax, zombie; W8 sleep joins at implementation).
	g.GET("/recommendations/openshift/hcp/advisories", rosapi.GetHCPAdvisories)
	g.GET("/recommendations/openshift/hcp/:recommendation-id", rosapi.GetHCPRecommendationSet)
}

// observeRows is the pure counting core of AfterIngest: how many rows fall in
// known HCP namespaces, and which distinct HCP workloads sit outside the
// pinned inventory (tripwire). Blank workloads classify by namespace and never
// trip (see hcplib.UnknownWorkloads).
func observeRows(rows []ingestion.MetricRow, hcpNamespaces map[string]bool) (hcpRows int, unknown []string) {
	var hcpSubset []ingestion.MetricRow
	for _, row := range rows {
		if !hcplib.GuardrailFor(row.Namespace, hcpNamespaces) {
			continue
		}
		hcpRows++
		hcpSubset = append(hcpSubset, row)
	}
	workloadNames := make([]string, 0, len(hcpSubset))
	for _, row := range hcpSubset {
		workloadNames = append(workloadNames, row.WorkloadName)
	}
	return hcpRows, hcplib.UnknownWorkloads(workloadNames)
}

// observeCoverage is the coverage analogue of [observeRows]: one coverage
// entry per container/day digest group, so the tripwire still sees HCP
// traffic when the streaming ingestor retains no rows (#1083).
func observeCoverage(coverage []ingestion.IngestCoverage, hcpNamespaces map[string]bool) (hcpRows int, unknown []string) {
	var hcpSubset []ingestion.IngestCoverage
	for _, entry := range coverage {
		if !hcplib.GuardrailFor(entry.Namespace, hcpNamespaces) {
			continue
		}
		hcpRows++
		hcpSubset = append(hcpSubset, entry)
	}
	workloadNames := make([]string, 0, len(hcpSubset))
	for _, entry := range hcpSubset {
		workloadNames = append(workloadNames, entry.Workload)
	}
	return hcpRows, hcplib.UnknownWorkloads(workloadNames)
}

// AfterIngest resolves the persisted HCP namespace set once per ingest (one
// SELECT, never per-row) and records tripwire telemetry. It never fails the
// run: missing data, unreadable state, and empty sets degrade to no
// observation. Rows are used when an ingestor retained them; otherwise the
// per-file coverage (one entry per digest group) is what the streaming
// container path reports (#1083).
func (p *HCPPlugin) AfterIngest(ctx context.Context, pool *pgxpool.Pool, result plugin.IngestResult, orgID, clusterUUID string) error {
	if pool == nil || (len(result.Rows) == 0 && len(result.Coverage) == 0) {
		return nil
	}
	maxLookbackDays := config.GetConfig().MaxLookbackDays
	if maxLookbackDays <= 0 {
		maxLookbackDays = 14
	}
	namespaces, err := pgrec.ReadHCPNamespaces(ctx, pool, orgID, clusterUUID, time.Now().UTC().AddDate(0, 0, -maxLookbackDays))
	if err != nil {
		logging.ForOrg(orgID, clusterUUID).Warnf("hcp: unable to read hcp namespaces (tripwire off): %v", err)
		return nil
	}
	set := hcplib.NewNamespaceSet(namespaces)
	if len(set) == 0 {
		return nil
	}
	var hcpRows int
	var unknown []string
	if len(result.Rows) > 0 {
		hcpRows, unknown = observeRows(result.Rows, set)
	} else {
		hcpRows, unknown = observeCoverage(result.Coverage, set)
	}
	metrics.HCPNamespaceRowsTotal.Add(float64(hcpRows))
	metrics.HCPPinMissTotal.Add(float64(len(unknown)))
	if len(unknown) > 0 {
		sample := unknown
		if len(sample) > 5 {
			sample = sample[:5]
		}
		logging.ForOrg(orgID, clusterUUID).Warnf("hcp: %d workload(s) in HCP namespaces outside pinned inventory (sample: %v)", len(unknown), sample)
	}
	return nil
}
