# #835 Hour-Grain Activity Statistic — Implementation Plan

> **For agentic workers:** superpowers:test-driven-development governs every step.
> Owner approved 2026-11-11 (the issue's close gate): adopt the hour-grain
> activity signal; blip-resistant (a single sample never carries an hour);
> storage shape decided before implementation; regressions for the 16-container
> rotation repro and the single-container one-hour-per-day repro; retain the
> night-burst, alternating-container, quiet and constant controls.

**Goal:** off-window activity concentrated in **one hour per day** — or spread
across a **rotation fleet** whose containers each carry a different hour — must
veto the sleep advisory. The p95 leg (#826) reads both as 0 by construction,
so the advisory fired high-confidence over hours the workload was running.

## Decisions

**D1 — an hour is active when its p75 reaches the floor.** The hour statistic
is `PercentileFromSorted(hour's samples, 0.75)` (nearest-lower-rank, the core
at `librobne/digest/digest.go:62`), compared against the existing
`SleepOutsideBHIdleFloorMC`. At the 15-minute production cadence that is
exactly the recorded "≥2 of 4 samples"; at one sample per hour (the CLI's
hourly CSVs and every in-repo sleep fixture) it degrades to that hour's only
observation instead of reading the series permanently quiet. No new knob
(#628: floors are not tenant knobs).

**D2 — store the statistic, not a count.** `off_hour_p75_max_mc BIGINT` on
`hcp_sleep_evidence`, per container-day, nullable: the **maximum over the
day's off-window hours** of that hour's p75. A *count of active hours* would
bake the per-org floor into the evidence, so a policy change would silently
invalidate rows (the #831 lesson, one level down). The evaluator sums the
column across the workload's container rows and vetoes at the same floor as
the p95 leg:

```
veto  ⇔  SUM(off_cpu_p95_mc) >= floor  OR  SUM(off_hour_p75_max_mc) >= floor
```

Workload-grain SUM per the #826 convention (a conservative upper bound for the
veto direction). NULL = unmeasured: the off leg is measured only when
`COUNT(off_cpu_p95_mc) = COUNT(off_hour_p75_max_mc) = COUNT(*)` — a partially
re-ingested workload cannot mix a re-measured sibling with a legacy one (#826
review F1, one column over).

**No ledger.** The signal cannot be derived from stored digests (they carry no
hour breakdown), but one `BIGINT` per container-day carries everything the
predicate needs; a rotation fleet spreads across *containers*, not tables, and
the existing per-container row is already the right grain.

## Corrections recorded (accepted)

- **C1 — `dayBHActive` is a day-level precondition.** A rotation fleet idle
  during business hours routes to idle-always (the zombie rule) and never
  reaches sleep; the repro needs one BH-active container alongside the
  rotators.
- **C2 — night-only workloads are already silenced by #761** (no BH row →
  unknown). The reachable single-hour shapes are an **off-only day** (a
  Saturday under a Mon–Fri schedule: the BH requirement is vacuous) and an
  always-present container active in BH and busy one off hour. The repro uses
  the weekend shape; a night-only fixture would be green pre-fix for the wrong
  reason.

## Executed boundary (why both legs are needed)

`idx = floor(pct*(n-1))`; 2000m in the active samples:

| samples in the off window | 1h active | 2h active |
|---|---|---|
| 16 (hourly) | p95 = 0 | p95 = 2000 |
| 64 (16h at 15-min) | p95 = 0 | p95 = 2000 |
| 96 (off-only day at 15-min) | p95 = 0 | p95 = 2000 |

The p95 leg stays: the new statistic does **not** subsume it (two isolated
samples in two different hours sit below both gates — the deliberate
single-sample-noise boundary).

## Surface (as implemented)

| Layer | Change |
|---|---|
| `migrations/000227_hcp_sleep_evidence_hour_p75.{up,down}.sql` | `ADD COLUMN off_hour_p75_max_mc BIGINT` |
| `internal/ingestion/sleep_evidence.go` | `maxHourP75MC(offWindow)`, row field, upsert column |
| `internal/engine/correlate/sleep.go` | `SUM`/`COUNT` in the loader, `offMeasured` completeness, the OR veto, evidence string |
| `librobne/types` | `DigestRow.CPUUsageHourP75MaxMC` |
| `librobne/pgdigest` | read: NULL → `offLegacy` (present-but-unmeasured); write: the column |
| `librobne/advisory` | `DaySum.OffHourP75Max`, `SleepSumsAll` sums it, `SleepEvidence.OutsideHourPeakMC`, the OR veto, evidence string |
| `librobne/csv` | `AttachHourP75Max` (CSV-mode derivation) |
| `cmd/robne` | merge onto the off legs after `DailyDigestsWeighted` |
| `vendor/.../librobne` | `go mod vendor` |
| docs | ADR-0348 §5 amendment, `CHANGELOG.md` + regenerated `docs-site/changelog.md`, this plan |

Evidence strings gain `outside_bh_hour_p75_max_mc:N` (raw provenance only — no
`details` key, so the ADR-0349 typed contract and the IQE field table are
untouched).

## Tests (each fails pre-fix for the mechanism)

Writer (`internal/ingestion`):
- `TestSleepEvidence_HourP75_FifteenMinuteCadence` — hour 20 = 2-of-4 active →
  2000; hour 21 = 1-of-4 → not active (any-sample rule caught); hour 22 = one
  5000m spike → not active (max-of-samples caught); the p95 leg reads 0.
- `TestSleepEvidence_HourP75_HourlyCadence` — one sample per hour: the sole
  observation counts, p95 = 0.
- `TestSleepEvidence_HourP75_NullWhenOffLegUnmeasured` — a BH-only container
  carries no off stat.

Server evaluator (`internal/engine/correlate`):
- `TestSleepSignature_HourGrainActivityVetoes` — predicate grain: p95 = 0,
  hour = 2000 → no match; the peak rides the return value; the floor still
  applies to the statistic.
- `TestSleepCandidate_WeekendSingleBusyHourVetoes` — single-container 1h/day
  repro in the C2 weekend shape (fires high-confidence pre-fix).
- `TestSleepCandidate_RotationFleetVetoes` — 16 containers, one distinct busy
  off hour each, plus the BH-active anchor (fires pre-fix).
- `TestSleepCandidate_HourGrainEvidenceVetoes` — end to end through the DB
  loader.
- `TestSleepCandidate_LegacyHourStatisticReadsUnknown` — p95 present, hour
  NULL → unmeasured, never stale quiet (cold start).

Offline:
- `librobne/csv`: `TestAttachHourP75Max_FifteenMinuteCadence`,
  `_HourlyCadence`, `_RespectsWindow`.
- `librobne/advisory`: `TestSleepCandidate_HourGrainOffActivityVetoes`,
  `TestSleepCandidate_RotationFleetVetoes`,
  `TestSleepSumsAll_HourStatSums` (SUM, not MAX, across containers).
- `cmd/robne`: `TestComputeSleepAdvisory_HourGrainOffActivityVetoes` (CSV mode
  parity), `TestSleepEvidenceHourP75_ReadRouting` (legacy routing),
  `TestWriteReadSleepEvidenceHourP75RoundTrip` (DB-mode write parity).

Controls retained and green: quiet firing, night-burst, alternating
containers, constant 300m, weekend 300m proxy shape.

**Mutation checks executed** (each reverted independently; the failure message
names the mechanism):
- `maxHourP75MC`: p75 → max-of-samples ⇒ 5000 instead of 2000 (lone spike).
- `maxHourP75MC`: p75 → p50 ⇒ 0 (2-of-4 hour no longer counts).
- Predicate: drop the hour leg from the OR ⇒ both repros fire again.
- `SleepSumsAll`: SUM → MAX ⇒ 3500 reads as 2000 (rotation fleet sums).
- `offMeasured`: drop `hourN == totalN` ⇒ legacy rows read as quiet 0.
- Writer: drop the hour column ⇒ the read routes measured rows to legacy and
  the advisory goes silent.

## Cold start

Pre-#835 rows carry NULL → the off leg reads unmeasured → the #761 gate makes
the day unknown until re-ingestion. Bounded by the 14-day window and closable
by `reship_ros` (the #826/#827 precedent, stated in the ADR amendment).

## Residual, stated honestly

- Two isolated samples in two different hours still read quiet (the owner's
  blip constraint).
- A lone sample in a gappy hour counts as that hour (the price of
  cadence-agnosticism; the #827 coverage floor still applies to the leg).
- An hour with two samples and one active counts (p75 of two is the lower
  value).
- The firing rate drops for legitimate 1h/day workloads — the intended safety
  trade.

## Non-goals

No new threshold or policy knob; no change to the BH-activity leg (p50 stays);
no change to the p95 leg's role; no ledger table; no `details`/API contract
change.
