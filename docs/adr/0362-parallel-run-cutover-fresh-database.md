# ADR-0362: parallel-run cutover to the native engine with a fresh database

## Status

Accepted

## Phase

Kruize decommission ([#65](https://github.com/pgarciaq/ros-ocp-backend/issues/65)); runbook [#1255](https://github.com/pgarciaq/ros-ocp-backend/issues/1255)

## Context

Two-repo model (owner ruling, 2026-12-31): `RedHatInsights/ros-ocp-backend`
stays the legacy Kruize-based line and owns any deployment still on the
poller; `project-koku/ros-ocp-backend` is the new native-engine line. The
native engine requires Prometheus metrics Kruize never collected, so the new
line cannot inherit a Kruize-era database: recommendations regenerate from
scratch on a fresh DB. The decommission target of Q3 2026 was missed; this
is the late cutover design.

The initial serving set at flip is **container, namespace, and GPU
(MIG + time-slicing)**. Their windows — 1/7/15-day terms, 3/7/14-day GPU
confidence tiers, 7-day GPU node freshness — make fifteen days of digests
the data floor. Business-hours recommendations use the same CSV and term
windows (schedule-weighted), so they add no extra days.

Two cutover shapes were evaluated:

- **Takedown + replay** — stop the service for hours-to-days and regenerate
  all recommendations from stored raw metrics. Costs a customer-visible
  outage plus a backfill pipeline that exists nowhere today.
- **Parallel-run** — deploy the new backend to SaaS in digest-only mode
  before flip while the legacy service keeps serving; flip the gateway when
  the data gate passes.

## Decision

Parallel-run.

1. The new backend consumes the same upload topic under its own Kafka
   consumer group (no operator change) and digests silently while legacy
   serves. The processor computes recommendations inline on each upload, so
   nothing needs "regenerating" — by flip day each regularly-uploading
   cluster's last upload already carries full-window recommendations.
2. **The flip gate is coverage, not a calendar:** every active cluster holds
   ≥15 contiguous clean digest days (upload gaps within tolerance). In
   practice ~day 17–18 after digest start. The final 48h runs a coverage
   compare against legacy per org/cluster — the same discipline the legacy
   poller-cutover runbook prescribed, applied where it is cheap.
3. Cutover is a **gateway flip (minutes)**. No takedown; no replay; no data
   migration.
4. **Phased plugin enablement:** container, namespace, GPU at flip. Each
   later phase's earliest date = digest start + the feature's minimum data
   age:

| Feature | Window (defaults) | Earliest enable |
|---|---|---|
| Container / namespace terms | 1 / 7 / 15 days | flip |
| GPU confidence tiers | 3 / 7 / 14 days | flip |
| GPU node freshness | 7 days | flip |
| Business hours | same CSV + term windows | flip |
| Snapshot orphan age | 7 days | flip-eligible |
| Idle detection | `ROS_IDLE_MIN_OBSERVATION_DAYS` = 14 | flip-eligible |
| Node trend / PVC trend | 3 / 2 days | flip-eligible |
| Snapshot never-restored | 30 days | ~day 30 |
| Snapshot stale | 90 days | ~day 90 |
| OOM timeline full lookback | `ROS_MAX_LOOKBACK_DAYS` = 90 | ~day 90 |
| vm / hcp / slo / quota / cluster-quota | verify per phase | per phase |

   Features whose windows exceed the accumulated data are **suppressed
   until their window fills** (a data-age gate): on a fresh DB a snapshot
   whose last restore predates digest start looks never-restored, and
   firing that finding for 30 days would be systematically wrong.

5. The soak window doubles as staging: IQE and smoke lanes run against the
   digest-only backend at zero customer risk.

## Consequences

- No outage; no backfill pipeline to build or time-box.
- Recommendation **content shifts at flip** (native ≠ Kruize; the legacy
  line's comparison CLI, ADR-0140, pre-documents representative deltas for
  the customer comms note).
- Per-cluster availability at flip follows upload cadence; stragglers lag
  by their cadence.
- The fresh DB is an operating rule of the new line: deployments never
  point this backend at a Kruize-era database. The stored-blob fallback
  legs of the ADR-0337 bridge remain in the code until #604 — they are
  unreachable under this rule, not removed by it.
- Supersedes the "Q3 2027, SaaS-gated decommission" premise of ADR-0337's
  context **for this repo line**; the ADR-0337 bridge itself remains active
  until consumers migrate (#611) and #604 removes it.
- Cutover-day ownership: to be named (#1255).
