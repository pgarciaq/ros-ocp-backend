# Namespace Recommendations

> **Last verified:** 2026-12-23

!!! info "Quick Facts"
    **API:** `GET /api/cost-management/v1/recommendations/openshift/namespaces` (list),
    `GET .../namespaces/{id}` (detail),
    `GET .../namespaces/{id}/history` (per-term history)  
    **Plugin:** `namespace` (priority 90; stays enabled in Kruize mode for HTTP routes)  
    **Configurable:** Per-org Settings API + admin env vars  
    **Engines:** cost, performance (both stored; `filter[engine]` limits list/detail)  
    **Savings:** Yes — `estimated_monthly_savings` (+ `cpu_savings` / `memory_savings` breakdown) and `estimated_monthly_waste` for idle/zombie namespaces when cost integration is enabled  
    **OpenShift only:** Requires namespace ROS CSV from the metrics operator

## Overview

The **namespace** plugin rolls up container usage digests per OpenShift namespace and
recommends CPU/memory **request** and **limit** targets for each term × engine. It
complements the [ResourceQuota](quota-recommendations.md) plugin, which right-sizes
existing `ResourceQuota` **hard** limits.

**Related:** [ResourceQuota recommendations](quota-recommendations.md) tune existing
`ResourceQuota` **hard** limits against container sums. Namespace recommendations
propose ideal namespace totals from observed usage — a different feature.

Internal design: [`docs/features/namespace-recommendations.md`](../features/namespace-recommendations.md) (repo `docs/` tree).

---

## How it works

```mermaid
flowchart TD
  Op[Metrics operator] --> CSV[Namespace ROS CSV]
  Cont[Container plugin] --> Digests[daily_container_digests]
  CSV --> ND[daily_namespace_digests]
  Digests -->|same-schedule OOM evidence| Eng[RecommendAllNamespaces]
  ND --> Eng
  Eng --> API[GET .../namespaces/]
```

