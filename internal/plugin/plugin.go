// Package plugin defines the trait interfaces and registry for the
// ros-ocp-backend plugin architecture.
//
// Plugins are compile-time, in-process components that own one recommendation
// domain (container CPU/memory, PVC storage, GPU, node utilization, namespace
// quotas, or VolumeSnapshot staleness). Each plugin self-registers via init()
// and implements one or more trait interfaces beyond the base [Plugin] interface.
//
// # Trait Interfaces
//
//   - [Plugin] — base: name, execution phase, priority within phase, and enabled state
//   - [CSVIngestor] — owns CSV parsing for one or more report types
//   - [IngestHook] — runs after a CSVIngestor processes matching CSV types
//   - [APIProvider] — registers HTTP routes on the authenticated API group
//   - [APIEnricher] — decorates responses produced by other handlers
//   - [RetentionProvider] — declares tables and sweep logic for data retention
//   - [HistoryRetentionProvider] — declares history-class tables swept at the
//     days-based cutoff by the core history sweep (#701)
//   - [TermProvider] — declares configurable recommendation time-window terms
//   - [MigrationProvider] — reserved for future DDL ownership declaration
//
// # Registration and Lifecycle
//
// Plugins call [Register] in their init() function. At startup, cmd/start.go
// imports the "internal/plugins" aggregator package (which blank-imports all
// production plugins) and calls [Init] to apply ROS_ENABLED_PLUGINS /
// ROS_DISABLED_PLUGINS filtering.
//
// # Adding a New Plugin
//
// See internal/plugins/example/ for a complete authoring template. Key steps:
//  1. Create a package under internal/plugins/<name>/
//  2. Define a struct implementing [Plugin] + desired trait interfaces (embed [BasePlugin] for Phase 1 / priority 50)
//  3. Call [Register] in init()
//  4. Add internal/plugins/import_<name>.go with the blank import and its build constraint
//  5. Add the name to KnownPlugins in internal/plugin/catalog.go (sorted)
//  6. If implementing [TermProvider], choose appropriate default terms and MaxWindowDays
//
// # Runtime Configuration
//
// Plugins are toggled via environment variables:
//   - ROS_ENABLED_PLUGINS: comma-separated allowlist (empty = all registered)
//   - ROS_DISABLED_PLUGINS: comma-separated denylist (applied after allowlist)
//
// The Kruize legacy plugin is mutually exclusive with all native plugins.
package plugin

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
)

// Plugin is the base interface every plugin implements. It declares the plugin's
// identity, execution phase, and whether it is active in the current configuration.
type Plugin interface {
	// Name returns the unique identifier for this plugin (e.g., "container", "gpu", "pvc").
	// This name is used for registry lookups, env var configuration, API responses,
	// and log fields. It must be stable across versions.
	Name() string
	// Enabled reports whether this plugin should participate in the registry.
	// Implementations typically delegate to [EnabledFor] with plugin-specific
	// exceptions (for example a template plugin that is always off, or the namespace
	// plugin that stays enabled in Kruize mode for route compatibility).
	Enabled() bool
	// Phase returns the execution phase (1=Produce, 2=Enrich, 3=Optimize). The registry
	// runs all plugins in phase N before any plugin in phase N+1. Embed [BasePlugin]
	// for the default Phase 1 (Produce).
	Phase() int
	// Priority returns the execution priority within a phase. Lower values run first.
	// Plugins with the same priority run in name-sorted order (deterministic but arbitrary).
	// Embed [BasePlugin] for default priority 50.
	Priority() int
}

// IngestResult is a CSVIngestor's per-file output, handed to IngestHook
// plugins. Both channels are optional:
//
//   - Rows carries the fully parsed rows when the ingestor retains them.
//   - Coverage carries the compact per-file summary when the ingestor writes
//     as it parses (the streaming container path retains no rows, #1083).
//
// The zero value is valid and common: most production ingestors persist their
// own data and return neither channel on success, so an empty result is not a
// failure signal. Coverage is bounded by the digest group count (#758), never
// by the CSV row count, so handing it to hooks does not reintroduce the
// peak-memory problem streaming removed.
type IngestResult struct {
	Rows     []ingestion.MetricRow
	Coverage []ingestion.IngestCoverage
}

