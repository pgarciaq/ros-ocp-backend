# V21 mechanisms — the report's spine

**Last verified:** 2026-12-09. Campaign #1159.

Findings are filed per defect. This file groups them by **mechanism**, because
the fix track repairs mechanisms, not rows: one guard change usually closes a
cluster, and knowing the cluster stops the same shape recurring in the next
range.

Status: in progress — legs are still returning. A cluster is listed once at
least two independent findings support it; a single-sighting mechanism stays in
the findings file until a second leg corroborates it.

## 1. The fix landed on one of N sibling sites

The range's dominant shape. A repair is applied to the site named in the issue
and the sibling sites that share the same need are left alone, so the defect is
closed on the reported path and open one call away.

| Member | Where | Sibling left open |
|---|---|---|
| `V21-LEG1-S01-01` (P1) | `handlers_snapshot.go:348` | #1119 added the node-only deny; project-only returns no clause at all, on a surface that never calls `dataProjectScope` while the PVC list does |
| `V21-LEG1-K4-02` (P2) | `fetchSummary` | #1062 added `useLatestRequest` to `fetchData`, not to the summary fetch — header shows the previous filter's population |
| `V21-LEG1-S14-01` (P2) | `tag_filters.go:406` | three sibling sites negate each exclude filter separately; this one ANDs them and negates once, so `NOT (env=prod AND team=legacy)` keeps a prod-only row |
| `V21-LEG1-S13-01` (P2) | compat container lists | the variation remap covers `short`/`cost` only; the other ten sort keys order by the short/cost row's percentages while the blob displays each term's own |
| `V21-LEG2-S29-05` (P3) | `openapi.json:5160` | the new `DELETE /settings/snapshot/cost-rate` omits the 503 its handler returns; its sibling omits 401 and 503 too |

**Why it matters for phase18.** This is not a coding error, it is a review
habit: "does the issue's fix hold?" without "where else does this need hold?".
The cheapest structural countermeasure is the one leg 6 named — move the scope
decision into the shared helper so a handler cannot omit it — applied per
mechanism, not per route.

## 2. A guard that cannot fail

The check exists, runs green, and accepts the thing it was written to reject.

| Member | Where | Why it cannot fail |
|---|---|---|
| `V21-LEG1-S11-01` (P3) | `runbook_queries_test.go:171` | unions every column of every table into `known` and exempts any token preceding `(`, so `wrong_table.col` passes — in the guard protecting an operator's copy-pasted incident query |
| `V21-LEG1-S18-02` (P3) | `node_digest_test.go:415` | the gpu-b leak assertion compares rows whose `BucketDate` is 10:00 against midnight keys — structurally dead |
| `V21-LEG4-S05-01` (P3) | `handlers_gpu_summary_integration_test.go:75` | four `GreaterOrEqual(count, 0)` assertions cannot fail on any response, including an empty one |
| `V21-LEG1-S39-03` (P3) | `docsgen_test.go:287` | the TermProvider test maps only the plugins it knows, omitting quota and cluster-quota — whose pages indeed lack the row the test exists to force |

## 3. GPU card accounting — one inventory, many readers, no single bound

Four findings from two legs (leg 1's S10 and leg 5's fix audit) converge on the
same missing invariant: **the card count used to bound a saving is not the card
count that exists now.**

| Member | Where | Direction of the error |
|---|---|---|
| `V21-LEG5-SVC-A-01` (P1) | `internal/engine/gpu/query.go:287` | `MAX(node_gpu_cards)` over the window after a card removal — saving exceeds the remaining card's full cost |
| `V21-LEG1-S10-01` (P2) | `timeslicing_persist.go:57` → `handlers_node_recs_group.go:65` | a card-bounded total is summed per term, so the served saving is ~3× achievable with the default term set |
| `V21-LEG1-S10-02` (P2) | same writer | the node-wide card count is applied to each model group, so a two-model node claims 2× its card cost |
| `V21-LEG1-S10-03` (P2) | same writer | `COUNT(DISTINCT gpu_uuid)` on a MIG node counts slices, so the rate is divided by the slice factor and every GPU saving is understated |
| `V21-LEG1-S25-02` (P2) | `librobne/gpu/timeslicing.go:236` | third independent sighting of the same invariant: `MAX` card inventory across the window, so the time-slicing total can exceed the physical cost of the cards that exist |
| `V21-LEG3-S15-02` / `V21-LEG3-S16-02` (P2) | `nodeGPUCards`, CLI | the CLI and server disagree on which column bounds a day: per-row `cards ?? count` then max, against `COALESCE(MAX(cards), MAX(node_gpu_count))` — a node with cards on some days and only slots on others gets 8 slots against 2 cards |

