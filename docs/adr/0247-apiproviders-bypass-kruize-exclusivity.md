# ADR-0247: APIProviders() bypasses Kruize exclusivity for namespace routes

## Status

Retired by #65

## Context

[ADR-0104](0104-kruize-mutually-exclusive-native.md) enforced mutual exclusivity: Kruize OR native engine per CSV ingest path and recommendation provider — not both for the same workload data.

[ADR-0163](0163-deprecate-kruize-plugin.md) deprecated Kruize, but deployments could still run Kruize mode during migration. Native namespace recommendation endpoints remained valuable for UI parity even when container CSV ingest used Kruize.

## Decision

While the Kruize integration existed, plugin **exclusivity applied only** to traits that competed for the same data pipeline:

- `CSVIngestor`
- `RecommendationProvider` (produce path)

`APIProviders()` returned **all** plugins that implemented API route registration, **regardless of Kruize/native exclusivity**. Native namespace list/detail routes stayed mounted when Kruize mode was active for container ingest.

Kruize did not register overlapping namespace native routes; exclusivity prevented duplicate produce, not duplicate read APIs from complementary plugins. The Kruize plugin and its exclusivity bypass were removed in #65; `APIProviders()` now uses each plugin's own enabled state with no Kruize special case.

## Alternatives Considered

### Hide native namespace API when Kruize enabled

Breaks UI features that depend on native namespace aggregates during migration.

### Single merged API provider facade

Over-abstraction; trait split already models responsibilities ([ADR-0100](0100-trait-interfaces-for-plugins.md)).

### Exclusivity on all plugin traits

Would disable GPU/VM API enrichers when Kruize runs — incorrect.

## Consequences

- OpenAPI `x-plugin-required` filtering ([ADR-0073](0073-dynamic-openapi-x-plugin-required.md)) had to account for routes visible in Kruize mode.
- Operators could see native namespace data alongside Kruize container data during the transition.
- There is no Kruize exclusivity left to bypass; route registration uses each plugin's own enabled state.

### Historical implementation note (December 2026)

The second and first consequences above were only half true. `APIProviders()`
asked each plugin's own `Enabled()`, as decided here, but the disabled-plugin
guards (`internal/api/server.go`) and the served spec's `x-plugin-required`
filter short-circuited on Kruize for *every* plugin. A `kruize`-only allowlist
therefore answered 404 for the namespace list while the plugin's parameterized
detail route won the match and answered — the same plugin both disabled and
serving. Both readers now ask `plugin.Enabled()` too
(`pluginRecommendationRoutesActive`), so the guard, the spec and registration
agree by construction and namespace reads stay mounted beside Kruize. `kruize`
together with a native plugin remained a fatal startup error, so a `kruize`-only
allowlist was the only runnable Kruize configuration. (#1172)

## Related Decisions

- [ADR-0104](0104-kruize-mutually-exclusive-native.md): Kruize mutually exclusive with native.
- [ADR-0163](0163-deprecate-kruize-plugin.md): Deprecate Kruize plugin.
- [ADR-0100](0100-trait-interfaces-for-plugins.md): Trait interfaces for plugins.
- [ADR-0362](0362-parallel-run-cutover-fresh-database.md): Native cutover context; it does not replace the retired `APIProviders()` mechanics.

## References

- [internal/plugins/registry.go](../../internal/plugin/registry.go)
- [internal/api/routes.go](../../internal/api/router.go)
