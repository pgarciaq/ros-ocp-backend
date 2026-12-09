# V21 adjudication — did the severe claims survive a hostile read?

**Last verified:** 2026-12-09. Campaign #1159. Plan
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

## 1. The three P1s — leg 7 (`gemini-4-argon`)

| Claim | Verdict | The line that decided it | Introduced in this range? |
|---|---|---|---|
| `V21-LEG5-API-A-02` project-resource wildcard bypasses cluster-quota grain isolation | **CONFIRMED** | `handlers_rbac_scope.go:125` → `dataProjectScope` returns `(_, false)` for `openshift.project: ["*"]`, so `clusterGrainDeniedForProjectOnly` returns before requiring a cluster grant | **yes** — `7d11a6c1` |
| `V21-LEG5-API-A-03` migrated cluster-quota rows reprice truncated CPU | **CONFIRMED** | `000228_…up.sql:14` multiplies an already-truncated core count (`1500/1000 = 1 → 1000`) instead of deriving `cpu_request_hard − cpu_request_recommended` | **yes** for the backfill — `f9cafc97`; the truncating writer predates `1a5a9e4e` |
| `V21-LEG5-SVC-A-01-S10` GPU savings exceed the remaining card's cost | **CONFIRMED** | `internal/engine/gpu/query.go:287` — `COALESCE(MAX(node_gpu_cards), MAX(node_gpu_count))` over the window, not the latest `bucket_date` | **yes** — `f63d4356`, `d2c7d7a0` |

**3 of 3 confirmed, all introduced by phase17's own fixes.** This is the
campaign's most important sentence: the P1s are not old debt that a rebase
would leave unchanged — they are regressions the replay in #944 would carry
forward.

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

## 5. Reproduce

```bash
docs/audit/v21/slices/leg6/refute-security.md      # C1-C4, per claim
docs/audit/v21/slices/leg7/p1-adjudication.md      # the three P1s
docs/audit/v21/slices/leg7/p2-sample.md            # the eight P2s
python3 scripts/review/validate-findings.py --campaign v21
```