1. The operator emits `ocp_ros_namespace_usage` (or `ros-openshift-namespace-*.csv`)
   for namespaces labeled for optimization (see [Enablement](#enablement)).
2. ROS ingests namespace digests; the container plugin runs first (lower priority)
   and stores the container digest stream that supplies namespace OOM evidence.
3. `RecommendAllNamespaces` sizes each namespace × term × engine using namespace
   percentile profiles and adaptive margin, then applies one memory OOM bump from
   the aggregated container evidence for that term and profile, followed by the
   limit multiplier.
4. After container (and GPU) recommendations exist, `AggregateNamespaceIdleState` sets
   namespace `idle_state` from child workloads.
5. Snapshots are written to `historical_namespace_recommendation_sets` for the
   history API.

---

## Dual engine and terms

| Engine | CPU percentile (defaults) | Memory percentile (defaults) |
|--------|----------------------------|------------------------------|
| `cost` | P60 | P95 |
| `performance` | P98 | Max (P100) |

<!-- docsgen:begin term-windows:container -->
| Term | Window | Min data days | Decay half-life |
|------|--------|---------------|-----------------|
| short | 1 day | 1 day | none |
| medium | 7 days | 3 days | 168 h (7 d) |
| long | 15 days | 7 days | 360 h (15 d) |
<!-- docsgen:end term-windows:container -->

List and detail responses nest engines under
`recommendations.recommendation_terms.{short|medium|long}_term.{cost|performance}`.
Every list and detail row also carries the unified classification:
`category`, `category_cpu`, `category_memory` (see
[Container Right-Sizing](container-recommendations.md) for the vocabulary;
values are omitted when unset).

See [Dual engine (cost vs performance)](dual-engine.md).

---

## OOM evidence and feedback

On the server and CLI PostgreSQL input paths, namespace memory sizing takes OOM
evidence from `daily_container_digests.oom_count_sum`. CLI CSV input instead
sums raw container CSV `OOMCount` values with equivalent namespace/UTC-day and
schedule-retention semantics. Neither path uses a separate namespace-CSV OOM
counter. For each tenant (`org_id`), cluster (`cluster_uuid`), and
`schedule_type`, the PostgreSQL aggregate is:

```text
SUM(daily_container_digests.oom_count_sum)
  WHERE org_id = :tenant
    AND cluster_uuid = :cluster
    AND schedule_type = :schedule
  GROUP BY namespace, bucket_date  -- UTC day
```

For CLI CSV input, OOM sample selection follows the same rule as server BH
ingestion:

- `all_hours` includes every sample, including zero-weight off-hours samples.
- Weighted/`business_hours` aggregation retains a container/day when **any**
  sample has positive schedule weight, but only samples with weight `> 0`
  contribute `OOMCount`. Zero-weight off-hours samples contribute no OOM.
  Positive `off_hours_weight` samples still contribute; this is not an
  in-window-only rule.
- The same positive-weight rule applies to CLI-persisted BH container digests,
  so CLI output and server ingestion do not diverge on zero-weight OOM.

Only an existing namespace digest row for the same namespace, UTC day, and
schedule receives the merged count. Container OOM evidence never creates a
namespace digest row, a namespace/day, or a recommendation.

Within each term window, ROS sums those daily counts once, then applies the
existing memory feedback formula once per namespace × term × profile (`cost`
and `performance`):

```text
oom_count   = SUM(daily OOM evidence in the term window)
memory_bump = min(ROS_OOM_MAX_BUMP,
                  1.0 + ROS_OOM_BASE_BUMP × log₂(1 + oom_count))
```

The bump applies to the adaptive-margin memory request; CPU sizing is unchanged,
and zero OOM evidence applies no bump. This is **not equivalent to summing
per-container bumps**: namespace evidence is aggregated first, so the logarithm
runs once on the namespace total for each profile rather than once per container.
The [recommendation math](../architecture/recommendation-math.md#namespace-recommendations)
shows the same sequence beside the container formulas.

### Schedule, missing-data, and late-data semantics

- `all_hours` reads only `schedule_type = 'all_hours'` container evidence, and
  `business_hours` reads only `schedule_type = 'business_hours'`. The streams
  never mix and BH never falls back to all-hours evidence. A BH count is a
  property of that digest stream; it is not independent proof that the OOM kill
  happened during wall-clock business hours.
- No matching container rows means **zero OOM evidence and successful namespace
  computation**. Database query, row-scan, or row-iteration failures propagate
  as namespace computation errors instead of silently becoming "no OOM".
- Container-only OOM data that arrives after a namespace payload is merged at
  read time on the next namespace recommendation run or namespace threshold
  recalculation. It does not update stored namespace digests and adds no new
  trigger. A late count can affect an existing namespace/day; it cannot create a
  missing namespace/day.

On namespace detail with `?include=explanation`, the existing `oom_count_sum`
and `oom_bump_applied` fields can now report this aggregate evidence and whether
the bump fired. The backing `expl_oom_count_sum` / `expl_oom_bump_applied`
columns may therefore be populated for namespace rows too. This does not change
the response shape or the namespace persistence schema.

---

## API quick reference

| Concern | Detail |
|---------|--------|
| List filters | `filter[cluster]`, `filter[project]` (alias `filter[namespace]`), `filter[idle_state]`, `filter[stale]`, `filter[engine]`, `filter[category]`, `filter[tag:*]` |
| List sorting | `order_by`: `cluster`, `project`, `last_reported`, and 12 `*_variation_*` columns |
| History only | `filter[term]` (`short_term` / `medium_term` / `long_term`), `filter[engine]` |
| CSV | Supported (`?format=csv` or `Accept: text/csv`) — the header row is served even for an empty page |
| Terms | `GET/PUT/DELETE .../settings/terms?recommendation_type=namespace` |
| Business hours | Dual `all_hours` / `business_hours` sizing on detail when enabled — [Business hours](business-hours.md) |

### Endpoints

```http
GET /api/cost-management/v1/recommendations/openshift/namespaces
GET /api/cost-management/v1/recommendations/openshift/namespaces/{recommendation-id}
GET /api/cost-management/v1/recommendations/openshift/namespaces/{recommendation-id}/history
```

Legacy aliases (deprecated): `GET .../openshift/namespace/recommendations`,
`GET .../namespace/{recommendation-id}`.

### List filters and sorting

| Parameter | Description |
|-----------|-------------|
| `filter[cluster]` / `cluster` | Cluster UUID |
| `filter[project]` / `project` / `namespace` | Namespace name (exact; comma-separated OR) |
| `filter[idle_state]` | `active`, `idle`, or `zombie` (comma-separated OR) — see [Idle / zombie detection](idle-detection.md) |
| `filter[stale]` / `stale` | Staleness filter: `false` (default, exclude stale), `true` (include stale and fresh), `only` (stale rows only). Recommendations older than 48h without fresh cluster data. |
| `filter[engine]` | `cost` or `performance` (omits the other engine from each item) |
| `filter[category]` | `zombie`, `idle`, `undersized`, `oversized`, `optimized` — comma-separated for multiple values; invalid values are rejected with **400** |
| `filter[tag:<key>]` | OpenShift label filter (`ROS_TAGS_ENABLED=true`) |
| `order_by` / `order_how` | Sort (e.g. `project`, `cluster`, `last_reported`, variation fields) |
| `limit` / `offset` | Pagination (default limit 100, max 1000) |

Sorting by a `*_variation_*` field reads only the term/engine row it names: a
namespace without that row stays in the list with a null sort value — ordered
with the other nulls — instead of dropping out of the pages or the total.

### History

History returns prior snapshots from `historical_namespace_recommendation_sets`.
Each DB row expands to separate **`cpu`** and **`memory`** entries.

| Parameter | Description |
|-----------|-------------|
| `filter[term]` | `short_term`, `medium_term`, `long_term` (or `short` / `medium` / `long`) |
| `filter[engine]` | `cost` or `performance` |
| `limit` | Snapshots to return (default 30, max 90) |

Each history entry includes `resource`, `term`, `recorded_at`, `recommended`,
`current`, and optional `notification_codes`.

Full parameter tables and handlers: [namespace plugin reference](../plugin-reference/namespace.md).

---

## Business hours

When `ROS_BUSINESS_HOURS_ENABLED=true` and a schedule exists (cluster, namespace,
or org), ingest dual-writes `daily_namespace_digests` for `all_hours` and
`business_hours`. Namespace **recommendation** rows stay all-hours only
([#516](https://github.com/pgarciaq/ros-ocp-backend/issues/516)). **Detail**
responses nest `business_hours` from those BH digests at GET time. List and
History stay all-hours ([#497](https://github.com/pgarciaq/ros-ocp-backend/issues/497)).
Utilization charts share the container Peak hours second-chart pattern
([#496](https://github.com/pgarciaq/ros-ocp-backend/issues/496)). See [Business Hours](business-hours.md).

---

## Notification codes

Namespace recommendations use the native notification set (not Kruize optimization
notice codes `323004`–`324004`):

| Code | Name | Severity | Message |
|------|------|----------|---------|
| 1 | `LOW_CONFIDENCE` | WARNING | Less than 4 days of data available for this workload |
| 2 | `STALE_DATA` | WARNING | No new metrics data received for more than 48 hours |
| 7 | `NEW_WORKLOAD` | INFO | Less than 24 hours of data — recommendation may be unstable |
| 9 | `MEMORY_TRENDING_UP` | WARNING | Memory usage trend suggests capacity risk within 30 days |
| 77 | `SPARSE_DATA` | INFO | Recommendation based on limited data; accuracy improves with more observation time |

Catalog: `GET .../notification-codes?filter[plugin]=namespace`. See [Notification codes — Namespaces](../architecture/notification-codes.md#namespaces).

!!! note
    Codes **70–72** belong to the [ResourceQuota](quota-recommendations.md) plugin, not namespace sizing.

---

## Configuration

**Settings API:** `GET` / `PUT` / `DELETE`
`/api/cost-management/v1/recommendations/openshift/settings/thresholds?recommendation_type=namespace`

**Term windows:** `GET` / `PUT` / `DELETE` `.../settings/terms?recommendation_type=namespace`

Key env vars: `ROS_NAMESPACE_CPU_COST_PERCENTILE`, `ROS_NAMESPACE_CPU_PERF_PERCENTILE`,
`ROS_NAMESPACE_MEM_*`, `ROS_NAMESPACE_CPU_FLOOR_MC`. See
[Configuration](../configuration.md) and [Configurable Thresholds](configurable-thresholds.md).

---

## Enablement

1. Add `namespace` to `ROS_ENABLED_PLUGINS` (default native engine includes it).
2. Label namespaces for ROS collection (operator ≥ 4.1.0):

   ```bash
   oc label namespace NAMESPACE cost_management_optimizations=true --overwrite
   ```

   Legacy label: `insights_cost_management_optimizations=true`.

Operator CSV fields: [Namespace metrics](https://github.com/project-koku/koku-metrics-operator/blob/main/docs/report-fields-description.md#2-namespace-metrics)
(29 columns including optional `*_namespace_used` quota-used sums).

---

## Operator data

The namespace ROS file includes workload aggregates plus optional ResourceQuota
**used** columns (`cpu_request_namespace_used`, `cpu_limit_namespace_used`,
`memory_request_namespace_used`, `memory_limit_namespace_used`) for observability.
Those columns feed digest ingestion; they do **not** replace the separate
[quota plugin](quota-recommendations.md) for ResourceQuota right-sizing.

---

## Native-first responses

The native query answers the namespace list. The legacy Kruize path serves an
org whose rows have not been reconciled yet, and only when the request carries
no filter that path cannot honour: `category`, `idle_state`, `engine` and
`term` are native-only, so a filtered request that legitimately matches nothing
returns an empty list instead of rows the filter excluded (#1029).

## RBAC grain

Namespace rows are **workload-grain**: `openshift.cluster` scopes them to the
caller's clusters and `openshift.project` narrows them to the caller's
namespaces. `openshift.node` is a **view gate on node listings** in Koku's
permission model — it names no namespace — so a node-only identity receives an
empty list (`200` with `data: []`), never an unfiltered one (#1020). This is the
same owner decision that keeps node surfaces node-grain
([node recommendations](node-recommendations.md#rbac-grain)).

## Related

- [Dual engine (cost vs performance)](dual-engine.md)
- [Idle / zombie detection](idle-detection.md) — namespace `idle_state` aggregation
- Internal design: [`docs/features/namespace-recommendations.md`](../features/namespace-recommendations.md)
