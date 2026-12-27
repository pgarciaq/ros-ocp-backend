# ResourceQuota Recommendations

> **Last verified:** 2026-12-27

!!! info "Quick Facts"
    **API:** `GET /api/cost-management/v1/recommendations/openshift/quota/`  
    **Plugin:** `quota` (priority 35, on by default in the native engine)  
    **Configurable:** Per-org Settings API + admin env vars  
    **Savings:** Yes for complete public tightening formulas when cost integration is enabled

Right-size Kubernetes **ResourceQuota** hard limits per namespace by comparing
configured limits and observed usage against aggregated container recommendation totals.

Each recommendation row is keyed by **`(cluster_uuid, namespace, quota_name)`** when the
metrics operator exports the Prometheus `resourcequota` label. Namespaces with multiple
ResourceQuota objects therefore get one row per quota. Older operator builds without
`quota_name` merge all quotas in a namespace into a single row (empty `quota_name`).

**Related:** [Namespace recommendations](namespace-recommendations.md) recommend ideal
namespace CPU/memory totals from usage digests. The `quota` plugin tunes **existing**
ResourceQuota objects against container rightsizing output and optional `kube_resourcequota`
used metrics.

**ClusterResourceQuota** (OpenShift multi-namespace quotas) is implemented by the
**`cluster-quota`** plugin — see [ClusterResourceQuota Recommendations](cluster-resource-quota.md).

---

## What it does

| Problem | ROS guidance |
|---------|--------------|
| Over-provisioned quota hard limits | `tighten` — reduce hard limits toward rightsized container sums plus headroom |
| Quota near or at capacity | `raise` + elevated `risk_level` — admission pressure before deployments fail |
| Quota aligned with workloads | `optimal` — no change recommended |

Resources covered in recommendations and risk:

| Resource | Tighten / raise | Savings on tighten | Notes |
|----------|-----------------|-------------------|-------|
| CPU request / limit | Yes | Yes (hourly usage rates) | Utilization uses max of used vs container rec sums |
| Memory request / limit | Yes | Yes (hourly usage rates) | Same signal as CPU |
| Storage request | Yes | Yes when `storage_gb_request_per_month` exists | `capacity_freed.storage_request_bytes` |
| Pods | Yes | Count only — no dollar estimate | `capacity_freed.pods_freed` |
| Object counts (`count/*`) | Visibility only | No | Risk + blocking notifications only |

---

## How it works

```mermaid
flowchart TD
  Op[Metrics operator] --> CSV[Namespace ROS CSV]
  Cont[Container plugin] --> RS[recommendation_sets]
  CSV --> Digests[daily_namespace_digests]
  RS --> Quota[RunQuotaRecommendations]
  Digests --> Quota
  Quota --> API[GET .../quota/]
```

1. The operator reports namespace-level quota **hard** (`*_namespace_sum`) and optional
   **used** (`*_namespace_used`) values from `kube_resourcequota`.
2. ROS ingests namespace digests and, in the same report cycle, runs container rightsizing.
3. After container `recommendation_sets` are written, `RunQuotaRecommendations` compares
   hard/used limits to aggregated container `term=medium` / `engine=cost` sums.
4. Each namespace with hard limits gets a recommendation type, risk level, and optional
   estimated savings for an independently complete public **tightening formula**
   (CPU, memory, and storage request capacity only). The object-count-only `unknown`
   exception can preserve that public capacity/savings even when the final verdict is
   `unknown`.

Quota does **not** use an ingest hook: namespace CSV hooks run before container
recommendations exist, so the authoritative run is the explicit call at the end of
`processContainerCSVNative` in the report processor.

Internal design (timing, object-count policy, pod-savings analysis):
[`docs/features/quota-recommendations.md`](quota-recommendations.md) in the repo `docs/` tree.

---

## Object-count resources

The operator reports aggregated **`object_count_*`** hard/used values (sum of Kubernetes
`count/*` quota types). ROS uses them for **visibility and alerting only**:

| Use case | Included? |
|----------|-----------|
| Risk level (`high` / `medium` / …) | Yes — counts toward max utilization across resources |
| Blocking notifications | Yes — code **72** (namespace), **73** (ClusterResourceQuota) when at hard limit |
| Tighten / raise recommendations | No — no workload-derived target from container rightsizing |
| Estimated savings | No — no cost-model rate for object counts in Koku `effective_rates` |

