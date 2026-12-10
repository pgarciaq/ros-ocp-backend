# PVC Right-Sizing

> **Last verified:** 2026-12-10

!!! info "Quick Facts"
    **What it does:** Identifies over-provisioned, under-provisioned (near-full), and orphaned PersistentVolumeClaims  
    **Data source:** koku-metrics-operator storage CSV (Prometheus: `kubelet_volume_stats_capacity_bytes`, `kubelet_volume_stats_used_bytes`)  
    **Update frequency:** Once per day (each ROS report ingestion cycle)  
    **Plugin:** `pvc` (priority 30, on by default in the native engine)  
    **API:** `GET /api/cost-management/v1/recommendations/openshift/pvcs`  
    **Configurable:** Yes — per-org Settings API + admin env vars (`ROS_PVC_*`)  
    **Key thresholds:** oversized when max usage &lt; 20% of capacity (default), near-full &gt; 85%, orphaned zero usage for `min_trend_days` (default 2)  
    **Savings:** Yes on **oversized** (capacity reduction) and **orphaned** (full capacity reclaim) when `KOKU_MASU_URL` and savings estimates are enabled

## Overview

PVC (PersistentVolumeClaim) right-sizing analyzes storage capacity vs. actual
usage and classifies PVCs to help reduce storage costs and prevent outages.

## How it works

```mermaid
flowchart TD
  Prom[Prometheus / operator metrics] --> CSV[Storage usage CSV]
  CSV --> Digest[Daily PVC digests]
  Digest --> Util[Compute utilization %]
  Util --> Compare{vs thresholds}
  Compare -->|under 20% utilization| Oversized[oversized — resize down]
  Compare -->|over 85% or growth trend| NearFull[near_full — expand]
  Compare -->|zero usage min_trend_days+| Orphaned[orphaned — delete candidate]
  Compare -->|20–85%| Healthy[healthy — no change]
  Oversized --> API[GET .../pvcs]
  NearFull --> API
  Orphaned --> API
  Healthy --> API
```

1. **Collection** — The koku-metrics-operator reports PVC capacity and usage
   (`persistentvolumeclaim_capacity_bytes`, `persistentvolumeclaim_usage_byte_seconds`)
   in hourly storage CSV rows.
2. **Digestion** — ROS aggregates samples into `daily_pvc_digests` (min/max/avg usage per day).
3. **Utilization** — For each PVC in the configured term window, max usage is compared
   to provisioned capacity to compute `usage_ratio`.
4. **Classification** — Thresholds flag **oversized** (under-provisioned waste),
   **near-full** (capacity risk, including growth projection), **orphaned** (zero usage),
   or **healthy** (no action).
5. **Recommendation** — `RecommendPVCs()` writes `pvc_recommendation_sets` with
   recommended capacity, `resize_note`, notifications, and optional dollar savings.

## Data Source

The koku-metrics-operator already collects PVC metrics and writes them as
`cm-openshift-storage-usage-YYYYMM.csv` files in the upload tarball. No operator
changes are required for data collection.

> **Labels do not gate PVCs:** the storage CSVs come from the cost pipeline,
> which covers all namespaces. Setting (or not setting)
> `cost_management_optimizations` on a namespace changes container and
> namespace-quota collection only — PVC data for that namespace flows
> identically either way. There is currently no supported way to exclude
> individual namespaces from PVC collection.

> **File routing (implemented):** The storage CSV is in the manifest `files`
> array (cost pipeline). The Koku listener was updated to also route it to the
> ROS Kafka topic — see `koku/masu/external/kafka_msg_handler.py` (the
> `_ros_extra_patterns` tuple). See the [snapshot staleness design doc](snapshot-staleness.md) for the
> architectural rationale behind this "Strategy A" approach.

**CSV columns used:**
- `interval_start`, `interval_end` — time window
- `namespace`, `persistentvolumeclaim`, `persistentvolume`, `storageclass`
- `pod` — mounting pod name (API `mounted_by`, persisted as `last_seen_pod`)
- `vm_name` — KubeVirt VM name when the operator storage CSV includes it
- `persistentvolumeclaim_capacity_bytes` — provisioned capacity
- `persistentvolumeclaim_usage_byte_seconds` — usage × seconds (converted to bytes)
- `volume_request_storage_byte_seconds` — request × seconds

