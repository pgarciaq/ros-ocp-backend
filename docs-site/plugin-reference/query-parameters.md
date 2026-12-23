# Query Parameters

> **Last verified:** 2026-12-23

ROS-OCP API query parameters support **two equivalent syntaxes** used across the Cost
Management ecosystem:

| Syntax | Used by | Example |
|--------|---------|---------|
| **Flat (ROS legacy)** | koku-ui-ros, IQE plugins | `?project=payments&order_by=project&order_how=asc` |
| **Bracket (Koku-aligned)** | Koku cost report APIs | `?filter[project]=payments&order_by[project]=asc` |

Both are fully supported simultaneously for backward compatibility. Clients may use either
or mix them in one request. For `order_by`, bracket syntax takes precedence when both forms
are present.

`openapi.json` lists both spellings on every operation that accepts a filter: the bracket
parameter, and a flat row described as the *compatibility spelling of* it. Where the legacy
word differs from the bracket field — `cluster_uuid` for `cluster`, `namespace` for
`project`, `node_name` for `node` — the bracket entry also carries `x-flat-aliases`, the
full set of spellings the server binds for that filter, so a reader of the bracket parameter
alone learns them. The two spellings are the same request: the served `data` and `meta` match
(it is the `links` that echo the query you sent), and a repository test
(`internal/api/flat_alias_equivalence_test.go`) asserts that equivalence with each filter
required to narrow the set.

## Include expansions (`?include=`)

Detail endpoints support an optional comma-separated `include` query parameter for
opt-in response expansions:

| Token | Effect |
|-------|--------|
| `explanation` | Adds nested `explanation` object with driving factors computed at recommendation time (ADR-0296) |

```
GET /recommendations/openshift/{uuid}?include=explanation
GET /recommendations/openshift/{uuid}?include=explanation,savings_detail   # future
```

Unknown tokens are silently ignored. List endpoints do **not** include explanation by
default — request it only on detail/breakdown fetches.

See [Understanding Your Recommendations](../architecture/understanding-recommendations.md)
for factor definitions.

**Preferred going forward:** bracket syntax (`filter[…]`, `order_by[…]`, `filter[tag:…]`),
aligned with Koku Cost Management report APIs. Flat syntax remains supported for koku-ui-ros,
IQE plugins, and other legacy clients.

