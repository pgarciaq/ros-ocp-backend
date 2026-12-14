# V21 adjudication — did the severe claims survive a hostile read?

**Last verified:** 2026-12-13. Campaign #1159. Plan
`docs/plans/v21-phase17-polish-review.md`.

A review that only counts its own findings measures its own confidence. This file
records the counter-reads: who was asked to **refute** a claim, what they were
given, and what survived. Every number here is one line of a leg's output file,
not a summary of a summary.

## Method — what the counter-reader was given

Claim, file and line. **Not** the mechanism, not the severity, not the
claimant's model, and not any other leg's output. Leg 6 (refutation) got the
claim text because refuting a mechanism requires knowing which mechanism; leg 7
(tie-break) got the claim only, so its derivation is independent.

Both were told to look for the guard that would make the claim false, and to
answer `CONFIRMED` / `REFUTED` / `NARROWED` — never to agree for agreement's
sake.

## 1. The six P1s — all confirmed

Every P1 filed in this campaign survived a hostile read. Three came from the
fix audit (leg 5) and were adjudicated together; two from leg 1's slices (the
business-hours marker, and the mixed-GPU resize, both counter-read by the
coordinator with leg 6 and leg 7 independently); and one from the snapshot
slice (leg 1, adjudicated by leg 6).

| Claim | Verdict | The line that decided it | Introduced in this range? |
|---|---|---|---|
| `V21-LEG1-S21-01` mixed idle+active GPU clears `RequireGPUInstance` and resizes the VM to a CPU-only type while a GPU is still in use | **CONFIRMED** | `vm_gpu.go:155` — `RequireGPUInstance = worst.action != vmGPUActionRemoveGPU && GPUCount > 0`. `worst` is the highest-severity device, so in the mixed case it is the *idle* one, while `GPUCount` is set to `activeCount` two lines above (`:157-159`): the object says one GPU is needed and simultaneously demands a GPU-less instance, and `vm_recommender.go:228` then calls `MatchInstanceType(..., requireGPU=false, ...)` so the non-GPU catalog supplies the type | **yes** — `1324586f` (`fix(#1076)`), which closed the all-idle case and overshot into the mixed one |
|---|---|---|---|
| `V21-LEG1-S28-01` leftover reship marker becomes a permanent disabled cluster override | **CONFIRMED** | `pending_marker.go:26` (`if !reshipPending { return false }`) with `reship/store.go:51-53` nulling only the timestamp, so `cache.go:85-89` reads the surviving `enabled=false` row as an explicit cluster override that blocks org inheritance | **yes** — `ee68f961` (`fix(#1068)`), which added the guard without deleting the stub on clear |
| `V21-LEG1-S01-01` snapshot surfaces serve every namespace to project-only identities | **CONFIRMED** | only predicate on all four paths is `WHERE org_id = $1`; no middleware or post-filter scopes them, and `handlers_snapshot.go` never calls `dataProjectScope` while the PVC list does | pre-existing gap — but #1119 hardened this exact function for node-only and stopped one grain short, so the range touched the site and did not close it |
| `V21-LEG5-API-A-02` project-resource wildcard bypasses cluster-quota grain isolation | **CONFIRMED** | `handlers_rbac_scope.go:125` → `dataProjectScope` returns `(_, false)` for `openshift.project: ["*"]`, so `clusterGrainDeniedForProjectOnly` returns before requiring a cluster grant | **yes** — `7d11a6c1` |
| `V21-LEG5-API-A-03` migrated cluster-quota rows reprice truncated CPU | **CONFIRMED** | `000228_…up.sql:14` multiplies an already-truncated core count (`1500/1000 = 1 → 1000`) instead of deriving `cpu_request_hard − cpu_request_recommended` | **yes** for the backfill — `f9cafc97`; the truncating writer predates `1a5a9e4e` |
| `V21-LEG5-SVC-A-01-S10` GPU savings exceed the remaining card's cost | **CONFIRMED** | `internal/engine/gpu/query.go:287` — `COALESCE(MAX(node_gpu_cards), MAX(node_gpu_count))` over the window, not the latest `bucket_date` | **yes** — `f63d4356`, `d2c7d7a0` |