Operators should treat object-count signals as admission-risk indicators, not FinOps dollar impact.

---

## Pod capacity freed

When pod quota can be tightened, the API reports **`capacity_freed.pods_freed`** (count only).
Monthly **`estimated_savings`** for savings-eligible public tightening formulas includes
CPU, memory, and storage request capacity — not pod slots. There is no
`pod_cost_per_month` metric in the cost model.

---

## Recommendation types and risk

| `recommendation_type` | Meaning |
|----------------------|---------|
| `tighten` | Recommended hard limits are below current hard — reclaim stranded quota |
| `raise` | Usage or recommendation totals are near the hard limit — admission risk |
| `optimal` | Quota is reasonably aligned with workload needs |
| `none` | No hard limits on the namespace snapshot |
| `unknown` | A participating used value is unknown; ROS does not fabricate a verdict |

| `risk_level` | Typical utilization (max across CPU/memory request/limit) |
|--------------|-----------------------------------------------------------|
| `high` | ≥ high-risk threshold (default 90% of hard) |
| `medium` | ≥ medium threshold (default 70%) |
| `low` | Below medium but non-zero |
| `none` | No utilization signal |
| `unknown` | A participating used value is unknown; sorts after `none` |

Utilization uses the **greater** of quota **used** metrics and container recommendation sums
vs hard limits. An independently observed high signal can still produce `raise`/`high` when
another dimension is unknown.

For `order_by=utilization`, the key is the greatest **known public** utilization across CPU,
memory, storage request, and pods; internal object-count utilization never participates. A row
with no known public utilization has a null sort key rather than a zero key, and null keys sort
last in both directions. Risk and savings use the same null-last rule when their value is
unknown or not computable.

### Used-value presence: omitted, `null`, and `0`

`quota_used` preserves the difference between a missing observation and an observed zero:

- **Object omitted:** no public resource is applicable. Internal object-count state alone
  cannot create the object.
- **Object present with per-field presence:** the possible fields are
  `cpu_request_millicores`, `cpu_limit_millicores`, `memory_request_bytes`,
  `memory_limit_bytes`, `storage_request_bytes`, and `pods`. Applicable fields are
  emitted and non-applicable fields are omitted. A `null` field is
  applicable-but-unknown; a field with `0` is an observed zero.
- **Unknown is not zero:** a missing/empty CSV used value and a legacy row with an ambiguous
  zero stay unknown. Observation provenance, not the numeric value alone, decides whether a
  stored zero is known: a presence-aware explicit `0` is observed, while a positive used value
  from a legacy row remains usable. Unknown values cannot create headroom, capacity freed,
  savings, blocking notifications, grouped totals, or an `optimal` verdict.
- **Per-formula survival:** namespace CPU/memory formulas can still use independently complete
  container aggregates. An independent high signal can still yield `raise`/`high`; otherwise
  an unknown participating value yields `unknown`/`unknown`. When only object-count usage is
  unknown, the verdict remains `unknown` with reason `object_count_used_unknown`, but complete
  public capacity and monetary savings are preserved.

Detail `explanation.recommendation_reason` distinguishes `used_unknown` from
`object_count_used_unknown`. Utilization, savings, and risk ordering place unknown values last
in both directions. CSV export uses an empty cell for unknown/not-applicable used values and
`0` for an observed zero. On presence-aware backends, detail `history[]` always emits
`current_used`, with `null` for unknown rather than omitting it. Pre-#1233 backends may
omit `current_used`; consumers must treat that legacy omission as unknown too.

**Rollout compatibility:** schema expansion/validation alone does not rewrite existing
recommendations or activate presence-aware writers. During a rolling deployment, readers must
continue to accept all three states (including legacy omission); a new server or `robne`
PostgreSQL writer is enabled only through the coordinated cutover, never merely by applying the
additive migration.

### Notification codes

| Code | Name | When emitted |
|------|------|--------------|
| **70** | `QUOTA_NEAR_CAPACITY` | `risk_level` is `high` (utilization near hard limit) |
| **71** | `QUOTA_OVERSIZED` | `recommendation_type` is `tighten` (quota hard exceeds rightsized need) |
| **72** | `QUOTA_BLOCKING` | Any resource at or above hard limit (`used >= hard`) |

Code **73** (`NotifClusterQuotaAtCapacity`) applies to **ClusterResourceQuota** rows only.
See [Notification codes](../architecture/notification-codes.md).

---

## Configuration

