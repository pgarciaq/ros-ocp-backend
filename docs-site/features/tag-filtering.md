# Tag filtering

> **Last verified:** 2026-12-08

!!! info "Quick Facts"
    **Filter syntax:** `filter[tag:key]=value` to include, `exclude[tag:key]=value` to exclude (bracket notation, preferred); `?tag=key:value` for the legacy flat include form  
    **Data source:** Push-synced `org_container_keys.resolved_tags` (`ROS_TAGS_SOURCE=api`, chart/deployed default); or Koku's pod and storage-volume label summaries, windowed to report periods in `[last_month_start, this_month_end]` (`db`, binary unset / advanced)  
    **Feature gate:** `ROS_TAGS_ENABLED=true` (default: `true`)  
    **Supported plugins:** Containers, Namespaces, Nodes, VMs, GPU MIG, GPU Time-Slicing, PVC, Quota, Cluster-Quota  
    **Multi-value:** Comma-separated values use OR logic within a key; multiple keys use AND

Filter OpenShift optimization recommendations by labels (tags) that Cost Management already tracks for billing. Tag keys must be **enabled** under **Settings → Tags** in Cost Management; ROS does not expose a separate public tag catalog.

## Architecture (tag flow)

Labels flow through the ecosystem in three stages:

1. **koku-metrics-operator** collects pod, namespace, node, and PV labels from Prometheus (`kube_namespace_labels`, `kube_pod_labels`)
2. **Koku** ingests labels from CSVs, resolves them, and manages enabled/disabled keys via Settings → Tags
3. **ros-ocp-backend** reads resolved tags from Koku — chart/deployed default is push sync (`ROS_TAGS_SOURCE=api`); binary unset default is shared PostgreSQL (`ROS_TAGS_SOURCE=db`, advanced)

## Filter syntax

Use Koku bracket notation (preferred) or legacy flat `?tag=` parameters:

```bash
GET /api/cost-management/v1/recommendations/openshift?filter[tag:environment]=production
GET /api/cost-management/v1/recommendations/openshift?filter[tag:environment]=production,staging
GET /api/cost-management/v1/recommendations/openshift?filter[tag:team]=platform
GET /api/cost-management/v1/recommendations/openshift?exclude[tag:environment]=production
GET /api/cost-management/v1/recommendations/openshift?tag=environment:production
```

| Pattern | Semantics |
|---------|-----------|
| `filter[tag:key]=value` | Exact match |
| `filter[tag:key]=a,b` | OR within the same key |
| Multiple `filter[tag:*]` keys | AND across keys |
| `filter[tag:key]=*` | Key present (any value) |
| `exclude[tag:key]=value` | Drop rows whose key carries the value; rows **without** the key are kept |
| `exclude[tag:key]=a,b` | Drop rows carrying **any** of the values (OR within the key) |
| `filter[exact:tag:key]=value` | Same as `filter[tag:key]` — tag matching is always exact |

**Exclusion is subtractive, not a negative match.** `exclude[tag:environment]=production`
removes namespaces whose `environment` resolves to `production` and keeps both the
namespaces with another value and the namespaces with no tag row for that key at all —
the same contract Koku's report API applies to `exclude[...]`. An excluded wildcard
(`exclude[tag:key]=*`) is ignored: "exclude every row that carries the key" would be a
different, destructive request. Include and exclude compose with AND, and both spellings
behave identically in `api` and `db` tag sources.

Full parameter reference: [Query parameters](../plugin-reference/query-parameters.md).

The machine-readable parameter catalog is in [`openapi.json`](../openapi.md). All list endpoints
(except snapshots) document `filter[tag:environment]` and other tag keys as query parameters.

## Supported endpoints

Tag filters apply to these list APIs (and container **history**). **Snapshot** list and summary endpoints do **not** support `filter[tag:key]`.

| Resource | Path |
|----------|------|
| Containers | `GET .../recommendations/openshift` |
| Container history | `GET .../recommendations/openshift/history` |
| Namespaces | `GET .../recommendations/openshift/namespaces` |
| Nodes | `GET .../recommendations/openshift/nodes` |
| PVCs | `GET .../recommendations/openshift/pvcs` |
| VMs | `GET .../recommendations/openshift/vm` |
| GPU MIG | `GET .../recommendations/openshift/gpu/mig` |
| GPU time-slicing | `GET .../recommendations/openshift/gpu/timeslicing` |
| Resource quota | `GET .../recommendations/openshift/quota` |
| Cluster resource quota | `GET .../recommendations/openshift/cluster-quota` |
| Clusters | `GET .../recommendations/openshift/clusters` |
| Cluster detail | `GET .../recommendations/openshift/clusters/{cluster}` — narrows `namespaces[]` only |

**Fleet history vs per-resource detail:** `filter[tag:key]` works on **fleet history**
(`GET .../recommendations/openshift/history`). It does **not** apply to per-resource detail or
per-resource history routes (for example `GET .../containers/{id}` or
`GET .../namespaces/{id}/history`).

## Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `ROS_TAGS_ENABLED` | `true` | Master switch for tag filters and tag `group_by` on savings summary |
| `ROS_TAGS_SOURCE` | `api` (chart / deployed default); binary unset default is `db` | How ROS resolves namespace tags. `api` = Koku push sync into `resolved_tags` (on-prem chart and SaaS). `db` = direct Koku PostgreSQL reads (advanced shared-DB only) |
| `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS` | (empty) | Comma-separated service accounts authorized to call the internal push sync endpoint, written `namespace:name` (or `system:serviceaccount:namespace:name`); a bare name is refused at startup because it would match that SA in any namespace |

When `ROS_TAGS_ENABLED=false`, tag query parameters are ignored and list APIs return unfiltered results.

## Tag key discovery

Use the Cost Management Tags API (not ROS):

```bash
GET /api/cost-management/v1/tags/openshift/
GET /api/cost-management/v1/tags/openshift/{tag-key}/
```

Enable keys in **Settings → Tags** before filtering. If a key is unknown or has no matching workloads, list responses may include `meta.warnings` with `count: 0`.

Operators can monitor tag sync freshness (`api` mode) via `GET /api/cost-management/v1/internal/tags/status?org_id=<org_id>`.

## RBAC interaction

Tag filters intersect with cluster and project RBAC scope. A row must match **both** the caller's
permitted clusters/namespaces **and** the tag predicate. Restricted users never see recommendations
outside their scope, even when a tag would match globally.

When identity has restricted cluster access, results are the intersection of RBAC-allowed scope
and tag matches. A valid tag filter scoped to a cluster the caller cannot access returns **200**
with an empty list, not **403**.

## Group by tag (fleet savings summary)

Aggregate **container** savings per tag value (not available on list or history responses):

```bash
GET /api/cost-management/v1/recommendations/openshift/savings-summary?group_by[tag:environment]=*
GET /api/cost-management/v1/recommendations/openshift/savings-summary?group_by=tag:environment
```

Optional scoping when grouping: `filter[cluster]`, `filter[project]` (see [Query parameters](../plugin-reference/query-parameters.md)).

## Caveats and operational risks

**Namespace-scoped resolution:** All containers in a namespace share the same resolved
tags. Pod-level labels are not individually resolvable — tag filtering operates at
namespace granularity.

**Multi-value tag keys (storage and filtering):** `resolved_tags` stores each
key's values as a sorted, de-duplicated array (#814), and the Koku payload carries
the full value union per namespace since koku's half of #814 (cycle 2). Tag
filters match a namespace when **any** of the key's stored values matches
(`filter[tag:key]=v1,v2` is any-of across values), so `environment=staging` finds
a namespace that also runs `production`. Rows pushed before the ROS update may
hold bare strings, which keep matching (both shapes are read). List responses
still expose **one** value per key in `tags` (the alphabetically first) while the
response change is tracked in #940 — the shape is unchanged for UI compatibility.

In advanced on-prem mode (`ROS_TAGS_SOURCE=db`), ROS list queries read Koku's tenant
**label-summary tables** (`reporting_ocpusagepodlabel_summary` and
`reporting_ocpstoragevolumelabel_summary`, joined through
`reporting_ocpusagereportperiod` for the cluster) — the same sources the push
sync and the Koku Tags API read, with the same month-snapped report-period
window, so `db` and `api` mode select the same clusters for the same org data
(#815). A disabled tag key stops matching **immediately** (query-time check
against `reporting_enabledtagkeys`, scoped to OCP), not on the next
summarization. `api` and `db` mode resolve multi-value keys the same way: both
match any value in the key's union (#814 cycle 2 closed the last divergence).
The remaining difference is timing only: `db` mode reads at query time, `api`
mode reads what the last push landed. The startup probe checks
`reporting_enabledtagkeys`. A Koku upgrade that renames tables or changes the
summary schema can break tag filters without any ROS code change.

| Check | Covers | Does not cover |
|-------|--------|----------------|
| Startup DB probe | `reporting_enabledtagkeys` exists and is queryable | Column renames, JOIN semantics drift |
| Runtime SQL errors | Obvious breakage after deploy | Silent wrong filters (rare) |