> **TODO (GA):** Decide whether to deprecate flat query syntax or keep both permanently.
> Supporting both doubles the parameter parsing surface and test matrix. See
> [`internal/api/queryparams/queryparams.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/internal/api/queryparams/queryparams.go).

## Filter syntax (bracket)

```
GET /api/cost-management/v1/recommendations/openshift
  ?filter[project]=payments,frontend
  &filter[cluster]=550e8400-e29b-41d4-a716-446655440000
  &filter[workload_type]=deployment
  &filter[tag:team]=platform
  &order_by[last_reported]=desc
  &limit=50
  &offset=0
```

## Filter syntax (flat)

```
GET /api/cost-management/v1/recommendations/openshift
  ?project=payments,frontend
  &cluster=550e8400-e29b-41d4-a716-446655440000
  &workload_type=deployment
  &tag=team:platform
  &order_by=last_reported&order_how=desc
  &limit=50
  &offset=0
```

| Parameter | Flat (ROS) | Bracket (Koku) | Description |
|-----------|------------|----------------|-------------|
| Project | `project`, `namespace` | `filter[project]` (alias `filter[namespace]`) | Namespace (comma-separated OR) |
| Cluster | `cluster`, `cluster_uuid` | `filter[cluster]` | Cluster UUID (exact) or alias (case-insensitive substring; every matching cluster is returned — see [cluster filter](#cluster-filter)) |
| Workload | `workload` | `filter[workload]` | Workload name |
| Workload type | `workload_type` | `filter[workload_type]` | Kubernetes workload kind |
| Container | `container` | `filter[container]` | Container name |
| Hosted cluster | `hosted_cluster_id` | `filter[hosted_cluster_id]` | Associated hosted cluster (`/hcp` surface; unknown IDs return empty 200) |
| Node | `node`, `node_name` | `filter[node]` | Node name — exact, case-sensitive (node/GPU endpoints). `filter[exact:node]` selects the same set as `filter[node]`, a repeat unions, and `exclude[node]` subtracts; all three are honoured on both node lists (node utilization and GPU time-slicing) |
| Term | `term` | `filter[term]` | Recommendation term — `short_term` / `medium_term` / `long_term` in any case; the bare `short` / `medium` / `long` spelling is accepted wherever `filter[term]` filters rows, and an unknown value is a `400` |
| Engine | `engine` | `filter[engine]` | Recommendation engine (`cost`, `performance`) |
| GPU presence | `has_gpu` | `filter[has_gpu]` | GPU presence (`true` / `false`) |
| GPU model | `gpu_model` | `filter[gpu_model]` | GPU model substring match — literal (`%` and `_` are not wildcards), same rule on the summary, list, grouped, detail and history surfaces |
| GPU classification | `gpu_classification` | `filter[gpu_classification]` | GPU classification exact match |
| Staleness | `stale` | `filter[stale]` | Container and namespace lists: `false` (default) excludes stale rows, `only` returns only stale rows, `true` disables the filter. All three modes are read: `filter[exact:stale]` takes `true`/`false` (not `only`), `exclude[stale]=true` is the same as `filter[stale]=false`, `exclude[stale]=false` is the same as `filter[stale]=only`, and a request that requires both stale and non-stale rows is a `400`. A row becomes stale when its cluster stops reporting (14 days by default, `ROS_CLUSTER_LIVENESS_HOURS`) or when a cycle stops refreshing it (`ROS_STALENESS_THRESHOLD_HOURS`, default 48h) |
| Category | `category` | `filter[category]` | Unified node classification filter ([details](#node-utilization-filters)). Values: `idle`, `overcommitted`, `stranded_cpu`, `stranded_memory`, `underutilized`, `optimized` |
| Recommendation type | `recommendation_type` | `filter[recommendation_type]` | Recommendation category (PVC/snapshot endpoints) |
| Tag | `tag=key:value` (repeatable) | `filter[tag:<key>]` | Tag key filter (when tags feature enabled). The exclude spelling `exclude[tag:<key>]` subtracts matching rows and keeps rows without the key; `filter[exact:tag:<key>]` is the same match as `filter[tag:<key>]` (see [Tag filtering](../features/tag-filtering.md)) |
| Exact match | `exact:<field>` | `filter[exact:<field>]` | Exact match instead of partial (for `cluster`, honoured on every surface — list, aggregate and single-object — see [cluster filter](#cluster-filter)) |
| Exclude | — | `exclude[<field>]` | Exclude matching values (same cluster scope as exact) |
| Sort | `order_by` + `order_how` | `order_by[<field>]` | Sort field; value is `asc` or `desc` |
| Pagination | `limit` / `offset` | `limit` / `offset` | Offset pagination (most list endpoints) |
| Keyset cursor | `after` | `after` | Keyset pagination — supported on all list endpoints (container, namespace, node, PVC, GPU MIG, GPU timeslicing, VM, quota, cluster-quota, machineset, snapshot); the value is an opaque base64url-encoded cursor from `meta.next_cursor`; see [API Pagination](../pagination.md) |
| Date range | `start_date` / `end_date` | `start_date` / `end_date` | Monitoring window (`YYYY-MM-DD`) |

`exclude[<field>]` is **bracket-only** (no flat equivalent). `exact` accepts both
spellings: `filter[exact:<field>]` and the flat legacy `exact:<field>`.

### Cluster filter

`filter[cluster]` (and its flat forms `cluster` and `cluster_uuid`) means one
thing on every surface that accepts it:

- A value that parses as a UUID binds exactly — that cluster's rows only.
- Any other value is an **org-scoped, case-insensitive substring of the cluster
  alias**, and the result is the **union** of every matching cluster's rows.
  `filter[cluster]=team-a` therefore returns `team-a-frontend` and
  `team-a-backend` together, not the first match.
- The union is always intersected with the caller's RBAC grant. A substring
  that also matches an ungranted cluster returns only the granted rows; one
  that matches nothing the caller may read returns the surface's empty
  outcome (an empty `data` array, except the GPU time-slicing detail route,
  which answers `404` — a node lookup with no readable cluster is an unknown
  node there).
- A lookup failure is a `5xx`, never an empty `200`: "could not resolve" and
  "matched nothing" stay distinguishable.

**Surfaces that can render only one cluster answer `400`.** The node detail
(`/nodes/{node}`), the per-node hourly series
(`/node/{node}/hourly-utilization`), the GPU time-slicing detail
(`/gpu/timeslicing/{node}`), the per-VM hourly series
(`/vm/hourly-activity`), the HCP per-cluster history
(`/hcp/fleet-capacity/history`), the cluster instance-types catalog
(`/instance-types`), the cluster detail (`/clusters/{cluster}`) and the
single-object detail routes
(`/vm/detail`,
`/pvcs/detail`, `/quota/detail`, `/cluster-quota/detail`) place one object — or
one series whose rows carry no cluster column — in the response. An alias that
resolves to several readable clusters therefore has no truthful answer there:
returning one cluster's object would show another cluster's data under the same
name, and merging the hourly series would interleave two clusters. Those
surfaces answer `400` with the match count and the way out (`pass a cluster
UUID or a narrower alias`). The rule is applied **after** `exclude[cluster]`
subtraction, so a two-cluster alias narrowed by an exclude naming one of them
is a one-cluster request. List and aggregate surfaces — every other
row-carrying surface — keep the union above.

**`filter[exact:cluster]` and `exclude[cluster]`, and repeated values.** Every
surface that accepts a cluster filter honours all three modes, and they
compose:

- `filter[exact:cluster]` matches the **whole alias**, case-insensitively —
  never a substring. `filter[exact:cluster]=prod` matches a cluster aliased
  `prod`, never `prod-east`.
- `exclude[cluster]` removes a cluster by UUID or whole alias, on the same
  literal, case-insensitive rule, and then composes with an include:
  `filter[cluster]=team-a&exclude[cluster]=team-a-backend` returns
  `team-a-frontend` only.
- A repeated value in any mode is OR'd: two `filter[cluster]` values return the
  union of both, two `exclude[cluster]` values remove both.
- A value that is both kept and dropped is a `400` on every surface — a page
  minus itself is indistinguishable from a filter bug.

An include that matches no readable cluster is the surface's empty outcome; an
exclude that matches nothing subtracts nothing.

This is one rule for **every cluster surface** — list, aggregate,
single-object and history: container,
namespace, node, PVC, snapshot, snapshot summary, quota, cluster quota,
machine-set, VM, VM instance types, GPU MIG, GPU time-slicing, fleet heatmap,
savings summary
(grouped by idle state or tag), the cluster list and detail, HCP
fleet-capacity and its per-cluster history, history and quality. Before #970, twelve of
those routes — node, PVC, snapshot, snapshot summary, quota, cluster quota,
machine-set, VM, GPU MIG, the GPU time-slicing list, the fleet heatmap and the
grouped savings summary — read only the first plain `filter[cluster]` value: an
`exact`-only or `exclude`-only request answered as though nothing were
filtered, and a repeated value kept the first.

**One exception: the ungrouped savings summary.** `GET .../savings-summary`
without `group_by` always aggregates every RBAC-visible cluster: it ignores
`filter[cluster]`, `filter[exact:cluster]`, `exclude[cluster]` and
`filter[project]`. That is deliberate — the route answers the fleet question,
and its cached entry is keyed on the org, the RBAC grant, the engine and the
term, with no cluster dimension. The payload is still per-cluster:
`by_cluster[]` carries `cluster_uuid`, `cluster_alias`,
`estimated_monthly_savings` and `has_cost_data` for each granted cluster, which
is the scoped answer. The grouped shapes (`group_by[idle_state]`,
`group_by[tag:key]`) apply the rule above.

The cluster list and detail read the same three modes. On the detail route the
three cluster filters are part of the identity resolution, so the path
coordinate and a filter must name the same one cluster; naming a second one is
the shared ambiguous `400`. Namespace-scoped filters on the detail route
(`filter[project]`, `filter[idle_state]`, `filter[category]`, tag filters)
narrow `namespaces[]` and `namespaces_total` only — the cluster scalars stay the
`engine`/`term`/`filter[stale]` projection. The nested namespace read also uses
the namespace list's date validation: `start_date=abc` answers the same `400`
body (`invalid start_date format, use YYYY-MM-DD`) rather than a server error.
A genuine failure to read the namespace rows remains a `503` with message
`unable to fetch cluster namespaces`.

The **single-object and per-cluster history** routes read the same three modes
and compose them identically:

| Route | Cluster | Empty outcome |
|-------|---------|---------------|
| `/nodes/{node}` | optional | `404 node not found` |
| `/gpu/timeslicing/{node}` | optional | `404 node not found` |
| `/node/{id}/hourly-utilization` | required | `200` with an empty series |
| `/vm/hourly-activity` | required | `200` with an empty series |
| `/vms/{vm_name}/history` | required | `200` with an empty page |
| `/hcp/fleet-capacity/history` | required | `200` with an empty page |
| `/gpu/timeslicing/history` | required | `200` with an empty page |
| `/clusters/{cluster}` | required (path) | `404 cluster not found` |
| `/instance-types` | required | `200` with no instance types |
| `/pvcs/detail`, `/quota/detail`, `/cluster-quota/detail`, `/vm/detail` | required | the route's `404` |

The object coordinate itself — flat `cluster_uuid` / `cluster`, or the bracket
`filter[cluster_uuid]` / `filter[cluster]` — is an include in the same family.
It composes with `filter[exact:cluster]`, is subtracted by `exclude[cluster]`,
and a value kept and dropped is the same `400` as everywhere else. An
`exact`-only value therefore names a cluster where one is mandatory, while
`exclude[cluster]` alone does not. A request that resolves to no readable
cluster keeps the empty outcome above — it is never a `400`, so the route does
not disclose whether the cluster exists. Before #977 these ten read one plain
value: an `exact`-only or `exclude`-only request either answered `400` naming
the missing `cluster_uuid` (where one is mandatory) or fell through to the
unfiltered lookup (where it is optional), and a repeated value kept the first.
Tracked as
[#977](https://github.com/pgarciaq/ros-ocp-backend/issues/977). The cluster
instance-types catalog (`/instance-types`) joined the same contract in
[#979](https://github.com/pgarciaq/ros-ocp-backend/issues/979): it read only the
flat `cluster_uuid`, so an alias was a `400 invalid cluster_uuid` and the three
modes were rejected by the query gate. It is cluster-grain, so it takes the
one-cluster rule above and answers `200` with no instance types when the request
resolves to nothing.

The two HCP fleet-capacity routes joined the same contract in
[#965](https://github.com/pgarciaq/ros-ocp-backend/issues/965): the list
(`/hcp/fleet-capacity`) renders one row per cluster and returns the union of
every match, while its history (`/hcp/fleet-capacity/history`) is the
one-cluster surface in the table above. Before #965 they read three spellings
and compared the value byte-for-byte against the grant, so an alias was a
`400`, `filter[exact:cluster]` and `exclude[cluster]` were ignored, and a valid
but non-canonical UUID (uppercase, braced, `urn:uuid:`) passed validation and
then matched nothing.

**Matching semantics.** `filter[node]` is an exact, case-sensitive identifier on
every surface, list and detail alike. On the two node lists the whole family is
read — `filter[node]`, `filter[node_name]`, `filter[exact:node]` and
`exclude[node]` — rather than only the first include value (#1172). `filter[gpu_model]` is a literal,
case-insensitive substring match everywhere it is accepted — the GPU summary,
the time-slicing list/grouped/detail surfaces and time-slicing history — and
`filter[guest_os]` on `/vm` follows the same rule. On the parameters that accept
a `*` wildcard (the machineset aggregation list's `filter[machineset_name]` and
the snapshot summary's `filter[project]`), `*` is the only wildcard: `%` and `_`
in the value match themselves.

**Backward compatibility:** `filter[namespace]` and flat `namespace` still work on every
endpoint that filters by OpenShift namespace. They are aliases for `filter[project]`: the
operations that accept them list `filter[namespace]` as a parameter and name `namespace` in
`filter[project]`'s `x-flat-aliases`. New integrations should use `filter[project]`.

**Workload-type values:** `GET /api/cost-management/v1/recommendations/openshift/workload-types`
returns the distinct `workload_type` values for the authenticated org (for
`filter[workload_type]` dropdowns). See [Container recommendations — Workload types](../features/container-recommendations.md#workload-types).

## Node utilization filters

These filters apply to **`GET /api/cost-management/v1/recommendations/openshift/nodes`**
(node consolidation / utilization listings).

| Parameter | Flat | Bracket | Description |
|-----------|------|---------|-------------|
| Category | `category` | `filter[category]` | Unified classification filter. Comma-separated values (OR): `idle`, `overcommitted`, `stranded_cpu`, `stranded_memory`, `underutilized`, `optimized`. |
| Instance type | `instance_type` | `filter[instance_type]` | Exact match on operator-reported instance type. |
| MachineSet (node list) | `machineset_name` | `filter[machineset_name]` | Exact match on MachineSet name when present in ROS CSV. |
| MachineSet (aggregation list) | `machineset_name` | `filter[machineset_name]` | On `GET .../machinesets` only: exact match, or `*` as the only wildcard (`worker*` → `worker%`; `*` alone means all). `%` and `_` match themselves. |

```
GET /api/cost-management/v1/recommendations/openshift/nodes?filter[category]=underutilized
GET /api/cost-management/v1/recommendations/openshift/nodes?filter[category]=overcommitted,idle
GET /api/cost-management/v1/recommendations/openshift/nodes?filter[category]=stranded_cpu
GET /api/cost-management/v1/recommendations/openshift/nodes?category=optimized
GET /api/cost-management/v1/recommendations/openshift/nodes?filter[instance_type]=m5.xlarge
```

Response objects include `classification` (with `category` field), `pod_capacity`,
`pod_scheduling_headroom`, and nested `recommendation_terms`.
See [node plugin reference](node.md) and [UI integration — node recommendations](../ui-integration-guide.md#3-node-recommendations).

## Hourly series windows (`days`, `term`)

The two hourly heatmap routes — `GET .../vm/hourly-activity` and
`GET .../node/:id/hourly-utilization` — take one window, resolved in this
order:

1. **`days`** (flat or `filter[days]`) sets the width outright,
   `[today - days, today]`. It must be a **positive integer**; empty,
   whitespace-only, non-numeric, fractional, zero and negative values are a
   `400` naming the offending spelling and the accepted range. Values above 90 are **capped at 90** (the
   `hourly_*_digests` retention), not rejected. When both spellings are present,
   both are validated and the flat value wins.
2. **`term`** (flat or `filter[term]`; `short_term` / `medium_term` /
   `long_term`) sets the width from that term's lookback — the VM plugin's
   <!-- docsgen:begin term-window-days:vm -->7 / 15 / 30<!-- docsgen:end term-window-days:vm --> days,
   the container family's
   <!-- docsgen:begin term-window-days:container -->1 / 7 / 15<!-- docsgen:end term-window-days:container --> — **floored at one
   week**: the grid is day-of-week × hour, so the container family's 1-day
   `short_term` would otherwise draw a single row of it (#1150).
3. Neither: 14 days.

An explicit `days` beats `term`. A term whose lookback is shorter than one week
(`short_term` on nodes, containers, namespaces and GPUs) resolves to 7 days;
`short_term` on a VM is already at the floor. An unknown `term` is a `400` naming
the valid values. An invalid `days` never silently falls back to the term or
default window (#1220).

When the window holds no rows and the entity has older hourly rows, the series
is re-anchored to the entity's newest `report_date` at the same width rather
than returning an empty series — hourly rows only exist while the cluster keeps
reporting (#1147). `meta` reports `window_start`, `window_end`,
`latest_report_date` and `stale` so a caller can caption the window instead of
presenting it as current.

```
GET /api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=<uuid>&namespace=prod&vm_name=web-1&term=long_term
GET /recommendations/openshift/node/{id}/hourly-utilization?cluster_uuid=<uuid>&days=30
```

## Tag filtering

Tag filters narrow recommendation lists by OpenShift labels tracked in Cost Management.
Tag filtering is **enabled by default** on the ROS API (`ROS_TAGS_ENABLED=true`). Which
keys are filterable is controlled in **Settings → Tags**. Set `ROS_TAGS_ENABLED=false` to
ignore tag parameters entirely.

### Syntax

Both legacy ROS and Koku bracket forms are accepted:

```
# Koku-aligned
GET /api/cost-management/v1/recommendations/openshift
  ?filter[tag:environment]=production,staging
  &filter[tag:team]=platform

# ROS legacy (repeatable)
GET /api/cost-management/v1/recommendations/openshift
  ?tag=environment:production&tag=team:platform
```

| Syntax | Meaning |
|--------|---------|
| `filter[tag:environment]=production` | Exact value match |
| `filter[tag:environment]=prod,staging` | OR across comma-separated values |
| `tag=environment:production` | Legacy exact match (repeat for multiple keys) |
| Multiple tag keys | AND across keys |
| `filter[tag:environment]=*` | Tag key present (any value) |

Value wildcards (e.g. `prod*`) are not supported in v1.

### Deployment mode and tag availability

Which tags are available depends on **`ROS_TAGS_SOURCE`** (see [Configuration → Tag Sync](../configuration.md#tag-sync)):

| Mode | `ROS_TAGS_SOURCE` | Where tags come from | Freshness |
|------|-------------------|----------------------|-----------|
| On-prem (chart default) and SaaS | `api` | Koku pushes to `org_container_keys.resolved_tags` | After summarization + push; up to ~6h if push fails |
| On-prem (advanced) | `db` | ROS reads Koku PostgreSQL tables (`reporting_ocptags_values`) at query time | After last Koku OCP summarization |

In `api` mode a push arrives only after the caller is authenticated: Koku presents a
ServiceAccount token (audience `ros-api`), ROS verifies it with TokenReview and matches the
qualified identity against `ROS_TAGS_ALLOWED_SERVICE_ACCOUNTS`. A rejected push leaves the
previous tags in place, so a filter can look healthy while sync is failing — see
[Configuration → Authentication](../configuration.md#authentication-api-source-only) for the
chain, the `namespace:name` entry rule, and the failure modes.

**Prerequisites (both modes):**

1. Tag keys enabled in Cost Management **Settings → Tags**.
2. OCP reports ingested with namespace/pod labels from the cluster.
3. `ROS_TAGS_ENABLED=true` on ROS.

**`api` mode (chart/deployed default):** Koku must run with `ROS_TAGS_SOURCE=api` and successfully push tags before
filters match push-synced data. Check
`GET /internal/tags/status?org_id=<org_id>` for `synced_at`.

Tag filters apply to container, namespace, node, PVC, GPU (MIG/time-slicing), VM, quota,
and cluster-quota list endpoints, plus fleet container history (`GET .../history`). They do
**not** apply to per-resource detail or per-resource history routes (for example
`GET .../containers/{id}`). See [Tag Filtering](../features/tag-filtering.md) for the full
endpoint table, tag discovery (Koku Tags API), RBAC intersection behavior, and operator configuration.

### Group by tag (savings summary)

When `ROS_TAGS_ENABLED=true`, fleet savings summary supports grouping container savings
by a single tag key via SQL `GROUP BY` on `org_container_keys.resolved_tags`:

```
GET /api/cost-management/v1/recommendations/openshift/savings-summary
  ?group_by[tag:environment]=*

# Flat form
GET .../savings-summary?group_by=tag:environment
```

The bracket value (`*`) is ignored; only the key name matters. The response shape is
`{ "meta": { "count": N }, "data": [ { "tag_value": "production", "estimated_monthly_savings": {...} }, ... ] }`.
`tag_value` is `null` for containers that do not have the requested key.

When tag filtering is disabled, `group_by[tag:key]` is ignored and the default fleet
summary response is returned.

### Empty results and `meta.warnings`

List endpoints that support tag filters may include `meta.warnings` (string array) when
all of the following are true: `ROS_TAGS_ENABLED=true`, a tag filter was applied, and
the result count is zero. Warnings explain likely causes (unknown tag key in the catalog,
or push sync never completed / stale in SaaS `api` mode). Check
`GET /internal/tags/status?org_id=<org_id>` for `synced_at` and the enabled-key catalog.
Warnings are omitted when results are non-empty or tag filtering is disabled.

## Ordering

**Bracket syntax** (Koku-aligned):

```
?order_by[project]=asc
?order_by[last_reported]=desc
```

**Flat syntax** (ROS legacy):

```
?order_by=project&order_how=asc
?order_by=last_reported&order_how=desc
```

When both are present, bracket syntax wins.

## Savings response format

Dollar savings fields use a structured object (not a bare float). The value is a
**string** with six decimal places; `units` carries the ISO currency code from the
cost model (typically `USD`).

```json
{
  "estimated_monthly_savings": {
    "value": "12.34",
    "units": "USD"
  }
}
```

| Endpoint / context | JSON field |
|--------------------|------------|
| Container list/detail (`recommendations`) | `recommendations.estimated_monthly_savings` |
| Container list/detail (`recommendations`) | `recommendations.cpu_savings` (CPU-only breakdown) |
| Container list/detail (`recommendations`) | `recommendations.memory_savings` (memory-only breakdown) |
| History rows | `estimated_monthly_savings` |
| Fleet savings summary (total and per cluster) | `estimated_monthly_savings` |

Plugin breakdown totals inside `by_plugin` use the same `MoneyAmount` shape
(`value` + `units`) as the fleet-level total and per-cluster rows.

## CSV export (`format=csv`)

Append `format=csv` (or send `Accept: text/csv`) on list endpoints to download a flat
attachment instead of JSON. Nested JSON (recommendation terms, engines, savings objects)
is flattened into columns. Savings use `*_value` and `*_units` column pairs. List fields
(nodes, namespaces) use semicolon separators. Notification codes use bracketed lists
(e.g. `[5,8]`).

| Endpoint | CSV filename prefix | Notes |
|----------|---------------------|-------|
| `GET .../recommendations/openshift` | `recommendations-` | One row per container × term × engine; includes current/variation metrics and `notification_codes` |
| `GET .../recommendations/openshift/namespaces` | `namespace-recommendations-` | One row per namespace × term × engine |
| `GET .../recommendations/openshift/nodes` | `node-utilization-` | One row per node × term × engine |
| `GET .../recommendations/openshift/pvcs` | `pvc-recommendations-` | One row per PVC recommendation |
| `GET .../recommendations/openshift/gpu/mig` | `gpu-mig-recommendations-` | One row per MIG profile recommendation; CSV includes trailing `id` and `workload_type` |
| `GET .../recommendations/openshift/gpu/timeslicing` | `gpu-timeslicing-` | One row per node GPU time-slicing recommendation |
| `GET .../recommendations/openshift/quota` | `quota-recommendations-` | Flattened quota hard/used/recommended/utilization/capacity columns |
| `GET .../recommendations/openshift/cluster-quota` | `cluster-quota-recommendations-` | Flattened CRQ metrics and `namespaces` list |
| `GET .../recommendations/openshift/vm` | `vm-recommendations-` | VM sizing, metadata, GPU, disk projection, savings |
| `GET .../recommendations/openshift/machinesets` | `machineset-recommendations-` | Aggregated MachineSet rows for the active `term` filter |
| `GET .../recommendations/openshift/clusters` | `clusters-` | One row per cluster: counts, rolled-up idle state/category, last report, savings |
| `GET .../recommendations/openshift/clusters/{cluster}` | `clusters-` | The single cluster's list row |
| `GET .../recommendations/openshift/snapshots` | `snapshot-recommendations-` | One row per VolumeSnapshot recommendation |
| `GET .../recommendations/openshift/savings-summary` | `savings-summary-` | The fleet summary as columns (no `group_by`) |
| `GET .../recommendations/openshift/hcp` | `hcp-recommendations-` | One row per container × term × variant |

CSV exports use `RecordLimitCSV` (see [Configuration](../configuration.md)) instead of the
default JSON page size, and a CSV export **ignores `offset`**: the export is the whole
filtered set up to `RecordLimitCSV`, never the JSON page the caller happened to ask for.
This holds on every exported list, including node utilization, VM history, the quality
surfaces and the container/namespace/HCP readers that widen their own page (#1172).
Nested recommendation maps (all three terms) are expanded into separate rows rather than
embedded JSON cells.

### Grouped exports (`group_by`)

A grouped list answers CSV too — `format=csv` with `group_by[...]` is never answered with
the grouped JSON body and is never refused. The row shape follows the group, not the flat
list: the columns are the group keys plus the group's `count` and its money
`*_value` / `*_units` pair. One grouped request produces one row per group.

| Endpoint | Grouped CSV filename prefix | Columns |
|----------|------------------------------|---------|
| `GET .../recommendations/openshift/nodes` (and `/nodes/utilization`) | `node-utilization-groups-` | `cluster_uuid`, `count`, `estimated_monthly_savings_value`, `estimated_monthly_savings_units` |
| `GET .../recommendations/openshift/gpu/timeslicing` | `gpu-timeslicing-groups-` | same as above |
| `GET .../recommendations/openshift/gpu/mig` | `gpu-mig-groups-` | `cluster_uuid`, `namespace`, `count` (the requested group key is filled, the other is empty) |
| `GET .../recommendations/openshift/vm` | `vm-groups-` | `cluster_uuid`, `cluster_alias`, `namespace`, `count`, `estimated_monthly_savings_value`, `estimated_monthly_savings_units` |
| `GET .../recommendations/openshift/hcp` | `hcp-groups-`, `hcp-namespace-groups-` | `hosted_cluster_id` or `namespace`, `count`, `estimated_savings_value`, `estimated_savings_units` |
| `GET .../recommendations/openshift/savings-summary` | `savings-summary-groups-` | `idle_state` groups: `idle_state`, `estimated_monthly_waste_value`, `estimated_monthly_waste_units`, `container_count`; `group_by[tag:…]` groups: `tag_value`, `estimated_monthly_savings_value`, `estimated_monthly_savings_units` |
| `GET .../recommendations/openshift/pvcs`, `/quota`, `/cluster-quota`, `/snapshots` | same prefix as the flat export | The group row *is* the flat row type, so the flat writer and columns apply; `count` is carried alongside |

An empty grouped result is a header-only CSV with the grouped header, not a JSON body under
a `text/csv` request. The grouped export uses the same `RecordLimitCSV` window and ignores
`offset` as the flat export.

## Unsupported keys

A bracket key the matched route does not read is rejected with `400` before the handler
runs. The response uses the ROS error shape and names both the offending keys and the set
the route accepts:

```json
{
  "status": "error",
  "message": "unsupported query key \"filter[bogus]\"; this route accepts: filter[cluster], filter[project], filter[tag:<key>], order_by[<field>]"
}
```

The check covers the four bracket families that name a field: `filter[...]`, `exclude[...]`,
`order_by[...]` and `group_by[...]`. `exclude[x]` and `filter[exact:x]` are accepted exactly
where `filter[x]` is; a value the handler would reject (an unknown `order_by` field, a bad
enum) is still the handler's own `400`, with its own message. Bare top-level parameters are
left alone on purpose: `?_=` cache busters, flat legacy aliases and parameters this contract
does not model keep the silent-ignore behaviour clients have today. The flat legacy
`exact:x` spelling is one of those bare parameters, so the gate does not validate it; the
handlers read it as the same exact filter where the route supports `x`.

Which keys each route accepts is checked in, one row per route, in
[`internal/api/queryvocab/vocab.go`](https://github.com/pgarciaq/ros-ocp-backend/blob/main/internal/api/queryvocab/vocab.go).
Three tests keep it from drifting:

- A census over the registered routes fails if a route has no row, so a new route cannot
  ship without stating its keys.
- A source test reads the handler call graph and fails when a row omits a key its handler
  reads. Without it, the gate would turn a working filter into a `400`; the `/vm` row was
  missing `has_gpu`, `guest_agent_detected` and `is_network_bound` when the gate was built.
- A spec test fails if the OpenAPI document advertises a parameter the table refuses, or a
  client following the spec would be sent a request the server rejects.
- The documented bracket set must equal each route's accepted set in both directions, so a
  filter the gate accepts cannot stay undiscoverable and one it refuses cannot be advertised.
- Every documented filter must be read by a handler the route registers (followed
  transitively, including a function passed as a value), because a documented key the handler
  ignores answers with an unfiltered page rather than an error.
- Each route's term family is pinned to a family its handler loads, with "none" reserved for
  routes that document `filter[term]` but narrow nothing by it.

The gate fails open when a route has no row — an unlisted route keeps serving rather than
rejecting its traffic. The census test is what stops that from becoming a hole.

Three properties are worth stating plainly:

- **Accepted does not always mean applied.** A row lists what the handler reads, but the
  inventory over-approximates where a helper is shared between handlers. If a key is accepted
  and has no effect, the response is what the handler does; the table does not promise
  per-key semantics.
- **Detail routes take response-shaping filters.** The container and namespace detail
  endpoints accept `term` and `engine`: `term` selects which term's percentile bands the
  response carries and `engine` selects the engine, so both shape the response instead of
  filtering the list. They are in the table for that reason — the entry documents the key,
  and the response semantics are the handler's. See
  [#961](https://github.com/pgarciaq/ros-ocp-backend/issues/961).
- **Tag parameters are never rejected.** When tag data is unavailable the tag family is
  silently ignored, and a tag key that matches nothing is an empty result. That is the
  accepted decision in [ADR-0227](https://github.com/pgarciaq/ros-ocp-backend/blob/main/docs/adr/0227-ros-tags-enabled-master-gate-silently-disables-tag-filters.md),
  which lists "400 on tag params when disabled" as the rejected alternative.

Authorization precedes the key check: a caller without access to the surface gets `403`
before any parameter is examined, so the accepted set is never disclosed to a caller who
could not use the route.

## Authentication

All endpoints require the `x-rh-identity` header. On-prem deployments may adopt **mTLS**
for service accounts in a future release; query syntax will not change.

See also: [OpenAPI specification](../openapi.md), [operations API reference](../plugin-reference/query-parameters.md).
