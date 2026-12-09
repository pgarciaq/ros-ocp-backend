---
title: Correlate's collision guard is asymmetric — sleep yields to any verdict while headroom overwrites any verdict, so aligned windows silence the sleep rule permanently (P2)
issue: 1170
labels: bug, native-engine, correctness, severity/P2, audit
---

## What happens

Two advisory writers target the same primary key `(org_id, hc_cluster_id, window_start, management_cluster_uuid)` (migration `000218`) with **opposite** collision policies:

- **Sleep** will not replace a different verdict: `ON CONFLICT DO UPDATE … WHERE verdict = EXCLUDED.verdict` (`internal/engine/correlate/sleep.go:458`). If the row already holds another rule's verdict, `RowsAffected()==0` and the write is withheld.
- **Headroom** writes unconditionally (`internal/engine/correlate/job.go`), so it replaces whatever is there.

Both behaviours are defensible alone. Together they make the outcome depend on which rule ran last and which verdict happens to be sitting on the key — and the guard cannot tell "a stricter verdict stands" from "an unrelated verdict got here first".

**The permanent case (`V21-LEG1-S09-01`, P2).** A tenant sets `window_h = 24 × sleep_window_days` — validator-legal pairs 24/1 through 168/7, with no cross-check forbidding them. In `RunCycle`, the headroom pass runs before the sleep cycle. For any run in `[00:00, 01:00)` UTC both truncations yield midnight, so the two rules compute the **byte-identical** `window_start` and target the same row:

- headroom writes `do_not_add_workers_first` first;
- sleep's conditional update fails against it;
- the withholding path increments `HCPAdvisoryVerdictCollisionsTotal{kept=do_not_add_workers_first, dropped=schedule_nonprod_sleep}` and logs the "stricter verdict stands" line — for a verdict that is not stricter, just earlier;
- the headroom row survives `expiry_h` (24h), covering every remaining sleep cycle that day;
- the next midnight realigns both windows on the new key, so the block **repeats indefinitely**.

Before the guard, sleep's unconditional update overwrote the headroom row. This is a regression introduced by the fix.

**The mirror case (`V21-LEG5-ENGINE-05-S09`).** A six-day sleep advisory already exists; headroom fires at 23:00 UTC with a 167-hour lookback; both window starts are midnight six days back, so the unconditional headroom write replaces the sleep advisory **with no collision event for its replacement**. The metric counts the sleep→headroom direction and not the headroom→sleep one.

## Why

The key admits one verdict per `(org, hc, window_start, management cluster)`, which is a reasonable design. The mistake is that the writers were given different, locally-reasonable policies without a shared rule for **who wins**, and the loser is attributed to a collision counter that assumes the survivor is stricter.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S09-01` | P2 | `internal/engine/correlate/sleep.go:453-476` | sleep yields to any prior verdict; aligned windows make the yield permanent |
| `V21-LEG5-ENGINE-05-S09` | P3 | `internal/engine/correlate/job.go:21` | headroom overwrites a daily sleep row with no collision event |
| `V21-LEG1-S09-03` | P3 | `internal/engine/correlate/zombie.go:421` | corroborating API read runs on discard paths and scans the org's rollups per candidate |
| `V21-LEG1-S09-04` | P3 | `internal/engine/correlate/zombie.go:546` | incarnation bound treats first `hc_uid` emission as the cluster's birth |
| `V21-LEG1-S09-05` | P3 | `internal/engine/correlate/zombie.go:157` | per-candidate incarnation subquery re-scans unserved snapshot predicates hourly |
| `V21-LEG5-ENGINE-01-S09` | P3 | `internal/engine/correlate/zombie.go:320` | request evidence mixes same-named sources from different reporting clusters |
| `V21-LEG1-S09-02` | P3 | `internal/engine/correlate/zombie_api_source_1069_test.go:46` | test seeds yesterday's month without ensuring its SLO partition |

## Acceptance cases

- [ ] `V21-LEG1-S09-01` — with `window_h=168` and `sleep_window_days=7`, a `RunCycle` at 00:30 UTC writes `schedule_nonprod_sleep` for that `window_start`. Pre-fix none exists and the collision counter increments hourly.
- [ ] `V21-LEG5-ENGINE-05-S09` — a headroom write that replaces an existing daily sleep verdict records a collision event naming both verdicts.
- [ ] The rule is stated once: which verdict wins when two rules compute the same key, independent of write order. Sleep must yield to **zombie** (the stricter verdict) and not to headroom.
- [ ] `V21-LEG1-S09-03` — `EXPLAIN (ANALYZE)` of `zombieDailyTotals` shows `hc_cluster_id` in an Index Cond, and the discarded-path call is gone.
- [ ] `V21-LEG1-S09-02` — the test passes on the 1st of a month before 18:00 UTC (seed both months' partitions).

## How to prove closure

```bash
go test ./internal/engine/correlate/... -count=1 -run 'Sleep|Advisory|Zombie'
make test-short
```

The window-alignment case is already probe-verified for all seven pairs; the acceptance is an integration test, not the probe. It must fail pre-fix with the collision counter incrementing, and the failure message must name the dropped verdict — a test that merely asserts "some advisory exists" can pass on the headroom row.

## Cost

`Cost: none at runtime` — one guard condition and one collision event. The zombie items are the documented expensive ones: `S09-03` and `S09-05` are index/scan findings, and their fixes **reduce** per-cycle work (org-prefix scan of ~90 retained partitions per candidate per hour). Any index added there is measured before/after with `EXPLAIN (ANALYZE)` on a seeded org, per the project's performance gate.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanisms 2 and 9.
- Records: `docs/audit/v21/findings/leg1/S09.jsonl`, `docs/audit/v21/findings/leg5/engine.jsonl`.
- Predecessor: #1084 (the "stricter verdict stands" guard — correct for zombie, over-broad for headroom). This issue narrows it.
- Related: #1077 (the same unserved-index class, fixed for `hosted_nodepool_rollups` and left here).
