---
title: The business-hours reship marker outlives its clear — an org-level schedule change silently disables digests for every cluster without its own row (P1)
issue: 1161
labels: bug, correctness, severity/P1, ingestion, audit
---

## What happens

An admin sets an **org-level** business-hours schedule. Clusters that had no cluster-scope row of their own stop producing business-hours digests, permanently, and `GET /clusters/{id}` reports them as *explicitly disabled* — although the admin never touched a cluster schedule (`V21-LEG1-S28-01`, **P1**).

The mechanism is one row and one missed delete:

1. The org-level PUT/DELETE triggers a reship for **every cluster in the org** — not only the clusters that have a schedule row.
2. `MarkReshipPending` **inserts** a cluster-scope stub for each: UTC, `00:00-23:59`, `[monday]`, weight 0, `enabled:false`.
3. When reship completes, `ClearReshipPending` **only NULLs `reship_pending_since`**. The stub row stays, now indistinguishable from a user-written disabled override.
4. `LoadSchedules` gates the stub-shape test on the pending flag, so with the flag cleared the stub is no longer recognised as a stub: `cache.cluster = stub, enabled:false`, `ProducesBusinessHoursDigests` short-circuits the org row, ingestion stops writing digests, and the detail `business_hours` nest disappears.

Two further consequences of the same leftover state:

- **A cluster PUT that omits `enabled` writes a disabled override** (`V21-LEG1-S28-02`). `LoadScheduleAtScope` returns the marker as if it were a user override, the handler copies `stored.Enabled` when `req.Enabled` is nil, and the customer gets `202 {enabled:false}`. The documented contract — *"a PUT that does not mention the field never enables a disabled scope; a scope with no stored row starts enabled"* — becomes unreachable for that cluster.
- **A disabled override inherits the org schedule while reship is pending** (`V21-LEG5-SVC-B-05`). The marker write sets `reship_pending_since` on real overrides too, and both loaders then drop the override as a stub, falling through to the enabled org default.

## Why

The stub is a *system* row stored in the *user* namespace, and the fix that made the shape test pending-aware (#1068) removed the only thing that had distinguished it. Before `ee68f961`, `IsPendingMarkerStub` discarded the stub on shape alone, so the leftover row was harmless by accident. After it, the shape test only applies *while pending* — so the moment reship completes, the identical row reads as a deliberate `enabled:false`.

`MarkReshipPending` (`internal/reship/store.go:26-41`) is called from `reshipClusterIDs`, which for an org-level change returns `listClusterUUIDsForOrg` (`internal/api/handlers_business_hours_settings.go:693-716`) — every cluster. `ClearReshipPending` (`bhschedule/store.go:50-58`) has no delete; the only production delete is `bhschedule.DeleteSchedule`, reached only from an explicit-scope DELETE API. So no code path ever removes the row the org change created.

## Where

| Finding | Sev | Site | Outcome |
|---|---|---|---|
| `V21-LEG1-S28-01` | **P1** | `internal/bhschedule/pending_marker.go:25-47`, `cache.go:84-89,236-238` | leftover stub becomes an explicit disabled override; digests stop |
| `V21-LEG1-S28-02` | P2 | `internal/bhschedule/store.go:41-76` | later cluster PUT without `enabled` persists `enabled:false` |
| `V21-LEG5-SVC-B-05` | P2 | `internal/bhschedule/pending_marker.go:25-46` | a real disabled override is dropped as a stub while pending, inheriting the org schedule |

## Acceptance cases

- [ ] `V21-LEG1-S28-01` — after an org-level PUT and a completed reship, every cluster that had no cluster-scope row has none, and `ProducesBusinessHoursDigests` is true for it.
- [ ] `V21-LEG1-S28-02` — after the same sequence, a cluster PUT omitting `enabled` yields `enabled:true` (the documented "no stored row starts enabled").
- [ ] `V21-LEG5-SVC-B-05` — a real disabled cluster override saved under an enabled org default stays disabled while that cluster's reship is pending.

## How to prove closure

Two acceptable repairs, and the first is preferred:

1. `ClearReshipPending` **deletes** the marker rows it created, rather than nulling the flag. The stub then cannot outlive its purpose, and the shape test stays a safety net rather than the load-bearing distinction. Requires distinguishing "row I created" from "row that existed" — the reship record already knows which clusters were inserted.
2. Keep the row but make the loader ignore any row whose shape is the marker *and* whose `reship_pending_since` is null, and make `LoadScheduleAtScope` apply the same test on the write path.

After either, the three probes: (a) org PUT → reship completes → `SELECT count(*) FROM business_hours_schedule WHERE scope='cluster' AND …` matches the pre-change count; (b) cluster PUT with no `enabled` → 200/202 body says `enabled:true`; (c) disabled override + pending reship → effective source stays `cluster`, `enabled:false`.

The regression test must fail on the pre-fix tree **for the reason in the message** — a test that passes because the fixture never exercises a completed reship is what let this through.

## Cost

Repair 1 costs one `DELETE` per affected cluster on reship completion — an org-wide operation that runs once per settings change, on a table with one row per cluster. No hot-path change: `LoadSchedules` is unchanged. Repair 2 costs one extra comparison per loaded row. Either way: `Cost: none at runtime on the read path; one bounded DELETE per cluster at reship completion.`

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg1/S28.jsonl`, `leg5/svc-b.jsonl`
- **Introduced by `ee68f961` (`fix(#1068)`)** — the fix that taught the predicate to trust the pending timestamp.
- Product contract: `docs-site/features/business-hours.md:202`; ADR-0036.
- Cluster 1 of `docs/audit/v21/mechanisms.md` (a fix landed on one of N sibling sites) and cluster 9 (the guard is on the wrong variable).