// CSVIngestor plugins own CSV parsing for one or more logical CSV report types.
// When a Kafka message arrives with a CSV matching one of the declared types,
// the report processor routes the reader to this plugin's type-aware ingest.
//
// Both ingest methods are part of the contract so [DispatchCSV] can always
// pass the classified type. Go has no default interface methods, so the
// backward-compatible default is supplied by [BasePlugin]: its
// IngestCSVTyped returns [ErrUseLegacyCSVIngest], which the dispatcher
// translates into a call to IngestCSV (preserving the [IngestResult] for
// hooks). Plugins that branch on the payload type override IngestCSVTyped
// (the fused hcp plugin owns "slo" and "hcp-capacity"); their IngestCSV
// delegates to IngestCSVTyped with an empty type for direct callers.
type CSVIngestor interface {
	Plugin
	// SupportedCSVTypes returns the CSV type identifiers this plugin handles
	// (e.g., "container", "storage", "snapshot", "namespace").
	SupportedCSVTypes() []string
	// IngestCSV parses the CSV content from r, processes it into domain-specific
	// digest tables, and reports what it retained or covered so downstream
	// IngestHook plugins can observe the file.
	IngestCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) (IngestResult, error)
	// IngestCSVTyped parses the CSV content using the classified csvType.
	// Implementations must honor the type rather than sniff headers: the
	// filename/header contract belongs to the classifier. clusterID is
	// reserved for callers that have the operator's cluster identifier
	// distinct from clusterUUID; DispatchCSV currently passes an empty string.
	IngestCSVTyped(ctx context.Context, pool *pgxpool.Pool, csvType string, reader io.Reader, orgID, clusterID, clusterUUID string) error
}

// ErrUseLegacyCSVIngest is the default [BasePlugin.IngestCSVTyped] result.
// It tells [DispatchCSV] that the plugin has no type-aware implementation and
// the legacy IngestCSV path must run instead. A type-aware plugin may also
// return it for types it deliberately leaves to its legacy path, but only
// before reading from the stream or producing side effects: the dispatcher
// passes the same reader to IngestCSV, so a late sentinel would mean a
// partial read or duplicate writes.
var ErrUseLegacyCSVIngest = errors.New("plugin: use legacy IngestCSV")

// IngestCSVTyped is the backward-compatible default for CSV ingestors. It
// exists on BasePlugin so every plugin (and the generated scaffold) satisfies
// [CSVIngestor] without growing a method it does not need; the dispatcher
// recognizes the sentinel and calls the plugin's IngestCSV instead.
func (BasePlugin) IngestCSVTyped(context.Context, *pgxpool.Pool, string, io.Reader, string, string, string) error {
	return ErrUseLegacyCSVIngest
}

// IngestHook runs once per successfully ingested CSV of a matching type, even
// when the ingestor retained no rows. This allows plugins to piggyback on
// another plugin's ingestion without owning the CSV themselves (e.g., GPU and
// node plugins extract their data from container CSVs).
type IngestHook interface {
	Plugin
	// HookAfterCSVTypes returns which CSV types trigger this hook (e.g., "container").
	HookAfterCSVTypes() []string
	// AfterIngest receives the ingestor's per-file result and extracts
	// domain-specific data (e.g., GPU metrics, node capacity metrics, or the
	// HCP tripwire counts). Hooks that need full rows must return early when
	// result.Rows is empty; hooks that only need what landed use
	// result.Coverage.
	AfterIngest(ctx context.Context, pool *pgxpool.Pool, result IngestResult, orgID, clusterUUID string) error
}

// APIProvider registers HTTP routes on the authenticated API group. Each plugin
// owns its own URL namespace and handler implementations.
type APIProvider interface {
	Plugin
	// RegisterRoutes adds this plugin's HTTP endpoints to the given Echo group.
	// The group is pre-configured with authentication middleware.
	RegisterRoutes(g *echo.Group)
}

// APIEnricher plugins decorate responses produced by other handlers/plugins.
// This allows cross-domain enrichment (e.g., adding GPU classification to
// container recommendation responses) without tight coupling between plugins.
type APIEnricher interface {
	Plugin
	// EnrichResponse decorates the given response object with this plugin's
	// domain data. Implementations should type-assert resp to the expected
	// enrichment input type and no-op if the assertion fails.
	EnrichResponse(ctx context.Context, resp interface{}) error
}

// DependencyDeclarer plugins name the sibling plugins they require at
// startup (e.g., gpu requires container for hooks and rec reads).
// Requirements are validated fail-fast in Boot; they are never enabled
// implicitly — the allowlist is explicit operator intent (no auto-drag).
// Declared edges mirror the docs-site dependency matrix
// (plugin-reference/index.md#plugin-dependencies); update both together.
type DependencyDeclarer interface {
	Plugin
	// Requires returns sibling plugin names that must be enabled alongside
	// this plugin. Empty means standalone.
	Requires() []string
}

