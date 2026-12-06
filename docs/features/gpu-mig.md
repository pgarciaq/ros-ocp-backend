# GPU MIG Recommendations (internal)

Public docs: [docs-site/features/gpu-mig.md](../../docs-site/features/gpu-mig.md).

## Overview

Per-container MIG profile recommendations on MIG-capable NVIDIA GPUs. List endpoint
returns rows where `recommended_gpu_profile` is set and not `full_gpu`.

| Item | Value |
|------|-------|
| API | `GET /api/cost-management/v1/recommendations/openshift/gpu/mig` |
| Handler | [`GetGPUMIGRecommendations`](../../internal/api/handlers_gpu_mig.go) |
| Engine | [`QueryGPURecommendations`](../../internal/engine/gpu/query.go), MIG bin-pack in [`gpu_recommender.go`](../../librobne/gpu/recommend.go) |
| Catalog | [`gpu_catalog.yaml`](../../librobne/gpu/gpu_catalog.yaml) |

Uses **recommendation terms** (`short` / `medium` / `long`), not `filter[engine]=cost|performance`.
Savings: container detail only (`GET .../recommendations/openshift/{uuid}` → `gpu.{term}`).

## Flow

1. Daily [`gpu_container_digests`](../../internal/testutil/fixtures.go) (DCGM aggregates).
2. Classification + idle detection → [`RecommendGPU`](../../librobne/gpu/recommend.go).
3. MIG profile selection (P98 FB × `fb_headroom_factor`).
4. MIG rows persisted to `gpu_mig_recommendation_sets`; list filters/sorts/paginates in SQL in the handler.

## API (list)

| Filter | Alias | Notes |
|--------|-------|-------|
| `filter[cluster]` | `cluster`, `cluster_uuid` | RBAC + unknown cluster → empty 200 |
| `filter[project]` | `namespace` | Comma-separated OR |
| `filter[gpu_idle_state]` | — | `active`, `idle`, `zombie` |
| `filter[tag:<key>]` | — | Requires `ROS_TAGS_ENABLED` |

`order_by`: `cluster_uuid`, `namespace`, `workload`, `container`, `term`, `gpu_model`, `confidence`, `gpu_idle_state`.
`limit` / `offset` (default 100, max 1000). `format=csv` or `Accept: text/csv`.
CSV appends `id` and `workload_type`. List rows include `id` (container
recommendation id for `GET .../recommendations/openshift/{id}`) and
`workload_type`. Duplicate `id` values across term (and GPU-model) rows for the same
container are expected. Group-by rows omit `id`. No nested `business_hours` on
this list. No `GET .../gpu/mig/{id}` route.

Both writers — the server's digest re-query and `robne`'s `librobne/pgdigest`
reader — take `workload_type` from the GPU digest, so the item `id` is the
container recommendation `id` of that kind. An empty `workload_type` means the
row was persisted before the kind was recorded (#1129); the next processing
pass rewrites it. The digest's natural key omits the kind, so when one container
holds rows under several kinds both writers pick the latest non-empty kind, and
a same-interval tie falls to the smaller kind — an empty kind never erases a
known one.

Peak hours Visual Insights is UI-only dual radar: all-hours SM/DRAM/tensor/FB
from the list row, Peak hours metrics from container
`gpu.{term}.business_hours`, VRAM axis from parent `total_fb_mib`. Hide Peak
hours charts when the nest is reason-only.

## Settings

| Endpoint | Purpose |
|----------|---------|
| `GET/PUT/DELETE .../settings/gpu` | GPU thresholds ([`threshold_settings_routes.go`](../../internal/api/threshold_settings_routes.go)) |
| `GET/PUT/DELETE .../settings/terms?recommendation_type=gpu` | Term windows |

Defaults include `idle_threshold` (0.02), `fb_headroom_factor` (1.20), `mig_fb_percentile` (0.98).
See [configurability](../../docs-site/architecture/configurability.md#gpu).

## Notifications

Container detail may include GPU advisory codes **10**, **26–28** (MIG right-sizing / idle).
Time-slicing uses code **36** on `GET .../gpu/timeslicing` responses (gpu plugin catalog).

Reference: [notification-codes](../architecture/notification-codes.md).

## RBAC

- Clusters: `openshift.cluster` — [`filterClustersByRBAC`](../../internal/api/handlers_gpu_mig.go).
- Nodes: `openshift.node` — [`filterGPUMIGEntriesByRBAC`](../../internal/api/handlers_gpu_mig.go).
- **Not project-scoped** (owner decision #873, 2026-11-20): GPU MIG results are node-grain — `openshift.project` grants do not narrow them (nodes do not belong to projects; same grain split as #789, and Koku's OCP reports carry no project access filtering either).
- No ROS permissions → **403** (identity middleware).
- `filter[cluster]` for a cluster outside RBAC → **empty list (200)**.

Integration coverage: [`handlers_gpu_mig_integration_test.go`](../../internal/api/handlers_gpu_mig_integration_test.go).

## Test Data Generation

Generate OCP payloads with GPU ROS metrics using [nise](https://github.com/project-koku/nise):

```bash
nise report ocp \
  --static-report-file /path/to/ocp_static_data.yml \
  --ocp-cluster-id <cluster_uuid> \
  --ros-ocp-info \
  --write-monthly
```

Use a static YAML that defines GPU-enabled workloads (A100/H100 nodes, containers with low SM/DRAM
utilization for MIG candidates). The `--ros-ocp-info` flag emits container-level ROS CSVs
(`ocp_ros_usage.csv`, `ocp_ros_namespace_usage.csv`) required by the ros-ocp-backend processor.

GPU usage CSVs (`ocp_gpu_usage.csv` from cost ingestion) should include columns used for
classification and MIG sizing:

| Column | Role |
|--------|------|
| `gpu_model` | NVIDIA model name (must match [`gpu_catalog.yaml`](../../librobne/gpu/gpu_catalog.yaml)) |
| `gpu_uuid` | Device identity |
| `instance_name` | MIG instance / profile when partitioned |
| `utilization` | Utilization signal (with DCGM-derived SM/DRAM/FB fields in ROS GPU digests) |

Package typed monthly files into a tarball with `manifest.json` (`start`/`end` dates, `files`,
`resource_optimization_files`) and upload via ingress. See
[validating-native-engine](../../docs-site/testing/validating-native-engine.md) for on-prem E2E flow.

## Plugin Management

GPU MIG routes are provided by the **`gpu`** recommendation plugin. Enable or disable via:

| Variable | Behavior |
|----------|----------|
| `ROS_ENABLED_PLUGINS` | When non-empty, allowlist only (e.g. `container,gpu,node`). Omit `gpu` to disable. |
| `ROS_DISABLED_PLUGINS` | When allowlist is empty, subtract plugins from the default native set. |

When the `gpu` plugin is disabled, `GET .../recommendations/openshift/gpu/mig` and related
`/gpu/*` paths return **404** with `plugin 'gpu' is not enabled` (route guards), not a container
detail 400. GPU threshold settings (`GET .../settings/gpu`) follow the same plugin gating.

See [Plugin architecture](../../docs-site/architecture/plugin-architecture.md) for registry, phases, and
trait design. Integration coverage:
[`handlers_gpu_mig_integration_test.go`](../../internal/api/handlers_gpu_mig_integration_test.go).

## Related

- [GPU time-slicing](gpu-time-slicing.md) — node-level; mutually exclusive with MIG candidates
- [GPU classification](../architecture/gpu-classification.md)
- Koku cost report: `GET .../reports/openshift/gpu/mig_profiles/` (spend, not ROS recommendations)