Pin compatible Koku and ROS versions when using `db` mode and smoke-test `filter[tag:key]=value`
after Koku upgrades. See [Configuration → Tag Sync](../configuration.md#tag-sync) for
deployment settings.

## Push sync operations (`ROS_TAGS_SOURCE=api`)

Default for both the **cost-onprem chart** and **SaaS**. Tags flow **one way (Koku → ROS)** via
`POST /api/cost-management/v1/internal/tags/sync`. Event-driven sync runs within seconds
of Settings changes or OCP summarization; a Celery Beat safety-net runs every **6 hours**.
Alert if `GET /internal/tags/status?org_id=` shows `synced_at` older than ~7 hours.

**Source and coverage.** Koku builds the payload from its per-report-period label summaries
(pod and PV labels) for report periods from the start of last month through the end of this
month — the same sources and window the Koku Tags API uses. Every cluster that reported
inside that window is included, whichever day it last summarized; a cluster summarized a day
earlier no longer disappears from tag filters. A cluster that stops reporting keeps its tags
until its last report period leaves the window.

**Tag-key batching.** Tag keys take effect for a cluster when its next report is summarized.
The `tag_keys` catalog updates on the next sync, but namespace values arrive with that
cluster's next summarized report; enabling or disabling several keys at once produces one
catalog update, not one per key. This is intentional — toggling keys one by one must not
trigger a recompute per click.

Sync triggers, example Helm env vars, manual sync commands, and authentication are documented
in [Configuration → Tag Sync](../configuration.md#tag-sync).

### Authentication (push sync)

Koku → ROS calls are authenticated with Kubernetes **ServiceAccount tokens**. Koku presents a
projected token whose audience is `ros-api`; ROS verifies it with the **TokenReview** API,
requires that audience to be echoed back, and then matches the caller's qualified identity
(`system:serviceaccount:<namespace>:<name>`) against `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`.
Entries are written `namespace:name` — a bare `koku` is refused at startup because it would
match that ServiceAccount in *any* namespace (#1067). The auth mechanism itself is unchanged;
only the entry spelling was tightened.

The ROS ServiceAccount must hold the `system:auth-delegator` ClusterRole (the chart binds it).
Full chain, RBAC, worked examples (`kubectl create token … --audience=ros-api`) and the
failure-mode table: [Configuration → Authentication](../configuration.md#authentication-api-source-only).

## Tag lifecycle

What happens to a filter when the tags behind it change. The modes differ in *when* a change
reaches the filter and *how long a stale value keeps matching* — and they are not equally
prompt about removals.

Koku never prunes summarized label values. Within a report period a key's value list is a
**union** of every value seen, so a value that disappears keeps matching until that report
period leaves the sync window (`[last_month_start, this_month_end]`, selected on report-period
start) or the key is disabled. Enabling a key does not backfill — only report periods
summarized after the enable contribute values.

| Event | `api` (chart / deployed default) | `db` (advanced shared database) |
|-------|----------------------------------|---------------------------------|
| Key enabled in Settings → Tags | The push is queued immediately and updates the catalog; values appear for report periods summarized after the enable | Key appears in Koku's enabled table immediately; values appear for report periods summarized after the enable |
| Key disabled in Settings | The queued push omits the key and the full replace clears it from every container | The filter checks `reporting_enabledtagkeys` at query time (#815) — the key stops matching immediately, without waiting for a summarization purge |
| Tag mapping changed | The push is queued immediately; the mutation also queues an async current-month re-summarization, so newly mapped values can arrive after it completes | The mutation queues the same current-month re-summarization; values change when it completes |
| Key disappears from a cluster (still enabled) | Values already summarized for the period are kept and keep being pushed until the period leaves the window | Same semantics (#815): the filter reads the label summaries with the same month-snapped window, so the cluster keeps matching until its report period leaves the window |
| New tag value appears | Visible after summarization + a successful push | Visible after the next summarization (query-time read) |
| Values disappear (pods deleted or relabeled) | The summarized value list is a union, never pruned — the stale value keeps matching until the period leaves the window or the key is disabled | Same union semantics, read at query time (#815) — kept until the period leaves the window or the key is disabled |
| Cluster stops reporting | Its tags keep matching until its last report period leaves the window (~2 months); the next sync then clears them, because the payload omits the cluster and the sync is a full replace | Same window, evaluated at query time (#815): a row stops matching once its last report period leaves the window |
| Sync failure (network, ROS down) | Previous tags retained; the failed org retries on the next event or the 6-hour cycle; other orgs unaffected | Not applicable — no HTTP sync |
| ROS pod restart | No state loss; tags live in PostgreSQL | No state loss; reads are stateless |

Row visibility is a separate question from tag matching, and neither mode applies a recency
gate of its own. The retention sweep owns the recency clock: once every `clusters` row for a
cluster reports older than `ROS_CLUSTER_LIVENESS_HOURS` (default 14 days), its recommendation
rows are marked stale — they leave default lists, every counter on the fleet summary card
(including `total_containers`, `abandoned_containers` and `cluster_count`), and savings totals,
while `filter[stale]=only` still lists them and the next report restores them. The rows are
deleted `ROS_STALE_CLEANUP_DAYS` (default 30) after the mark, so a decommissioned cluster
disappears from active figures at day 14 and is reclaimed at day 44. Tag filtering only narrows
the rows that are already visible. Koku behaves the same way for tag matching — its cluster
resource-type list applies no time or recency predicate either.

## Advanced on-prem startup health check (`ROS_TAGS_SOURCE=db`)

With `ROS_TAGS_ENABLED=true` and `ROS_TAGS_SOURCE=db`, ROS probes
`reporting_enabledtagkeys` at startup. Failure disables tag filtering for the process
lifetime. The probe confirms table reachability, not full column-level schema compatibility.
This path does **not** apply when using the chart default (`api`).

## Related documentation

- [Query parameters](../plugin-reference/query-parameters.md) — full filter and pagination syntax
- [Savings estimations](savings-estimations.md) — fleet `savings-summary` behavior
- Internal dual-path reference: [`docs/features/tag-filtering.md`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/features/tag-filtering.md)