**Four legs, one invariant.** `LEG5-SVC-A-01`, `S10-01..03`, `S25-02` and the
two CLI sightings all reduce to: *the number of cards used to bound a saving is
not the number of cards that exist now.* Any fix that does not name a single
authoritative inventory read (latest bucket, one column, one place) will close
one member and leave the rest.

## 4. Replay is safe everywhere except one table

Ingestion is written to be re-deliverable: container and namespace digests
replace on conflict, so a second delivery is a no-op. The PVC digest adds.

| Member | Where | Evidence |
|---|---|---|
| `V21-LEG1-S18-04` (P2) | `internal/ingestion/pvc.go` | upsert is additive; a crash between `tx.Commit` and `markFileDone` (or a duplicate manifest message) doubles `sample_count` |
| `V21-LEG5-DATA-05` (P2) | `internal/ingestion/pvc.go:258` | same mechanism, found independently by the fix-audit leg while judging #1074 — the fix's own test cannot see it because its first attempt commits zero rows |

**Cross-leg agreement.** These two were found by different legs, from different
directions, with different wording. That is the campaign's strongest evidence
class and it is the reason this mechanism ranks above its P2 label: the repo's
own comment claims atomicity is solved.

## 5. RBAC grain decided per handler instead of once

| Member | Where | Grain that leaks |
|---|---|---|
| `V21-LEG1-S01-01` (P1) | snapshot list/grouped/CSV/summary | project-only identity receives every namespace in the org |
| `V21-LEG5-API-A-02` (P1) | `handlers_rbac_scope.go:124` | `openshift.project: ["*"]` makes `dataProjectScope` return false, so the cluster-quota grain check returns early |
| leg 6 C2 / C4 | PVC detail, `/clusters/:cluster` | detail gates the cluster only; `readerProjectAllowed` exists and is called from quota paths alone |

## 6. The served contract drifts from the handler

| Member | Where | Client-visible consequence |
|---|---|---|
| `V21-LEG2-S29-01` (P2) | `openapi.json:7975` | 200 typed as `SavingsSummary`, but `group_by[idle_state]` and `group_by[tag]` serve two other shapes — a generated client parses two of three legitimate responses wrongly |
| `V21-LEG1-S07-01` (P2) | `namespace_fallback.go:65` | the fallback gate checks only `rule.Filters`, not `rule.Params`, so `?format=csv` on an empty page answers 406 where the same URL answers 200 CSV for a populated org |
| `V21-LEG1-S07-02` (P2) | same gate | `?after=<end-of-set cursor>` falls back to the legacy list, which rebuilds from limit/offset and serves page 1 again as a 200 |

## 7. One intended semantic, two consumer exits

The server and the `robne` CLI share a library, so the **builder** is common and
the **gate** that decides whether to emit is not. Parity is documented and
tested per-function, never end to end.

