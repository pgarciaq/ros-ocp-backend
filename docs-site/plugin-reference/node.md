# node

> **Last verified:** 2026-12-23

Package: [`internal/plugins/node`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/plugins/node)

**Node right-sizing** — analyzes node-level CPU and memory utilization, recommends capacity targets, and surfaces consolidation opportunities using instance types observed in the fleet.

## Plugin metadata

| Property | Value |
|----------|-------|
| Name | `node` |
| Phase | 1 (Produce) |
| Priority | 30 |
| CSV types | (none — `IngestHook` after `container`) |
| Retention tables | `daily_node_digests` (partitions), `hourly_node_digests` (date-based DELETE) |
| Generation gate | Yes — skipped unless `node` enabled (#591); recalc central covered |

## Traits

| Trait | Supported |
|-------|-----------|
| IngestHook | Yes — after `container` CSV; derives node digests only when the ingestor retains `Rows`; no-op on the production streaming path, where the streaming pipeline writes `daily_node_digests` |
| APIProvider | Yes — list, detail, utilization, machinesets |
| RetentionProvider | Yes |
| TermProvider | Yes — short/medium/long (max 90 days) |

## What it does

1. The streaming pipeline upserts node allocatable and P95 usage into `daily_node_digests` while parsing container CSVs. The `node` `IngestHook` is a no-op when `Rows` is empty; a row-retaining ingestor can still use it to derive the digests.
2. Classify each node (underutilized, overcommitted, stranded CPU/memory, well_utilized).
3. Produce dual-engine recommendations (`cost` at ~80% target, `performance` at ~55%).
4. Compute fleet-aware consolidation (`node_count_reduction`) and optional `suggested_instance_type`.
5. Persist savings at ingestion when cost models and `ROS_SAVINGS_ESTIMATES_ENABLED` are available.

See [Node recommendations](../features/node-recommendations.md).

**Business hours:** node **detail** nests `recommendation_engines.{cost|performance}.business_hours`
when an org or cluster schedule is enabled. List stays all-hours. Code **79**
(`NODE_BH_NOT_PEAK_SAFE`) is a WARNING on the nested object when sizing is present.
Namespace-only schedules do not apply. Sibling `daily_digests_business_hours` is
on detail when Visual Insights is on (same row shape as `daily_digests`; omitted
when empty; never merged). See [Business hours](../features/business-hours.md).

## Permissions

Node recommendation endpoints require the `openshift.node:read` permission.
Callers without this permission receive empty result sets. Callers with no
ROS permissions at all receive HTTP 403.

## History and quality

Node recommendations do **not** have per-node history or quality API endpoints.

- **History** — Use the fleet container history endpoint with `filter[cluster]`, `filter[project]`, `filter[workload]`, or `filter[container]` as needed: `GET /api/cost-management/v1/recommendations/openshift/history`. That API is container-scoped; it does not store node-level recommendation history and has no `filter[node]`.
- **Quality** — Quality metrics (`GET /recommendations/openshift/quality`, plus per-plugin `GET .../quality/pvcs`, `GET .../quality/vms`, `GET .../quality/gpu`, `GET .../quality/snapshots`) cover container, PVC, VM, GPU MIG, and snapshot recommendations. They do not apply to node or namespace recommendations.

See [Recommendation History & Quality](../features/history-and-quality.md).

## Endpoints

```
GET /api/cost-management/v1/recommendations/openshift/nodes
GET /api/cost-management/v1/recommendations/openshift/nodes/{node}
GET /api/cost-management/v1/recommendations/openshift/nodes/utilization
GET /api/cost-management/v1/recommendations/openshift/machinesets
```

Handlers: [`internal/plugins/node/plugin.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/plugins/node/plugin.go) (`RegisterRoutes`) and node handlers in `internal/api/handlers_node_utilization.go`, `internal/api/handlers_node_detail.go`.

### Hourly utilization (feature-gated)

When both `ROS_VISUAL_INSIGHTS_ENABLED` and `ROS_HOURLY_NODE_DIGESTS_ENABLED` are `true`:

```
GET /api/cost-management/v1/recommendations/openshift/node/:id/hourly-utilization
```

Returns hourly CPU/memory utilization data for a specific node, used by visual-insights dashboards. Not registered when either feature flag is disabled: the served document (`GET /api/cost-management/v1/recommendations/openshift/openapi.json`) omits the path (`x-requires-config`), and a request that still arrives answers `404` `not_found` with `feature disabled: this path requires ROS_VISUAL_INSIGHTS_ENABLED=true and ROS_HOURLY_NODE_DIGESTS_ENABLED=true` (pinned by `TestConfigGatedRoutesAnswerDocumented404`).

| Parameter | Where | Meaning |
|-----------|-------|---------|
| `cluster_uuid` (or `cluster`) | required | Cluster the node belongs to |
| `term` | optional | `short_term` / `medium_term` / `long_term` — widens the window to the term's lookback |
| `days` / `filter[days]` | optional | Positive integer window width; wins over `term` when both are sent. Invalid or empty values are `400`; values above 90 are capped at 90 |

**Window.** The window is `[today - days, today]`. `days` must be a **positive
integer**; an empty, whitespace-only, non-numeric, fractional, zero or negative value is a
`400` naming the offending spelling and accepted range, never a silent fallback
to the term or default window (#1220). Values above 90 are **capped at 90** (the
`hourly_node_digests` retention), not rejected. When both `days` and
`filter[days]` are present, both are validated and the flat value wins. Without
`days`, the term's lookback sets the window from the container family's
[term table](../architecture/recommendation-engines.md#default-terms-container-namespace-node-gpu)
— floored at one week so the day-of-week grid always holds a full week, and 14
days when no term is named (#1150). `days` sent explicitly beats `term`. An
unknown `term` is a `400`, never a silent default.

**Stale windows.** If the anchored window holds no rows and the node has older
hourly rows, the same-width window is re-anchored to the node's newest
`report_date` instead of returning an empty series; `meta.stale` says which
window was used. Rows exist only while the cluster keeps reporting, and two of
a lab's nodes commonly have no hourly rows at all — those keep the empty series
with `latest_report_date: null`.

**Response `meta`.** `count`, `days` (the resolved width), `window_start`,
`window_end`, `latest_report_date` (the node's newest hourly `report_date`,
`null` when it has none), and `stale`.

### Fleet-wide views

For org-wide aggregates, see [Visual Insights](../features/visual-insights.md#node-fleet-heatmap-api):
`GET .../fleet-summary` (container health counts, medium-term cost engine)
and `GET .../fleet-heatmap` (per-node utilization bands, Visual Insights
gated, `metric` / `filter[term]` / `filter[engine]` / `filter[cluster]`
params). Those endpoints are documented once on the Visual Insights page;
this page stays the home for per-node list/detail/utilization/machinesets.

## Key features

### Terms

| Term | Default window | Min data |
|------|----------------|----------|
| `short` | <!-- docsgen:begin term:container:window:short -->1<!-- docsgen:end term:container:window:short --> day | <!-- docsgen:begin term:container:min_data:short -->1<!-- docsgen:end term:container:min_data:short --> day |
| `medium` | <!-- docsgen:begin term:container:window:medium -->7<!-- docsgen:end term:container:window:medium --> days | <!-- docsgen:begin term:container:min_data:medium -->3<!-- docsgen:end term:container:min_data:medium --> days |
| `long` | <!-- docsgen:begin term:container:window:long -->15<!-- docsgen:end term:container:window:long --> days | <!-- docsgen:begin term:container:min_data:long -->7<!-- docsgen:end term:container:min_data:long --> days |

Filter list/detail with `filter[term]=short_term|medium_term|long_term` (legacy `short|medium|long` accepted) and `filter[engine]=cost|performance`.

### Confidence

Each `recommendation_terms.{short|medium|long}_term` block includes:

| Field | Meaning |
|-------|---------|
| `data_days` | Daily node digests in the term window |
| `confidence_level` | `min(data_days / window_days, 1.0)` — same formula as container recommendations |

When `confidence_level` is below the low-confidence threshold (default **0.5**) and `data_days > 0`, notification code **1** (`NotifLowConfidence`) is included on the engine notifications. When `data_days` is at or below **2** (default sparse-data threshold) and greater than zero, code **77** (`SPARSE_DATA`) is also included — orthogonal to low-confidence (e.g. 1 day in a 1-day window has confidence 1.0 but still emits **77**).

### Tag filtering

| Parameter | Description |
|-----------|-------------|
| `filter[tag:<key>]` | Namespace label filter when `ROS_TAGS_ENABLED=true` (nodes match when any workload namespace on the cluster has the label) |

Syntax: `filter[tag:<key>]=<value>`, comma-separated OR within a key, multiple `filter[tag:*]` keys ANDed. See [Query parameters](query-parameters.md).

### Consolidation and MachineSets

When nodes are underutilized, the engine recommends reducing node count within instance-type (or capacity-based) groups. List rows may include `machineset_name` when present on digests; `GET .../machinesets` aggregates fleet savings by MachineSet.

#### MachineSet aggregation API (`GET .../machinesets`)

Tier 1 **aggregation only** — groups existing `node_recommendations` rows (cost engine,
non-empty `machineset_name`). There is no separate `machineset` engine or
`machineset_recommendations` table yet (Tier 2 planned).

| Filter | Alias | Notes |
|--------|-------|-------|
| `filter[cluster]` | `cluster_uuid` | RBAC-scoped; unknown cluster → empty 200 |
| `filter[machineset_name]` | `machineset_name` | Exact or `*` wildcard (`*` → SQL `LIKE`) |
| `filter[term]` | `term` | `short` / `medium` / `long` (default `medium`) |

**Pagination:** `limit` (default 10), `offset`, or keyset `after` from `meta.next_cursor`
(sort: total monthly savings descending; tie-break: machineset name + cluster). **No**
`order_by` parameter.

**Response (per group):** `machineset_name`, `cluster_uuid`, `cluster_alias`,
`instance_type`, `current_node_count`, `recommended_node_count`, `excess_nodes`,
`total_monthly_savings` (`MoneyAmount`), `avg_cpu_utilization`, `avg_memory_utilization`,
`nodes`. `meta.currency` carries the ISO 4217 code (default `USD`). **No**
`confidence_level` — apply confidence on per-node list/detail instead.

**CSV:** `?format=csv` or `Accept: text/csv` (filename prefix `machineset-recommendations-`).

**Notifications:** MachineSet list rows do not include notification maps. Code **76**
(fleet consolidation) on node list/detail may reference the MachineSet name in its message. Code **84**
(infra scope) on node list/detail flags rows whose machineset matches infra (`-infra-`/`-infra` suffix) with guardrail framing; sizing numbers are unchanged. Code **85**
(control-plane scope) flags master-role rows on 3+ master clusters with CPMS-rolling-update framing; single-master clusters never match. Code **85**
(control-plane scope) flags master-role rows on 3+ master clusters with CPMS-rolling-update framing; single-master clusters never match.

See [MachineSet recommendations (planned)](../planned-features/machineset-recommendations.md) and
[MachineSet recommendations](../planned-features/machineset-recommendations.md) and [Autoscaler optimization](../planned-features/autoscaler-optimization.md) for Tier 2/3 scope.

### Instance type hints

For stranded-resource nodes, responses may include `suggested_instance_type`, `instance_type_reason`, or notification **13** (`suggested_direction`).

## Idle detection

Node utilization list supports idle/zombie filters aligned with workload idle state on the node. See [Idle / zombie detection](idle-detection.md#node-idle).

## Notification codes

Node-specific codes include consolidation and stranded-resource signals. Filter: `GET /recommendations/openshift/notification-codes?filter[plugin]=node`.

See [Notification codes — Nodes](../architecture/notification-codes.md#nodes).

## Savings

Per-node `estimated_monthly_savings` on each `recommendation_engines.{cost|performance}` block (structured `value` + `units`):

- Compares current vs recommended CPU, memory, and monthly node cost from Koku rates.
- Consolidation contributes via `node_count_reduction` (fewer nodes × per-node cost).

When no cost data is available, code **25** applies and savings are `$0` or omitted.

`estimated_monthly_savings.value` can be **negative** when current node capacity is already below the recommended target (upsize for headroom). Display as additional monthly cost, not as a savings opportunity.

Node savings roll into fleet totals: `GET .../savings-summary` → `by_plugin.node`.

See [Savings estimations](../features/savings-estimations.md) and [Cost integration — Node savings](../architecture/cost-integration.md#node-savings-cpumemory-utilization).

## Settings

Per-organization thresholds and term overrides:

```
GET /api/cost-management/v1/recommendations/openshift/settings/node
PUT /api/cost-management/v1/recommendations/openshift/settings/node
DELETE /api/cost-management/v1/recommendations/openshift/settings/node
```

Env locks: `ROS_NODE_*`. See [Configurability](../architecture/configurability.md) (node section).

## Architecture

- [Node recommendations (feature)](../features/node-recommendations.md)
- [Recommendation engines](../architecture/recommendation-engines.md)
- [Cost integration](../architecture/cost-integration.md)
- Internal design: [`docs/features/node-recommendations.md`](../features/node-recommendations.md)
