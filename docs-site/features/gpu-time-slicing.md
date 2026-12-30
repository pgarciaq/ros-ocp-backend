# GPU time-slicing recommendations

> **Last verified:** 2026-12-30

!!! info "Quick Facts"
    **API:** `GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing` (list),
    `GET .../gpu/timeslicing/{node}` (detail),
    `GET .../gpu/timeslicing/history` (history)  
    **Scope:** Per-node × GPU model (not per-container)  
    **Engines:** Recommendation **terms** only (`short`, `medium`, `long`) — **not** cost/performance dual engine  
    **Savings:** Yes — `total_node_savings` and `savings_per_gpu` on list rows (when cost-model rates available at ingest)  
    **Configurable:** Yes (GPU thresholds + term windows via Settings API)

Node-level recommendations to share underutilized physical GPUs across containers via NVIDIA
device-plugin time-slicing. Recommendations are **persisted at ingest** and served from
`node_gpu_timeslicing_recommendations`.

## Endpoints

```
GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing
GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing/{node}
GET /api/cost-management/v1/recommendations/openshift/gpu/timeslicing/history
```

Container list/detail includes time-slicing cross-reference fields on the `gpu` block when a
workload is a sharing candidate (`time_slicing_node`, `time_slicing_replicas`, notification 36).

## Persistence

During each ingest cycle (when the `gpu` plugin is enabled):

1. GPU classifications are stored on `recommendation_sets`.
2. Node time-slicing recommendations are computed and upserted into `node_gpu_timeslicing_recommendations`.
3. A history snapshot is appended to `node_gpu_timeslicing_recommendation_history`.
4. Candidate containers receive `time_slicing_node` and `time_slicing_replicas` on `recommendation_sets`.

The list API reads persisted rows. Orgs without persisted data fall back to compute-at-read until
backfill or the next ingest completes.

### Backfill

Platform operators can re-run persistence without re-ingesting reports:

```
POST /api/cost-management/v1/internal/backfill-gpu-timeslicing?org_id=<org>&cluster_uuid=<uuid>
```

Requires service-account authentication (same as `/internal/tags/sync`). Omit `org_id` to process
all organizations; omit `cluster_uuid` to process all clusters in the scope.

The `200` body reports per-cluster outcomes:

- `status` — `completed` iff zero attempted clusters failed, `partial` otherwise; a zero-attempted run (no matching orgs/clusters) stays `completed` with zero counts.
- `org_id` / `cluster_uuid` — present only when given as query params.
- `orgs_processed` — orgs the run processed.
- `clusters_attempted` — clusters the run tried.
- `clusters_processed` — clusters that succeeded.
- `failed_clusters` — always a JSON array (never omitted, `[]` when nothing failed) of `{org_id, cluster_uuid}` pairs; error strings never appear in the body — per-cluster failure detail stays in the processor logs.

Partial is still `200`: a per-cluster failure is body data, not a handler-level failure.

Completed:

```json
{
  "status": "completed",
  "org_id": "1234567",
  "cluster_uuid": "550e8400-e29b-41d4-a716-446655440000",
  "orgs_processed": 2,
  "clusters_attempted": 3,
  "clusters_processed": 3,
  "failed_clusters": []
}
```

Partial:

```json
{
  "status": "partial",
  "org_id": "1234567",
  "orgs_processed": 1,
  "clusters_attempted": 3,
  "clusters_processed": 2,
  "failed_clusters": [
    {"org_id": "1234567", "cluster_uuid": "55555555-5555-5555-5555-555555555552"}
  ]
}
```

## Savings

When GPU cost-model rates are available at ingest, `estimated_savings_cents` and
`savings_per_gpu_cents` are stored on the live row and exposed as `MoneyAmount` on the list API.
When rates are unavailable, savings columns are NULL and dollar fields are omitted from responses.

The savings bound and the per-GPU rate use the node's **physical card count** — the distinct
`gpu_uuid` values observed on the node-day — not the advertised `nvidia.com/gpu` slot count,
which is cards × replicas on a time-sliced node. Koku charges GPU cost per `gpu_uuid` line item,
so physical cards are also the basis of the spend being split. A payload without UUIDs falls back
to the reported allocatable count ([#1094](https://github.com/pgarciaq/ros-ocp-backend/issues/1094)).

Time-slicing savings are **not** included in `GET .../savings-summary` fleet totals.

## Detail

`GET .../gpu/timeslicing/{node}` returns all GPU-model × term rows for one node (same
row shape as the list). Nested `business_hours` is attached here only when org ⊕ cluster
is enabled and every container in the node × GPU model group uses the cluster window.
Heterogeneous namespace windows omit the nested object. Replica sizing on the nested
object emits notification **81** (`GPU_TS_BH_CLUSTER_WINDOW`). Nested BH includes
replica sizing plus SM/DRAM/tensor/FB averages and catalog `total_fb_mib`. Nested BH
never includes dollar savings. List, history, and GPU summary `timeslicing.count` stay all-hours.

**Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493) / [#494](https://github.com/pgarciaq/ros-ocp-backend/issues/494)):**
Timeslicing breakdown fetches this detail path (not the list) with `cluster_uuid`,
`filter[gpu_model]`, and `filter[term]`, then picks the matching row. Peak hours
shows replica count when the nest has sizing; warning **81** is the nest `message`
on that card. Peak hours radar uses nest SM/VRAM. Lists stay all-hours. Hide Peak
hours charts when the nest is reason-only.

## History

The history endpoint returns prior replica counts and savings for a given node × GPU model × term.
History rows are retained for 90 days.

## Settings

Configure thresholds and term windows via:

- `GET/PUT/DELETE .../settings/gpu`
- `GET/PUT/DELETE .../settings/terms?recommendation_type=gpu`

See [GPU plugin reference](../plugin-reference/gpu.md) for classification and confidence details.

## Related

- [GPU plugin reference](../plugin-reference/gpu.md)
- [Query parameters](../plugin-reference/query-parameters.md)
