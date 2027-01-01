# ADR-0163: Deprecate and Remove the Kruize Plugin

## Status

Accepted — implemented in #65

## Context

ROS-OCP-Backend originally integrated with Kruize (Autotune), an external Java service, as its recommendation engine. ADR-0001 established the native Go engine as the production path; ADR-0104 made Kruize mutually exclusive with native plugins. The native engine now covers all recommendation domains that Kruize ever supported—containers, namespaces, nodes, GPUs, PVCs, ResourceQuotas, ClusterResourceQuotas, VolumeSnapshots, and OpenShift Virtualization VMs—and adds capabilities Kruize never had (notification codes, settings API, dollar savings, recommendation history, tag filters, and more).

The Kruize plugin itself was never fully implemented as a first-class plugin. It registered only for enable/disable semantics and mutual exclusivity (`internal/plugins/kruize/plugin.go`); it did not implement `CSVIngestor`, `APIProvider`, or `TermProvider`. Its processing path was split across `internal/services/report_processor.go` (legacy CSV dataframe path), `internal/utils/kruize/` (HTTP client), and `internal/types/kruizePayload/` (request/response types). The integration with Autotune/Kruize was never completed. The plugin, HTTP client, recommendation poller, and legacy ingestion path have now been removed; the response-shape types remain only where the #604 compatibility surface needs them.

Four adversarial review findings in the Kruize code path were accepted as won't-fix specifically because Kruize is slated for removal:

| Finding | Issue | Location |
|---------|-------|----------|
| #33 | Legacy Kruize CSV path lacks `report_file_status` tracking | `internal/services/report_processor.go` |
| #39 | Kruize API debug logs include full HTTP payloads | `internal/utils/kruize/kruize_api.go` |
| #44 | Kruize legacy fetch errors misclassified as transient | `internal/services/report_processor.go` |
| #55 | Kruize heavy endpoints share global HTTP client timeout | `internal/utils/kruize/kruize_api.go` |

The plugin code was dead weight: it increased maintenance surface, complicated ingestion routing (`plugin.EnabledFor(plugin.KruizePluginName)` branches throughout the codebase), and required a separate Kruize/Autotune container.

## Decision

The Kruize plugin and its integration are removed in #65.

- No further enhancements, bug fixes, or security hardening apply to Kruize plugin code paths; the affected code is gone.
- The native recommendation engine is the only recommendation backend.
- Accepted adversarial review findings #33, #39, #44, and #55 were closed by removing the affected Kruize path.
- `ROS_ENABLED_PLUGINS=kruize` is no longer a mode. The name is unknown to the registry: an allowlist containing only unknown names is fatal, while a mixed allowlist warns and starts the registered plugins. (`ROS_USE_NATIVE_ENGINE` had already been removed; see ADR-0157.)

## Consequences

### Positive

- Reduces codebase complexity and attack surface by eliminating legacy branching and external HTTP calls.
- Resolves four accepted adversarial review risks (#33, #39, #44, #55) by removing the affected code.
- Removes dependency on external Autotune/Kruize service and its Java runtime.
- Simplifies deployment: no Kruize sidecar/service, no `recommendation-poller`, no `KRUIZE_*` configuration.
- Consolidates all recommendation logic in the native Go engine and plugin architecture.

### Negative

- Operators who configured Kruize-only mode must migrate to the native engine (see [native-migration.md](../architecture/native-migration.md)).
- The Kruize vs Native comparison tool (ADR-0140) loses its Kruize baseline once the service is removed; comparison against historical exports remains possible.
- No features are uniquely available through Kruize that the native engine lacks. Native covers a strict superset: VM recommendations, quota/CRQ, snapshot analysis, dollar savings, settings API, 54+ notification codes, and business-hours dual streams were never available on the Kruize path.

### Removal Plan

| Phase | Scope | Status |
|-------|-------|--------|
| **Phase 1** | Mark all Kruize-specific config as deprecated in docs; publish this ADR | Complete |
| **Phase 2** | Remove the Kruize plugin package, legacy CSV path, HTTP client, recommendation poller, deployment surface, config keys, and `plugin.EnabledFor(KruizePluginName)` branches | Complete in #65 |
| **Phase 3** | Remove downstream Helm chart values, Kruize container images, `kruize-clowdapp.yaml`, and CI workflows that still reference the retired service | Separate deployment cleanup; not part of the plugin removal |

The #604 compatibility boundary is deliberately **not** part of the removal: `internal/compat/`, `internal/api/kruize_constants.go`, the reserved `internal/types/kruizePayload/` symbols, and the legacy response/CSV format legs remain until consumers migrate. They describe a response shape, not a Kruize integration.

## Phase Progress Update

**Native engine is the sole recommendation source for queries.** Commit `f8dd05b1` removed `getNativeRecommendationByIDFallback()` from `internal/model/recommendation_set_native.go`. Detail lookup now uses indexed `container_id` only; composite-key fallback scans are no longer exercised.

The Kruize plugin, its HTTP client, recommendation poller, legacy ingestion routing, and mutual-exclusivity checks are removed. No runtime path calls Kruize or selects a Kruize engine mode. The remaining Kruize-shaped types and handlers are the #604 compatibility surface for existing API consumers.

## References

- [docs/audits/adversarial-review.md](../audits/adversarial-review.md) — Findings #33, #39, #44, #55
- [ADR-0001](0001-native-engine-over-kruize.md) — Native engine over Kruize
- [ADR-0104](0104-kruize-mutually-exclusive-native.md) — Kruize mutually exclusive with native plugins
- [ADR-0140](0140-kruize-vs-native-comparison-tool.md) — Kruize vs Native comparison tool
- [docs/architecture/native-migration.md](../architecture/native-migration.md) — Migration guide
- [internal/services/report_processor.go](../../internal/services/report_processor.go) — Legacy CSV ingestion path