Resolution order: **per-org Settings API** → **environment variables** → **compiled defaults** (10 / 90 / 70).

| Variable | Default | Purpose |
|----------|---------|---------|
| `ROS_QUOTA_HEADROOM_PERCENT` | `10` | Margin on recommended hard values (10 → 110% of container rec sums) |
| `ROS_QUOTA_HIGH_RISK_THRESHOLD_PERCENT` | `90` | Triggers `raise` and `high` risk |
| `ROS_QUOTA_MEDIUM_RISK_THRESHOLD_PERCENT` | `70` | `medium` risk band |

**Settings API:** `GET` / `PUT` / `DELETE`
`/api/cost-management/v1/recommendations/openshift/settings/quota`

```json
{
  "headroom_percent": 10,
  "high_risk_threshold_percent": 90,
  "medium_risk_threshold_percent": 70,
  "locked_fields": []
}
```

PUT requires all three percent fields. `high_risk_threshold_percent` must be greater than
`medium_risk_threshold_percent`. Fields listed in `locked_fields` (set via `ROS_QUOTA_*`
env vars) cannot be updated through the API. DELETE clears per-org overrides.

For platform-wide defaults without tenant overrides, use deployment
env vars (Helm `ros.api.quotaRecommendations` on cost-onprem).

| Feature | Runtime tuning |
|---------|----------------|
| Idle detection | `GET/PUT/DELETE .../settings/idle-detection` + env locks |
| Snapshot | `GET/PUT .../settings/snapshot` + env locks |
| Container, namespace, node, GPU, PVC | `GET/PUT/DELETE .../settings/thresholds?recommendation_type=...` |
| Business hours | `.../settings/business-hours` (+ cluster/namespace overrides) |
| **ResourceQuota (`quota`)** | `GET/PUT/DELETE .../settings/quota` + env locks |

Disable the feature: `ROS_DISABLED_PLUGINS=quota` or omit `quota` from `ROS_ENABLED_PLUGINS`
(the list endpoint returns 404).