**6 of 6 confirmed.** Five of the six were introduced by phase17's own
commits (`ee68f961`, `7d11a6c1`, `f9cafc97`, `f63d4356`/`d2c7d7a0`,
`1324586f`); the sixth is a pre-existing gap whose function this range edited
without closing. That is the campaign's most important sentence: the P1s are
not old debt a rebase would leave unchanged — they are regressions the replay
in #944 would carry forward.

**Two of the five self-inflicted ones are a fix that overshot.** #1068 taught
`IsPendingMarkerStub` to trust the pending timestamp and left the stub row
behind on clear; #1076 cleared `RequireGPUInstance` for an idle GPU and cleared
it for a VM that still has an active one. Both closed the reported case
correctly and broke an adjacent one, which is the same shape as mechanism 1 in
`mechanisms.md` — *the fix landed on one of N sites* — with the difference that
here the site the fix landed on was correct and the neighbour it did not
examine was not.

`S28-01` is the one to fix first of the five. It is silent, it is
default-on (`ROS_BUSINESS_HOURS_ENABLED=true`), it fires on an ordinary
org-level schedule edit, and it affects every cluster in the org without its
own override — the definition of a P1 rather than a P2. The fix the leg named
is one line: delete the marker row (or exclude marker-shaped rows) when reship
clears, which also closes `S28-02`, the cluster PUT that persists the leftover
stub as a deliberate disable.

**Coordinator counter-read (`S28-01`).** Verified independently of the leg that
filed it, by reading the three files rather than the claim: `MarkReshipPending`
(`internal/reship/store.go:25-42`) inserts the cluster-scope row with
`enabled=false`, `UTC`, `00:00`–`23:59`, `[monday]`, weight `0` and
`reship_pending_since=NOW()`, and its `ON CONFLICT DO UPDATE` only sets the
timestamp on an existing real override; `ClearReshipPending` (`:50-66`) nulls
`reship_pending_since` and `reship_forward_only_since` and never deletes the
row; `LoadSchedules` (`internal/bhschedule/cache.go:84-92`) calls
`IsPendingMarkerStub(sched, reshipPending)`, which returns false immediately when
`reshipPending` is false (`pending_marker.go:26`), so the surviving row becomes
`cache.cluster`; and `ProducesBusinessHoursDigests` (`cache.go:229-243`) then
returns `c.cluster.Enabled == false` and never consults `c.org`. Two callers
reach it in the API (`handlers_business_hours_settings.go:388` on PUT, `:473` on
DELETE) plus the reship service's own retry path (`reship/service.go:181`), so
the trigger is any org-level edit or a reship that fails and retries.

## 2. The eight-P2 sample — leg 7 (`gemini-4-argon`)

Sampled across six batches so one batch's habits could not set the rate:
`#1028`-sibling node CSV, the OpenAPI served enum, PVC replay, VM GPU
recommendation, debouncer shutdown, robne advisory context, compare teardown,
UI projection links.

**8 confirmed · 0 refuted · 0 narrowed.**

The honest bound: zero refutations in eleven claims (the eight plus the three
P1s) still allows a true refutation rate near **24%** at 95% confidence. What
the sample supports is "no counter-example was found in a stratified sample",
not "leg 5 is right". The report states it that way.

**Checker of the checker.** The coordinator re-derived the first sample claim by
hand before accepting the batch: `respondNodeUtilizationRecs` clamps to
`defaultNodeUtilLimit`, never reads `RecordLimitCSV`, and streams `pagedRecs` —
while `csv_page_size_census_test.go` enumerates a closed list of CSV sites that
excludes it. The adjudicator's `file:line` was correct.

## 3. The four security claims — leg 6 (`deepseek-v4.1-flash`)

