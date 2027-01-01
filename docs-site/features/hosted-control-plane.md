# Hosted Control Plane Recommendations

> **Last verified:** 2026-12-20

!!! success "Status: Shipped"
    Per-hosted-cluster rightsizing for OpenShift HyperShift control planes:
    association, dedicated list/filter/group-by surface, grouped savings,
    UI tab, correlator advisories, and correlator policy settings. Proven live
    on lab SNO + HCP clusters. Remaining fleet work (RH-operated bridge,
    cost distribution, dedicated masters) stays on the
    [planned page](../planned-features/hosted-control-plane-fleet-optimization.md#shipped-vs-remaining).

!!! info "Quick Facts"
    **API:** `GET /api/cost-management/v1/recommendations/openshift/hcp` (list),
    `GET .../hcp/{recommendation-id}` (detail)  
    **Fleet-capacity advisory (implemented; pending integration release):** `GET .../hcp/fleet-capacity` (latest per cluster), `GET .../hcp/fleet-capacity/history?filter[cluster_uuid]=…` (per-cluster trend). "Pending integration release" = the KMO CSV emission rides the rosocp fork branch (lab-proven); an upstream KMO release has not cut it yet. Offline consumers do not wait: `robne recommend --plugins hcp` ([#700](https://github.com/pgarciaq/ros-ocp-backend/issues/700)) reads the same CSV from a payload, and nise can generate it for testing ([#702](https://github.com/pgarciaq/ros-ocp-backend/issues/702))
    **Configurable:** Yes (correlator policy via `/settings/hcp-correlation`)  
    **Engines:** cost, performance (both returned on every response)

## Overview

On HyperShift, each hosted cluster's control plane (etcd, kube-apiserver,
konnectivity, …) runs as ordinary pods in a namespace on the *management*
cluster — but `koku-metrics-operator` bills that usage to the management
cluster, hiding which hosted cluster each control-plane watt belongs to.
HCP recommendations attribute control-plane container rightsizing to the
hosted cluster it serves, so platform teams can answer "what does *this*
hosted cluster's control plane cost me" without touching etcd sizing blind.

Out of scope by design: hosted-cluster *sizing* (node counts), hosted
application workloads (those live on the [Container](container-recommendations.md)
tab under their own namespaces), and cost redistribution across hosted
clusters (postponed; association is not an allocation key).

## How it works

```mermaid
flowchart TD
    Op[Operator topology reader] --> Snap[manifest_hcp_snapshots]
    Snap --> Assoc[Post-write association marking]
    Assoc --> Rows[recommendation_sets.hosted_cluster_id]
    Rows --> API[Dedicated /hcp surface]
    API --> UI[Hosted control plane UI tab]
    SLO[SLO rollup store] --> Corr[Hourly correlator]
    Corr --> Adv[Correlation advisories]
```

1. **Emission** — The operator's topology reader emits namespace→hosted-cluster
   snapshot observations (`manifest_hcp_snapshots`, report-scoped, fail-closed).
   Unknown hosted IDs fail closed with an info log; incomplete windows are omitted.
2. **Association** — A post-write pass stamps `hosted_cluster_id` on rows whose
   namespace is HCP-evidenced (snapshot union clusters-row list), and clears it
   when evidence lapses. Mixed-evidence namespaces stay unassociated rather
   than misattributed.
3. **History** — `recommendation_history` carries the frozen per-row
   association (`''` sentinel = null), so past advice keeps the cluster it was
   computed for.
4. **Serving** — The dedicated surface lists HCP-namespaced container rows:
   associated rows carry the frozen ID, unassociated-but-evidenced rows show
   `incomplete: true`, app-namespace rows never appear (and 404 on detail).
5. **Correlator (advisory-only)** — An hourly job evaluates hosted API pain
   against management-plane stress and writes sweep-expiring advisories; it
   never modifies existing recommendations.

## List, filter, group-by

| Capability | Shape |
|------------|-------|
| `filter[hosted_cluster_id]` | Narrows to one hosted cluster; unknown IDs return 200 with an empty list |
| `filter[scope]=management` | Selects the **management-overhead** scope instead: rows on `cluster_topology = 'management'` clusters whose namespace is not a hosted control plane (absent from `hcp_namespaces`; NULL reads as empty). Keyword-selectable — no other value is accepted (unknown values → 400). Without the param the served shape is unchanged |
| `group_by[hosted_cluster_id]` | One row per hosted cluster: container count plus summed `estimated_savings` (`MoneyAmount` in display currency, `meta.currency` names it) |
| `group_by[namespace]` | One row per namespace under the active scope: container count plus summed `estimated_savings`; combined with `filter[scope]=management` this serves the overhead sub-tab |
| Grouped CSV | `group_by[hosted_cluster_id]` or `group_by[namespace]` with `format=csv` exports one row per group (`hosted_cluster_id` or `namespace`, `count`, `estimated_savings_value`, `estimated_savings_units`) instead of the grouped JSON body |
| Term/engine projection | Rows carry all six variants; projection is display-side (same as the classic container list) |
| Detail | `GET .../hcp/{id}` — same shape as container detail (native engine JSON: `include=explanation` opt-in, `filter[term]`/`filter[engine]` honored, plots percentile bands); rows the native engine has not written fall back to the synth shape; off-scope IDs 404 under the active scope (a management row 404s without the param and vice versa). Top-level `hosted_cluster_id`, `incomplete` and `management` carry the HCP facts where in scope |

## UI tabs

The **Hosted control plane** optimizations page carries two sub-tabs; the
split between them is the scope selector:

- **Hosted clusters** (default — no scope param): control-plane container rows
  of the hosted clusters. Associated rows carry the hosted cluster they
  serve; an `Incomplete` state marks unassociated-but-evidenced rows (never
  rendered as healthy attribution). Hosted-application workloads never appear
  here — they live on the [Container](container-recommendations.md) tab under
  their own namespaces. Term/engine projection, hosted-cluster filter, and
  group-by with drill-down; detail pages inherit list projection.
- **Management overhead** — the same list with
  `filter[scope]=management&group_by[namespace]`: the management cluster's
  own collected overhead (multicluster-engine, hive, the operator itself)
  aggregated per namespace. The Hosted clusters sub-tab never carries the
  scope selector.

Which management-cluster namespaces make it that far is an explicit
opt-in policy: the `cost_management_optimizations` label must exist on the
namespace object of each management cluster (documentation of a list is not
opt-in; the operator has no default include list — see
[ADR-0342](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0342-label-wins-over-namespace-exclusion.md)). The operational
include list and the deliberate exclusions are in the
[data-collection policy](../configuration.md#management-overhead-namespace-label-list-management-clusters).

## Fleet-capacity advisory (W4; implemented, pending integration release)

How many more hosted control planes could the management cluster's eligible
worker set host? Two endpoints answer with the native published-sizing model
(`native_model_version`), with MCE capacity gauges as an optional,
separately-labeled reference:

- **`GET /recommendations/openshift/hcp/fleet-capacity`** — the latest
  snapshot **per authorized management cluster** (the card-list discovery
  surface). The cluster filter narrows the set with the same three modes as
  every other cluster surface: a UUID binds one cluster, an alias returns the
  union of every match, `filter[exact:cluster]` binds the whole alias and
  `exclude[cluster]` subtracts.
- **`GET .../fleet-capacity/history?filter[cluster_uuid]=…`** — the
  newest-first per-cluster trend. Naming one cluster is required and the value
  must resolve to **exactly one** readable cluster (an ambiguous alias is a
  `400` with the match count), with `limit`/`offset` pagination.

Each row carries five scenarios (`request`, `low_qps`, `average_qps`,
`medium_qps`, `high_qps`) with limiting-resource attribution and serve-time
headroom — **null** when occupancy, worker placement, or average QPS is
unknown, and **withheld** when node pressure is affirmed (an over-committed
cluster must not advertise an exact `+N`). An empty `limiting_resource`
means the scenario has no estimate; absent MCE gauges are null, never zero.
Explicit warnings: `stale` (age over 2× the row's own max cadence),
`below_version_floor` (known OCP under 4.17 — data still served),
`pressured`, `pressure_unknown`, `mce_may_be_stale`, and
`shared_infrastructure` (compact topology: control-plane nodes double as
workers, so estimates may overstate dedicated capacity). Unauthorized or
unknown clusters are non-disclosing (200 with empty data). Design record:
[ADR-0334](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0334-fleet-admission-headroom-w4.md)
(amended); status and roadmap on the
[planned-features page](../planned-features/hosted-control-plane-fleet-optimization.md).

## HCP advisories (W2/W3/W5/W8; first served surface)

The correlator's advisories are served by
**`GET /recommendations/openshift/hcp/advisories`** — every verdict in one
org-scoped list, with typed per-verdict `details` plus the raw correlator
`evidence` (key:value signals). One advisory exists per hosted cluster per
window, so when two rules could claim the same window the outcome is a fixed
precedence, never a race between rules:

| Rank | Verdict | Key grain | Windows per cluster per day |
|---|---|---|---|
| 3 (highest) | `review_unused_hosted_cluster` | one per UTC day | 1 |
| 2 | `schedule_nonprod_sleep` | one per UTC day | 1 |
| 1 | `do_not_add_workers_first` | one per UTC hour | 24 |

The order follows how many chances a verdict gets to be seen. A day-keyed
verdict holds a single window: if another rule displaces it, that cluster
shows no sleep or zombie advisory until tomorrow. An hour-keyed headroom
verdict holds 24 windows, each re-served on a shifted hour — losing one of
them costs a single hourly instance that the next run replaces. So the
hour-keyed verdict yields, and between the two day-keyed rules the more
specific finding (`review_unused_hosted_cluster` — idle all day — which
implies sleep's predicate) keeps the window. `tune_noisy_webhook` is outside
the order: it is management-cluster-scoped (`hosted_cluster_id` is null) and
holds a key no per-cluster rule can touch.

A displaced write is not a firing: it increments
`rosocp_hcp_advisory_verdict_collisions_total{kept,dropped}` and its own log
line, and the displaced verdict is not counted on the advisories counter.
A stored verdict the running binary does not recognise is never displaced —
it is left to expire rather than clobbered, so a rollback cannot overwrite a
newer deployment's output. This ordering was implemented in #1170 after a
demonstrated case (**#1084** was the first): `window_h = 24 × sleep_window_days`
is a legal tuning, and for runs just after 00:00 UTC it made headroom's
hourly window and sleep's daily window share one key; headroom wrote first,
sleep's write was dropped, and since headroom's expiry outlived the day the
sleep verdict was dropped again the next day. The
`z_idle_cpu_floor_mc <= sleep_bh_activity_floor_mc` cross-validation remains —
it keeps a day from matching both the zombie and sleep predicates, which is a
data-quality rule — but the serving outcome no longer depends on it or on a
`ROS_HCP_*` override order.

| Verdict | Meaning |
|---|---|
| `do_not_add_workers_first` | Headroom (W2): hosted API latency and control-plane saturation say add workers before workloads. Details: `hosted_api_p99_seconds`, `hosted_api_threshold_seconds`, `control_plane_capacity_ratio`. |
| `tune_noisy_webhook` | API-tax (W5): a webhook storms the shared API plane. Management-cluster-scoped — `hosted_cluster_id` is null on these rows. Details: `webhook`, `webhook_p99_seconds`, `webhook_p99_threshold_seconds`, `webhook_rejected_rate`. |
| `review_unused_hosted_cluster` | Zombie (W3): the hosted cluster looks unused while its control plane keeps costing. Details: `peak_user_cpu_mc`, `idle_floor_cpu_mc`, `control_plane_cpu_request_mc`, `api_max_daily_requests` (omitted when unknown). |
| `schedule_nonprod_sleep` | Non-prod sleep candidate (W8) — the section below. |

The zombie verdict's evidence is reproducible by construction (#1069). The
corroborating `api_max_daily_requests` comes from **one** collector source,
named in the raw evidence as `api_source:<name>` — kubernetes first, then
metrics-server, then the lexicographically first other non-empty source,
with legacy rows that carry no source last. Sources compile unrelated
histogram bucket schemas with unrelated counter bases, so summing across
them would report a number no collector measured. The idle leg is also
bounded to the current HostedCluster incarnation: a cluster recreated under
the same `spec.clusterID` (new HostedCluster UID) starts with no idle
history — its predecessor's digests are not evidence about it — and fresh
snapshots proving two incarnations at once stay silent rather than guess.

The field vocabulary evolves additively only — fields may appear, never
rename or disappear. Design record:
[ADR-0349](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0349-hcp-advisories-serving-api-contract.md);
API reference: the served `openapi.json`.

## Non-prod sleep advisory (W8; implemented, pending lab verification)

Could this hosted cluster's workers sleep outside business hours? The
advisory fires when **both** gates pass — a declaration and a usage
signature — and recommends the validated two-step sleep (scale the
NodePool to zero plus pause, with a finite drain timeout; see the
provider's runbook). It never acts: ROS recommends, the administrator
decides.

- **Declaration.** The HostedCluster carries the label
  `insights.cost-management/hc-tier=non-prod`:
  `oc label hostedcluster <name> -n <namespace> insights.cost-management/hc-tier=non-prod`.
  The label joins the established ROS label family
  (`insights.cost-management/optimizations` on namespaces) and is carried
  by the metrics operator's topology report. Label changes and label
  removal take effect on the next collection cycle (the latest
  observation wins).
- **Signature.** User workloads are active during the org's business
  hours and idle outside them (the dual business-hours/all-hours
  digests). A day counts only when both digest streams exist — partial
  coverage reads unknown, never zero-activity. A day requires
  business-hours evidence exactly when it carries business hours under
  the schedule — classified in the schedule's own timezone, including
  the post-midnight portion of overnight windows, so a timezone-shifted
  weekly schedule (e.g. `Pacific/Kiritimati`) demands and exempts the
  right UTC days, not the ones its local weekday list names on a UTC
  calendar.

**Why the declaration is required (and what the signature does *not*
mean):** a production cluster that happens to be quiet at night produces
usage data *identical* to a development cluster — the digests cannot
tell them apart. Only an administrator's declaration can. That is why v1
advises only labeled clusters, worded definitively, and why
inference-based discovery for unlabeled clusters ("this one *looks*
non-prod") is a planned follow-up rather than shipped behavior.
Conversely, the declaration does not override the data: a labeled
cluster running overnight workloads gets **no** advisory — sleeping it
would break those workloads. The declaration classifies; the usage data
proves sleeping is safe.

**Schedule constraint:** the signature resolves against the org-wide or
cluster-level business-hours schedule only. Namespace-scoped schedules
never define a hosted cluster's hours (with per-namespace windows, "the
cluster's business hours" is ill-defined); an org with no org/cluster
schedule gets no sleep advisories.

**What the advisory says (and does not):** the reclaim is **worker
capacity only — the control plane keeps running**; the pause mechanism
is never framed as the saving (it pauses reconciliation, not the control
plane); waking takes ~20 minutes of full reprovision, not a quick
rejoin; the estimate is node-hours per week (worker nodes × non-business
hours of the week — including non-scheduled days, which are part of the
sleep window), never dollars. Design record:
[ADR-0348](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/adr/0348-w8-nonprod-sleep-advisory.md);
status and the orchestration roadmap on the
[planned-features page](../planned-features/hosted-control-plane-fleet-optimization.md).

## Correlator policy settings

Thin cross-plane policy via **`GET/PUT/DELETE /settings/hcp-correlation`**.
PUT replaces the whole domain (all fields required); values take effect on
the next hourly run (at most one cycle of delay, no recalculation):

| Setting | Default | Env var (locks value) |
|---------|---------|----------------------|
| `h_p99_threshold_s` | 0.30 | `ROS_HCP_H_P99_THRESHOLD_S` |
| `h_baseline_multiple` | 3 | `ROS_HCP_H_BASELINE_MULTIPLE` |
| `c_cpu_pct` | 80 | `ROS_HCP_C_CPU_PCT` |
| `c_etcd_p99_s` | 0.01 | `ROS_HCP_C_ETCD_P99_S` |
| `window_h` | 1 | `ROS_HCP_WINDOW_HOURS` |
| `skew_m` | 5 | `ROS_HCP_SKEW_MINUTES` |
| `freshness_h` | 2 (must cover `window_h`) | `ROS_HCP_FRESHNESS_HOURS` |
| `expiry_h` | 24 | `ROS_HCP_EXPIRY_HOURS` |
| `z_idle_req_per_day` | 100 (DEPRECATED — accepted, no longer read; do not tune) | `ROS_HCP_ZOMBIE_IDLE_REQ_PER_DAY` |
| `z_idle_cpu_floor_mc` | 10 (discouraged to tune — see guide; must not exceed `sleep_bh_activity_floor_mc`) | `ROS_HCP_ZOMBIE_IDLE_CPU_FLOOR_MC` |
| `z_short_window_days` | 3 (pool-zero fast lane; validated ≤ idle window) | `ROS_HCP_ZOMBIE_SHORT_WINDOW_DAYS` |
| `z_short_required_days` | 3 (covered pool-evidence days; validated ≤ short window) | `ROS_HCP_ZOMBIE_SHORT_REQUIRED_DAYS` |
| `z_idle_window_days` | 14 (standard lane; Christmas-docs in guide — shorten with care) | `ROS_HCP_ZOMBIE_IDLE_WINDOW_DAYS` |
| `sleep_window_days` | 14 (W8 sleep-candidate signature window) | `ROS_HCP_SLEEP_WINDOW_DAYS` |
| `sleep_bh_activity_floor_mc` | 10 (daily per-workload BH CPU counting as active in hours; must be at least `z_idle_cpu_floor_mc`) | `ROS_HCP_SLEEP_BH_ACTIVITY_FLOOR_MC` |
| `sleep_outside_bh_idle_floor_mc` | 10 (daily per-workload CPU outside BH that breaks the signature) | `ROS_HCP_SLEEP_OUTSIDE_BH_IDLE_FLOOR_MC` |

Fixed methodological floors (not tunable): 30-minute minimum data per window,
36-hour node-recency calibration. `ROS_SETTINGS_LOCKED_HCP` freezes tenant
overrides under global lock. Full reference:
[configurability](../architecture/configurability.md#hcp-correlation).

## Guardrails

- HCP namespaces keep a control-plane floor profile; no replica
  recommendations for control-plane components.
- The plugin honors `ROS_DISABLED_PLUGINS=hcp`; its routes register only when it is enabled.
- SLO ingest never permanently fails (skip-with-counters, always `Done`) so a
  poisoned rollup file cannot gate container recommendations.

## Key metrics

| Field | Meaning |
|-------|---------|
| `hosted_cluster_id` | Associated hosted cluster (omitted when empty — never guessed) |
| `management` | `true` when the row's cluster is a management cluster (`clusters.cluster_topology = 'management'`) — a topology fact |
| `incomplete` | `true` when the row's namespace is HCP-evidenced (`hcp_namespaces` member or a complete fresh snapshot) yet its association is missing (empty `hosted_cluster_id`) — a data-quality fact; never fired under `filter[scope]=management` |
| `estimated_savings` (grouped) | Per-HC summed cents rendered as `MoneyAmount` |

### `management` vs `incomplete`

The two flags are independent facts about different things and must never be
read as one state:

| Flag | Question it answers | True when |
|------|--------------------|-----------|
| `management` | *Which kind of cluster does this row run on?* (topology fact) | row's cluster topology is `management` |
| `incomplete` | *Is a hosted association expected but missing?* (data-quality fact) | namespace is HCP-evidenced yet `hosted_cluster_id` is empty |

Documented state space:

- **`management: true`, no `incomplete`** — management-platform namespace
  (multicluster-engine, hive, …): hosted attribution simply does not apply.
  The UI shows the management cluster name (`cluster_alias`), never "—".
- **`management: true` and `incomplete: true` — possible and correct.** HCP
  API pods run as ordinary workloads on the management cluster: such a row
  *runs on a management cluster* (fact 1) *and* its expected hosted
  attribution is missing (fact 2).
- **`management: false`** ⇒ `incomplete` is never set with it today:
  attribution on hosted-topology rows is stamped or the row fails closed
  upstream, so "unassociated" only ever arises on management-topology
  (evidence-carrier) rows.

Design rationale: [HCP per-hosted-cluster design](https://github.com/pgarciaq/ros-ocp-backend/blob/{{ git_branch }}/docs/design/hcp-per-hostedcluster-recommendations.md).
Product decisions: ADRs 0328–0332.