See [Configuration](../configuration.md#resourcequota-recommendations) for deployment notes.

---

## Timing and one-cycle lag

Namespace quota **hard/used** metrics and container **recommendation sums** come from
different ROS CSV files. They can be up to **one operator upload cycle** out of phase.

**Mitigations (implemented):**

- After **container** CSV: quota runs when `recommendation_sets` are written (fresh sums).
- After **namespace** CSV: quota runs again so hard/used and blocking signals use the latest
  `kube_resourcequota` snapshots.

**Accepted behavior:** Split-CSV ingestion cannot merge both signals in a single pass when
only one file type arrives. For steady-state clusters that upload container and namespace
data regularly, one cycle of skew is expected and acceptable. On first deployment, allow one
full report cycle before tighten/raise fully align.

When a bundle includes container CSV, quota runs after container recommendations are
persisted. If only namespace CSV arrives in a cycle, quota refreshes hard/used immediately
but container sums remain from the **previous** cycle until container CSV is processed again.

---

## API

```http
GET /api/cost-management/v1/recommendations/openshift/quota/
GET /api/cost-management/v1/recommendations/openshift/quota/?format=csv
GET /api/cost-management/v1/recommendations/openshift/quota/detail
```

### CSV export

Append `format=csv` (or send `Accept: text/csv`) on the list endpoint to download a flattened
CSV with the same filters, sort, and pagination as JSON. Columns include `cluster_uuid`,
`namespace`, `quota_name`, `recommendation_type`, `risk_level`, savings fields,
`last_observed_at`, and `count` (for `group_by` rows). Used-value columns contain `0` for an
observed zero and an empty cell for unknown or not-applicable values.

### RBAC

When `RBAC_ENABLE=true`, list results are scoped to clusters the caller may read
(`openshift.cluster` permission). `filter[cluster]` for a cluster UUID that is unknown or not
authorized returns **HTTP 200** with an empty `data` array (not 403), matching other ROS list
endpoints.

**Quota rows are namespace-grain, so `openshift.project` grants also narrow them** — the same
rule containers and PVCs follow. The list, `group_by`, CSV export, detail and trend paths admit
only the caller's granted namespaces, composing with (never replaced by) `filter[project]` and
the cluster scope; an out-of-scope namespace answers `404` on detail and trend,
indistinguishable from an unknown one. A project grant names a namespace, not a cluster, so a
granted namespace is readable on every readable cluster.

**ClusterResourceQuota rows are cluster-grain**, so a project grant does not imply its parent
cluster: an identity holding `openshift.project` with no `openshift.cluster` grant gets an empty
`/cluster-quota` list and a `404` on its detail, because a CRQ row aggregates every namespace on
the cluster. See [the cluster-quota RBAC grain](cluster-resource-quota.md#rbac-grain).

A node-only identity (`openshift.node` with no cluster or project grant) names no namespace and
no cluster, so the quota list, group-by, CSV, detail and trend paths answer their empty shape
(#1119), and so do the cluster-quota paths.

The detail endpoint renders one quota, so `filter[cluster]` there must resolve to exactly
one readable cluster: an alias matching several answers `400` (pass a UUID or a narrower
alias). See [cluster filter](../plugin-reference/query-parameters.md#cluster-filter).

### List filters, sorting, and grouping

| Parameter | Example | Description |
|-----------|---------|-------------|
| `filter[cluster]` | UUID (exact) or alias (partial) | Cluster UUID (exact) or alias (case-insensitive substring; every matching cluster's rows are returned) |
| `filter[project]` | `production` | Limit to one namespace |
| `filter[quota_name]` | `team-alpha-budget` | ResourceQuota object name (exact match) |
| `filter[resource_quota_name]` | `team-alpha-budget` | Alias for `filter[quota_name]` |
| `filter[recommendation_type]` | `tighten,raise` | `tighten`, `raise`, `optimal`, `none`, or `unknown` |
| `filter[risk_level]` | `high,medium` | `high`, `medium`, `low`, `none`, or `unknown` |
| `filter[tag:<key>]` | `production` | Namespace tag filter (requires `ROS_TAGS_ENABLED=true`) |
| `format` | `csv` | Flattened CSV export (`Accept: text/csv` also supported) |
| `order_by` | `utilization` | Sort key: `namespace`, `quota_name`, `utilization`, `estimated_monthly_savings`, `risk_level` |
| `order_how` | `desc` | `asc` (default) or `desc` |
| `group_by[cluster]` | — | Aggregate rows per cluster (sums capacity freed and savings) |
| `group_by[project]` | — | Aggregate rows per namespace |
| `limit` / `offset` | `20` / `0` | Pagination (default limit 20, max 100) |

Do not combine `group_by[cluster]` and `group_by[project]` in one request.

For `order_by=utilization`, `order_by=risk_level`, and
`order_by=estimated_monthly_savings`, unknown/non-computable values sort after all known
values in both `asc` and `desc` directions. Grouped responses omit incomplete member
aggregates rather than exposing a partial sum as complete.

### Detail endpoint

```http
GET /api/cost-management/v1/recommendations/openshift/quota/detail
  ?cluster_uuid={uuid}&namespace={ns}&quota_name={name}
```

Returns the same fields as a list row plus **`history[]`** (up to 30 per-resource snapshots
drawn from 90-day retention). `quota_name` is optional when only one quota exists for the namespace.

### Example response

```json
{
  "meta": {
    "count": 1,
    "limit": 100,
    "offset": 0,
    "currency": "USD"
  },
  "links": {
    "first": "/api/cost-management/v1/recommendations/openshift/quota/?limit=100&offset=0",
    "last": "...",
    "next": null,
    "previous": null
  },
  "data": [
    {
      "cluster_uuid": "550e8400-e29b-41d4-a716-446655440001",
      "namespace": "production",
      "quota_name": "team-alpha-budget",
      "recommendation_type": "tighten",
      "risk_level": "low",
      "quota_hard": {
        "cpu_request_millicores": 100000,
        "memory_request_bytes": 107374182400,
        "storage_request_bytes": 536870912000,
        "pods": 500
      },
      "quota_used": {
        "cpu_request_millicores": 25000,
        "cpu_limit_millicores": null,
        "memory_request_bytes": null,
        "memory_limit_bytes": null,
        "storage_request_bytes": 107374182400,
        "pods": 42
      },
      "quota_recommended": {
        "cpu_request_millicores": 36000,
        "memory_request_bytes": 45097156608,
        "storage_request_bytes": 118111600640,
        "pods": 55
      },
      "utilization": {
        "cpu_request_percent": 25.0,
        "storage_request_percent": 20.0,
        "pods_percent": 8.4
      },
      "capacity_freed": {
        "cpu_millicores": 64000,
        "memory_bytes": 62277025792,
        "storage_request_bytes": 418759311360,
        "pods_freed": 445
      },
      "estimated_savings": {
        "value": 142.50,
        "units": "USD",
        "currency": "USD"
      },
      "notifications": {
        "71": {
          "code": 71,
          "severity": "info",
          "description": "ResourceQuota hard limits exceed rightsized workload needs"
        }
      },
      "last_observed_at": "2026-05-28T12:00:00Z"
    }
  ]
}
```

Full schema: [OpenAPI specification](../openapi.md) and [`openapi.json`](../openapi.md).

---

## Operator data

**Compute (required):** `cpu_request_namespace_sum`, `cpu_limit_namespace_sum`,
`memory_request_namespace_sum`, `memory_limit_namespace_sum`.

**Compute used (optional):** `cpu_request_namespace_used`, `cpu_limit_namespace_used`,
`memory_request_namespace_used`, `memory_limit_namespace_used`.

**Extended resources (optional, current operator builds):** storage request hard/used,
`pods_*`, `object_count_*`, and per-quota `quota_name`.

Older operators without `*_namespace_used` columns still work. Missing used values stay
unknown; namespace CPU/memory formulas may still use independently complete container
recommendation sums, while storage/pods formulas without a known used input do not emit a
fabricated value.

---

## Roadmap / Future Work

### Quota UI (deferred)

The **`quota`** and **`cluster-quota`** plugins, settings APIs, detail endpoints, notification
codes **70–73**, and `history[]` on detail responses are **API-ready**. Dedicated **koku-ui**
views are planned as future work (large effort; deferred from the ResourceQuota status report).

Planned UI scope:

- **List view** — utilization, risk level, recommendation type, estimated savings
- **Detail view** — hard / used / recommended breakdown, capacity freed, notifications
- **ClusterResourceQuota view** — aggregate CRQ recommendations across namespace selectors
- **Notifications** — surface codes 70–73 in the optimizations experience
- **Trends** — historical recommendation snapshots from detail `history[]`

Until UI ships, use the REST API or internal tooling. See
[UI integration guide](../ui-integration-guide.md#4b-resourcequota-and-clusterresourcequota-recommendations)
and [Deferred: Quota UI](../historical/feature-status-archive.md#deferred-quota-detail-ui-historical).

### Savings and fleet rollup

Each quota list or detail row may include **`estimated_savings`** when its public
CPU/memory/storage tightening formula is complete, including the object-count-only `unknown`
exception. Those values are persisted per row and refresh on ingestion and when Koku calls
`POST /api/cost-management/v1/internal/recalculate-savings` with `recommendation_types`
including `quota`.

**`GET /api/cost-management/v1/recommendations/openshift/savings-summary` does not include
quota or cluster-quota savings** in its fleet `total` or `by_plugin` rollup. Use per-row
`estimated_savings` on `GET .../quota/` and `GET .../cluster-quota/` (or the detail endpoints)
for ResourceQuota FinOps totals. ClusterResourceQuota follows the same pattern.

### Limitations

| Limitation | Impact |
|------------|--------|
| **Fleet savings-summary exclusion** | Quota and CRQ `estimated_savings` are per-row only; not summed in `GET .../savings-summary` |
| **Object-count quotas** | Included in risk and blocking (code **72**), but not in tighten/raise or savings |
| **Extended resources** | `requests.ephemeral-storage`, GPU quota, hugepages, custom device plugins — not collected (future work; see [CRQ doc](cluster-resource-quota.md#extended-resources-future-work)) |
| **Pod quota savings** | `pods_freed` is count-only; no `estimated_savings` for pod slots |
| **One-cycle lag** | Container rec sums and namespace quota hard/used can be one operator upload out of phase (see [Timing](#timing-and-one-cycle-lag)) |
| **Savings after cost model change** | Quota and cluster-quota `estimated_savings` refresh on ingestion and via Koku→ROS savings recalculation (same as container/node/PVC). See [Cost Integration — Savings recalculation](../architecture/cost-integration.md#savings-recalculation-after-cost-model-changes) |
| **Per-quota identity (legacy operators)** | Without `quota_name` in namespace CSV, multiple ResourceQuota objects merge into one row |

**Not planned:** Dollar savings for freed pod quota slots (see internal doc
*Pod savings feasibility*, `docs/features/quota-recommendations.md`).
Use **`pods_freed`** for capacity reporting and node consolidation savings for node-level FinOps impact.
