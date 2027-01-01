# hcp

> **Last verified:** 2027-01-01

Package: [`internal/plugins/hcp`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/plugins/hcp)

**HyperShift hosted-control-plane plugin** — three parts: the observer, the
fleet-capacity ingestor, and the SLO rollup store. The observer watches
container CSV ingestion on management clusters for HyperShift control-plane
namespaces (counts + workload-inventory tripwire). The fleet-capacity ingestor
(W4, [#392](https://github.com/pgarciaq/ros-ocp-backend/issues/392)) ingests the
operator's `ros-openshift-hcp-capacity-*` snapshot CSV and persists it as
capacity history rows via `internal/ingestion`. The SLO rollup store (fused in
[#1240](https://github.com/pgarciaq/ros-ocp-backend/issues/1240)) persists
bounded per-hosted-cluster histogram bucket rollups of hosted apiserver latency
plus backend-derived worker-pressure summaries; it is correlation input for the
HCP correlator and ships no recommendations itself.

## Plugin metadata

| Property | Value |
|----------|-------|
| Name | `hcp` |
| Phase | 1 (Produce) |
| Priority | 50 (default) |
| Requires | `container` (observer reads container rows) |
| CSV types | `slo` — SLO rollup CSV `ros-openshift-slo-*.csv`; `hcp-capacity` — `ros-openshift-hcp-capacity-*` (the operator writes 25 columns; read name-based — order-insensitive, extra columns tolerated with a warning, missing names a named file-level error, #704) |
| Terms | None — `hcp` is term-less by design (ADR-0346, [#793](https://github.com/pgarciaq/ros-ocp-backend/issues/793)); term windows belong to the operator's own capacity horizon |
| History retention | `hosted_api_bucket_rollups`, `hcp_capacity_history` (history days via `ROS_HISTORY_RETENTION_DAYS`) |
| Honors | `ROS_DISABLED_PLUGINS=hcp` — removes both registry CSV claims and the HCP routes; the core fallback writers keep ingesting both payload types (see [Enablement boundary](#enablement-boundary)) |

## Traits

| Trait | Supported |
|-------|-----------|
| CSVIngestor | Yes — claims the `slo` and `hcp-capacity` CSV types; type-aware dispatch (`IngestCSVTyped`) routes `slo` to `ingestion.ProcessSLOCSV` and `hcp-capacity` to `ingestion.ProcessHCPCapacityCSV`; rows are parsed and persisted as history by `internal/ingestion` (shared parser with the robne CLI, `librobne/csv`) |
| IngestHook | Yes — observes every processed `container` file (`AfterIngest`); uses parsed rows when retained, otherwise the per-file digest-group coverage from the streaming path ([#1083](https://github.com/pgarciaq/ros-ocp-backend/issues/1083)) |
| HistoryRetentionProvider | Yes — declares exactly `hosted_api_bucket_rollups` and `hcp_capacity_history`; swept by the core history sweep at the days cutoff by construction ([#701](https://github.com/pgarciaq/ros-ocp-backend/issues/701), [#1240](https://github.com/pgarciaq/ros-ocp-backend/issues/1240)). `hcp_correlation_advisories` is deliberately NOT declared — it is unpartitioned and self-cleans by `expires_at` in the correlator job every run (the documented lifecycle boundary) |
| RetentionProvider | No — the two declared tables are history-days only; the retired `slo` plugin's digest-month declaration was deliberately not carried over, because a month sweep would drop data the history retention keeps |
| APIProvider | Yes — registers the dedicated HCP surface: `GET /recommendations/openshift/hcp`, `GET .../hcp/:recommendation-id`, plus the fleet-capacity endpoints `GET .../hcp/fleet-capacity` (latest per authorized management cluster; the cluster filter returns the union of every match) and `GET .../hcp/fleet-capacity/history` (per-cluster trend; the cluster must resolve to exactly one). Both read the three-mode cluster filter contract ([#965](https://github.com/pgarciaq/ros-ocp-backend/issues/965)). Routes are absent when disabled |
| TermProvider | No — term-less by design (ADR-0346, [#793](https://github.com/pgarciaq/ros-ocp-backend/issues/793)); a `TermProvider` scaffold was removed |

## SLO rollup store (fused in #1240)

The retired `slo` plugin's payload and behavior live here. Only the plugin name
retired: the `slo` payload type and the `ros-openshift-slo-` prefix are stable
(the KMO producer keys on the prefix — do not rename).

1. Ingest per-cycle cumulative histogram snapshots (`hc_cluster_id | window_start | window_end | verb_group | le | bucket_count | collected_at | source`) into `hosted_api_bucket_rollups`, with idempotent hourly upserts. Verb groups are `mutating` / `read` / `other` with verb regexes baked in at collection; `WATCH`/`CONNECT`/`PROXY` are excluded at source. `source` is the Prometheus job (`kubernetes`, `metrics-server`, …) — one row set per job, since jobs compile different bucket schemas and per-job sets keep each progression a coherent cumulative histogram. Counts are stored verbatim; reset-aware deltas are computed at read (correlator).
2. Worker pressure (`hosted_worker_pressure`) is backend-derived from node digests (codes `12` `NODE_OVERCOMMITTED` / `74` `NODE_POD_SCHEDULING_LIMIT` + freshness gate) — no operator CSV, no source dimension (per-HC). Absence/staleness never renders healthy. It stays a core-correlator table: the core history-retention fallback sweeps it, not this plugin's declaration.

**Load-bearing behavior.** SLO ingest never permanently fails on parse/ingest
errors (skip-with-counters, marked `Done`): a poisoned SLO file must not gate
container recommendations via manifest completeness. Transient fetch failures
still retry — they are not marked `Done`. The deferred recommendation switch
needs no `slo` case — unknown types skip.

**Retention.** `hosted_api_bucket_rollups` is one of the two tables the fused
plugin declares through `HistoryRetentionProvider`, so it is swept at the
`ROS_HISTORY_RETENTION_DAYS` cutoff (default 90 days) by construction; the
retired plugin's `RetentionProvider` declaration is deliberately not carried
over.

**Architecture.** Implements the #624 closed investigation
(bucket/shape/writer/oracle/retention locks); canonical contract lives on
[#644](https://github.com/pgarciaq/ros-ocp-backend/issues/644). Operator
emission: `koku-metrics-operator` `internal/collector/slo_{queries,collector}.go`
(External-gated hourly snapshot). Consumer: HCP correlator
([#625](https://github.com/pgarciaq/ros-ocp-backend/issues/625)).

## Enablement boundary

`hcp` owns both CSV claims in the registry, so disabling it removes both claims.
The core pipeline's per-type fallback writers stay alive: when no enabled
ingestor claims a payload, `internal/services` still calls
`ingestion.ProcessSLOCSV` / `ingestion.ProcessHCPCapacityCSV` directly. This is
the documented boundary, not a behavior change (owner ruling 3, #1240). The HCP
API routes are plugin-registered and are absent when `hcp` is disabled.

Naming the retired plugin `slo` in either `ROS_ENABLED_PLUGINS` or
`ROS_DISABLED_PLUGINS` is **fatal** (exact-name rejection, naming `hcp` as the
fusion target); `slox` or `slo2` keeps the benign unknown-name warning path.

## Observability

- `rosocp_hcp_namespace_rows_total` — HCP-namespaced container rows (or digest groups on the streaming path) observed per processed file
- `rosocp_hcp_pin_miss_total` — workload-inventory tripwire
- `rosocp_hcp_association_total` — namespace→hosted-cluster association marking (`associated`/`cleared`)
- `rosocp_hcp_correlator_runs_total` / `rosocp_hcp_correlation_advisories_total` — hourly cross-plane correlator

## Architecture

- Association persistence: [`manifest_hcp_snapshots` + `hosted_cluster_id` marking (#632)](https://github.com/pgarciaq/ros-ocp-backend/issues/632); frozen history IDs ([#634](https://github.com/pgarciaq/ros-ocp-backend/issues/634)); snapshot-union routing ([#631](https://github.com/pgarciaq/ros-ocp-backend/issues/631)).
- Fleet capacity (W4): ADR-0334 (amended) — published-sizing model from raw management-cluster inputs, MCE capacity gauges as a separately labeled reference; serve-time derivation shared with the robne CLI in `librobne/hcp`.
- SLO rollups (#644): `ros-openshift-slo-*` CSV → `hosted_api_bucket_rollups`; worker pressure derived from node digests; consumer is the HCP correlator (#625).
- Correlator policy (incl. W3 idle floor `z_idle_cpu_floor_mc`): three-tier `hcp-correlation` settings domain — see [configurability](../architecture/configurability.md).
- Consumer-facing contract: [Hosted Control Plane Recommendations](../features/hosted-control-plane.md).
