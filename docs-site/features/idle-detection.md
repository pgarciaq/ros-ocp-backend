# Idle and zombie workload detection

2026-12-17

!!! info "Quick Facts"
    **States:** `active`, `idle`, `zombie` on containers, GPUs, namespaces, and nodes  
    **List filter:** `filter[idle_state]=zombie,idle`  
    **Settings:** `GET/PUT/DELETE .../settings/idle-detection`  
    **Waste:** `estimated_monthly_waste` on non-active container rows; fleet rollup via `group_by[idle_state]`

Classify underutilized OpenShift workloads so operators can find reclaimable spend and terminate guidance without chasing false positives from bursty or platform workloads.

Full design (classification math, DB schema, rollout): [internal idle-detection design](idle-detection.md).

## What the states mean

| State | Meaning |
|-------|---------|
| **active** | Utilization relative to requests (or burst activity) is above idle thresholds. Rightsizing savings apply. |
| **idle** | Sustained low CPU and memory utilization vs configured percentages over the observation window. |
| **zombie** | Near-zero CPU: P95 and peak below zombie millicore thresholds (defaults 1 mc / 10 mc). Strongest terminate signal. |

Zombie is a subset of non-active: a namespace is only **zombie** when every container and GPU in it is zombie; a mix of idle and zombie containers rolls up to namespace **idle**.

## Viewing idle workloads

Container list (comma-separated values are ORed):

```bash
curl -s -H "x-rh-identity: $IDENTITY" \
  'https://<ros-api>/api/cost-management/v1/recommendations/openshift?filter[idle_state]=zombie,idle'
```

Namespace list (canonical plural path; `/namespace` alias also works):

```bash
curl -s -H "x-rh-identity: $IDENTITY" \
  'https://<ros-api>/api/cost-management/v1/recommendations/openshift/namespaces?filter[idle_state]=idle,zombie'
```

Sort idle workloads:

```bash
curl -s -H "x-rh-identity: $IDENTITY" \
  'https://<ros-api>/api/cost-management/v1/recommendations/openshift?order_by=idle_duration_days&order_how=desc'
```

Node list uses `filter[category]` on `GET .../recommendations/openshift/nodes` (not `filter[idle_state]`, which the container and namespace lists accept).

GPU workloads on container rows: `filter[has_gpu]=true` and `filter[gpu_idle_state]=idle,zombie`. MIG recommendations support `filter[gpu_idle_state]` on the MIG endpoint.

Non-active container rows include `idle_since`, `idle_duration_days`, `peak_cpu_millicores`, `peak_memory_bytes`, `estimated_monthly_waste`, and `idle_recommendation` (`action`, `confidence`, `reason`). Active rows omit waste and terminate fields; rightsizing `estimated_monthly_savings` is cleared when `idle_state` is not `active`.

## Waste estimation

For **idle** and **zombie** containers (and idle GPUs), waste reflects the **full monthly cost** of retained resources—not the rightsizing delta. Fleet rollup:

```bash
curl -s -H "x-rh-identity: $IDENTITY" \
  'https://<ros-api>/api/cost-management/v1/recommendations/openshift/savings-summary?group_by[idle_state]=*'
```

CSV export (`?format=csv`) adds `idle_state`, `idle_since`, `idle_duration_days`, `estimated_monthly_waste`, and currency columns.

On `savings-summary`, `format=csv` with `group_by[idle_state]=*` exports one row per
idle state (`idle_state`, waste value/units, `container_count`) instead of the grouped
JSON body — see [Grouped exports](../plugin-reference/query-parameters.md#grouped-exports-group_by).

## Configuring thresholds

Per-organization settings (tenant DB overrides with environment locks):

| Method | Path |
|--------|------|
| GET | `/api/cost-management/v1/recommendations/openshift/settings/idle-detection` |
| PUT | same (partial `idle_detection` body) |
| DELETE | same (reset tenant overrides) |

Example PUT:

```bash
curl -s -X PUT -H "x-rh-identity: $IDENTITY" -H "Content-Type: application/json" \
  -d '{
    "idle_detection": {
      "enabled": true,
      "thresholds": {
        "cpu_utilization_percent": 2,
        "memory_utilization_percent": 5,
        "burst_ratio": 10,
        "minimum_observation_days": 14,
        "gpu_sm_active_basis_points": 500,
        "gpu_dram_active_basis_points": 500,
        "zombie_cpu_millicores": 1,
        "zombie_peak_millicores": 10
      },
      "exclusions": {
        "namespaces": ["kube-system", "openshift-*"],
        "workload_types": ["DaemonSet"]
      }
    }
  }' \
  "https://<ros-api>/api/cost-management/v1/recommendations/openshift/settings/idle-detection"
```

PUT and DELETE enqueue async recalculation for **container**, **gpu**, **namespace**, **node**, and **pvc** plugins. A cluster whose effective settings hash is unchanged is skipped, so a PUT that changes nothing does no work. Idle-detection thresholds feed **container**, **gpu**, and the **namespace** idle rollup, so those recompute on an idle change; **node** and **pvc** idle come from their own settings and are skipped.

The **namespace** recalc rolls up the container and GPU `idle_state`, so it is dispatched only after those two runs finish: a settings change does not leave namespace rows describing the previous classification.

Key thresholds: utilization percents, `burst_ratio` (protects CronJobs), `minimum_observation_days`, GPU basis points, and zombie millicore guards. Fields listed in `locked_fields` cannot be changed via API when set by `ROS_IDLE_*` deployment env vars.

Settings can be sent flat (`{"cpu_utilization_percent": 2}`) or nested under `thresholds`/`exclusions`; both shapes are checked against the same key set. An unknown name anywhere in the body is a **400** naming the field, so a typo cannot be stored as an override that does nothing while the request reports success.

## Node, GPU, and PVC support

- **Nodes** — idle/zombie from node digests and pod counts; filter with `filter[category]` on the node utilization API (the node list does not accept `filter[idle_state]`). Notification code **15** (`NODE_IDLE`).
- **GPUs** — DCGM SM/DRAM basis points on container and MIG rows; `gpu_idle_state` on list/detail `gpu` blocks. Filter with `filter[gpu_idle_state]=idle,zombie`. Notification code **26** (`GPU_IDLE`).
- **PVCs** — PVC recommendations do **not** use `idle_state` (`active` / `idle` / `zombie`). They use **`recommendation_type=orphaned`** when a volume has no mounting pods (sustained zero usage in digests). Orphaned rows expose `idle_since` and `idle_duration_days` for how long the volume has been unused — distinct from container idle/zombie classification. See [PVC right-sizing](pvc-rightsizing.md).

## Notification codes

| Code | Name | When |
|------|------|------|
| 5 | IDLE_WORKLOAD | Container idle or zombie (`idle_state`) |
| 15 | NODE_IDLE | Node idle/zombie |
| 26 | GPU_IDLE | GPU idle |

When full idle classification applies, `idle_state` drives code **5**. Code **8** (`ABANDONED_WORKLOAD`) is no longer emitted by the engine — all-zero usage classifies authoritatively as zombie/code 5.

## Related

- [Configurable thresholds](configurable-thresholds.md)
- [Savings estimations](savings-estimations.md)
- [Container right-sizing](container-recommendations.md)
- [Plugin reference: idle detection](../plugin-reference/idle-detection.md)
