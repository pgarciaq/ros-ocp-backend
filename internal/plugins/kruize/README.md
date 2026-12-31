# Kruize legacy plugin (`kruize`)

This package registers the **deprecated legacy Kruize recommendation engine**
as a named plugin so it can participate in registry enable/disable and mutual
exclusivity semantics (ADR-0163). It implements no traits: no CSV ingestor, no
API provider, no term provider. Removal is tracked by #65.

## Where its pieces live

- **Registry semantics only** — this package ([`plugin.go`](plugin.go)).
- **Processing wiring** — Kafka consumer routing and polling live in
  `internal/services/` (`recommendation_poller.go`); the Kruize HTTP client
  lives in `internal/utils/kruize/`.
- **Kruize-shape response synthesis** — the compat translator native serving
  depends on moved to [`internal/compat/`](../compat/) (ADR-0337); it is
  served by the native engine and outlives this plugin.

## Behavior

- **Disabled by default.** Unlike native plugins, `kruize` is off unless
  listed in `ROS_ENABLED_PLUGINS`.
- **Mutual exclusivity.** When `kruize` is enabled,
  [`plugin.Enabled()`](../../plugin/registry.go) returns only Kruize-backed
  plugins so native ingest hooks and CSV ingestors do not run in parallel.
- CSV ingestion and HTTP routing for legacy vs native behavior key off
  [`plugin.EnabledFor(plugin.KruizePluginName)`](../../plugin/registry.go).

## Configuration

To use the legacy Kruize engine, set `ROS_ENABLED_PLUGINS=kruize` in your
deployment manifest; native engine plugins will not load. No dual
configuration is required. (`ROS_USE_NATIVE_ENGINE` has been removed; see
ADR-0157.)

## Tests

Unit tests for [`KruizePlugin`](plugin.go) live in this directory. Registry
mutual exclusivity with other built-in plugins is covered by
[`internal/plugins/kruize_registry_integration_test.go`](../kruize_registry_integration_test.go)
(`package plugins_test`) because blank-importing `internal/plugins` from
`kruize` tests would create an import cycle.
