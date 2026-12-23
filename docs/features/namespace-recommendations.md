# Namespace Recommendations (internal reference)

The **namespace** plugin aggregates container usage digests per namespace and
produces CPU/memory request and limit targets (cost and performance engines,
short/medium/long terms). It complements the **quota** plugin, which right-sizes
existing ResourceQuota hard limits.

## API

- **List:** `GET /api/cost-management/v1/recommendations/openshift/namespaces`
- **Detail:** `GET .../namespaces/{recommendation-id}`
- **History:** `GET .../namespaces/{recommendation-id}/history`

Public feature page: [docs-site/features/namespace-recommendations.md](../../docs-site/features/namespace-recommendations.md).

## Filters

List supports `filter[cluster]`, `filter[project]` (namespace), tag filters,
pagination, sorting, **`filter[term]`** (`short`/`medium`/`long` or
`short_term`/`medium_term`/`long_term`; legacy flat `?term=` also accepted),
**`filter[engine]`** (`cost` or `performance`; legacy flat `?engine=` also
accepted), and **`filter[stale]`**:

| Term/engine filter | Behavior |
|--------------------|----------|
| omitted | List items include `short_term` cost only (slim default) |
| `filter[term]=medium_term` | Only the medium-term block under `recommendation_terms` |
| `filter[engine]=performance` | Only the performance engine under each included term |

| Engine filter | Behavior |
|---------------|----------|
| omitted | Both `cost` and `performance` under each `recommendation_terms.<term>.recommendation_engines` |
| `filter[engine]=cost` | Only the cost engine block is returned |
| `filter[engine]=performance` | Only the performance engine block is returned |

List items use a slim list DTO
([`BuildNamespaceListResponse`](../../internal/model/list_response.go)) that
preserves table columns (`current`, selected term cost `variation`,
`notification_codes`, `monitoring_end_time`) while omitting plots and duplicate
notification nesting. Unfiltered list still returns `NamespaceDetailResponse`
rows (ADR-0294 fat default) but **omits** nested `business_hours` ([#497](https://github.com/pgarciaq/ros-ocp-backend/issues/497)).
Detail still uses
[`BuildNamespaceDetailResponse`](../../internal/model/detail_response.go)
and keeps the nest. Rec persist is all-hours only
([#516](https://github.com/pgarciaq/ros-ocp-backend/issues/516)); BH nest is GET-time
from `daily_namespace_digests`.

Cost uses lower usage percentiles for rightsizing; performance uses higher
percentiles for headroom (same model as container recommendations).

Utilization charts share the container Peak hours second-chart pattern
([#496](https://github.com/pgarciaq/ros-ocp-backend/issues/496)): all-hours
stay 24×7 `plots` + 24×7 rec; Peak hours uses `business_hours_plots` + BH
request/limit. Hide Peak hours when the nest is reason-only or BH plots are
empty.

| Value | Behavior |
|-------|----------|
| `false` | Default — exclude stale rows |
| `true` | Include stale and non-stale |
| `only` | Only stale rows |

Legacy alias: `?stale=` (same values).

## OOM evidence and feedback

On the server and CLI PostgreSQL input paths, namespace memory sizing reads OOM
evidence from `daily_container_digests.oom_count_sum`, not from a
namespace-CSV counter. The PostgreSQL aggregate is `SUM(oom_count_sum)` filtered
by `org_id`, `cluster_uuid`, UTC `bucket_date`, and `schedule_type`, grouped by
namespace and UTC day
([`ReadNamespaceOOMCountsBySchedule`](../../librobne/pgdigest/read_namespace.go)).
CLI CSV input does not query that table: it aggregates raw container CSV
`OOMCount` values with equivalent namespace/UTC-day and schedule-retention
semantics. `all_hours` includes every sample. Weighted/BH aggregation retains a
container/day when any sample has positive schedule weight, but only
positive-weight samples contribute OOM; zero-weight off-hours samples contribute
none, while positive `off_hours_weight` samples still contribute. This matches
server BH ingestion, which drops weight-`<= 0` rows before digest construction;
CLI-persisted BH container digests follow the same rule.
[`MergeOOMCounts`](../../librobne/namespace/oom.go) overlays the resulting
counts only onto matching existing namespace digest rows; it never creates
namespace rows or days.

For each namespace and term, [`RecommendNamespaces`](../../librobne/namespace/recommend.go)
sums the merged daily counts once and passes that same total to the existing
container memory finalizer for each of the cost and performance profiles. The
result is `min(ROS_OOM_MAX_BUMP, 1 + ROS_OOM_BASE_BUMP × log₂(1 + oom_count))`
applied to the adaptive-margin request. It is not a sum of per-container bumps:
the namespace total is aggregated before the single logarithm. CPU sizing is
unchanged.

`all_hours` reads only all-hours container evidence and `business_hours` reads
only the BH container stream; there is no cross-stream fallback. BH counts
describe the digest stream, not proof that an OOM kill occurred during
wall-clock business hours. Product namespace recommendation persistence stays
all-hours only; the BH nest remains a GET-time detail projection
([#516](https://github.com/pgarciaq/ros-ocp-backend/issues/516)).

No matching container rows is valid zero evidence and namespace computation
succeeds. Query, scan, and iteration errors propagate instead of becoming a
silent zero. Late container-only OOM arrivals do not rewrite stored namespace
digests; the next namespace recommendation run or threshold recalculation reads
and merges them, with no new trigger. A late count can affect an existing
namespace/day only — it cannot create a missing one.

Existing `expl_oom_count_sum` / `expl_oom_bump_applied` persistence may now be
populated for namespace recommendations, and the existing detail explanation
fields `oom_count_sum` / `oom_bump_applied` can report them when requested. No
response shape or namespace persistence schema changes.

## Staleness

When a cluster has not reported within **`ROS_STALENESS_THRESHOLD_HOURS`** (default **48**),
namespace rows are marked `stale = true` and notification code **2** (`STALE_DATA`) is
attached. Fresh ingestion clears staleness on the next recommendation run.

Full behavior, API semantics, and lifecycle: [docs/operations/stale-detection.md](../operations/stale-detection.md).
