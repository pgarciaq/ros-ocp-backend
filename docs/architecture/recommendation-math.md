# Recommendation Math

This document describes the mathematical algorithms used in the ROS-OCP-Backend native recommendation engine.

> **Complete parameter reference:** For all default thresholds, percentiles, term windows,
> and environment variables across every plugin, see
> [Recommendation Engine Reference](recommendation-engines.md).

## Implementation note: one implementation of this math

The post-percentile stages above (adaptive margin → OOM bump → floor → limit) are
implemented **once** in [`finalizeCPU` and `finalizeMem`](../../librobne/container/finalize.go),
shared by the three container entry points:

- `RecommendCPUAndMemory` — the fused walk production uses (one pass over the
  digest window for both resources, plus the `expl_*` explanation factors)
- `RecommendCPU` / `RecommendMemory` — single-resource walks

Do not add a second copy of the margin/OOM/floor/limit sequence for a new entry
point; call the shared helper. The two solo paths previously duplicated this
sequence, which is what [#602](https://github.com/pgarciaq/ros-ocp-backend/issues/602)
existed to remove — the fused path and the tested paths had drifted apart silently
because only one of them shipped. The container hot path selects columns with
`types.Column` descriptors rather than closures; see
[ADR-0338](../adr/0338-column-descriptors-over-extractor-closures.md) and
[Decay Weights](decay-weights.md).

## CPU Recommendation

### Algorithm

1. **Weighted Percentile**: Compute decay-weighted average of daily CPU usage at the target percentile
2. **Adaptive Margin**: Apply a dynamic safety margin based on workload variability
3. **Floor**: Enforce minimum resource allocation
4. **Limit**: Set limit as a multiplier of request

```
cost_request = max(floor, round(WeightedPercentile(usage, cost_pctile) × adaptive_margin))
perf_request = max(floor, round(WeightedPercentile(usage, perf_pctile) × adaptive_margin))
cost_limit = round(cost_request × limit_multiplier)
perf_limit = round(perf_request × limit_multiplier)
```

### Default Parameters

| Parameter | Cost Profile | Performance Profile | Env override |
|-----------|-------------|---------------------|--------------|
| Percentile | P60 | P98 | `ROS_CONTAINER_CPU_COST_PERCENTILE` / `ROS_CONTAINER_CPU_PERF_PERCENTILE` (see [Configurability](../../docs-site/architecture/configurability.md#container)) |
| Min margin | 1.15 (15%) | 1.15 (15%) | `ROS_CONTAINER_MIN_MARGIN` |
| Max margin | 1.50 (50%) | 1.50 (50%) | `ROS_CONTAINER_MAX_MARGIN` |
| Limit multiplier | 1.05 | 1.05 | `ROS_CONTAINER_LIMIT_MULTIPLIER` |
| Floor | 25 mc (millicores) | 25 mc | `ROS_CONTAINER_CPU_FLOOR_MC` |

## Memory Recommendation

Same structure as CPU with memory-specific percentiles and OOM feedback:

1. Compute decay-weighted average at the profile percentile (cost: P95, performance: max/P100)
2. Apply the same adaptive margin as CPU
3. If OOM events detected: multiply request by `min(ROS_OOM_MAX_BUMP, 1.0 + ROS_OOM_BASE_BUMP × log₂(1 + OOMCount))`
   - Defaults: `ROS_OOM_BASE_BUMP` = **0.15**, `ROS_OOM_MAX_BUMP` = **1.60** (cap at 60% bump)
4. Set limit = `round(request × 1.05)` (same limit multiplier as CPU)
5. Memory uses MiB (mebibytes) as the unit; there is no memory floor constant

| Parameter | Cost Profile | Performance Profile | Env override |
|-----------|-------------|---------------------|--------------|
| Percentile | P95 | Max (P100) | `ROS_CONTAINER_MEM_COST_PERCENTILE` / `ROS_CONTAINER_MEM_PERF_PERCENTILE` |
| Min / max margin | 1.15 / 1.50 | 1.15 / 1.50 | `ROS_CONTAINER_MIN_MARGIN` / `ROS_CONTAINER_MAX_MARGIN` |
| Limit multiplier | 1.05 | 1.05 | `ROS_CONTAINER_LIMIT_MULTIPLIER` |
| OOM bump | `min(1.60, 1.0 + 0.15 × log₂(1 + OOMCount))` | same | `ROS_OOM_BASE_BUMP`, `ROS_OOM_MAX_BUMP` |

## Decay Weighting

For visual charts, edge-weight tables, configuration examples, and performance
notes on lookup tables, see [Decay Weights](decay-weights.md).

Decay weighting gives more importance to recent data:

```
weight(row) = exp(-ln(2) × age_hours / half_life_hours)
```

Where `age_hours = (now - row.interval_start).Hours()`

| Term | Window | Half-Life | Effect |
|------|--------|-----------|--------|
| Short | 1 day | 0 (no decay) | Equal weight to all data in window |
| Medium | 7 days | 168h (7 days) | 50% weight at 7 days old |
| Long | 15 days | 360h (15 days) | 50% weight at 15 days old |

When `half_life_hours = 0`, all data points receive equal weight (no decay). This is intentional for the short term where the window is already 1 day.

### Decay Design Notes

- Decay is **hour-based**, not calendar-day-based. This avoids DST complications (all timestamps are UTC).
- The ~1h skew from hour-based vs day-based decay is negligible on 7–15 day windows.
- Upper bound validation: half-life is capped at 8760 hours (1 year) in the API.

## Weighted Percentile

The `WeightedPercentile` function computes a decay-weighted average of values extracted from daily digest rows:

1. Extract the target metric from each digest row via a selector function (pre-computed daily percentile column)
2. Compute decay weight for each row based on age
3. Return the weighted average: `round(Σ(value × weight) / Σ(weight))`

This is NOT an interpolated percentile — it averages pre-computed daily percentile observations with recency weighting.

## Adaptive Margin

The margin adapts to workload variability using decay-weighted averages of daily P95, P50, and mean:

```
variability = (p95 - p50) / mean
margin = clamp(1.0 + variability, min_margin, max_margin)
```

- Stable workloads (low variability): margin approaches `min_margin` (15%)
- Bursty workloads (high variability): margin approaches `max_margin` (50%)
- Zero or negative mean: falls back to `min_margin` (1.15)

## Trend Detection

Linear regression slope on daily digest values across the term window:

```
slope = Σ((x - x̄)(y - ȳ)) / Σ((x - x̄)²)
```

Where x = day index (0-based), y = selected metric. A positive slope indicates growing resource demand.

| Scope | Metric used | Minimum data |
|-------|-------------|--------------|
| Container CPU | P98 (`CPUUsageP98MC`) | ≥ 2 days (otherwise slope = 0) |
| Container memory | P95 (`MemUsageP95KiB`) | ≥ 2 days (otherwise slope = 0) |
| Node CPU utilization | EMA-smoothed daily P50 utilization | ≥ 3 valid days |

## Idle Detection

A container is classified as **idle** when **every** digest row in the term window satisfies:

- `CPUUsageMaxMC` < `DefaultIdleThresholdMC` (**10** millicores) **and**
- `MemUsageMaxKiB` < `DefaultIdleThresholdMemKiB` (**10240** KiB = 10 MiB)

Idle containers receive 100% savings estimation (recommend deallocation).

Constants are defined in [`detect_idle.go`](../../librobne/types/detect_idle.go) (compiled defaults; the newer inline idle/zombie system is tenant-configurable via `/settings/idle-detection` — see [Configurability](../../docs-site/architecture/configurability.md#idle--zombie-detection)).

## Abandoned Detection

A container is **abandoned** when ALL usage metrics are exactly zero across all digests in the window. This is stricter than idle — zero usage means the container exists but does absolutely nothing.

## Namespace Recommendations

Namespace recommendations use namespace-level digest percentiles and aggregate
usage, then run the same shared finalization stages as container sizing:
adaptive margin → OOM feedback → floor → limit multiplier. They are not sums of
per-container recommendations.

On the server and CLI PostgreSQL input paths, OOM evidence is a separate
aggregate over `daily_container_digests`; the PostgreSQL form is:

```text
daily_oom(tenant, cluster, namespace, UTC day, schedule)
  = SUM(daily_container_digests.oom_count_sum)
    scoped to org_id + cluster_uuid + schedule_type
    grouped by namespace, bucket_date (UTC day)

oom_count(namespace, term, schedule)
  = SUM(daily_oom over the namespace digest rows in the term window)
```

CLI CSV input does not query this table: it aggregates raw container CSV
`OOMCount` values with equivalent namespace/UTC-day and schedule-retention
semantics. `all_hours` includes every sample. Weighted/BH aggregation retains a
container/day when any sample has positive schedule weight, but only
positive-weight samples contribute OOM; zero-weight off-hours samples contribute
none, while positive `off_hours_weight` samples still contribute. This matches
server BH ingestion, which drops weight-`<= 0` rows before digest construction;
CLI-persisted BH container digests follow the same rule.

For each term, the same `oom_count` feeds the cost and performance memory
profiles, and each profile applies the existing formula once after aggregation:

```text
bumped_memory_request
  = adaptive_margin_request
    × min(ROS_OOM_MAX_BUMP,
          1.0 + ROS_OOM_BASE_BUMP × log₂(1 + oom_count))
```

With zero OOM evidence there is no bump. This is **not equivalent to summing
per-container bumped memory values**: every container's evidence is included in
the namespace total before the single logarithm for that profile.

The server reads and merges this evidence in
[`recommendNamespaces`](../../internal/engine/recommend_namespace.go), using
[`ReadNamespaceOOMCountsBySchedule`](../../librobne/pgdigest/read_namespace.go)
and [`MergeOOMCounts`](../../librobne/namespace/oom.go). The `all_hours` and
`business_hours` streams are independent: each uses only its own
`schedule_type`, with no BH fallback to all-hours. BH evidence describes the
digest stream, not proof of the OOM kill's wall-clock time. Counts merge only
onto existing namespace digest rows. No container rows means zero evidence with
successful namespace computation; query, scan, or iteration failures propagate.
Late container-only OOM data is picked up by the next namespace recommendation
run or threshold recalculation, without a new trigger.

Public feature semantics and the unchanged explanation/API shape:
[Namespace Recommendations — OOM evidence and feedback](../../docs-site/features/namespace-recommendations.md#oom-evidence-and-feedback).

## Node Recommendations

Node-level recommendations classify nodes by utilization patterns:

| Classification | Condition |
|---------------|-----------|
| Underutilized | Avg CPU P95 **and** avg mem P95 < `ROS_NODE_UNDERUTIL_THRESHOLD` (default **0.30**) |
| Overcommitted | Max CPU requests / allocatable > `ROS_NODE_OVERCOMMIT_THRESHOLD` (default **1.50**) |
| Stranded | EMA-smoothed `\|cpu_p95 - mem_p95\| / max(cpu_p95, mem_p95)` > `ROS_NODE_STRANDED_IMBALANCE_THRESHOLD` (default **0.60**); requires ≥ 2 valid days |
| Healthy | None of the above |

**Supporting parameters:**

| Parameter | Default | Env variable |
|-----------|---------|--------------|
| Allocatable fallback factor | 0.93 | `ROS_NODE_ALLOCATABLE_FACTOR` |
| EMA smoothing alpha | 0.3 | `ROS_NODE_EMA_ALPHA` |
| Cost engine target utilization | 80% | — (compiled in [`recommend_nodes.go`](../../librobne/node/recommend.go)) |
| Performance engine target utilization | 55% | — |

Node EMA smoothing uses `ROS_NODE_EMA_ALPHA` (default 0.3) to filter noise from daily utilization before trend/classification.

**Sizing:** recommended capacity = `max(usage_p95, requests) / target_utilization`.

## Source Files

- CPU: [`internal/engine/recommend_cpu.go`](../../internal/engine/recommend_cpu.go)
- Memory: [`internal/engine/recommend_memory.go`](../../internal/engine/recommend_memory.go)
- Decay/percentile: [`librobne/types/decay.go`](../../librobne/types/decay.go), [`librobne/types/percentile.go`](../../librobne/types/percentile.go) (lookup tables: [`decay_table.go`](../../librobne/types/decay_table.go))
- Margin: [`librobne/types/margin.go`](../../librobne/types/margin.go)
- Trend: [`librobne/types/trend.go`](../../librobne/types/trend.go)
- Idle: [`librobne/types/detect_idle.go`](../../librobne/types/detect_idle.go)
- Term config: [`internal/engine/term_config.go`](../../internal/engine/term_config.go)
- Defaults / OOM config: [`internal/engine/types.go`](../../internal/engine/types.go), [`internal/config/config.go`](../../internal/config/config.go)
- Node: [`librobne/node/recommend.go`](../../librobne/node/recommend.go)
