# Koku Integration Contract

> **Last verified:** 2026-12-26

This document describes integration between ROS-OCP-Backend and Koku: **data ingestion**,
**tag filtering**, **cost/savings estimation** (`effective_rates`), **savings recalculation**,
and **business-hours reship** (`reship_ros`).

For recommendation thresholds and term configuration (not cost-specific), see
[Recommendation Engine Reference](recommendation-engines.md).

## Overview

ROS-OCP-Backend fetches cost model rates from Koku to compute estimated monthly savings for each recommendation. The integration uses Koku's internal `effective_rates` endpoint.

**Cost rate source:** Rates are sourced exclusively from Koku cost models via the
`effective_rates` API. ROS does not provide a standalone cost-rate configuration
endpoint. To change rates, update the cost model in Koku (which triggers rate refresh
on the next ingestion cycle or via [savings recalculation](#savings-recalculation-after-cost-model-changes)
when configured).

## Integration map

| Integration | Direction | Contract | ROS implementation | Koku implementation |
|-------------|-----------|----------|-------------------|---------------------|
| **Data ingestion** | Koku → ROS (Kafka + S3) | [Data ingestion](#data-ingestion-contract) · [`kafka-schema.md`](kafka-schema.md) | `internal/kafka/consumer.go`, `internal/services/report_processor.go` | [`masu/external/ros_report_shipper.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/external/ros_report_shipper.py), [`kafka_msg_handler.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/external/kafka_msg_handler.py) |
| **Effective rates** | ROS → Koku (HTTP GET) | [Effective rates](#effective-rates-endpoint) | [`internal/costdata/provider.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/costdata/provider.go) | [`masu/api/effective_rates.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/effective_rates.py) |
| **Savings recalculation** | Koku → ROS (HTTP POST) | [Savings recalculation](#savings-recalculation-after-cost-model-changes) | [`internal/engine/savings_recalculate.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/savings_recalculate.go) | [`masu/processor/ros_savings_recalc.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/processor/ros_savings_recalc.py) |
| **Tag filtering** | DB (on-prem) or HTTP push (SaaS) | [Tag filtering](../features/tag-filtering.md) | [`internal/tags/`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/tags/) | [`masu/processor/ros_tag_sync.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/processor/ros_tag_sync.py) (SaaS only) |
| **Business-hours reship** | ROS → Koku (HTTP POST) | [Reship](#business-hours-reship-reship_ros) | [`internal/reship/`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/reship/) | [`masu/api/reship_ros.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/reship_ros.py) |
| **User currency** | ROS → Koku (HTTP GET) | [Multi-currency](#multi-currency-savings-conversion) | [`internal/costdata/provider.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/costdata/provider.go) | [`masu/api/user_currency.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/user_currency.py) |
| **Exchange rate** | ROS → Koku (HTTP GET) | [Multi-currency](#multi-currency-savings-conversion) | [`internal/costdata/provider.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/costdata/provider.go) | [`masu/api/exchange_rate.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/exchange_rate.py) |

Koku architecture overview: [`koku/docs/architecture/ros-ocp-integration.md`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/docs/architecture/ros-ocp-integration.md) (sibling repository).

---

## Data ingestion contract

ROS does **not** read Koku PostgreSQL line-item tables for recommendations. Usage data flows through the **same operator upload pipeline** as Cost Management, with ROS-specific CSVs shipped separately.

### Pipeline

1. **koku-metrics-operator** uploads a tarball to ingress (`/api/ingress/v1/upload`) containing `manifest.json` with `resource_optimization_files` (ROS container, namespace, GPU, storage, VM, quota CSVs).
2. **Koku listener** processes cost CSVs; [`ROSReportShipper`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/external/ros_report_shipper.py) copies ROS files to the ROS S3 bucket and publishes one Kafka announce per file.
3. **ROS processor** consumes `platform.upload.announce`, filters `category == "ros"`, downloads the presigned CSV URL, parses rows, and writes digests/recommendations to the **ROS PostgreSQL** database.

ROS and Koku use **separate databases**. The only shared persistence in on-prem **advanced** mode is PostgreSQL **instance** access for tag filtering (`ROS_TAGS_SOURCE=db`). The cost-onprem chart defaults to `api` (push sync into `org_container_keys.resolved_tags`).

### Kafka message shape

Documented in [`kafka-schema.md`](kafka-schema.md). Reship uses the same Kafka payload as initial upload (see [Business-hours reship](#business-hours-reship-reship_ros)).

### Manifest contract

| Field | ROS uses |
|-------|----------|
| `resource_optimization_files[]` | Filenames Koku ships to ROS S3 (container, namespace, GPU, storage, VM, quota CSVs) |
| `files[]` | Koku cost pipeline only (pod/node labels, etc.) — not consumed by ROS |

CSV column headers must match koku-metrics-operator output ([`librobne/csv/csv_contract_test.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/csv/csv_contract_test.go) for container ROS; [`internal/ingestion/csv_contract_test.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/ingestion/csv_contract_test.go) for cluster quota).

---

## Tag filtering (enabled tag keys)

ROS recommendation list APIs support `filter[tag:key]=value`. Tag **keys** are governed by Koku's **enabled tag keys** (`reporting_enabledtagkeys`, managed via Cost Management **Settings → Tags** and [`masu/api/enabled_tags.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/enabled_tags.py) for pipeline enablement). Tags do **not** flow through `effective_rates` or the ingestion Kafka message; they are a parallel concern.

| Deployment | Chart default | Binary default | How tags reach ROS |
|------------|---------------|----------------|-------------------|
| **On-prem** (cost-onprem chart) | `api` | `db` | **api:** Koku Celery [`sync_ros_ocp_tags`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/processor/ros_tag_sync.py) POSTs to ROS `POST /api/cost-management/v1/internal/tags/sync` (chart default). **db (advanced):** ROS JOINs Koku's `reporting_ocptags_values` at query time on a shared PostgreSQL instance — no HTTP sync; `reporting_enabledtagkeys` supplies the key catalog and the startup probe |
| **SaaS** | `api` | `api` | Same push path as on-prem `api` mode |

Detailed docs:

- [Tag Filtering](../features/tag-filtering.md) — filter syntax, lifecycle, SQL paths, and push-auth (`api` mode)
- [Configuration — tags](../configuration.md#tag-sync) — env vars and chart defaults
- Koku: [`ros-ocp-integration.md` § Tag Sync](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/docs/architecture/ros-ocp-integration.md#tag-sync-koku--ros)

---

## Effective rates endpoint

```
GET {KOKU_MASU_URL}/api/cost-management/v1/effective_rates/
```

### Query Parameters

| Parameter | Type | Description |
|-----------|------|-------------|
| `org_id` | string | Organization ID (without `org` prefix) |
| `cluster_id` | string | Cluster UUID |
| `start_date` | string | Start date (YYYY-MM-DD, UTC) |
| `end_date` | string | End date (YYYY-MM-DD, UTC) |
| `money_scale` | string | `microcents` (what ROS sends) or `dollars` (Koku's default when omitted). The response echoes the scale it used. See [Money scale](#money-scale-461) |

### Response Schema

Every request ROS makes carries `money_scale=microcents`, so this is the payload ROS
actually reads:

```json
{
  "cluster_id": "abc123-...",
  "provider_uuid": "def456-...",
  "currency": "USD",
  "distribution_type": "cpu",
  "money_scale": "microcents",
  "markup_pct": 1000,
  "configured_rates": {
    "cpu_core_usage_per_hour": {
      "infrastructure": 0,
      "supplementary": 700000
    },
    "cpu_core_request_per_hour": {
      "infrastructure": 0,
      "supplementary": 20000000
    },
    "memory_gb_usage_per_hour": {
      "infrastructure": 0,
      "supplementary": 900000
    },
    "memory_gb_request_per_hour": {
      "infrastructure": 0,
      "supplementary": 5000000
    },
    "node_cost_per_month": {
      "infrastructure": 100000000000,
      "supplementary": 0
    },
    "gpu_cost_per_month": {
      "infrastructure": 180000000000,
      "supplementary": 0
    },
    "storage_gb_request_per_month": {
      "infrastructure": 0,
      "supplementary": 1000000
    },
    "storage_gb_usage_per_month": {
      "infrastructure": 0,
      "supplementary": 1000000
    }
  },
  "namespace_aggregates": {
    "my-namespace": {
      "cost_model_cpu_cost": 15025000000,
      "cost_model_memory_cost": 8050000000,
      "infrastructure_cost": 50000000000,
      "distributed_cost": 20000000000,
      "cpu_usage_hours": 720000,
      "cpu_request_hours": 1440000,
      "mem_usage_hours": 360000,
      "mem_request_hours": 720000
    }
  }
}
```

`rates[]` (the cost model's rows verbatim — see the Koku-side guide) is integer
micro-cents under **both** scales and is not affected by the parameter.

### Money scale (#461)

The producer and the ROS consumer deploy separately, so the scale is negotiated per
request instead of assumed:

| `money_scale` | `configured_rates`, `namespace_aggregates` money, `markup_pct` | `rates[]` |
|---|---|---|
| `microcents` — **ROS sends this** | integer micro-cents (`1 USD = 100_000_000`); hour fields are integer **milli-hours** under their unchanged names; `markup_pct` is integer **basis points** (`10%` → `1000`) | integer micro-cents |
| `dollars` — Koku's default | float dollars and float hours; `markup_pct` float percent | integer micro-cents |

ROS requires `microcents` and treats anything else as a contract error. A Masu build
that predates #461 ignores the parameter, answers `"money_scale": "dollars"` (or omits
the field), and ROS fails the fetch by name:

```
koku effective-rates answered money_scale="dollars"; this build requires "microcents"
(the Koku/Masu build predates #461 or ignored the parameter)
```

That failure sets `costData = nil`, appends `NotifNoCostData` (**25**), and leaves
savings at `$0` — visibly unavailable rather than off by 10⁸. Two independent guards
produce it: the echoed scale, and the integer field types (a float money or hours
value fails to decode). **Deploy Masu before ROS** when upgrading, or accept the
`NotifNoCostData` window.

## How ROS Uses Cost Data

### OCP-on-cloud clusters (OCP on AWS / Azure / GCP)

When Koku has **both** the OpenShift source and the matching cloud source configured
and OCP-on-cloud correlation has run, Koku back-populates `infrastructure_raw_cost`
on `reporting_ocpusagelineitem_daily_summary` with amortized cloud infrastructure
spend (for example EC2/EBS on AWS). The masu `effective_rates` endpoint sums this
into `namespace_aggregates[].infrastructure_cost` (plus markup in the same field).

ROS consumes that aggregate in [`internal/engine/savings.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/savings.go)
alongside cost-model CPU/memory costs and distributed overhead. **No extra ROS work
is required for OCP-on-cloud** — container savings already reflect real correlated
cloud spend when Koku ingestion and correlation are healthy.

Prerequisites on the Koku side:

- OCP and cloud sources ingested for the same cluster
- OCP-on-cloud correlation processed (see Koku `back_populate_ocp_infrastructure_costs`)
- An OCP cost model assigned (supplementary rates and distribution type)

On-prem OCP-only clusters use the same code path; `infrastructure_cost` reflects
cost-model infrastructure rates (node/cluster monthly costs) rather than cloud CUR
data.

Koku implementation: `koku/masu/api/effective_rates.py` (sibling repository).

### Stale OCP sources (SaaS operations)

Separate from cost/savings, Koku can detect OCP sources with no manifest
upload for **3+ days** and emit a `cm-operator-stale` platform notification
(Celery task `check_for_stale_ocp_source`). That path is **SaaS-only** (Kafka
to console.redhat.com); on-prem relies on the operator CRD and ROS staleness
(notification code **2**). Manual run: Masu
`GET /api/cost-management/v1/notifications/?stale_ocp_check`. Details:
[Stale detection — Koku-side](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/operations/stale-detection.md#koku-side-stale-source-detection-saas).

### Container Savings

1. Fetch effective rates once per ingestion cycle per cluster ([`report_processor.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/services/report_processor.go))
2. Map `ClusterCostData` → integer `RateCard` **once** (`ClusterCostDataToRateCard`); Koku path is Tier B (namespace spend)
3. Compute savings in [`ApplySavingsEstimates()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/container/savings.go) (`RateCard` + calendar `hoursPerMonth`) and persist `estimated_savings_cents` on ingest (exposed as `estimated_savings_cents` in API JSON)

Savings always use the **`all_hours`** recommendation row. The optional `business_hours` perspective on container and namespace detail responses affects sizing only, not `estimated_savings_cents` or fleet savings totals.

**Formula** (`hours_per_month = HoursInMonth(year, month)` — calendar-accurate; see [ADR-0326](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0326-calendar-accurate-monthly-hours.md); replica count from `desired_replicas` or `pod_count_avg`):

```
cpu_delta_cores = (current_cpu_request_mc - rec_cpu_request_mc) / 1000
mem_delta_gib   = (current_mem_request_kib - rec_mem_request_kib) / (1024 × 1024)

model_cpu_rate = cost_model_cpu_cost / cpu_request_hours
model_mem_rate = cost_model_memory_cost / mem_request_hours
model_savings  = (cpu_delta_cores × model_cpu_rate + mem_delta_gib × model_mem_rate)
                 × hours_per_month × replicas

infra_pool = infrastructure_cost + distributed_cost
infra_rate = infra_pool / cpu_request_hours   (distribution_type = cpu)
          or infra_pool / mem_request_hours   (distribution_type = memory)
infra_savings = (cpu_delta_cores or mem_delta_gib) × infra_rate × hours_per_month × replicas

estimated_monthly_savings = round(model_savings + infra_savings, 2)
```

Idle/abandoned workloads use the same rates but treat **100%** of current CPU + memory allocation (plus apportioned infra/distributed overhead) as recoverable savings.

If the namespace is missing from `namespace_aggregates`, savings stay `$0` and `NotifNoCostData` (code **25**) is appended.

### Node Savings (CPU/memory utilization)

Computed at **ingestion** (same cycle as container recommendations). Each node produces **two engine rows** per term (`cost` and `performance`), mirroring the container `recommendation_engines` pattern:

| Engine | Target utilization | Consolidation |
|--------|-------------------|---------------|
| `cost` | 80% | Recommend node consolidation when underutilized (workloads fit at 80% target) |
| `performance` | 55% | Consolidate only with extreme waste (underutilized + full spare node of headroom) |

Shared classification (underutilized, overcommitted, stranded) uses the same thresholds for both engines.

1. [`runNodeRecommendations()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/services/report_processor.go) reuses the cluster's `effective_rates` fetch from container processing
2. [`RecommendNodes()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/node/recommend.go) classifies once per (node, term), then sizes per engine via [`sizeNodeForEngine()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/node/recommend.go)
3. [`ApplyNodeSavings()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/node/savings.go) compares current vs recommended node CPU cores and memory GiB per engine row
4. Rates from `configured_rates`: `cpu_core_usage_per_hour`, `memory_gb_usage_per_hour`, `node_cost_per_month`
5. When underutilized, `node_cost_per_month` is included per row as `node_count_reduction × node_cost_per_month`. Reduction counts come from [`applyInstanceTypeConsolidation`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/node/recommend.go) (Level 3: group by `instance_type` when present) or per-node binary logic when `instance_type` is empty. **`machineset_name`** on digests is surfaced in list JSON for fleet/UI grouping; consolidation math still keys off `instance_type` or capacity keys until Tier 2 MachineSet plugins ship.
6. **Instance type suggestions** (migration **000123**): for stranded nodes, [`applyFleetInstanceTypeSuggestions`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/node/recommend.go) sets `suggested_instance_type` / `instance_type_reason` using instance types already seen in the cluster (ratio-based, no external catalog).
7. Persisted on `node_recommendations` with PK `(org_id, cluster_uuid, node, term, engine)` (migration **000071**): `estimated_savings_cents`, plus sizing fields from migration **000072** (`recommended_cpu_cores`, `recommended_memory_gib`, `node_count_reduction`)

**Node allocatable capacity:** Ingestion prefers **`node_allocatable_cpu_cores`** and
**`node_allocatable_memory_bytes`** from koku-metrics-operator ROS container CSV rows
(when present). These populate `daily_node_digests` allocatable columns used for
utilization ratios. If absent, the pipeline falls back to
`ROS_NODE_ALLOCATABLE_FACTOR` × observed request totals (default **0.93**), preserving
backward compatibility with older operator builds.

**List API:** `GET /recommendations/openshift/nodes` returns one object per node with nested `recommendation_terms.<term>.recommendation_engines.{cost,performance}`. Shared classification and metrics come from the medium-term cost row when present. Pagination and default sort (`order_by=estimated_savings_cents`) operate on distinct nodes.

Fleet savings summary aggregates container, node, and VM savings for the selected **`engine`** and **`term`** query parameters on `GET /recommendations/openshift/savings-summary` (defaults: **`cost`**, **`medium`**), consistent with container list behavior. PVC totals honor **`term`** only (engine-agnostic). Snapshot totals are **term-independent** (all snapshot rows are summed).

**Formula** (rates = infrastructure + supplementary from `configured_rates`):

```
cpu_savings  = (current_cpu_cores - recommended_cpu_cores) × cpu_core_usage_per_hour × hours_per_month
mem_savings  = (current_memory_gib - recommended_memory_gib) × memory_gb_usage_per_hour × hours_per_month
node_savings = node_count_reduction × node_cost_per_month

estimated_monthly_savings = round(cpu_savings + mem_savings + node_savings, 2)
```

### PVC Savings

Computed at **ingestion** during storage CSV processing:

1. [`processStorageCSVNative()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/services/report_processor.go) fetches `effective_rates` when savings are enabled
2. [`ApplyPVCSavings()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/pvc/pvc_savings.go) uses `(request_gib - recommended_gib) × storage_rate_per_month`
3. Prefers `storage_gb_request_per_month`; falls back to `storage_gb_usage_per_month`
4. Persisted on `pvc_recommendation_sets.estimated_savings_cents` (migration **000070**; API field `estimated_savings_cents`)

**Formula** (`storage_rate` = `storage_gb_request_per_month`, falling back to `storage_gb_usage_per_month` when request rate is zero):

```
current_gib     = request_bytes (or capacity_bytes if request is zero) / 1024³
recommended_gib = recommended_bytes / 1024³
delta_gib       = current_gib - recommended_gib

estimated_monthly_savings = round(delta_gib × storage_rate, 2)   # oversized / near_full

# orphaned (deletion): full provisioned capacity is recoverable
estimated_monthly_savings = round(current_gib × storage_rate, 2)
```

Positive `delta_gib` means the PVC is oversized. **Orphaned** PVCs (zero usage, delete recommendation) use the full `current_gib × storage_rate` — all monthly storage cost is recoverable. Near-full PVCs without a shrink target may still return `$0` when upsizing is required.

### VM Savings

Computed at **ingestion** during VM CSV processing:

1. [`RunVMRecommendations()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/vm/vm_runner.go) fetches `effective_rates` when savings are enabled
2. [`ApplyVMSavings()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/vm/vm_savings.go) compares current vs recommended vCPU and memory using **effective** hourly rates (`max(request, usage)` per metric from `configured_rates`)
3. Optional `vm_cost_per_month` and `gpu_cost_per_month` contribute for idle/abandoned, power-off, and GPU reduction scenarios
4. Persisted on `vm_recommendations` as `estimated_savings_cents` / `savings_currency` (API field `savings`)

**Formula** (rates = infrastructure + supplementary from `configured_rates`; `hours_per_month = HoursInMonth(year, month)`):

```
# Downsize (default)
cpu_savings = (current_vCPU − recommended_vCPU) × effective_cpu_rate × hours_per_month
mem_savings = (current_mem_GiB − recommended_mem_GiB) × effective_mem_rate × hours_per_month

# Idle / abandoned / power-off: full current allocation (+ vm_cost_per_month when configured)
estimated_monthly_savings = round(cpu_savings + mem_savings + vm_monthly + gpu_component, 2)
```

When Masu rates are unavailable or `ROS_SAVINGS_ESTIMATES_ENABLED=false`, API `savings` is JSON `null` (VM does not emit notification code **25**).

### GPU Savings

**MIG and idle GPU savings** are persisted at ingestion and on container savings recalculation:

1. [`StoreGPUClassifications()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/gpu_query.go) runs after container ingestion (and when `recommendation_types` includes `container` on recalculate-savings) and writes `estimated_gpu_savings_cents` on `recommendation_sets` (migration **000136**).
2. Rates use `gpu_cost_per_month` (infrastructure + supplementary) from `configured_rates`.
3. Idle GPUs: savings = full `gpu_cost_per_month`.
4. MIG candidates: savings = `(1 - recommended_slices / total_slices) × gpu_cost_per_month`.
5. [`enrichWithGPU()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/gpu_enrichment.go) reads persisted cents when present; otherwise computes at read time via [`ApplyGPUSavings()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/gpu/recommender.go).

**Node GPU time-slicing** remains **API read-time** (not persisted):

1. [`ComputeNodeTimeslicingRec()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/librobne/gpu/timeslicing.go) uses live candidate selection per node.
2. Exposes `total_node_savings` / `savings_per_gpu` (`MoneyAmount`) on `GET .../gpu/timeslicing` and per-container `estimated_monthly_timeslicing_savings` on container `gpu` blocks.

Time-slicing savings are not aggregated into fleet `savings-summary` (`by_plugin.gpu` = 0). Persisted MIG/idle GPU savings are also excluded from fleet totals today (see [Future: GPU savings persistence (v2)](#future-gpu-savings-persistence-v2)).

GPU API enrichment does **not** append `NotifNoCostData`; savings fields are omitted or `$0` when Masu is unavailable.

### Snapshot cost (dynamic default from effective-rates)

**Snapshot byte sizing (non-goal):** Holding-cost math uses `restore_size_bytes` from
VolumeSnapshot `.status.restoreSize` (logical volume size). ROS and the operator do
**not** scrape CSI- or cloud-provider metrics for actual snapshot bytes consumed on
backend storage — no portable in-cluster signal, high per-driver maintenance, and
[COST-7523](https://redhat.atlassian.net/browse/COST-7523) is the path to billing-accurate
bytes. `restoreSize` may overstate incremental/COW snapshot cost until then (v1 acceptable).

Snapshot recommendations estimate recoverable monthly cost as
`restore_size_bytes × cost_per_gib_month_usd`. The rate is resolved at **ingestion**
with this priority:

1. Per-org Settings API value (`cost_per_gib_month_usd` in `snapshot_settings`) — only when the tenant explicitly set it; a partial PUT of another field does not store the compiled default (it records "unset", so this step falls through)
2. `ROS_SNAPSHOT_COST_PER_GIB_MONTH` env var — admin override (locked in Settings API)
3. `storage_gb_usage_per_month` from Masu `effective_rates` — sum of infrastructure + supplementary from the cluster's OCP cost model (PVC storage usage rate; a better proxy than a hardcoded default)
4. Compiled default `$0.05`/GiB/month

> **Note:** Snapshot savings currently use a flat `cost_per_gib_month_usd` approximation
> (default **$0.05/GiB**). This will be enhanced with billing-derived snapshot costs in
> [COST-7523](https://redhat.atlassian.net/browse/COST-7523).

Step 3 runs only when `ROS_SAVINGS_ESTIMATES_ENABLED=true` and the Masu fetch
succeeds ([`processSnapshotCSVNative()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/services/report_processor.go)
→ [`ResolveSnapshotSettings()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/snapshot/snapshot_settings.go)).
When the kill-switch is off or Masu is unreachable, ingestion uses steps 1, 2, and 4 only.

The Settings API GET/PUT path has no cluster context, so it does **not** report a
cost-model rate (step 3 is resolved per cluster): `cost_per_gib_month_usd` is the
stored tenant value, or the env-locked value, and is `null` when neither is in
force. `cost_per_gib_month_usd_source` (`tenant` | `env` | `unset`) says which
one applies, so the settings page can show an "automatic / per-cluster" state
instead of a number the tenant is not using.
See [features-f-snapshot-staleness.md](../features/snapshot-staleness.md).

**v1 placeholder:** `cost_per_gib_month_usd` (Settings API / env / compiled default)
is an **approximate** holding-cost knob for FinOps prioritization, not billing truth.
Even step 3 (`storage_gb_usage_per_month`) is a PVC usage proxy, not cloud snapshot
line items.

**Future ([COST-7523](https://redhat.atlassian.net/browse/COST-7523)):** Accurate
recoverable cost should be derived from:

- **Cloud provider billing** ingested by Koku (CUR and equivalent exports), where
  snapshot or backup storage charges exist; and/or
- **OCP cost model** user-defined storage rates (today's proxy; future dedicated
  snapshot metric such as `snapshot_gb_per_month`).

Koku work under COST-7523 introduces an **effective cost internal endpoint** (Masu
or successor to today's `effective_rates` path). ROS will call that endpoint to
resolve cluster- and StorageClass-aware snapshot rates instead of relying on the flat
`cost_per_gib_month_usd` chain. Per-StorageClass cost overrides in snapshot settings v2
are tracked in [COST-7563](https://redhat.atlassian.net/browse/COST-7563). See
[features-f-snapshot-staleness.md](../features/snapshot-staleness.md) for component
breakdown (Koku, koku-ui, operator, ROS). Until COST-7523 ships, keep tuning
`/settings/snapshot` for on-prem and demo clusters.

## Plugin savings coverage

| Plugin | Dollar estimates | When computed | Data source |
|--------|------------------|---------------|-------------|
| **Container** | Yes | Ingestion | Masu `effective_rates` → DB `estimated_savings_cents` (API: `estimated_savings_cents`) |
| **GPU** (MIG/idle on container) | Yes | Ingestion + container recalc | Masu `effective_rates` → DB `estimated_gpu_savings_cents` (API: `estimated_monthly_gpu_savings`) |
| **Node GPU time-slicing** | Yes | API read | Masu `effective_rates` → `total_node_savings` / `savings_per_gpu` (`MoneyAmount`) |
| **Node** (CPU/memory utilization) | Yes | Ingestion | Masu `effective_rates` → DB per engine (`cost` 80%, `performance` 55%) → nested API `estimated_savings_cents` |
| **Namespace** | No | — | CPU/memory recommendations only; no USD field |
| **PVC** | Yes | Ingestion | Masu `effective_rates` → DB `estimated_savings_cents` (API: `estimated_savings_cents`) |
| **VM** | Yes | Ingestion | Masu `effective_rates` → DB `estimated_savings_cents` (API: `savings`) — delta between current and recommended VM spec cost |
| **Snapshot** | Yes (recoverable cost) | Ingestion | Settings API / env / effective-rates `storage_gb_usage_per_month` / default |

Migration **000070** adds the savings column to `node_recommendations` and
`pvc_recommendation_sets` (as `estimated_monthly_savings_usd`, renamed to
`estimated_savings_cents` in migration **000137**). Container savings use the existing column on `recommendation_sets`
(relational columns since migration 000028, likewise renamed in 000137).

## Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `KOKU_MASU_URL` | `""` | Koku masu API base URL (e.g., `http://cost-onprem-masu:5042`) |
| `ROS_SAVINGS_ESTIMATES_ENABLED` | `true` | Kill-switch — set `false` to skip all Masu cost fetches |
| `GLOBAL_HTTP_CLIENT_TIMEOUT_SECS` | 30 | HTTP timeout for cost data requests |

## Currency field

Koku's `effective_rates` response includes a top-level `currency` field (ISO 4217,
default `"USD"`). ROS propagates it to API responses that expose monetary values.
Existing `_usd` JSON field names are unchanged for backward compatibility — use
`currency` to format amounts when the cost model uses a non-USD unit.

| Endpoint | `currency` location |
|----------|---------------------|
| Container list / detail | Top-level on each recommendation object |
| GPU blocks on container detail | Top-level on each `gpu.<model>` block |
| `GET .../nodes` (CPU/memory utilization) | `meta.currency` |
| `GET .../gpu/timeslicing` | Top-level on list response |
| `GET .../pvcs` | `meta.currency` |
| `GET .../snapshots` | `meta.currency` |
| `GET .../fleet-summary` | Top-level |
| `GET .../savings-summary` | Top-level |

When Masu is unavailable or savings are disabled, ROS defaults to `"USD"`.
Deploy **koku** (Masu `effective_rates` currency field) before or with
ros-ocp-backend. See [upgrade-runbook.md](../operations/upgrade-runbook.md).

### MoneyAmount.Units consistency

All `MoneyAmount` objects (`{ "value": "1.23", "units": "USD" }`) now have their
`units` field set to the resolved currency from the cost model, matching
`meta.currency` or the per-object `currency` field. Previously, `units` was
hardcoded to `"USD"` regardless of the cost model currency. See
[#363](https://github.com/pgarciaq/ros-ocp-backend/issues/363) and
[ADR-0081](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0081-meta-currency-propagation.md).

Set `ROS_SAVINGS_ESTIMATES_ENABLED=false` on **ros-processor** and **ros-api** to
disable Masu-based dollar savings:

- No HTTP calls to Masu `effective_rates` for container, node, PVC ingest or GPU API enrichment
- Container, node, PVC, and GPU recommendations still produced; savings fields are `$0` / omitted
- `NotifNoCostData` (notification code **25**) on **container, node, and PVC** when savings cannot be computed (GPU omits dollar fields without code 25)
- Snapshot recoverable-cost estimates skip the dynamic effective-rates default (steps 1, 2, and 4 of the snapshot cost chain still apply)

Implementation: [`internal/config/config.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/config/config.go),
[`getCostDataProvider()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/services/report_processor.go),
[`getGPUCostProvider()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/gpu_enrichment.go).

When `KOKU_MASU_URL` is empty (and savings are enabled), a `NilCostDataProvider`
is used — same behavior as the kill-switch: all savings values are $0.00, and
`NotifNoCostData` is appended.

## Error Handling

| Scenario | Behavior |
|----------|----------|
| `ROS_SAVINGS_ESTIMATES_ENABLED=false` | No Masu HTTP calls; ingestion savings `$0`; `NotifNoCostData` on container, node, PVC |
| `KOKU_MASU_URL` empty | Same as kill-switch — `NilCostDataProvider` |
| Koku/Masu unreachable | Log warning, use `NilCostDataProvider` for this cycle |
| Non-200 response | Log error with status + body, skip savings for this cluster |
| JSON decode failure | Log error, skip savings for this cluster |
| Empty `configured_rates` | Savings computed as `$0.00` (no cost model assigned) |
| Namespace missing from aggregates | Container savings `$0`, `NotifNoCostData` for that workload |

### Notification code 25 — `NotifNoCostData`

Defined in migration `000040_add_no_cost_data_notification` as `NO_COST_DATA` (severity **INFO**):

> No cost data available — savings estimate not computed

Emitted on **container**, **node**, and **PVC** recommendations when Masu cost data is unavailable,
`ROS_SAVINGS_ESTIMATES_ENABLED=false`, or (for containers) the workload namespace is absent from
`namespace_aggregates`. API responses expose this as notification code **25**: list rows
include it in `notification_codes` (int array); detail and per-engine blocks include the
full `notifications` map (key `"25"`).

GPU enrichment skips this notification; dollar fields are simply null/zero.

## Authentication

The `effective_rates` endpoint is an **internal masu API** endpoint — it does NOT require `x-rh-identity` authentication. It is only accessible within the cluster network (service-to-service communication). In on-prem deployments, network policies restrict access.

## Freshness

| Savings type | Refresh cadence |
|--------------|-----------------|
| Container (`estimated_savings_cents`) | Ingestion per cluster; also on Koku cost model update when savings recalculation is enabled |
| Node CPU/memory (`estimated_savings_cents`) | Ingestion per cluster; also on Koku cost model update when savings recalculation is enabled |
| PVC (`estimated_savings_cents`) | Storage ingestion per cluster; also on Koku cost model update when savings recalculation is enabled |
| Quota / cluster-quota (`estimated_savings` / `estimated_savings_cents`) | Ingestion per cluster; also on Koku cost model update when savings recalculation is enabled (complete public tightening formulas, including the object-count-only `unknown` exception) |
| GPU MIG/idle (`estimated_gpu_savings_cents`) | Ingestion per cluster; also when `container` is included in savings recalculation |
| GPU node time-slicing | On each API request that enriches GPU data |
| Snapshot recoverable cost | On each snapshot ingestion cycle (resolved rate from settings / env / effective-rates / default) |

The `effective_rates` date range covers the most recent 30 days (configurable via
lookback). Koku cost model updates trigger a savings-only recalculation for
container, node, PVC, quota, and cluster-quota when configured (see [Savings recalculation after cost model changes](#savings-recalculation-after-cost-model-changes)); GPU still refreshes on the next API call.

## Negative savings

Savings values (`estimated_savings_cents`, fleet summary totals, and
per-plugin aggregates) may be **negative**. This is intentional, not a bug.

When a recommendation suggests **more** CPU, memory, storage, or node capacity
than the workload currently requests, the delta is negative and the savings
field reflects an **additional monthly cost** to implement the recommendation.
These upsizing recommendations typically target reliability or performance
(for example, reducing OOM risk, addressing CPU throttling, or expanding a
near-full PVC).

**UI guidance:** koku-ui should display negative savings as an additional cost
(for example, "Additional cost: $X/month") rather than "Savings: -$X/month".
Positive values remain standard savings opportunities.

**Product documentation note for technical writers:** Red Hat Lightspeed Cost
Management end-user documentation should explain that negative savings indicate
a known cost increase when adopting a recommendation that improves performance
or reliability.

## Fleet savings summary API

`GET /api/cost-management/v1/recommendations/openshift/savings-summary` aggregates
persisted savings across all clusters for the authenticated organization.

Implementation: [`internal/api/handlers_savings_summary.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/handlers_savings_summary.go).

Query parameters **`term`** (`short`, `medium`, `long`; default `medium`) and **`engine`** (`cost`, `performance`; default `cost`) select which persisted savings columns are summed. The handler passes these into SQL `WHERE term = $n AND engine = $m` clauses (PVC uses `term` only; snapshot has no `term` filter). **`filter[cluster]`** is only applied when **`group_by[tag:*]`** or **`group_by[idle_state]`** is active. **`filter[project]`** is only applied when **`group_by[tag:*]`** is active (scopes container savings in tag-grouped responses). On the default (ungrouped) savings-summary response, results aggregate across all RBAC-visible clusters — **`filter[cluster]`** and **`filter[project]`** have no effect.

| Field | Source |
|-------|--------|
| `by_plugin.container` | `SUM(estimated_savings_cents)` on active `recommendation_sets` for the requested `term` and `engine` |
| `by_plugin.node` | `SUM(estimated_savings_cents)` on `node_recommendations` for the requested `term` and `engine` |
| `by_plugin.pvc` | `SUM(estimated_savings_cents)` on `pvc_recommendation_sets` for the requested `term` (engine-agnostic) |
| `by_plugin.snapshot` | `SUM(estimated_cost_cents)` on `snapshot_recommendation_sets` (recoverable holding cost; **term-independent**) |
| `by_plugin.vm` | `SUM(estimated_savings_cents)` on `vm_recommendations` for the requested `term` and `engine` |
| `by_plugin.gpu` | Always `$0` — see GPU limitation below |
| `by_cluster.has_cost_data` | `false` when **every** container, node, and PVC recommendation in that cluster has notification code **25** (`NotifNoCostData`) |

The response includes `gpu_savings_note` explaining that GPU dollar estimates
are excluded because they are computed at API read time (see below).

**GPU savings are excluded from fleet `savings-summary` totals** (`by_plugin.gpu` returns
`0`). GPU savings are computed at API read-time per container/node detail request and
are not persisted — they cannot be aggregated into fleet totals without a full table
scan. Consumers must query individual container or node detail endpoints for GPU dollar
savings.

Quota and cluster-quota `estimated_savings` are also excluded from this rollup to avoid
double-counting namespace-level capacity freed against container savings.

## Savings recalculation after cost model changes

When Koku finishes applying cost model rates to `OCPUsageLineItemDailySummary`,
the masu cost model updater notifies ROS to refresh **persisted dollar savings
only** — recommendation sizing and classification are unchanged.

### Endpoint

```
POST <ros-api>/api/cost-management/v1/internal/recalculate-savings
```

Implementation: [`internal/api/handlers_savings_recalculate.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/handlers_savings_recalculate.go),
[`internal/engine/savings_recalculate.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/savings_recalculate.go).

### Request body

| Field | Required | Description |
|-------|----------|-------------|
| `org_id` | Yes | Organization ID **without** the `org` schema prefix (e.g. `1234567`) |
| `cluster_uuid` | No | Scope recalculation to one cluster (Koku provider UUID) |
| `recommendation_types` | No | Subset of `container`, `node`, `pvc`, `quota`, `cluster-quota` (default: all five) |

Example:

```json
{
  "org_id": "1234567",
  "cluster_uuid": "02059694-68ab-4d58-8809-de1e91f1d0e5",
  "recommendation_types": ["container", "node", "pvc", "quota", "cluster-quota"]
}
```

### Response

`202 Accepted` with `status: "accepted"`. Work runs asynchronously in a background
goroutine ([`TriggerSavingsRecalculationAsync()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/savings_recalculate.go)).

### What recalculation does

1. Re-fetches Masu `effective_rates` for each affected cluster (same provider as ingestion).
2. Recomputes savings on existing recommendation rows for the requested types (container/node/PVC `estimated_savings_cents`; quota `estimated_savings_cents`; cluster-quota `estimated_savings_cents`).
3. When `container` is requested, also refreshes persisted GPU MIG/idle savings (`estimated_gpu_savings_cents`) via [`StoreGPUClassifications()`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/engine/gpu_query.go).
4. Does **not** re-run classification, percentile sizing, or CSV ingestion.

VM, snapshot, and GPU time-slicing dollar fields are out of scope for this path (VM requires ingestion; snapshot uses its own cost chain; time-slicing remains API read-time).

### When Koku calls it

After [`OCPCostModelCostUpdater.update_summary_cost_model_costs()`](https://github.com/project-koku/koku/blob/main/koku/masu/processor/ocp/ocp_cost_model_cost_updater.py)
completes (usage costs, markup, monthly costs, distribution, and UI summary refresh),
Koku invokes [`notify_ros_savings_recalculation()`](https://github.com/project-koku/koku/blob/main/koku/masu/processor/ros_savings_recalc.py)
inline (10s HTTP timeout). The call is **non-blocking for the cost model task** in the
sense that failures are logged as warnings and do not fail the updater; the HTTP call
itself is synchronous with a short timeout.

**Cross-repo dependency:** The Koku-side trigger lives at
`koku/masu/processor/ros_savings_recalc.py` (wired from
[`ocp_cost_model_cost_updater.py`](https://github.com/project-koku/koku/blob/main/koku/masu/processor/ocp/ocp_cost_model_cost_updater.py)).
That module may exist only in a local koku working tree until it is committed and merged
in the **koku** repository separately from ros-ocp-backend releases. On-prem/SaaS
deployments need both repos aligned for savings to refresh after cost model edits.

### Configuration

| Side | Variable | Default | Description |
|------|----------|---------|-------------|
| **Koku** | `ROS_API_HOST` | (unset) | ROS API hostname (e.g. `cost-onprem-ros-api.cost-onprem.svc.cluster.local`). No notification when unset unless `ROS_OCP_BACKEND_URL` is set |
| **Koku** | `ROS_API_PORT` | `8000` | ROS API port when using `ROS_API_HOST` |
| **Koku** | `ROS_OCP_BACKEND_URL` | `http://cost-onprem-ros-api:8000` | Fallback base URL when `ROS_API_HOST` is unset (on-prem chart) |
| **Koku** | `ROS_SERVICE_TOKEN` | (unset) | Optional bearer token; otherwise Koku uses the same service-account token path as ROS tag sync |
| **ROS** | `ROS_SAVINGS_RECALCULATION_ENABLED` | `true` | Gate for this endpoint (requires `ROS_SAVINGS_ESTIMATES_ENABLED` and `KOKU_MASU_URL`) |
| **ROS** | `ROS_SAVINGS_ESTIMATES_ENABLED` | `true` | Must be enabled for recalculation to run |
| **ROS** | `KOKU_MASU_URL` | (empty) | Masu base URL for fresh `effective_rates` during recalculation |

### Authentication

Same service-account bearer validation as internal tag sync
([`tags.ValidateBearerToken`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/tags/auth.go) — see `internal/tags/`).
User JWTs from the console are **not** accepted on this route.

Koku sends `Authorization: Bearer <token>` when:

1. `ROS_SERVICE_TOKEN` is set (static token for dev or explicit Helm override), or
2. The Celery worker reads the projected Kubernetes service account token at
   `ROS_TAGS_SA_TOKEN_PATH` (default `/var/run/secrets/kubernetes.io/serviceaccount/token`),
   same path used by [`ros_tag_sync._read_bearer_token()`](https://github.com/project-koku/koku/blob/main/koku/masu/processor/ros_tag_sync.py).

On ROS, `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS` (comma-separated) restricts which SA
usernames pass TokenReview when not using `ROS_TAGS_DEV_TOKEN`. Entries are
`namespace:name` (or the full `system:serviceaccount:namespace:name`); a bare
name is refused at startup because it would match that SA in any namespace. The
Koku worker ServiceAccount must appear in that list when tag-sync-style auth is
enforced, and its token must be minted for `ROS_TAGS_TOKEN_AUDIENCE` (default
`ros-api`, the audience the on-prem chart projects).

### On-prem Helm chart (`cost-onprem-chart`)

The chart wires Koku workers and API pods with `ROS_OCP_BACKEND_URL` pointing at
`http://<release>-ros-api:<port>` via `costManagement.rosIntegration` in
[`cost-onprem/values.yaml`](https://github.com/project-koku/cost-onprem-chart/blob/main/cost-onprem/values.yaml)
and [`templates/_helpers-koku.tpl`](https://github.com/project-koku/cost-onprem-chart/blob/main/cost-onprem/templates/_helpers-koku.tpl).

**Example overrides** (`openshift-values.yaml` or `-f` values file):

```yaml
costManagement:
  rosIntegration:
    # Optional: full URL instead of chart default
    # ocpBackendUrl: "http://cost-onprem-ros-api.cost-onprem.svc:8000"
    # Optional: host/port form (takes precedence over ocpBackendUrl in Koku)
    # apiHost: "cost-onprem-ros-api.cost-onprem.svc.cluster.local"
    # apiPort: "8000"

ros:
  api:
    savingsEstimatesEnabled: true
    savingsRecalculationEnabled: true
    # When using SA token auth from Koku worker, allow its SA username:
    # tagsAllowedServiceAccounts: "system:serviceaccount:cost-onprem:cost-onprem-koku"
```

**Koku Celery:** Savings notification runs from the **cost-model** queue worker
after `update_summary_cost_model_costs`. All workers inherit `ROS_OCP_BACKEND_URL`
from `cost-onprem.koku.commonEnv`; no separate worker-only env block is required.

**Verify end-to-end:**

```bash
# After a cost model PUT, cost-model worker logs should show:
# "ROS savings recalculation triggered"
kubectl logs -n cost-onprem -l cost-onprem.io/celery-type=worker,cost-onprem.io/worker-queue=cost-model --tail=50 | grep -i savings

# ROS API should accept the callback (202):
kubectl logs -n cost-onprem -l app.kubernetes.io/component=ros-api --tail=50 | grep -i recalc
```

### Failure mode

| Scenario | Koku behavior | ROS / savings behavior |
|----------|---------------|------------------------|
| ROS not configured | Debug log, skip POST | N/A |
| HTTP error / timeout | Warning log | Savings unchanged until next ingestion or retry |
| ROS returns 404 (recalc disabled) | Warning log | Savings unchanged |
| ROS accepts 202 | Info log | Background recalc updates persisted columns |

Savings will still refresh on the next successful operator upload and ingestion cycle
even when notification fails.

## Business-hours reship (`reship_ros`)

When an administrator changes a business-hours schedule, ROS must rebuild historical `business_hours` digests from stored ROS CSVs. ROS triggers Koku Masu to **re-publish** existing S3 objects to Kafka (no re-upload from the cluster).

### Endpoint

```
POST {KOKU_MASU_URL}/api/cost-management/v1/reship_ros/
```

**Koku implementation:** [`masu/api/reship_ros.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/reship_ros.py)

**ROS client:** [`internal/reship/client.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/reship/client.go) (`PostReship`)

### Query parameters

| Parameter | Required | Description |
|-----------|----------|-------------|
| `schema` | Yes | Tenant schema (e.g. `org1234567`) |
| `provider_uuid` | Yes | Koku provider UUID (ROS resolves cluster UUID → provider via `effective_rates` metadata) |
| `start_date` | Yes | Inclusive start date `YYYY-MM-DD` |
| `end_date` | Yes | Inclusive end date `YYYY-MM-DD` |

ROS builds the window from the container plugin max lookback (`PluginMaxWindowDays("container")`, default 90 days).

### Response (`200 OK`)

```json
{
  "request_id": "abc123...",
  "files_processed": 42,
  "files_total": 42
}
```

| Field | Description |
|-------|-------------|
| `request_id` | Masu correlation ID |
| `files_processed` | Kafka messages published |
| `files_total` | S3 objects matched under `{schema}/source={provider_uuid}/date={day}/` |

Masu lists one S3 prefix per day in the date range, presigns each object (48h TTL), and publishes to the ROS Kafka topic. Message shape matches [`ROSReportShipper.build_ros_msg`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/external/ros_report_shipper.py) (`request_id`, `b64_identity`, `metadata`, `files`, `object_keys`).

### Error responses

| Status | Cause |
|--------|-------|
| `400` | Missing/invalid `schema`, `provider_uuid`, or date range (`end_date` before `start_date`) |
| `503` | ROS S3 credentials not configured on Masu (`S3_ROS_*`) |
| `500` | S3 list failure or Kafka publish failure |

### ROS orchestration

| Component | Role |
|-----------|------|
| [`internal/reship/trigger.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/reship/trigger.go) | Async fan-out from BH settings PUT/DELETE |
| [`internal/reship/poller.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/reship/poller.go) | Retries when `reship_pending_since` is set |
| [`internal/reship/service.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/reship/service.go) | Single-flight lock, trailing reship, metrics |

Configuration: `KOKU_MASU_URL`, `ROS_RESHIP_CONCURRENCY`, `ROS_RESHIP_POLLER_INTERVAL_SECS`, `ROS_RESHIP_MAX_RETRIES` — see [configurability.md](configurability.md) and [upgrade-runbook.md](../operations/upgrade-runbook.md).

### Authentication

Internal Masu API — **no** `x-rh-identity` required (service-to-service, same as `effective_rates`).

### Prerequisites

- Koku deployed with `reship_ros` endpoint and ROS S3 bucket credentials (`S3_ROS_*`)
- Historical ROS CSVs already in S3 from prior operator uploads
- `ROS_BUSINESS_HOURS_ENABLED=true` on ROS API (starts reship poller)

---

## Future: GPU savings persistence (v2)

GPU savings (container detail enrichment and node GPU time-slicing) are computed
at **API read time** via [`gpu_enrichment.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/gpu_enrichment.go).
That approach always uses fresh Masu rates on each request but cannot be
aggregated cheaply for fleet-level summaries.

| Approach | Pros | Cons |
|----------|------|------|
| Read-time (current) | Always accurate rates | Not aggregatable; excluded from `savings-summary` |
| Persisted at ingestion (v2) | Fleet aggregatable; faster list APIs | Potentially stale until recalculation trigger (see v2 above) |

v2 could persist GPU savings alongside container/node/PVC columns and include
them in `by_plugin.gpu` once a cost-model change trigger exists.

## Multi-currency savings conversion

Savings amounts are stored in the **cost model currency** (typically USD) but the user may
configure a different display currency in Koku's `UserSettings`. ROS converts at API
response time using two new Koku Masu endpoints.

### Endpoints

#### `GET /api/cost-management/v1/user_currency/?org_id=<org_id>`

Returns the user's preferred display currency for a given org.

| Parameter | Type | Description |
|-----------|------|-------------|
| `org_id` | query string | Organization ID (without `org` prefix) |

Response: `{"currency": "EUR"}` (or `"USD"` when unset).

#### `GET /api/cost-management/v1/exchange_rate/?schema=<schema>&from=<from>&to=<to>`

Returns a single exchange rate pair. Uses `MonthlyExchangeRate` when Koku's
constant-currency flag is enabled, otherwise falls back to `ExchangeRateDictionary`.

| Parameter | Type | Description |
|-----------|------|-------------|
| `schema` | query string | Tenant schema (e.g., `org1234567`) |
| `from` | query string | Source currency code (e.g., `USD`) |
| `to` | query string | Target currency code (e.g., `EUR`) |

Response: `{"from_currency": "USD", "to_currency": "EUR", "rate": "0.92"}`
(rate is `null` when no exchange rate is available for the pair).

### Conversion flow

1. **Resolve stored currency** — from `effective_rates` response (cluster cost model currency).
2. **Resolve user currency** — via `user_currency/` endpoint (cached 1 hour per org_id).
3. **Fetch exchange rate** — via `exchange_rate/` endpoint (cached 1 hour per org_id+pair).
4. **Convert** — multiply stored cents by exchange rate; round half-up at the cent boundary.
5. **Display currency** — if rate is `1.0` and stored != user, fall back to stored currency
   (graceful degradation when exchange rates are unavailable).

### Caching

| Cache | Key | TTL | Max entries | Config |
|-------|-----|-----|-------------|--------|
| User currency | `org_id` | 1 hour | 1000 | `ROS_USER_CURRENCY_CACHE_TTL_SECONDS`, `ROS_USER_CURRENCY_CACHE_MAX_ENTRIES` |
| Exchange rate | `org_id:from:to` | 1 hour | 2000 | `ROS_EXCHANGE_RATE_CACHE_TTL_SECONDS`, `ROS_EXCHANGE_RATE_CACHE_MAX_ENTRIES` |

### Authentication

Internal Masu API — **no** `x-rh-identity` required (same as `effective_rates`).

### Implementation files

| Component | File |
|-----------|------|
| Provider methods | [`internal/costdata/provider.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/costdata/provider.go) — `GetUserCurrency()`, `GetExchangeRate()` |
| Conversion helper | [`internal/costdata/conversion.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/costdata/conversion.go) — `ConvertCents()` |
| API currency helpers | [`internal/api/currency.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/currency.go) — `resolveUserCurrency()`, `fetchExchangeRate()`, `convertAndPatchAmount()` |
| Money formatting | [`internal/money/format.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/money/format.go) — `ConvertAmount()`, `ParseCentsFromAmount()`, `SetAmountFromCents()` |
| Koku user_currency view | [`masu/api/user_currency.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/user_currency.py) |
| Koku exchange_rate view | [`masu/api/exchange_rate.py`](https://github.com/pgarciaq/koku/blob/pgarciaq-rosocp-superpowers-phase17/koku/masu/api/exchange_rate.py) |

---

## Planned enhancements

### Savings trends API

`recommendation_history` stores `estimated_savings_cents` per snapshot. A future
time-series aggregation endpoint could expose savings progression over time (for example,
weekly or monthly deltas). Not yet implemented.