| Member | Where | Divergence |
|---|---|---|
| `V21-LEG2-S24-01` (P2) | `cmd/robne/advisory_context.go:158` | the CLI stamps `declared_tier:prod` on a sleep advisory because it gates only on empty, while the server gates `tier != non-prod` before the rule runs — the CLI emits an advisory the server suppresses |
| `V21-LEG3-S16-01` (P2) | `cmd/robne/advisory_context.go:62` | `hcAssocMapNonEmpty` counts a namespace-bearing entry whose `hostedClusterID` is empty, which the server's `ResolveHCAssociation` refuses to prove (`proven > 0` needs an id) — the CLI fires a medium zombie advisory and the server writes nothing. This is the mirror image of #1014, fixed one predicate short in the same guard |
| `V21-LEG3-S16-02` (P2) | `nodeGPUCards` | CLI prefers cards per row then takes the max; the server does `COALESCE(MAX(cards), MAX(count))`. A node with cards on some days and only slots on others gets 8 slots against 2 cards — up to 4× the reported time-slicing saving. Also a GPU-bound member, so this cluster and cluster 3 overlap here |
| `V21-LEG5-SVC-B-07` (P2) | `cmd/robne/advisory_context.go:55` | the CLI sets `hcAssocMapNonEmpty` on any complete row and never checks for conflicting `HostedClusterID`/`HcUID`, while the server's `ResolveHCAssociation` drops a namespace seen against more than one pair |
| `V21-LEG2-S24-02` (P3) | `APITaxTotals` | order-dependent: the CLI feeds unsorted CSV rows, the server queries `ORDER BY collected_at`, so a newest-first CSV flips the 5% gate |
| `V21-LEG2-S24-03` (P3) | zombie `minSpan` | a tenant knob CLI-side against the fixed `HMinDataMinutes` floor server-side |

**Two legs, one file.** `S24-01` and `SVC-B-07` were filed independently by the
contract leg and the fix audit, both against `advisory_context.go`. The file is
small and the mechanism is the same: the CLI re-derives a decision the server
already made, and nothing compares the two outputs.

## 8. The teaching path outlived the interface it teaches

The hook signature changed. The code changed with it. Everything whose job is to
*teach the old signature* did not — so a newcomer following the documented path
produces a plugin that does not compile, and a reader of the architecture page
learns a contract that no longer exists.

| Member | Where | What still teaches the retired shape |
|---|---|---|
| `V21-LEG2-S38-04` (P2) | `cmd/newplugin/template.go:161` | the scaffolder emits `IngestCSV(...) ([]ingestion.MetricRow, error)` and `AfterIngest(..., rows []MetricRow, ...)`, so `make new-plugin TRAITS=csv` — the documented authoring path — is certain to produce a non-building plugin |
| `V21-LEG2-S23-05` (P2) | `plugin-architecture.md:172,215` | still publishes `AfterIngest(..., rows []ingestion.MetricRow, ...)` and states as confirmed that hooks "receive `[]MetricRow`", while `plugin-traits.md` describes `IngestResult{Rows, Coverage}` — the two pages contradict each other |
| `V21-LEG2-S23-01` (P3) | `plugin-reference/gpu.md:26`, `node.md:24` | credits the gpu/node IngestHooks with digest writes the new row gate makes impossible on every production ingest |
| `V21-LEG2-S23-03` (P3) | `disabled_plugin_integration_test.go:89` | keeps the `Rows==0 && Coverage==0` gate #1083 removed from production, and credits the absent digests to a disabled hook that cannot run for any setting |

**Why this cluster exists in a passing repo.** Each artifact was correct when
written and none of them is compiled or executed against the new interface — the
scaffolder is run by hand, the test compiles because the *test's* helper kept
the old gate, and a docs page is prose. A signature change needs a "who teaches
this?" sweep, exactly like a route rename needs a cheatsheet sweep.

## 9. The guard is on the wrong variable, path, or level

Distinct from "a guard that cannot fail" (cluster 2): these guards *do* fail on
some input, but the input they test is not the input that decides the outcome.
The code looks defended at every step and the defect lives in the gap between
two of them.

| Member | Where | Wrong one of the three |
|---|---|---|
| `V21-LEG1-S21-01` (P1) | `vm_gpu.go:155` | **variable** — `RequireGPUInstance` asks `worst.action` (the highest-severity device, which is the idle one in a mixed VM) instead of `activeCount`, which the function computes two lines above and uses for `GPUCount`. The object ends up asserting one GPU is needed and a GPU-less instance in the same breath |
| `V21-LEG1-S21-02` (P2) | `vm_recommender.go:219-246` | **path** — the equal-size branch pins `current_instance_type` and never consults `gpuAnalysis` at all, so a right-sized idle-GPU VM still serves `gn1.16xlarge` beside `remove_gpu`: #1076's contradiction, untouched, on the branch nobody edited |
| `V21-LEG1-S08-01` (P3) | `idle_settings.go:545` | **level** — the allowlist reuses the flat key set and `validateIdleThresholdKey` has no default arm, so `thresholds.<flat-key>` passes validation, returns 200, and is silently dropped. The #1108 inert-override class, one nesting level deeper than the fix |
| `V21-LEG1-S08-02` (P3) | `quota_projection.go:136-158` | **variable** — `derefInt64` is applied to *used* columns as well as limits, so `hard > 0` with a NULL used value reads as 0% utilization instead of failing loudly: missing data becomes a confident number |

