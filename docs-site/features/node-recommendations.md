# Node Consolidation & Right-Sizing

2026-12-17

!!! info "Quick Facts"
    **API:** `GET /api/cost-management/v1/recommendations/openshift/nodes`  
    **Configurable:** Yes  
    **Engines:** cost, performance (filter with `filter[engine]=cost` or `filter[engine]=performance`;
    the flat `?engine=` alias still works)  
    **Savings:** Yes — `estimated_monthly_savings` (`value` + `units`) per engine row

## Overview

Node recommendations analyze cluster-level CPU and memory utilization to identify
waste and sizing opportunities. Each node receives a **classification** (shared
across engines) plus **engine-specific sizing** and optional **consolidation**
guidance — recommending fewer nodes when workloads fit at a target utilization.

This is distinct from [GPU Time-Slicing](gpu-time-slicing.md), which covers
software GPU sharing at `GET .../gpu/timeslicing`.

## Tier 1 capabilities

Tier 1 is **shipped**. The table below lists node-recommendation capabilities
and their status across all tiers.

| Capability | Status |
|------------|--------|
| `GET .../recommendations/openshift/nodes` (list, filters, CSV) | Done |
| Dual engines, term windows, fleet consolidation | Done |
| Idle / zombie detection + settings | Done |
| `pod_capacity`, `pod_scheduling_headroom`, notification **74** | Done |
| `filter[category]`, `filter[instance_type]`, `filter[machineset_name]` | Done |
| `suggested_instance_type` / `instance_type_reason` (in-cluster ratio hints) | Done |
| `POST .../internal/recalculate-savings` after cost model changes | Done |
| Savings summary `filter[term]` alignment | Done |
| Dedicated `GET .../nodes/{node}` path | Done |
| Node recommendation history time series | **Future** (Tier 2) |
| Cloud instance catalog (AWS/Azure/GCP specs + pricing) | **Future** (Tier 2) |
| Persisted advisory MachineSet node-count guidance, detail/history | **Future** (Tier 2a; KMO snapshot/RBAC gate) |
| GPU-aware node consolidation | **Future** (Tier 2) |
| MachineSet engine + `machineset_recommendations` table | **Future** (Tier 2a) |
| MachineAutoscaler optimization (codes **14**, **16**, **17**) | **Future** (Tier 3) |
| Autonomous scaling recommendations | **Future** (Tier 3) |
| MachineAutoscaler bounds/history | **Future** (Tier 3) |

## How it works

```mermaid
flowchart TD
  ND[Node daily digests] --> Class[classifyNode]
  Class --> Shared[Shared classification]
  Shared --> Cost[cost engine: 80% target]
  Shared --> Perf[performance engine: 55% target]
  Cost --> Out[recommended_cpu_cores, node_count_reduction]
  Perf --> Out
```

1. **Digest aggregation** — Node allocatable capacity, P95 usage, and pod
   request totals are computed per day within the term window.
2. **Classification** — Each node is labeled once (see table below).
3. **Dual-engine sizing** — Recommended capacity =
   `max(usage_p95, requests) / target_utilization`.
4. **Consolidation (Level 3)** — When underutilized, engines compute a per-node
   consolidation flag, then [`applyInstanceTypeConsolidation`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/node/recommend.go)
   groups nodes by `instance_type` (from operator ROS CSV) when present, or by
    **capacity-based fleet keys** when it is absent: allocatable CPU and memory rounded
    to one decimal core/GiB (~10% tolerance) so similarly sized nodes consolidate
    together. Fleet math distributes `node_count_reduction` across the group (not
    only legacy per-node 0/1 binary reduction). When `machineset_name` is present on
    digests, list responses include it for UI grouping; `GET .../machinesets`
    aggregates fleet savings by MachineSet. Persisted node-count guidance and
    catalog-driven instance-family recommendations remain planned — see
    [MachineSet recommendations](../planned-features/machineset-recommendations.md).
