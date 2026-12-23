# VM (OpenShift Virtualization)

> **Last verified:** 2026-12-23

Package: [`internal/plugins/vm`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/plugins/vm)

**VM right-sizing** — analyzes KubeVirt virtual machines (whole vCPU/GiB), instance type matching, idle/abandoned detection, disk projection, GPU guest optimization, and placement hints.

## Plugin metadata

| Property | Value |
|----------|-------|
| Name | `vm` |
| Phase | 1 (Produce) |
| Priority | 40 |
| CSV types | `vm` (VM usage CSV), `vm-gpu` (VM GPU device CSV), `vm-pvc` (VM volume/PVC linkage CSV) |
| Retention tables | `daily_vm_digests`, `vm_recommendations`, `vm_recommendation_history`, `hourly_vm_digests` |

## Traits

| Trait | Supported |
|-------|-----------|
| CSVIngestor | Yes — parses ROS VM usage CSV |
| APIProvider | Yes — list, detail, history |
| RetentionProvider | Yes |
| HistoryRetentionProvider | Yes — `vm_recommendation_quality` (#701) |
| TermProvider | Yes — short/medium/long (max 90 days) |

!!! note "VM term naming convention"
    VM terms use the `_term` suffix (`short_term`, `medium_term`, `long_term`) in both code
    and API, unlike container/node/namespace/GPU plugins which use bare names (`short`,
    `medium`, `long`). This matches the legacy Kruize convention used by the original VM engine.

## What it does

1. Ingest 15-minute VM samples into `daily_vm_digests`.
2. Run native `recommendVM()` (cost and performance engines; no Kruize path).
3. Persist recommendations with notifications, optional `estimated_monthly_savings`, and metadata flags.
4. Append bounded history rows for the history API.

See [Virtual Machine recommendations](../features/virtual-machines.md).

**Business hours ([#486](https://github.com/pgarciaq/ros-ocp-backend/issues/486)):** nested `business_hours` on `GET .../vm/detail` only. List, history, CSV, and group-by stay all-hours. Namespace-only enablement **does** dual-write VM BH. Disabled schedule omits the object. Reason-only insufficient-data blocks omit 82. Full walkthrough: [Thin nest vs full nest](../features/business-hours.md#thin-nest-vs-full-nest-not-obvious) and [Drop-or-full vs weighted](../features/business-hours.md#drop-or-full-vs-weighted-percentiles-not-obvious).

#### Thin nest vs full nest (not obvious)

Nightly persist still writes all-hours `vm_recommendations` only. Detail-read invokes `RecommendVM` on the `business_hours` digest stream (one extra recommend per GET — not a second nightly pipeline) and copies **only** `recommended_vcpu`, `recommended_memory_gib`, `reason`, and nested notification **82** (`VM_BH_OFFICE_WINDOW`). Nested `notifications` is the Kruize **map**; parent VM `notifications` stay a JSON **array**. Do not merge 82 into the parent array.

A **full nest** (rejected) would copy the entire VM rec: instance-type SKU, idle/abandoned/power-off (including parent **64**), guest GPU, disk, I/O, network, and nested dollars.

#### Drop-or-full vs weighted (not obvious)

Ingest is **drop-or-full** (`weight <= 0` drops the 15-minute sample; any positive weight includes the **full** sample). Do not port container `ComputeWeightedDigest`. Default `off_hours_weight=0` matches true weighting. They diverge only at a fractional weight: five office 1000 mCPU samples plus one 02:00 8000 mCPU sample yield P95 ≈ 8000 under drop-or-full (`0.25` is a full vote) vs ≈ 1000 under weighted mass (the spike is a ¼ vote).

## Endpoints

```
GET /api/cost-management/v1/recommendations/openshift/vm
GET /api/cost-management/v1/recommendations/openshift/vm/detail
  ?cluster_uuid={uuid}&namespace={ns}&vm_name={name}&term=medium_term&engine=cost
GET /api/cost-management/v1/recommendations/openshift/vms/{vm_name}/history
  ?cluster_uuid={uuid}&namespace={ns}&term=medium_term&engine=cost
GET /api/cost-management/v1/recommendations/openshift/instance-types?cluster_uuid={uuid-or-alias}
```

| Endpoint | Purpose |
|----------|---------|
| `GET .../vm` | VM list (rightsizing, idle, GPU, network-bound filters); `?format=csv` or `Accept: text/csv` for export |
| `GET .../vm/detail` | Single VM with `daily_digests[]` and optional sibling `daily_digests_business_hours[]`; may nest thin `business_hours` (vCPU/GiB + code 82) |
| `GET .../vms/{vm_name}/history` | Append-only recommendation history (plural `vms` + path param); `?format=csv` supported |
| `GET .../instance-types` | Cluster instancetypes, preferences, and matching metadata (`cluster_uuid` required — a UUID or a flat alias; `filter[cluster]`, `filter[exact:cluster]` and `exclude[cluster]` compose with it, and the catalog is cluster-grain so several matches answer `400`) |
| `GET .../quality/vms` | VM recommendation quality metrics (stability, adoption, saturation days); `?format=csv` supported — see [Recommendation History & Quality](../features/history-and-quality.md#quality) |

List filters include `filter[cluster]`, `filter[project]` / `filter[namespace]`, `filter[vm_name]`, `filter[engine]`, `filter[term]`, `filter[is_idle]`, `filter[is_abandoned]`,
`filter[is_oversized]`, `filter[is_power_off_candidate]`, `filter[has_gpu]`, `filter[tag:<key>]` (when `ROS_TAGS_ENABLED=true`), and others. Routes return **404** when the `vm` plugin is disabled (i.e., listed in `ROS_DISABLED_PLUGINS`).

### Idle and abandoned

| Flag | Code | Meaning |
|------|------|---------|
| `is_idle` | **18** | Negligible CPU/memory activity across the term window |
| `is_abandoned` | **43** | Powered off or unscheduled for an extended period (default ≥ 14 days) |

List filters: `filter[is_idle]=true`, `filter[is_abandoned]=true`. Abandoned supersedes idle for classification. `filter[is_oversized]` and `filter[is_power_off_candidate]` narrow the same way — `true` is exactly that `category`, `false` is the complement.

### CSV export

`GET .../vm?format=csv` and `GET .../vms/{vm_name}/history?format=csv` return `text/csv` with the same query filters as JSON (pagination, `filter[term]`, `filter[engine]`, etc.). Prefer `Accept: text/csv` for explicit content negotiation.

### Notification codes

VM notifications use numeric `code` values in the **18–69** range (idle/stale **18**–**19**, sizing **37**–**54**, I/O/GPU/network **55**–**59**, placement **60**–**63**, power-off **64**, network QoS **65**–**66**, storage tiering **67**–**69**) plus nested detail **82** (`VM_BH_OFFICE_WINDOW`) on `business_hours` only. Catalog: `GET .../notification-codes?filter[plugin]=vm`. Full reference: [Notification codes](../architecture/notification-codes.md).

Tag filter syntax: `filter[tag:<key>]=<value>` (see [Query parameters](query-parameters.md)).

Handlers: [`internal/api/handlers_vm_recs.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/handlers_vm_recs.go), [`internal/api/handlers_vm_history.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/handlers_vm_history.go).

### Hourly activity (feature-gated)

When both `ROS_VISUAL_INSIGHTS_ENABLED` and `ROS_HOURLY_VM_DIGESTS_ENABLED` are `true`:

```
GET /api/cost-management/v1/recommendations/openshift/vm/hourly-activity
```

Returns hourly CPU/memory activity data for one VM, used by visual-insights dashboards. Not registered when either feature flag is disabled: the served document (`GET /api/cost-management/v1/recommendations/openshift/openapi.json`) omits the path (`x-requires-config`), and a request that still arrives answers `404` `not_found` with `feature disabled: this path requires ROS_VISUAL_INSIGHTS_ENABLED=true and ROS_HOURLY_VM_DIGESTS_ENABLED=true` (pinned by `TestConfigGatedRoutesAnswerDocumented404`).

| Parameter | Where | Meaning |
|-----------|-------|---------|
| `cluster_uuid` (or `cluster`) | required | Cluster the VM belongs to |
| `namespace` (or `filter[project]`) | required | VM's namespace |
| `vm_name` | required | VM name |
| `term` | optional | `short_term` / `medium_term` / `long_term` — widens the window to the term's lookback |
| `days` / `filter[days]` | optional | Positive integer window width; wins over `term` when both are sent. Invalid or empty values are `400`; values above 90 are capped at 90 |

**Window.** The window is `[today - days, today]`. `days` must be a **positive
integer**; an empty, whitespace-only, non-numeric, fractional, zero or negative value is a
`400` naming the offending spelling and accepted range, never a silent fallback
to the term or default window (#1220). Values above 90 are **capped at 90** (the
`hourly_vm_digests` retention), not rejected. When both `days` and
`filter[days]` are present, both are validated and the flat value wins. Without
`days`, the VM plugin's term lookback sets the window —
<!-- docsgen:begin term:vm:window:short -->7<!-- docsgen:end term:vm:window:short --> days for `short_term`, <!-- docsgen:begin term:vm:window:medium -->15<!-- docsgen:end term:vm:window:medium --> for `medium_term`, <!-- docsgen:begin term:vm:window:long -->30<!-- docsgen:end term:vm:window:long --> for `long_term` — longer than the
[container family's](../architecture/recommendation-engines.md#default-terms-container-namespace-node-gpu)
(see [why](../features/virtual-machines.md#why-the-vm-windows-are-longer-than-the-container-familys))
— with a one-week floor so the day-of-week grid always holds a full week (a
request without a term keeps the 14-day default; #1150). `days` sent explicitly
beats `term`. An unknown `term` is a `400`, never a silent default.

**Stale windows.** If the anchored window holds no rows and the VM has older
hourly rows, the same-width window is re-anchored to the VM's newest
`report_date` instead of returning an empty series: rows exist only while the
cluster keeps reporting, and a paused cluster would otherwise render as "no
hourly data". `meta.stale` says which window was used so a caller can caption
it instead of presenting it as current.

**Response `meta`.** `count`, `days` (the resolved width), `window_start`,
`window_end`, `latest_report_date` (the VM's newest hourly `report_date`, `null`
when it has none), and `stale`.

## Savings

Each VM recommendation includes an `estimated_monthly_savings` object (`value` + `units`) computed from:

- **Downsize:** Delta between current and recommended vCPU/memory × rates
- **Idle/Abandoned:** Full allocation cost (100% recoverable)
- **Power-off:** Full VM cost
- **GPU reduction:** GPU count delta × GPU rate

When no cost data is available, `estimated_monthly_savings` returns `null` (unlike container/node/PVC which return $0 with notification code 25).

`estimated_monthly_savings.value` can be **negative** when current VM allocation is already below the recommended target. Display as additional monthly cost, not as a savings opportunity.

VM savings are included in fleet `savings-summary` totals under `by_plugin.vm`.

## Kill-Switch Behavior

When `ROS_SAVINGS_ESTIMATES_ENABLED=false`, VM `estimated_monthly_savings` returns `null` (not computed).

## Settings

VM thresholds are configurable via the Settings API (`GET/PUT/DELETE .../settings/vm` and `.../settings/vm/terms`). Partial PUT accepts `thresholds`, `memory_floors`, `stability`, `disk`, `io`, `gpu`, `placement`, `network`, `instance_type_matching`, and optional sub-blocks:

- **`power_schedule`** — simplified power-off candidates (notification **64**)
- **`network_qos`** — SR-IOV / DPDK hints for network-bound VMs (notifications **65**–**66**)
- **`storage_tiering`** — multi-day I/O tier hints (notifications **67**–**69**)

Read-only `history_retention_days` mirrors env `ROS_VM_REC_HISTORY_RETENTION_DAYS` (default **90** days) for `vm_recommendation_history` retention.

## Related

- [Virtual Machine recommendations](../features/virtual-machines.md) — feature guide and notification table
- [Savings Estimations](../features/savings-estimations.md) — fleet rollup, accuracy notes
- [Cost Integration](../architecture/cost-integration.md) — rate resolution chain