**The pattern to carry into phase18.** Every member was written by someone
defending a variable they had just looked at. The question that finds them is
not "is this guarded?" but "which variable decides this, and is that the one in
the condition?" — and, for a fix, "which other path reaches the same decision?"

## 10. The runbook is executable and it executes wrong

A docs finding is usually cosmetic. These are not: each one is a command or a
status code an operator acts on, and the page is the only thing that tells them
what happened.

| Member | Where | What the operator sees |
|---|---|---|
| `V21-LEG2-S31-01` (P2) | `operations/upgrade-runbook.md:130-143` | Step 5 derives the schema head from the zero-padded filename (`000235`) and string-compares it to `schema_migrations.version` (`235`), so a **correctly migrated database always prints `MISMATCH`** — the leg ran the exact snippet to confirm |
| `V21-LEG2-S30-01` (P3) | `decay-weights.md:163` | documents `422` for an out-of-range `decay_halflife_hours`; both terms handlers return `400`, and the only `422` is the admin-lock rejection — a client branching on the documented code takes the wrong branch |
| `V21-LEG2-S30-02` (P3) | `configurability.md:282` | calls `/settings/vm/terms` "separate from generic terms table" when VM terms are rows in `org_recommendation_terms` with `recommendation_type='vm'` — the same rows the generic route writes and DELETEs, contradicting the page's own new DELETE-all paragraph |
| `V21-LEG2-S31-02` (P3) | `known-issues.md:20` vs `clowdapp.yaml:78` | the page says `DISABLE_NAMESPACE_RECOMMENDATION` was never implemented; the SaaS manifest still injects it, and `config/env.go` lists it among silently-ignored names |

**Why `S31-01` is the one to fix first in this cluster.** Every other member
misleads a reader; this one fails *loudly and always*, on the step that decides
whether an upgrade proceeded correctly. An operator who follows the runbook
will either halt a good upgrade or learn to ignore the check — and the second
outcome is how a real mismatch later ships.

## 11. The state the user requested is not the state the fetch used

The UI half of the campaign, and the cluster that matters most for #944: the
koku-ui rebase lands on top of these. Two shapes recur — a projection (term or
engine) carried in the URL that some fetches ignore, and a request whose
response can arrive out of order or belong to the previous filter.

| Member | Where | Consequence |
|---|---|---|
| `V21-LEG1-K3-01` (P2) | `koku-ui` detail fetches (7 sites) | the URL's term/engine is ignored by seven detail fetches, so a pasted or new-tab link fetches the default projection while the UI labels the requested term — the numbers and the label disagree |
| `V21-LEG1-K3-02` (P2) | namespace inventory pagination | the page index is kept across a term switch, so the new term's smaller result set lands on an empty page that is indistinguishable from "no data" |
| `V21-LEG1-K4-01` (P2) | `qualityToolbar.tsx` | local inputs are not synced to the prop, so a merge sends stale filters with fresh ones |
| `V21-LEG1-K4-02` (P2) | `fetchSummary` | no `useLatestRequest` guard (its sibling `fetchData` got one in #1062), so the header can show the previous filter's population |
| `V21-LEG1-K3-03` (P3) | history series | an all-null series renders blank axes rather than an empty state |

**The mechanism behind the mechanism.** Every member is a second consumer of
state that the first consumer handles correctly — the list fetch guards its
request, the detail fetch does not; the table resets its page, the toolbar does
not. That is cluster 1 in React clothing, and #944 should be reviewed with it in
hand: the rebase resolves conflicts in these files, and a conflict resolved
toward the unguarded sibling reintroduces the defect silently.