// RetentionProvider contributes retention sweep logic for domain-owned tables.
// The housekeeper service periodically calls SweepRetention on all enabled
// RetentionProvider plugins to remove data older than the configured threshold.
type RetentionProvider interface {
	Plugin
	// RetentionTables returns the table names this plugin owns for retention purposes.
	RetentionTables() []string
	// SweepRetention removes data older than olderThan from this plugin's tables.
	// Implementations should use partition-based deletion where possible.
	SweepRetention(ctx context.Context, pool *pgxpool.Pool, olderThan time.Time) error
}

// HistoryRetentionProvider declares history-class tables for the core
// history sweep (#701). Tables declared here are swept by
// engine.RunRetentionSweep at the ROS_HISTORY_RETENTION_DAYS cutoff
// (default 90 days) — NEVER the digest month cutoff — by construction:
// there is no code path where an implementer applies the months cutoff to
// a history table. The core historyRetainedTables list remains the
// plugin-less-binary fallback; plugin declarations ADD to it (overlap
// harmless, DROP IF EXISTS — the documented digest-class pattern,
// ADR-0107's fallback slice extended to the history class).
type HistoryRetentionProvider interface {
	Plugin
	// HistoryRetentionTables returns the history-class table names this
	// plugin owns; the core sweep drops their partitions older than the
	// history cutoff.
	HistoryRetentionTables() []string
}

// MigrationProvider is reserved for future use when plugins can declare DDL ownership
// in docs and tooling. Nothing in the dispatch pipeline consumes this trait yet.
// When implemented, it will allow plugins to declare which database tables they own,
// enabling automated migration generation and schema documentation.
type MigrationProvider interface {
	Plugin
	// OwnedTables returns the table names owned by this plugin's domain.
	OwnedTables() []string
}

// TermConfig defines the parameters for a single recommendation term.
// It mirrors engine.TermConfig to avoid import cycles between the plugin
// and engine packages. The engine package defines the canonical type used
// internally; this copy is used only in plugin trait declarations.
type TermConfig struct {
	// Name identifies the term (typically "short", "medium", or "long").
	Name string
	// WindowDays is the number of days of historical data the recommendation
	// engine considers when computing this term's recommendation.
	WindowDays int
	// MinDataDays is the minimum number of days of data required before the
	// engine will produce a recommendation for this term. If fewer days are
	// available, the term is skipped (no recommendation rather than a bad one).
	MinDataDays int
	// DecayHalfLifeHours controls exponential decay weighting. When > 0, data
	// points are weighted by exp(-ln(2) * age_hours / DecayHalfLifeHours),
	// causing recent data to have more influence. Set to 0 for uniform weighting.
	// Note: PVC terms typically use 0 because the WLS engine applies its own
	// internal decay weighting during slope computation.
	DecayHalfLifeHours float64
}

// TermProvider plugins declare that their recommendations are parameterized by
// configurable time-window terms (short, medium, long). Plugins that implement
// this trait:
//   - Appear in GET /settings/capabilities with supports_terms: true
//   - Allow per-tenant term customization via PUT /settings/terms?recommendation_type=<name>
//   - Can have terms admin-locked via environment variables (ROS_TERMS_<PLUGIN>_<TERM>_<FIELD>)
//
// Term resolution precedence (highest wins):
//  1. Admin environment variables (locked, tenants cannot override)
//  2. Per-tenant database overrides (set via API)
//  3. Plugin defaults (returned by DefaultTerms)
type TermProvider interface {
	Plugin
	// DefaultTerms returns the plugin-specific default term configurations.
	// These values are used when no admin or tenant override exists. The slice
	// should contain exactly three entries named "short", "medium", and "long"
	// with progressively larger WindowDays values.
	DefaultTerms() []TermConfig
	// MaxWindowDays returns the maximum allowed window_days for this plugin.
	// Used to validate both admin env var overrides and tenant API PUT requests.
	// Values exceeding this maximum are clamped (env vars) or rejected (API).
	// Choose based on how far back data remains meaningful for your domain:
	//   - Fast-moving metrics (CPU, memory, GPU): 90 days
	//   - Slow-moving metrics (storage growth): 365 days
	MaxWindowDays() int
}