| Claim | Verdict | Why |
|---|---|---|
| C1 snapshot surface, project-only identity | **CONFIRMED** (P1) | only predicate is `org_id`; rows carry `namespace`, `source_pvc_name`, `estimated_monthly_cost` on all four paths; no middleware or post-filter scopes them |
| C2 PVC detail, project-only identity | **CONFIRMED** (P2) | detail gates the cluster only; `readerProjectAllowed` exists but is called from quota paths only; list does apply `dataProjectScope` |
| C3 cluster list, node-only identity | **NARROWED** | mechanism real (`clusterListRBACScope` never consults `workloadGrainDenied`), but the named exposure is wrong: `ClusterListItem` carries no container counts, and UUID/alias/savings were already granted by the #789 owner decision, pinned in `node_only_grant_scope_regression_test.go:498-517`. What survives is `recommendation_count`/`stale_count`/`idle_state` |
| C4 project-only, cluster-grain rows | **CONFIRMED** (P2) | `clusterGrainDeniedForProjectOnly` has exactly two call sites, both quota |

The narrowing is the reason this leg exists. Filed as written, C3 would have
entered the report as a fourth confidentiality breach; the pinned owner
decision and the actual `ClusterListItem` fields make it a coherence gap
between two decisions.

## 4. What a fixer takes from this

Leg 6 named the single structural guard, which is more useful than four
per-route patches: move the project-scope decision into the shared helpers —
have `dataClusterScope` consult `dataProjectScope` /
`clusterGrainDeniedForProjectOnly` in its unrestricted branch, and make the
resolved-detail entry point deny project-only — so no handler can omit it the
way snapshot, PVC detail and cluster list each do today.

## 5. Counter-reads outside the sample

Two claims were overturned after filing. Neither was part of the P1/P2 sample;
both were caught by the coordinator while turning the findings into issues, and
both are recorded here rather than only in the refutation log, because a
`refuted` count that does not say what was refuted is not auditable.

| Refuted | Supersedes | Why it looked right | Why it is wrong |
|---|---|---|---|
| `V21-LEG7-S19-03` | `V21-LEG3-S19-03` | the parser really does reject a fractional `restart_count` | the producer averages that field into a CSV with no such column |
| `V21-LEG7-S30-02` | `V21-LEG2-S32-02` | the tree has 353 entries and the page renders 352 | the 353rd is `README.md`; the generator counts only `NNNN-` names, so 352 = 352 and the gate is green |

Both chains are in `slices/leg7/coordinator-refutation.md`. They count in the
report's `refuted` total (3) and its numbers were regenerated after them. The
lesson each carries is in the chain: read *the* producer path, and run the gate
you claim is red.

## 6. Repairs that changed a finding

The review is a snapshot; a repair recon reads the same lines again, at the
implementation pin, with the issue's own acceptance in hand. Four of the 27
`koku-ui` findings changed status there, and each is recorded because a fix
that "closed" a finding it silently reshaped is not auditable either. None
is a rejection of the reviewer: the mechanisms named are real code. What moved
is reachability and shape.