> **Configurable terms:** PVC uses the TermProvider trait with defaults of
> 7d (short), 30d (medium), 90d (long). The maximum allowed window is 365 days
> (storage growth patterns are slow-moving). Terms can be customized per-tenant
> via the Settings API or locked by administrators via environment variables.

## Classification

PVC recommendations use **capacity/usage types** (`oversized`, `near_full`,
`orphaned`, `healthy`) — not the container `idle_state` system (`active` /
`idle` / `zombie`). **Orphaned** means the PVC has no mounting pods and
sustained zero usage in digests; `idle_since` / `idle_duration_days` on
orphaned rows track unused duration only.

| Type | Condition | Action |
|------|-----------|--------|
| **Oversized** | max usage / capacity < 20% (sustained `min_trend_days`, default 2) | Recommends 2× max usage (min 1 GiB) |
| **Near-full** | max usage / capacity > 85% | Recommends expansion to 2× current usage |
| **Orphaned** | no mounting pods; zero usage for `min_trend_days`+ (default 2) | Recommends deletion |
| **Healthy** | usage between 20-85% | No action needed |

### Minimum data requirements

Two independent thresholds apply per term (`short`, `medium`, `long`):

| Purpose | Setting | Default | Effect when not met |
|---------|---------|---------|-------------------|
| **Classification** (oversized / orphaned) | `min_trend_days` | 2 | PVC stays **healthy** (or near-full on usage ratio alone) |
| **Confidence** | term `min_data_days` | 3 / 14 / 30 | `confidence_level` &lt; 1.0; notification code **1** (low confidence) |
| **Growth projection** | `max(term min_data_days, min_trend_days)` | 3 / 14 / 30 | `growth_bytes_per_day` = 0 and `days_to_full` omitted (`null`) |

Classification can appear after **2** digest days, but growth fields require the
**term's** minimum digest count (defaults: short **3**, medium **14**, long **30**).
The same PVC can therefore show `days_to_full` on the short term but not on medium
or long when history is shorter than the longer term thresholds — this is expected,
not a UI bug.

