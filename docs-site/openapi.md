# API Specification

> **Last verified:** 2026-12-30

The ROS-OCP Backend API is documented using the OpenAPI 3.0 specification.

## Viewing the Specification

The authoritative spec is [`openapi.json`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/openapi.json) at the repository root (also served at `GET /api/cost-management/v1/recommendations/openshift/openapi.json`).

You can view it interactively using:

- **Swagger UI**: Paste the raw URL into [editor.swagger.io](https://editor.swagger.io)
- **Redoc**: Use [redocly.github.io/redoc](https://redocly.github.io/redoc/?url=https://raw.githubusercontent.com/pgarciaq/ros-ocp-backend/{{ git_branch }}/openapi.json)
- **Local**: `npx @redocly/cli preview-docs openapi.json`

## Status codes

Each operation's documented codes are the ones its handler can actually return,
and the code names the layer that refused:

| Code | Layer | Meaning |
|------|-------|---------|
| `400` | query gate / handler | Invalid or ambiguous filter value, unknown bracket key, malformed body |
| `401` | identity middleware | `x-rh-identity` missing or undecodable |
| `403` | entitlement / RBAC | Unentitled identity, or no grant covering the resource |
| `404` | handler | Unknown or invisible row, or a feature-switched / plugin-disabled path |
| `422` | handler | A settings term named in the body is locked by an environment variable |
| `429` | rate limiter | Too many requests |
| `500` | handler | A defect or internal invariant — not a dependency |
| `503` | handler | The database behind the operation is unavailable; retryable |

A failed read answers `503`, never a bare `500`: an unreachable store is a
dependency failure, and Cost Management upstream names it the same way (`424`
from middleware when the connection drops, `503` for a failed settings read).
Three guards in `internal/api/openapi_status_codes_test.go` hold the document to
that: a census joining each handler's reachable status literals to the
documented set (bidirectional, so a stored code no path produces fails too), an
invariant refusing `500` beside `unable to fetch records from database`, and a
body check — every documented `4xx`/`5xx` must resolve to an `application/json`
schema, because an error entry that exists but carries no shape reads as
reviewed while leaving a generated client nothing to decode.

## Key Endpoints

| Group | Path | Method | Description |
|-------|------|--------|-------------|
| Containers | `/recommendations/openshift` | GET | Container recommendations |
| HCP | `/recommendations/openshift/hcp` | GET | HCP-namespaced rows by default; `filter[scope]=management` selects management-overhead namespace rows instead (unknown values → 400); `filter[hosted_cluster_id]`; `group_by[hosted_cluster_id]` and `group_by[namespace]` aggregate counts plus summed `estimated_savings` |
| HCP | `/recommendations/openshift/hcp/{recommendation-id}` | GET | HCP detail; off-scope IDs 404 per the active `filter[scope]` (default = HCP evidence scope, `management` = overhead scope) |
| HCP | `/recommendations/openshift/settings/hcp-correlation` | GET/PUT/DELETE | Correlator policy (whole-domain PUT, hourly pickup) |
| History & quality | `/recommendations/openshift/history` | GET | Container recommendation history — filters: `filter[engine]`, `filter[term]`, `filter[cluster]`, `filter[namespace]`, `filter[workload]`, `filter[container]`, `filter[tag:<key>]` |
| History & quality | `/recommendations/openshift/quality` | GET | Container recommendation quality metrics — filters: `filter[engine]`, `filter[cluster]`, `filter[namespace]`, `filter[workload]`, `filter[container]`. Per-plugin variants also exist: `/quality/containers`, `/quality/pvcs`, `/quality/vms`, `/quality/gpu`, `/quality/snapshots`. |
| History & quality | `/recommendations/openshift/namespaces/{id}/history` | GET | Namespace recommendation history — filters: `filter[term]`, `filter[engine]` |
| History & quality | `/recommendations/openshift/vms/{vm_name}/history` | GET | VM recommendation history — requires `cluster_uuid` (or `cluster_id`), `namespace`; optional `filter[term]`, `engine` |
| GPU | `/recommendations/openshift/gpu` | GET | GPU utilization summary |
| GPU | `/recommendations/openshift/gpu/timeslicing` | GET | Time-slicing recommendations (list, all-hours) |
| GPU | `/recommendations/openshift/gpu/timeslicing/{node}` | GET | Time-slicing detail (may nest `business_hours`) |
| GPU | `/recommendations/openshift/gpu/mig` | GET | MIG partition recommendations |
| Nodes | `/recommendations/openshift/nodes` | GET | Node utilization recommendations |
| MachineSets | `/recommendations/openshift/machinesets` | GET | MachineSet fleet aggregation (Tier 1 — groups node recommendations) |
| PVCs | `/recommendations/openshift/pvcs` | GET | PVC right-sizing list — filters: `filter[cluster]`, `filter[project]`, `filter[storageclass]`, `filter[term]`, `filter[recommendation_type]`, `filter[tag:<key>]`; list rows include `estimated_monthly_savings`, `mounted_by`, `vm_name`, growth (`days_to_full`, `growth_bytes_per_day` on near-full/oversized when projected), orphan idle (`idle_since`, `idle_duration_days` on orphaned); `format=csv` or `Accept: text/csv` for export |
| PVCs | `/recommendations/openshift/pvcs/detail` | GET | PVC detail — requires `cluster_uuid`, `namespace`, `persistentvolumeclaim`; returns all terms (with per-term growth fields when present), `mounted_by`, `vm_name`, plus `historical_usage` daily digests |
| PVCs | `/recommendations/openshift/settings/pvc` | GET/PUT/DELETE | PVC utilization thresholds (`oversized_threshold`, `near_full_threshold`, `min_trend_days`, `days_to_full_alert`, `locked_fields`) |
| PVCs | `/recommendations/openshift/notification-codes` | GET | Notification code catalog — `filter[plugin]=container|namespace|node|gpu|pvc|snapshot|vm|quota|cluster-quota` |
| Fleet | `/recommendations/openshift/fleet-summary` | GET | Fleet-wide recommendation counts and health summary |
| Fleet | `/recommendations/openshift/fleet-heatmap` | GET | Cluster × metric heatmap for fleet overview |
| Fleet | `/recommendations/openshift/savings-summary` | GET | Fleet savings rollup — `by_plugin.pvc` honors `term` only (engine-agnostic); `by_plugin.snapshot` is term-independent (sums all snapshot rows); container, node, and VM honor `engine` (default `cost`) and `term` (default `medium`). **Note:** both are filters, so the canonical spelling is `filter[term]` / `filter[engine]`; the flat `term` / `engine` aliases are accepted compatibility forms. |
| Quota | `/recommendations/openshift/quota` | GET | Namespace ResourceQuota right-sizing (`quota` plugin) |
| Quota | `/recommendations/openshift/quota/detail` | GET | ResourceQuota detail |
| Quota | `/recommendations/openshift/cluster-quota` | GET | ClusterResourceQuota right-sizing (`cluster-quota` plugin) |
| Quota | `/recommendations/openshift/cluster-quota/detail` | GET | ClusterResourceQuota detail |
| Namespaces | `/recommendations/openshift/namespaces` | GET | Namespace quota recommendations |
| Snapshots | `/recommendations/openshift/snapshots` | GET | Stale snapshot list |
| Snapshots | `/recommendations/openshift/snapshots/summary` | GET | Snapshot summary statistics (counts by state) |
| Snapshots | `/recommendations/openshift/snapshots/age-distribution` | GET | Snapshot age distribution histogram |
| Snapshots | `/recommendations/openshift/snapshots/cost-by-type` | GET | Snapshot storage cost breakdown by type |
| Settings | `/recommendations/openshift/settings/terms` | GET/PUT/DELETE | Term configuration (`?recommendation_type=<plugin>`) |
| Settings | `/recommendations/openshift/settings/capabilities` | GET | Plugin capabilities |
| Settings | `/recommendations/openshift/settings/snapshot` | GET/PUT/DELETE | Snapshot staleness thresholds; DELETE resets tenant overrides |
| Settings | `/recommendations/openshift/settings/{container,namespace,node,gpu,pvc}` | GET/PUT/DELETE | Per-plugin sizing thresholds (canonical) |
| Settings | `/recommendations/openshift/settings/thresholds` | GET/PUT/DELETE | Deprecated alias (`?recommendation_type=<plugin>`) |
| Settings | `/recommendations/openshift/settings/vm` | GET/PUT/DELETE | VM rightsizing thresholds (`vm` plugin) |
| Settings | `/recommendations/openshift/settings/vm/terms` | GET/PUT/DELETE | VM term windows |
| Settings | `/recommendations/openshift/settings/idle-detection` | GET/PUT/DELETE | Idle/zombie classification thresholds |
| Settings | `/recommendations/openshift/settings/quota` | GET/PUT/DELETE | ResourceQuota headroom and risk thresholds (`quota` plugin) |
| Settings | `/recommendations/openshift/settings/cluster-quota` | GET/PUT/DELETE | ClusterResourceQuota thresholds (`cluster-quota` plugin) |
| Settings | `/recommendations/openshift/settings/business-hours` | GET/PUT/DELETE | Org default business-hours schedule (PUT returns 202, triggers reship) |
| Settings | `/recommendations/openshift/settings/business-hours/clusters/{cluster_id}` | GET/PUT/DELETE | Cluster override |
| Settings | `/recommendations/openshift/settings/business-hours/clusters/{cluster_id}/namespaces/{namespace}` | GET/PUT/DELETE | Namespace override (most specific wins) |
| Settings | `/recommendations/openshift/settings/business-hours/effective` | GET | Resolved schedule for `cluster_id` and `namespace` query params (`resolved_from`: org, cluster, namespace, or none) |
| VMs | `/recommendations/openshift/vm` | GET | VM rightsizing list — filters include `filter[is_idle]`, `filter[is_abandoned]`, `filter[engine]`, `filter[term]`; `format=csv` or `Accept: text/csv` for export; `savings` object or `null` (not code **25**) |
| VMs | `/recommendations/openshift/vm/detail` | GET | VM detail with daily digests; may nest thin `business_hours` |
| VMs | `/recommendations/openshift/vms/{vm_name}/history` | GET | VM recommendation history — `format=csv` supported |
| VMs | `/recommendations/openshift/instance-types` | GET | Available instance types and preferences per cluster (`cluster_uuid` required; UUID or alias, one cluster) |
| VMs | `/recommendations/openshift/notification-codes` | GET | Filter `filter[plugin]=vm` for codes **18**–**19**, **37**–**69**, **82** |

## Non-OpenAPI routes

These endpoints are served by the ROS API and processor binaries but are deliberately **not** part of `openapi.json`:

| Path | Method | Description |
|------|--------|-------------|
| `/status` | GET | Trivial liveness — always 200 when process is up |
| `/healthz` | GET | Deep liveness — goroutine count, GC pause thresholds |
| `/readyz` | GET | Readiness — PostgreSQL ping; optional Kafka/S3 when `ROS_READINESS_CHECK_*` enabled |
| `/recommendations/openshift/openapi.json` | GET | The served spec, with disabled-plugin paths already removed; no identity required, so a client can read the contract before it authenticates |
| `/internal/tags/sync` | POST | Koku tag push sync (full-replace per org) |
| `/internal/tags/status` | GET | Tag sync freshness (`synced_at`, enabled key catalog) |
| `/internal/cost-groups/sync` | POST | Koku cost-group push sync (full-replace per org) |
| `/internal/recalculate-savings` | POST | Trigger savings recalculation after cost model updates |
| `/internal/backfill-gpu-timeslicing` | POST | Backfill GPU time-slicing recommendations from existing digest data. The `200` body reports per-cluster outcomes: `status` (`completed` iff zero attempted clusters failed, `partial` otherwise; a zero-attempted run stays `completed`), `org_id`/`cluster_uuid` (present when given), `orgs_processed`, `clusters_attempted`, `clusters_processed` (successes), and `failed_clusters` — always an array of `{org_id, cluster_uuid}` pairs (`[]` when none), never error strings |

### Internal error contract

Five internal handler paths across four operations classify failures from
their PostgreSQL-backed work after authentication and request validation. A
retryable
dependency failure answers `503`; every other failure answers `500`. The
classifier walks wrapped causes (network/connection failures, timeouts, and
selected PostgreSQL availability errors) rather than matching error text, so a
validation, configuration, invariant, mapping, or unknown defect is not
mislabeled as retryable. Authentication, request validation, feature-gate, and
org-allowlist responses keep their existing `400`/`401`/`403`/`404` semantics.

Every classified error body below has exactly the `status` and `message` fields:

| Operation | `503` dependency failure | `500` non-dependency failure |
|-----------|--------------------------|------------------------------|
| `GET /internal/tags/status` — catalog read | `failed to read tag status` | Same message |
| `GET /internal/tags/status` — sync-metadata read | `failed to read tag sync status` | Same message |
| `POST /internal/tags/sync` | `failed to sync tags` | Same message |
| `POST /internal/cost-groups/sync` | `failed to sync cost groups` | Same message |
| `POST /internal/backfill-gpu-timeslicing` | `database connection unavailable` | DB-family errors: `internal error while processing the request` (fixed, specifics in the operator log); other errors: `GPU time-slicing backfill failed: <cause>` (koku `reship_ros`-style wrapped message, also logged) |

A nil provider or sync service is a configuration failure and remains `500`;
the GPU handler's existing nil-pool guard remains `503` with
`{"status":"error","message":"database connection unavailable"}`. GPU
per-cluster failures keep their existing log-and-continue behavior and are not
part of this handler-visible classification: a run in which any attempted
cluster failed still answers `200` with `status: "partial"` and the failed
pairs in `failed_clusters`, while per-cluster error strings stay in the
processor logs.

Example `200` bodies for `POST /internal/backfill-gpu-timeslicing` — success:
`{"status":"completed","org_id":"1234567","orgs_processed":2,"clusters_attempted":3,"clusters_processed":3,"failed_clusters":[]}`;
partial: `{"status":"partial","org_id":"1234567","orgs_processed":1,"clusters_attempted":3,"clusters_processed":2,"failed_clusters":[{"org_id":"1234567","cluster_uuid":"55555555-5555-5555-5555-555555555552"}]}`.

The served spec does not describe its own endpoint: a generated client would gain a spec-fetch
method nothing calls, and because the copy is filtered per deployment, a client bootstrapped from
its own output would differ with `ROS_ENABLED_PLUGINS`.

See [Monitoring](monitoring.md) for probe configuration and [Configuration — Tag Sync](configuration.md#tag-sync) for internal tag routes.

When `ROS_SETTINGS_LOCKED=true`, settings GET responses include `settings_locked: true`; PUT/DELETE
return `403`. See [Configuration — Global Settings Lock](configuration.md#global-settings-lock).
`ROS_SETTINGS_LOCKED_BUSINESS_HOURS` applies the same lock to business-hours settings only.

Container and namespace **detail** responses and **list** responses (when business-hours enrichment is enabled) may include `recommendations.recommendation_terms.*.recommendation_engines.{cost,performance}.business_hours` (schedule-weighted sizing; omitted when no schedule applies). Node **detail** engines may nest `business_hours` (cores/GiB + code 79). Container **detail** `gpu.{term}` may nest `business_hours` (code 80). GPU timeslicing **detail** may nest `business_hours` (code 81). VM **detail** may nest a thin `business_hours` object (vCPU/GiB + code 82; Kruize map, not a full VM rec). Use the **effective** settings GET for timezone, `schedule`, `off_hours_weight`, and `enabled`.

## Authentication

Every `/recommendations/openshift/*` endpoint requires the `x-rh-identity` header (base64-encoded JSON identity), except the two pre-auth routes: the served spec and `notification-codes`. The probes (`/status`, `/healthz`, `/readyz`) answer without identity, and the `/internal/*` routes authenticate the calling service account with a TokenReview bearer token instead.
See the [API Versioning](architecture/api-versioning.md) doc for compatibility policy.

Query parameters are canonical in Koku bracket notation (`filter[project]`,
`order_by[field]`). Each filter's flat legacy spelling is documented beside it as the
compatibility form, and an entry whose legacy word differs (`cluster_uuid`, `namespace`,
`node_name`) carries `x-flat-aliases` naming every spelling the server binds; see
[Query Parameters](plugin-reference/query-parameters.md). **mTLS** is the planned auth upgrade
for on-prem service accounts; bracket syntax is unchanged.

## PVC right-sizing (list and detail)

The PVC plugin (`pvc`) exposes list and detail endpoints documented in
[plugin-reference/pvc.md](plugin-reference/pvc.md) and
[features/pvc-rightsizing.md](features/pvc-rightsizing.md).

**List response highlights** (default term `medium`):

| Field | When present | Description |
|-------|----------------|-------------|
| `estimated_monthly_savings` | Oversized/orphaned when Masu rates available | Structured `{value, units}` monthly savings |
| `idle_since`, `idle_duration_days` | `recommendation_type=orphaned` | First zero-usage date and days idle |
| `days_to_full`, `growth_bytes_per_day` | Near-full/oversized with growth projection | Capacity runway from WLS trend |
| `mounted_by` | When storage CSV reported a pod | Last-seen mounting pod name |
| `vm_name` | KubeVirt VM disk (`virt-launcher-*` + operator `vm_name` column) | Linked VM name |

**Notification codes** (catalog: `GET .../notification-codes?filter[plugin]=pvc`):

| Code | Severity | Meaning |
|------|----------|---------|
| 20 | WARNING | Zero usage across all intervals |
| 25 | INFO | No cost data — savings not computed |
| 29 | INFO | Capacity exceeds sustained usage — consider shrinking |
| 30 | WARNING | Usage approaching capacity or growth alert |

**Fleet rollup:** `GET /recommendations/openshift/savings-summary` includes `by_plugin.pvc`
alongside container, node, VM, and other plugins. PVC totals filter by `term` only (not `engine`).
Snapshot totals are **term-independent** (all snapshot recommendations are summed regardless of `term`).
Container, node, and VM totals honor both `engine` and `term`.

## VM (OpenShift Virtualization) recommendations

The `vm` plugin exposes list, detail, history, and instance-type endpoints documented in
[plugin-reference/vm.md](plugin-reference/vm.md) and
[features/virtual-machines.md](features/virtual-machines.md).

**List filters:** `filter[cluster]`, `filter[namespace]` / `filter[project]`, `filter[vm_name]`,
`filter[term]`, `filter[engine]`, `filter[is_idle]`, `filter[is_abandoned]`, `filter[is_oversized]`,
`filter[is_power_off_candidate]`, `filter[has_gpu]`, `filter[is_network_bound]`, `filter[guest_os]`, `filter[tag:<key>]` (when tags enabled).

**Savings:** `savings` is `{value, units}` when rates exist at ingestion, or JSON **`null`** when
`ROS_SAVINGS_ESTIMATES_ENABLED=false` or Masu has no rates — VMs do **not** emit notification code **25**.

**CSV export:** `GET .../vm?format=csv` and `GET .../vms/{vm_name}/history?format=csv` (or `Accept: text/csv`).

**Notification codes** (catalog: `GET .../notification-codes?filter[plugin]=vm`):

| Range | Topics |
|-------|--------|
| 18–19 | Idle, oversized |
| 37–54 | Sizing, disk, guest agent, GPU |
| 55–59 | Network-bound, vGPU, I/O pattern |
| 60–63 | Placement, NUMA |
| 64 | Power-off candidate |
| 65–69 | Network QoS, storage tiering |

**Business hours:** not applicable to VMs.