| Finding | Repair-time status | The line that decided it | Where the repair landed |
|---|---|---|---|
| `V21-LEG1-K4-01` (P2) | **refuted** — trigger unreachable (record: `V21-LEG7-K4-01`, supersedes it) | `setFilters` has exactly one caller — the toolbar's own handler, `qualityDashboard.tsx:223`. An entity switch renders the spinner branch at `qualityDashboard.tsx:398-405` *instead of* the toolbar, so it unmounts and its inputs re-seed from props on the next mount. The merged-search code (`qualityToolbar.tsx:39-52`) never runs against a stale `filters` prop | not repaired. The one-line prop-sync hardening was offered and **declined** by the owner (2026-12-13), because no behavioural case exists to test |
| `V21-LEG1-K4-06` (P3) | **narrowed to latent** — mechanism real, no UI trigger | `snapshotSettings.tsx:286` renders `<Spinner>` *instead of* the form while a load is in flight, and Save/Reset — the only controls that start a load — live inside that form. Two loads cannot overlap through the rendered page; a StrictMode double-mount is the only overlapping path left | guard landed anyway as parity and defence in depth: `useLatestRequest` on `loadSettings`, `pgarciaq/koku-ui@417644ef5` (#1204). No red-first behavioural test is possible by construction, so a characterization test pins the serialization the guard assumes |
| `V21-LEG1-K3-02` (P2 → **re-graded P3**, #1209) | **narrowed to latent** — mechanism real, no user path to it | The inventory is rendered only while `report?.project` is truthy (`namespaceBreakdown.tsx:163`), and a term change refetches the detail report — so against an uncached term the inventory unmounts and remounts at page 1 by itself. The stale page survives only when the target term is already in the store. And nothing switches a term inside a breakdown: `optimizationsBreakdownToolbar.tsx` is a stub imported only by its own test | reset landed as a render-time guard on `namespace\|clusterUuid\|term\|engine`, `pgarciaq/koku-ui@017ed99bc`. Unlike `K4-06` a red-first test exists (the component held mounted with new props is exactly the cached-term path), and the live pair shows what it prevents: `21 - 4 of 4` with the "no optimizations" state before, `1 - 4 of 4` after |
| `V21-LEG1-K5-02` (P3) | **narrowed to latent** — mechanism real, not reachable through the shipped loader | webpack dedupes an in-flight chunk import: `__webpack_require__.e(id)` stores the pending promise in `installedChunks[id]` and a second call pushes that same promise, so `retry`'s `loader()` attaches to attempt 1's request instead of issuing its own. Measured on the pre-fix lab build with the chunk held: `heldAfterTimeout: 1`, `heldAfterRetry: 1`, spinner up — one shared promise means there is no independent attempt-1 settlement to cancel attempt 2's guard | ownership contract hardened anyway: per-attempt `_timer`/`_attempt`, `settle()` clears only its own timer, `isCurrent()` gates every state write, `pgarciaq/koku-ui@aa6425646`. Unlike `K4-06` an independent-request loader is constructible in a test, so four red-first tests bind the contract. The same defect lived byte-identically in HCCM's `components/async/asyncComponent.tsx` and was fixed with it (`@021259d62`) |

The remaining 24 held: 11 P2 and 13 P3 confirmed as filed, with five mechanism
or scope corrections carried in the issue bodies themselves (`K2-02`'s alias
resolves to a substring *union*, not to empty results; `K2-03`'s affected
family is VM/node/GPU, not PVC; `K4-04`'s banner is cleared by the reload, so
the surviving symptom is a silent empty form; `K2-04` has six callers, not
eight; `UI-A-02`'s grouped shape comes from the Group by control, not from the
landing view). The slice's issues are #1201–#1213. Four more were filed *by*
these repairs rather than by the review, and a record ending at the original
27 would lose them:

| Filed | While repairing | What it is |
|---|---|---|
| #1215 (P2) | #1208 | `K2-02` was two tables wider than the repair: namespaces and HCP bound the alias too, so #1208 alone left the same over-match live. Closed at `c38d759f8`; the union harm was already pinned server-side (`TestResolveClusterFilterUUIDs`, `TestBuildSQLClauseWithFilterTypeMultipleParams`), so no lab mutation was manufactured for the proof |
| #1216 (P2) | batch 3 | `snapshot_settings.cost_per_gib_month_usd` is the last money column in a binary float — the class `000074_savings_usd_to_cents` already ruled on, one column it did not reach |
| #1217 (P3) | #1207 | the empty-rows branch returns above both signals, discarding a summary that loaded and silencing one that failed |
| #1218 (P3) | #1215 | with the alias gone the fallback is visible: a row without a `cluster_uuid` sends `filter[cluster]=`, which the server drops, so the click widens to every cluster — latent, and koku's own empty-means-unrestricted semantics, so recorded rather than changed at one layer |

This entry postdates the review report, so its `refuted` total (3) is a
snapshot: with `V21-LEG7-K4-01` the campaign total is 4.

## 7. Reproduce

```bash
docs/audit/v21/slices/leg6/refute-security.md      # C1-C4, per claim
docs/audit/v21/slices/leg7/p1-adjudication.md      # the three P1s
docs/audit/v21/slices/leg7/p2-sample.md            # the eight P2s
python3 scripts/review/validate-findings.py --campaign v21
```