5. **Instance type hints** — For stranded CPU/memory nodes, the engine may set
   `suggested_instance_type` and `instance_type_reason` by comparing capacity ratios
   across instance types already observed in the cluster (simplified catalog-free
   suggestion). Notification **13** also exposes `suggested_direction`
   (`memory-optimized` / `compute-optimized`).
6. **Savings** — Dollar estimates compare current vs recommended node CPU, memory,
   and monthly node cost. See [Cost Integration — Node Savings](../architecture/cost-integration.md#node-savings-cpumemory-utilization).
   When a Koku OCP cost model is updated, Koku notifies ROS to
   [recalculate persisted savings](../architecture/cost-integration.md#savings-recalculation-after-cost-model-changes)
   without waiting for the next operator upload.

## Classification types

| Type | Condition |
|------|-----------|
| **underutilized** | CPU P95 **and** memory P95 < 30% of allocatable |
| **overcommitted** | CPU requests / allocatable > 150% |
| **stranded_cpu** | EMA-smoothed CPU/memory imbalance > 0.6, CPU higher |
| **stranded_memory** | Same imbalance threshold, memory higher |
| **well_utilized** | None of the above |

Stranded-resource nodes have one dimension heavily used while the other sits idle
— a signal that instance type or workload placement may be mismatched.

## Infrastructure nodes (notification 84)

Node recs use identical sizing math on all roles — nothing excludes masters
or infra nodes from the pipeline. Rows whose machineset name matches infra
(`-infra-` infix or `-infra` suffix, e.g. `<id>-infra-<zone>`) carry
notification **84** (`NODE_INFRA_SCOPE`, INFO, framing-only — numbers never
move): apply changes via the infra MachineSet template (keep N+1, drain in
order); savings are smaller instances, never fewer subscriptions (infra
carries subscription entitlement). Matching is deliberately narrow-side: an
unrecognized infra shape stays unflagged rather than risk misframing. No
instance-type catalog is served (advisories name no target); role-label
matching is a stated future refinement.

## Control-plane nodes (notification 85)

Rows whose collected node role is `master` or `control-plane` (both labels
exist; the merge survivor varies) on clusters with **3+ master-role nodes**
carry notification **85** (`NODE_CP_SCOPE`, INFO, framing-only): rightsizing
via CPMS rolling update only, never below install minimums, quorum protected
by mechanism. The 3+ quorum-count gate structurally excludes single-master
(SNO) topologies and scopes to CPMS-relevant ones (both labels exist; the merge survivor varies) on clusters with **3+ master-role nodes**
carry notification **85** (`NODE_CP_SCOPE`, INFO, framing-only): rightsizing
via CPMS rolling update only, never below install minimums, quorum protected
by mechanism. The 3+ quorum-count gate structurally excludes single-master
(SNO) topologies and scopes to CPMS-relevant ones. Roles arrive via the
`node_role` container column (old CSVs without it read as unknown, never a
role); node digests, recs, and list/detail/CSV responses carry it alongside
`machineset_name`. UPI/manual and SNO remain out of scope for the control-plane
safety guidance in this section. This does not imply that the Machine API is
absent from every UPI cluster; MachineSet recommendation eligibility depends
on the actual API and supported topology.

## Dual engine behavior

| Aspect | Cost engine | Performance engine |
|--------|-------------|---------------------|
| Target utilization | 80% | 55% |
| Consolidation | Fleet-aware by `instance_type` when operator provides it | Same headroom guard; may assign `node_count_reduction = 0` when group cannot consolidate |
| Savings | More aggressive consolidation | Conservative; preserves headroom |

Filter list results: `filter[engine]=cost` (default for sorting) or
`filter[engine]=performance`; the flat `?engine=` alias still works.

## Sizing output

| Field | Meaning |
|-------|---------|
| `recommended_cpu_cores` | Target CPU capacity for the node (or cluster slice) |
| `recommended_memory_gib` | Target memory capacity (GiB) |
| `node_count_reduction` | Suggested nodes to remove in this engine/term (0 or 1 per row; fleet sum may exceed 1) |
| `classification.category` | Unified classification: `idle`, `overcommitted`, `stranded_cpu`, `stranded_memory`, `underutilized`, `optimized` (replaces former `idle_state`, `is_underutilized`, `is_overcommitted`, `stranded_resource`; migration **000179**) |
| `instance_type` | Cloud or cluster instance type from ROS metrics (e.g. `m5.xlarge`); omitted when unknown |
| `machineset_name` | MachineSet label when reported by the operator |
| `suggested_instance_type` | In-cluster alternative instance type for stranded nodes (see above) |
| `instance_type_reason` | Explanation when `suggested_instance_type` is set |
| `pod_capacity` | Max schedulable pods (from ROS CSV); omitted when unknown |
| `pod_scheduling_headroom` | `(pod_capacity − pod_count) / pod_capacity` when capacity is known |
| `estimated_monthly_savings` | Dollar delta vs current allocation (`value` + `units`) |

## Term support

Short, medium, and long terms use the same defaults as container (1d / 7d / 15d).
List API defaults to **medium** term for classification display; all terms are
nested under `recommendation_terms`.

## Cold start behavior

Node recommendations require **`min_data_days`** of collected data per term before
the engine emits results for that term. This is intentional — not a bug.

| Term | Default `min_data_days` |
|------|-------------------------|
| short | <!-- docsgen:begin term:container:min_data:short -->1<!-- docsgen:end term:container:min_data:short --> |
| medium | <!-- docsgen:begin term:container:min_data:medium -->3<!-- docsgen:end term:container:min_data:medium --> |
| long | <!-- docsgen:begin term:container:min_data:long -->7<!-- docsgen:end term:container:min_data:long --> |

The multi-term design handles cold start gracefully: each term appears once it
has its `min_data_days` (table above) of node digests, so short appears first and
long last.

Users see progressively more confident recommendations as data accumulates. Until
a term’s threshold is met, that term is omitted or empty in API responses
(`recommendation_terms`); other terms may still return data.

Override defaults per org:

```http
PUT /api/cost-management/v1/recommendations/openshift/settings/terms?recommendation_type=node
```

Body includes `terms[].min_data_days` (must be ≤ `window_days` for each term).
See [Configurability — Node terms](../architecture/configurability.md#node).

## Fleet consolidation — advisory only (Tier 1)

Tier 1 fleet consolidation is **intended for human review**, not unattended or automated execution. ROS does not scale MachineSets, drain nodes, or simulate the scheduler. It surfaces a FinOps signal: “this fleet likely has excess capacity.”

### What Tier 1 does

- Computes **`node_count_reduction`** per node (and fleet sums when nodes share a MachineSet, `instance_type`, or capacity bucket)
- Bases consolidation on **aggregate P95 CPU/memory utilization** vs engine target (80% cost / 55% performance), then screens the surviving nodes' free slots and requests before claiming the reduction
- Groups nodes by **MachineSet** when `machineset_name` is on digests, else **`instance_type`**, else **allocatable capacity bucket** (~10% tolerance)
- Exposes **`GET .../machinesets`** to roll up savings by MachineSet for platform review

### Safety gate: pod scheduling headroom

Before assigning consolidation on a node, the cost/performance engines check **`pod_scheduling_headroom`**:

```
pod_scheduling_headroom = (pod_capacity − pod_count) / pod_capacity
```

When capacity is known and headroom falls below **`pod_headroom_consolidation_gate`** (default **0.15**, configurable via node thresholds), **`node_count_reduction` is forced to 0** even if the node is underutilized. That blocks recommendations that would imply absorbing more pod churn onto an already full node.

Notification **74** fires when headroom is below **`pod_headroom_notification_threshold`** (default **0.10**). The consolidation gate must be ≥ the notification threshold.

### Safety gate: survivor capacity

The headroom gate above asks whether *one candidate* has room to give up. It does not ask whether the nodes that **remain** can take the pods that move — and the per-group math compares summed P95 usage against a single node's capacity, never against the survivors. Since [#981](https://github.com/pgarciaq/ros-ocp-backend/issues/981) the engine screens that before claiming a group reduction:

```
slots:     SUM(max pods of removed nodes)
             <= SUM(pod_capacity - max pods) over surviving nodes
requests:  SUM(max requests of removed nodes)
             <= SUM(window-min allocatable - max requests) over surviving nodes
```

with `requests` checked for CPU and memory independently. The digests' **daily maxima** bound the moved load from above and their **window minima** bound survivor capacity from below, so a **pass holds at every instant of the observed window**. A **failure proves nothing** — two nodes' maxima need not coincide in time — so the engine does not assert infeasibility: it keeps the largest reduction that does pass and withholds the rest, marking each node whose reduction was withheld with notification **91** (`NODE_CONSOLIDATION_BLOCKED`, INFO). Only `node_count_reduction` is affected; the node's right-sizing values are unchanged.

A dimension whose inputs are missing is **unknown** and does not block: absent `pod_capacity` (older producers) or absent requests on a node that runs no pods simply skips that dimension. Unknown must never read as infeasible. Binary (single-node fleet group) consolidation is outside the screen's reach, because there is no survivor set to check against.

### What Tier 1 does not do

- **PodDisruptionBudgets** — no min-available or max-unavailable checks
- **Placement proof** — the survivor capacity screen is a totals check over stored digests, not a scheduler simulation. It does not evaluate taints, tolerations, affinity/anti-affinity, DaemonSet placement, volume binding, or zone spread. A pass means *no total-capacity obstruction found* — never “placeable”.
- **MachineSet counts** — the operator does not yet emit a MachineSet API snapshot for desired `.spec.replicas`, observed, and available Machine counts (required for Tier 2a).

This scope matches **industry-standard advisory consolidation**: AWS Compute Optimizer, Kubecost, and CAST AI (among others) recommend rightsizing and fleet reduction without PDB or scheduling simulation. Customers apply changes manually after operational review.

### Recommended action path (platform team)

1. Review list or **`GET .../machinesets`** — note `node_count_reduction`, `machineset_name`, and `estimated_monthly_savings`
2. Validate **PDBs**, maintenance windows, and workload SLOs for workloads on candidate nodes
3. Confirm **scheduling constraints** (taints, affinity, storage, burst capacity) on remaining nodes
4. **Scale down** the MachineSet or remove nodes through your normal change process (drain → delete → adjust replica count)

Treat savings figures as **estimates** for prioritization, not guaranteed post-change spend.

### Future research: PDB and scheduler placement

Tier 2a is advisory and does not simulate PDB eviction or whether workloads
will fit on remaining nodes. PDB and placement feasibility are separate
investigations in [#709](https://github.com/pgarciaq/ros-ocp-backend/issues/709)
and [#710](https://github.com/pgarciaq/ros-ocp-backend/issues/710); no
“safe-to-apply” label or auto-apply behavior is promised. MachineAutoscaler
bounds remain a separate Tier 3 direction; see [MachineSet recommendations](../planned-features/machineset-recommendations.md#tier-overview)
and [Autoscaler optimization](../planned-features/autoscaler-optimization.md).

## Fleet instance type suggestions (Tier 1)

When a node is **CPU-stranded** or **memory-stranded**, the engine can suggest a different **instance type that already exists in the same cluster** (no external catalog):

| Stranded | Suggestion logic |
|----------|------------------|
| CPU (memory-heavy workload) | Instance type in cluster with **lower** allocatable CPU:memory ratio |
| Memory (CPU-heavy workload) | Instance type in cluster with **higher** allocatable CPU:memory ratio |

Response fields: `suggested_instance_type`, `instance_type_reason`. Empty when no better in-cluster type exists (directional stranded notifications still apply).

### Future: External Cloud Instance Catalog

Tier 1 instance type hints compare **types already observed in your cluster** only. A future enhancement would integrate external pricing catalogs (AWS EC2, Azure VM, GCP Compute pricing APIs) to:

- Recommend instance types **not yet present** in the cluster
- Factor in on-demand and reserved pricing for cost-optimized family/size changes

No delivery timeline — tracked in [MachineSet recommendations](../planned-features/machineset-recommendations.md#fleet-instance-type-suggestions-tier-1-vs-cloud-catalog).

## API

### List and filters

```http
GET /api/cost-management/v1/recommendations/openshift/nodes
GET /api/cost-management/v1/recommendations/openshift/nodes?format=csv
GET /api/cost-management/v1/recommendations/openshift/nodes?group_by[cluster]=*&format=csv
```

A grouped request with `format=csv` exports one row per cluster
(`cluster_uuid`, `count`, savings value/units) instead of the grouped JSON body.

When `RBAC_ENABLE=true`, the list is scoped by Insights permissions on
`openshift.cluster` and `openshift.node` (same as detail and CSV export). Users
without access to a cluster or node see an empty list rather than partial rows.

| Parameter | Description |
|-----------|-------------|
| `filter[cluster]` | Cluster UUID (exact) or alias (partial, case-insensitive) |
| `filter[node]` | Node name (exact, case-sensitive). `filter[node_name]`, `filter[exact:node]` and `exclude[node]` are honoured too — a repeat unions, an exclusion subtracts |
| `filter[term]` | `short`, `medium`, `long` (or `short_term` / `medium_term` / `long_term`); case-insensitive, unknown value is a `400` |
| `filter[engine]` | `cost`, `performance` |
| `filter[category]` | `idle`, `overcommitted`, `stranded_cpu`, `stranded_memory`, `underutilized`, `optimized` (comma-separated) |
| `filter[instance_type]` | Exact instance type |
| `filter[machineset_name]` | Exact MachineSet name |
| `filter[tag:<key>]` | Tag value filter when `ROS_TAGS_ENABLED=true` (node must host workloads with matching namespace tags) |
| `order_by` | `node` / `node_name`, `cluster_uuid`, `estimated_monthly_savings` (default, alias `estimated_monthly_savings_usd`), `cpu_util_p95`, `mem_util_p95`, `pod_count`, `fleet_reduction`, `category` |
| `limit` / `offset` | Pagination. Ignored by `format=csv`, which streams the whole set up to `RECORD_LIMIT_CSV` (default 1000) |

Every `order_by` key sorts on the value the response displays for that node, from
the row that supplies its `classification`, `metrics`, and `pod_count`. When a
node has no row for the request's term/engine — the default is `medium`/`cost` —
the displayed row is the closest match: the requested term wins over the
requested engine, and ties resolve in the detail list's row order (term, then
engine). Such a node sorts by its fallback row's value rather than last, so its
column and its position agree; it is then compared against other nodes' values,
which may come from a different term. Pass `filter[term]` and/or
`filter[engine]` to compare like with like.

Legacy flat params (`?cluster_uuid=`, `?node=`, `?term=`, `?engine=`) still work.

### Single-node detail

```http
GET /api/cost-management/v1/recommendations/openshift/nodes/{node}?filter[cluster]=UUID
```

Registered detail route — same nested `recommendation_terms` payload as list. When an org or cluster business-hours schedule is enabled, each engine may nest `business_hours` with cores/GiB sizing and notification **79** (`NODE_BH_NOT_PEAK_SAFE`). List rows omit that object. Namespace-only schedules do not produce node BH. When Visual Insights is on, detail also returns sibling `daily_digests_business_hours` (same shape as `daily_digests`; omitted when empty; never merged) for Peak hours usage charts.

This route renders one node, so `filter[cluster]` must resolve to exactly one readable cluster: an alias matching several answers `400` (pass a UUID or a narrower alias) rather than merging their rows — node names repeat across clusters. The per-node hourly series (`…/node/{node}/hourly-utilization`) follows the same rule. See [cluster filter](../plugin-reference/query-parameters.md#cluster-filter).

List-filter equivalent:

```http
GET /api/cost-management/v1/recommendations/openshift/nodes?filter[cluster]=UUID&filter[node]=worker-0&limit=1
```

Deprecated list alias: `GET .../nodes/utilization`.

### Example (abbreviated)

```json
{
  "meta": { "count": 12, "currency": "USD" },
  "data": [{
    "node": "worker-3.example.com",
    "cluster_uuid": "...",
    "instance_type": "m5.2xlarge",
    "machineset_name": "worker",
    "pod_count": 42,
    "pod_capacity": 110,
    "pod_scheduling_headroom": 0.618,
    "suggested_instance_type": "m5.large",
    "instance_type_reason": "Memory-heavy workload; lower CPU:memory ratio than m5.2xlarge",
    "recommendation_type": "cpu_memory_utilization",
    "recommendation_terms": {
      "medium_term": {
        "recommendation_engines": {
          "cost": {
            "recommended_cpu_cores": 8,
            "recommended_memory_gib": 32,
            "node_count_reduction": 1,
            "estimated_monthly_savings": {
              "value": "850.000000",
              "units": "USD"
            }
          },
          "performance": {
            "recommended_cpu_cores": 12,
            "recommended_memory_gib": 48,
            "node_count_reduction": 0,
            "estimated_monthly_savings": {
              "value": "200.000000",
              "units": "USD"
            }
          }
        }
      }
    }
  }]
}
```

## Configurable thresholds

Canonical path:

```http
GET /api/cost-management/v1/recommendations/openshift/settings/node
PUT /api/cost-management/v1/recommendations/openshift/settings/node
DELETE /api/cost-management/v1/recommendations/openshift/settings/node
```

Deprecated alias (returns `Deprecation: true` and a `Link` header to `/settings/node`):

```http
GET/PUT/DELETE .../settings/thresholds?recommendation_type=node
```

| Parameter | Default | Purpose |
|-----------|---------|---------|
| `underutil_threshold` | 0.30 | P95 util below → underutilized |
| `overcommit_threshold` | 1.50 | Request/allocatable ratio alert |
| `allocatable_factor` | 0.93 | Fallback when allocatable unknown |
| `stranded_imbalance_threshold` | 0.60 | CPU/memory imbalance detection |
| `ema_alpha` | 0.30 | EMA smoothing for trends |
| `cost_target_utilization` | 0.80 | Cost engine sizing target |
| `perf_target_utilization` | 0.55 | Performance engine sizing target |
| `perf_consolidation_headroom_multiplier` | 2.0 | Performance consolidation guard |
| `trend_min_days` | 3 | Min days for CPU trend slope |
| `zombie_cpu_p95_mc` | 200 | Zombie: CPU P95 below this (millicores) with few pods |
| `zombie_max_pods` | 5 | Zombie: max running pods |
| `idle_cpu_util_pct` | 10 | Idle: CPU util % of allocatable (0–100) |
| `idle_mem_util_pct` | 10 | Idle: memory util % of allocatable (0–100) |
| `idle_max_pods` | 10 | Idle: max running pods |
| `pod_headroom_consolidation_gate` | 0.15 | Min headroom before consolidation is suppressed |
| `pod_headroom_notification_threshold` | 0.10 | Headroom below this emits notification **74** |

Idle and zombie thresholds are tenant-configurable via the Settings API (not env-only).
Env vars: `ROS_NODE_*` — see [Configurability](../architecture/configurability.md#node).

## MachineSet aggregation

!!! note "Aggregation endpoint, not the planned engine"
    `GET /api/cost-management/v1/recommendations/openshift/machinesets` is an
    **aggregation endpoint** — it rolls up existing per-node recommendations by
    `machineset_name` (sums `node_count_reduction` and savings). It does **not**
    run the planned persisted MachineSet node-count engine or catalog-driven
    instance-family optimization. Those are documented in
    [MachineSet recommendations](../planned-features/machineset-recommendations.md).

`GET /api/cost-management/v1/recommendations/openshift/machinesets` groups existing per-node recommendations by OpenShift MachineSet name (aggregation over `node_recommendations`; no separate engine table yet).

```
GET /api/cost-management/v1/recommendations/openshift/machinesets
```

**MachineSet data availability:** MachineSet targets require a readable
`machine.openshift.io/v1beta1` API and fresh, complete collection. The current
documented support scope remains IPI until other topologies are
compatibility-tested. UPI is an installation method, not a definitive test of
Machine API availability; `platform: none` and other clusters without the
resources cannot receive MachineSet targets. RBAC/read failures or incomplete
coverage also withhold targets. Node-level recommendations remain available.
BareMetalHost inventory from BMO is not a substitute for MachineSet membership
or `.spec.replicas`.

In a MachineSet, `.spec.replicas` is the desired number of Machine objects
that become cluster nodes; it is not the replica count of an application Pod.

| Field | Meaning |
|-------|---------|
| `current_node_count` | Nodes in the MachineSet with a recommendation row |
| `excess_nodes` | Sum of `node_count_reduction` (fleet consolidation assigns 1 per removable node) |
| `recommended_node_count` | `current_node_count - excess_nodes` |
| `total_monthly_savings_usd` | Sum of member node savings (USD) |
| `avg_cpu_utilization` / `avg_memory_utilization` | Average P95 util across members |

These are Tier 1 query-time semantics: `current_node_count` is not an
authoritative MachineSet membership count. The planned Tier 2a API uses the
validated Machine/Node inventory and separately exposes desired and status
counts before returning a target.

Filters: `filter[cluster]`, `filter[machineset_name]` (exact or `*` wildcard), `filter[term]` (default `medium`). RBAC matches the node list API (`openshift.cluster`, `openshift.node`).

Persisted MachineSet node-count guidance requires the planned `machineset`
engine and KMO data/RBAC work. Cross-cloud instance-family changes also
require the catalog — see [MachineSet recommendations](../planned-features/machineset-recommendations.md).

## Future enhancements

Tier 1 (this document) is **implemented**. Planned work is grouped by tier below.

### Roadmap

Three tiers add recommendation capabilities; MachineSet and node recommendations
remain advisory and require human review.

| Tier | Status | Purpose | Automation posture | Primary API |
|------|--------|---------|-------------------|-------------|
| **1** | **Shipped** | Per-node classification, sizing, **advisory** fleet consolidation | **Human review required** — no PDB/scheduling simulation | `GET .../recommendations/openshift/nodes` |
| **2a** | Planned (partial: machinesets list) | Advisory MachineSet node-count targets, persistence, detail/history, notifications | **Human review required** — no scheduler simulation or auto-apply | `GET .../recommendations/openshift/machinesets` |
| **2b** | Planned | Catalog-based instance-family/size and cost comparison | Advisory; human review required | Extension of machinesets API |
| **3** | Planned | MachineAutoscaler min/max and scaling behavior | Future, separately designed capability | Extension of machinesets API or dedicated endpoint |

| Tier | Actionable unit | Est. remaining effort |
|------|-----------------|----------------------|
| **1** | Individual node (+ fleet grouping for advisory `node_count_reduction`) | — |
| **2a/2b** | MachineSet | Previous combined estimate; refresh against operator snapshot/RBAC work and split scope |
| **3** | MachineSet + MachineAutoscaler | **~4–6 weeks** after Tier 2 |

Full Tier 2 design: [MachineSet recommendations](../planned-features/machineset-recommendations.md). Tier 3: [Autoscaler optimization](../planned-features/autoscaler-optimization.md).

### Intentionally out of scope (Tier 1)

| Item | Rationale |
|------|-----------|
| **Business hours charts for nodes** | Node detail already nests `business_hours` sizing per engine (notification **79** when present); a dedicated Peak hours utilization second chart (container/namespace pattern) is not built for nodes. Container and namespace recommendations retain full business-hours chart support. |

### Tier 2 (planned)

Phased as **Tier 2a** (advisory node-count guidance; no cloud catalog) then
**Tier 2b** (catalog). See
[MachineSet recommendations (planned)](../planned-features/machineset-recommendations.md).

**Tier 2a:** `machineset` engine plugin, `machineset_recommendations` table,
node-count recommendations, `GET /machinesets/{name}` detail, history/trends,
MachineSet confidence, heterogeneous detection, and planned notification
candidates 88–90. The optional PDB caveat (code **4**) remains subject to #709
data/feasibility findings; it is not scheduler simulation.

**Tier 2b:** Cloud instance catalog (AWS/Azure/GCP), instance family/size recommendations,
cost comparison, deprecated-instance handling (codes **23**, **24**).

**Separate research:** PDB eviction and scheduler placement feasibility are
tracked in #709 and #710. Node recommendation history and GPU-aware node
consolidation remain separate future work.

### Tier 3 (future)

See [Autoscaler optimization (planned)](../planned-features/autoscaler-optimization.md) for MachineAutoscaler bounds, saturation/idle detection (notification codes **14**, **16**, **17**; code **75** reserved for future `minReplicas` signal — code **15** is **`NODE_IDLE`** for nodes), and operator metrics prerequisites.

## History and quality

Node history and quality endpoints do not exist. History and quality are available
for container recommendations (`GET .../history`, `GET .../quality`) and per-plugin
quality endpoints exist for PVC (`GET .../quality/pvcs`), VM (`GET .../quality/vms`),
GPU MIG (`GET .../quality/gpu`), and snapshot (`GET .../quality/snapshots`). Per-node
trend data is not exposed via a dedicated history API; use list/detail metrics and
notifications instead.

## Related

- [MachineSet recommendations (planned)](../planned-features/machineset-recommendations.md) — Tier 2 product direction and Tier 2a/2b phasing
- [Autoscaler optimization (planned)](../planned-features/autoscaler-optimization.md) — Tier 3 MachineAutoscaler bounds and scaling behavior
- [Dual Engine](dual-engine.md) — Cost vs performance trade-offs
- [Savings Estimations](savings-estimations.md) — Fleet-level node savings totals
- [GPU Time-Slicing](gpu-time-slicing.md) — Separate node-level GPU feature

## RBAC grain

**Owner decision (#873, 2026-11-20):** node-utilization results are **node-grain
by design** — they are scoped by `openshift.cluster` and `openshift.node`
grants, and are **not** narrowed by `openshift.project` grants: nodes do not
belong to projects. This matches Koku's permission model, where OCP report
data carries no project access filtering (and the container/namespace lists'
project scoping is a ROS-native refinement for namespace-scoped resources —
PVCs, per #873, are aligned to it; node-grain surfaces are not).

Koku's `openshift.node` grant names nodes only, so a node-only identity holds
no cluster- or namespace-grain data grant. The workload-grain surfaces that
scope through the shared cluster/project helpers — PVC, ResourceQuota,
ClusterResourceQuota, VM, snapshot, workload-type and HCP capacity lists, plus
their detail/trend/quality siblings — answer their empty shape to a node-only
identity (#1119), the same rule containers and namespaces follow (#1020).
Node-grain surfaces (this page, machinesets, GPU MIG, the fleet heatmap) keep
serving node-only callers. The fleet summary and savings rollup are
container-grain, so they answer their empty shape to an identity naming no
namespace (#1162, which supersedes the #789 exception). All of these are
deliberate, not leftovers of the helper gap.

Three surfaces go further and **deny a project grant** rather than narrowing it,
because their rows carry no namespace to narrow by (#1162, owner decision):
snapshot recommendation quality, HCP advisories, and the fleet heatmap. A
project grant names namespaces; none of these rows belongs to one, so serving
the org's rows would be the alternative. Each keeps serving the grant that
actually names its rows — cluster for quality and advisories, node or cluster
for the heatmap. Pinned by `TestGetSnapshotRecommendationQuality_RBACScope`,
`TestHCPAdvisories_ProjectOnlyDenied` and `TestFleetHeatmap_ProjectOnlyDenied`.