Configure term windows via `GET/PUT .../settings/terms?recommendation_type=pvc`.
Configure `min_trend_days` via `GET/PUT .../settings/pvc`. See
[Configurability — PVC](../architecture/configurability.md#pvc).

## Growth Trend Projection

When digest count in the term window meets the growth threshold above, ROS runs
weighted least squares (WLS) linear regression on daily average usage and sets
`growth_bytes_per_day` (slope in bytes/day). When slope is positive and capacity
is finite, `days_to_full` projects when the PVC will reach capacity at the current
rate.

If the threshold is **not** met, growth projection is skipped entirely:
`growth_bytes_per_day` is stored as **0** and `days_to_full` is **null** (omitted
from list rows). Classification and recommended capacity still apply from usage
ratio alone; only the trend and runway fields are withheld.

PVCs with `days_to_full < days_to_full_alert` (default **30**) receive a near-full
notification even if current usage is below 85%.

## Operational Notes

The API response includes a `resize_note` field with important context:

- **Oversized**: "Kubernetes does not support in-place PVC shrinking. Reducing
  this PVC requires creating a smaller volume, migrating data, and deleting the
  original."
- **Orphaned**: "This PVC has zero usage. If the data is no longer needed,
  deleting the PVC will reclaim the backing storage volume."

**Why PVC right-sizing saves money:** With dynamic provisioning (EBS, Azure Disk,
Ceph RBD via CSI), the backing volume is exactly the size of the PVC request.
You pay for provisioned capacity, not used capacity. Oversized PVCs mean paying
for storage you don't use.

## Dollar savings estimates

When `KOKU_MASU_URL` is configured and `ROS_SAVINGS_ESTIMATES_ENABLED=true` (default),
ROS computes `estimated_monthly_savings` at ingestion (structured `{value, units}` in API
responses) using storage rates from Masu `effective_rates`:

| Classification | Formula |
|----------------|---------|
| **Oversized** | `(current_gib − recommended_gib) × storage_gb_request_per_month` (falls back to `storage_gb_usage_per_month` when the request rate is zero) |
| **Orphaned** | `current_gib × storage_gb_request_per_month` — full monthly cost of provisioned capacity recoverable by deleting the PVC |

**Near-full** and **healthy** PVCs do not receive positive savings estimates (expansion
would imply additional monthly cost). Requires migration **000070**. When Masu is
unavailable or savings are disabled, savings are omitted or zero and notification code
**25** (`NotifNoCostData`) is appended.

Full plugin matrix and troubleshooting: [../architecture/cost-integration.md](../architecture/cost-integration.md).

## Fleet savings rollup

Fleet-level PVC savings visibility is available on the cross-plugin summary endpoint:

`GET /api/cost-management/v1/recommendations/openshift/savings-summary`

The response includes `by_plugin.pvc` with total estimated monthly savings across all PVC
recommendations for the selected `engine` (default `cost`) and `term` (default `medium`). Pair this
with the PVC list endpoint when building Optimizations overview totals.

## Realizing PVC savings (migration path)

Most CSI drivers and cloud block storage backends **do not support in-place PVC
shrinking**. When ROS classifies a PVC as oversized, `estimated_monthly_savings`
reflects the monthly cost difference between the current provisioned size
and the recommended size — but realizing that savings requires a manual migration:

1. Create a new PVC at the recommended (smaller) size.
2. Copy or migrate application data to the new volume (for example via a temporary
   Job, Velero, or application-specific tooling).
3. Update the workload to mount the new PVC.
4. Delete the old PVC to release the backing volume and stop paying for unused capacity.

The API `resize_note` on oversized PVCs repeats this guidance. Near-full and
orphaned PVC recommendations follow different actions (expand or delete). See
[Negative savings](../architecture/cost-integration.md#negative-savings) when a
near-full recommendation implies expansion (negative savings = additional monthly cost).

## Notification Codes

| Code | Severity | Message |
|------|----------|---------|
| 20 | WARNING | PVC has zero usage across all intervals |
| 25 | INFO | No cost data available — savings estimate not computed |
| 29 | INFO | PVC capacity significantly exceeds sustained usage — consider shrinking |
| 30 | WARNING | PVC usage approaching capacity — consider expanding or investigate growth |

## API

### List

`GET /api/cost-management/v1/recommendations/openshift/pvcs`

Returns one row per PVC for the selected **term** (default `medium`). Use the detail
endpoint for all terms plus daily usage history.

### Detail

`GET /api/cost-management/v1/recommendations/openshift/pvcs/detail`

Required query parameters: `cluster_uuid` (or `filter[cluster]`), `namespace` (or
`filter[project]`), `persistentvolumeclaim` (or `pvc_name`). Response includes a
`terms` map (`short`, `medium`, `long`) and `historical_usage` (daily min/max/avg
from `daily_pvc_digests`).

The detail route renders one PVC, so `filter[cluster]` must resolve to exactly one
readable cluster: an alias matching several answers `400` (pass a UUID or a
narrower alias). See
[cluster filter](../plugin-reference/query-parameters.md#cluster-filter).

### Query Parameters (list)

Bracket syntax is preferred; flat ROS aliases are also accepted. See
[API query parameters](../plugin-reference/query-parameters.md).

| Parameter | Type | Description |
|-----------|------|-------------|
| `filter[cluster]` | UUID (exact) or alias (partial) | Filter by cluster (`cluster`, `cluster_uuid`) |
| `filter[project]` | string | Filter by namespace (`namespace`, `project`) |
| `filter[recommendation_type]` | enum | `oversized`, `near_full`, `orphaned`, `healthy` |
| `filter[term]` | enum | `short`, `medium`, `long` (default `medium`); aliases `short_term`, `medium_term`, `long_term` also accepted |
| `filter[storageclass]` | string | Filter by StorageClass name |
| `filter[tag:<key>]` | string | Tag filter (when `ROS_TAGS_ENABLED=true`) |
| `order_by` | string | Sort column (default `usage_ratio`) |
| `order_how` | string | `asc` or `desc` (default `desc`) |
| `limit` | int | Results per page (1–100, default 20) |
| `offset` | int | Pagination offset |
| `format` | string | `csv` for CSV export (`Accept: text/csv` also supported) |

**Allowed `order_by` values:** `usage_ratio` (default), `estimated_monthly_savings`
(deprecated alias `estimated_monthly_savings_usd`), `pvc_name` / `persistentvolumeclaim`,
`capacity_bytes`, `recommendation_type`, `namespace`.

### List response

```json
{
  "meta": { "count": 3, "limit": 20, "offset": 0, "currency": "USD" },
  "links": { },
  "data": [
    {
      "cluster_uuid": "aaaaaaaa-...",
      "namespace": "production",
      "persistentvolumeclaim": "old-logs",
      "mounted_by": "virt-launcher-old-logs-x9y8z",
      "persistentvolume": "pv-123",
      "storageclass": "gp3",
      "capacity_bytes": 107374182400,
      "usage_bytes_max": 0,
      "usage_ratio": 0.0,
      "recommendation_type": "orphaned",
      "recommended_bytes": null,
      "idle_since": "2026-05-01",
      "idle_duration_days": 14,
      "days_to_full": null,
      "growth_bytes_per_day": 0,
      "estimated_monthly_savings": { "value": "12.50", "units": "USD" },
      "notifications": {
        "20": { "type": "WARNING", "message": "PVC has zero usage...", "code": 20 }
      },
      "data_days": 14,
      "term": "medium",
      "resize_note": "This PVC has zero usage. If the data is no longer needed, deleting the PVC will reclaim the backing storage volume."
    }
  ]
}
```

`mounted_by` is the most recently observed pod that mounted the PVC (from the storage
CSV `pod` column, persisted as `last_seen_pod`). It is display context only — not a
stable workload identity for VM correlation (see [known issues](../historical/feature-status-archive.md#pvc--storage-rightsizing-req-63)).

`vm_name` is set when the mounting pod is a `virt-launcher-*` workload and the operator
storage CSV includes the `vm_name` column (authoritative KubeVirt VM link).

**Orphan idle fields:** `idle_since` (first date with zero usage, `YYYY-MM-DD`) and
`idle_duration_days` (days since `idle_since` at the last classification run) appear on
**orphaned** PVCs only.

### CSV export

List endpoint supports flattened export for spreadsheets and integrations:

```
GET /api/cost-management/v1/recommendations/openshift/pvcs?format=csv
```

Use `Accept: text/csv` for explicit content negotiation. Export respects the same
filters as the JSON list (`filter[cluster]`, `filter[project]`, `filter[term]`, etc.).
Pagination uses `limit` and `offset` (max **100** records per request; default 20).

CSV columns (23): `cluster_uuid`, `namespace`, `persistentvolumeclaim`,
`mounted_by`, `vm_name`, `persistentvolume`, `storageclass`,
`recommendation_type`, `usage_ratio`, `capacity_bytes`, `usage_bytes_max`,
`recommended_bytes`, `days_to_full`, `growth_bytes_per_day`,
`estimated_monthly_savings_value`, `estimated_monthly_savings_units`,
`confidence_level`, `idle_since`, `idle_duration_days`, `data_days`, `term`,
`resize_note`, `notification_codes`.

### Detail response (excerpt)

```json
{
  "cluster_uuid": "aaaaaaaa-...",
  "namespace": "production",
  "persistentvolumeclaim": "old-logs",
  "mounted_by": "virt-launcher-old-logs-x9y8z",
  "storageclass": "gp3",
  "capacity_bytes": 107374182400,
  "terms": {
    "short": { "recommendation_type": "healthy", "usage_ratio": 0.45, "term": "short" },
    "medium": { "recommendation_type": "orphaned", "usage_ratio": 0.0, "term": "medium" }
  },
  "historical_usage": [
    {
      "date": "2026-05-01",
      "capacity_bytes": 107374182400,
      "usage_bytes_min": 0,
      "usage_bytes_max": 0,
      "usage_bytes_avg": 0
    }
  ]
}
```

## Settings

Per-organization PVC classification thresholds are managed at:

- `GET /api/cost-management/v1/recommendations/openshift/settings/pvc`
- `PUT /api/cost-management/v1/recommendations/openshift/settings/pvc`
- `DELETE /api/cost-management/v1/recommendations/openshift/settings/pvc` (reset to defaults)

Key threshold fields:

| Field | Purpose |
|-------|---------|
| `oversized_threshold` | Max usage / capacity below this fraction → **oversized** (default `0.20`) |
| `near_full_threshold` | Usage / capacity above this fraction → **near_full** (default `0.85`) |
| `min_trend_days` | Minimum days of usage data before computing a growth slope |
| `days_to_full_alert` | Fire a near-full alert when projected days-to-full falls below this value (default `30`) |

Orphaned classification requires sustained zero usage for at least `min_trend_days`
(default **2** digest days) — the same classification gate as oversized — not the
active term's `min_data_days`. Term windows themselves
are configured at `GET/PUT .../settings/terms?recommendation_type=pvc`.

Administrators can lock fields with `ROS_PVC_*` environment variables. See the
[PVC section in Configurability](../architecture/configurability.md#pvc) for the full parameter
matrix, defaults, and env var names.

## Database Tables

### `daily_pvc_digests` (partitioned by `bucket_date`)

Daily aggregated PVC metrics. Unique on `(cluster_uuid, namespace, pvc, date)`.

### `pvc_recommendation_sets`

Current PVC recommendations. Unique on `(org_id, cluster_uuid, namespace, pvc, term)`.
Overwritten on each ingestion cycle (one row per term).

## Key Files

| File | Purpose |
|------|---------|
| `internal/ingestion/pvc.go` | CSV parsing, digest computation, upsert |
| `librobne/pvc/recommend.go` | Classification, growth trend, DB write |
| `internal/engine/pvc/pvc_savings.go` | Dollar savings from Masu storage rates |
| `internal/api/handlers_pvc.go` | API handler |
| `migrations/000047_create_pvc_tables.up.sql` | Schema |
| `migrations/000048_add_pvc_notification_codes.up.sql` | Notification seed |
| `migrations/000070_add_node_pvc_savings_columns.up.sql` | `estimated_savings_cents` column |
| `migrations/000113_fix_pvc_recommendation_term_unique.up.sql` | Per-term unique key on `pvc_recommendation_sets` |
| `migrations/000114_add_pvc_last_seen_pod.up.sql` | `last_seen_pod` on digests and recommendations (`mounted_by` in API) |
| `internal/api/handlers_pvc_detail.go` | Detail handler (multi-term + historical usage) |

## Manual QE Verification

```bash
# 1. Generate OCP data with storage metrics (nise includes storage by default)
# 2. Ingest data
# 3. Query PVC recommendations:
IDENTITY=$(echo -n '...' | base64 -w0)
curl -s -H "x-rh-identity: $IDENTITY" \
  'http://localhost:8000/api/cost-management/v1/recommendations/openshift/pvcs' \
  | python3 -m json.tool

# Filter by type:
curl -s -H "x-rh-identity: $IDENTITY" \
  'http://localhost:8000/api/cost-management/v1/recommendations/openshift/pvcs?filter[recommendation_type]=oversized'

# Check digest data directly:
psql -c "SELECT * FROM daily_pvc_digests LIMIT 10;"
psql -c "SELECT * FROM pvc_recommendation_sets ORDER BY usage_ratio DESC LIMIT 10;"
```

## RBAC grain

**PVC lists are project-scoped** (owner decision #873, 2026-11-20): PVCs are
namespace-scoped resources — the same grain as containers — so
`openshift.project` grants narrow the PVC list, group-by, and CSV paths,
composing with (never replacing) client filters and the `openshift.cluster`
scope (#752's composition rule). A project-restricted caller sees only their
namespaces' PVCs; an empty project grant set denies; absent or `*` grants
mean unscoped. Node-grain surfaces (node-utilization, GPU MIG) are
deliberately not project-scoped — see the grain split on #789/#873.

A node-only identity (`openshift.node` with no cluster or project grant) names
no cluster and no namespace, so the PVC list, group-by and CSV paths answer
their empty shape (`200` with `data: []`), never an unfiltered organization
inventory (#1119). The same rule governs the `/pvcs/detail` and
`/quality/pvcs` siblings.

`/pvcs/detail` resolves one PVC in one namespace, so the namespace must also be
inside the caller's project scope: a project-restricted caller naming another
namespace's PVC gets `404` — indistinguishable from a PVC that does not exist, the
same convention the quota detail route follows (#1162). Pinned by
`TestPVCDetail_ProjectGrantCannotReadAnotherNamespace`.
