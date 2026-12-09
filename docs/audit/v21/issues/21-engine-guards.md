---
title: Seven engine-side guards pin the wrong fact — a union of every column, four unmatched DELETE shapes, a selector that frees an alias, a guard its own documented end state breaks, a single-file scan, an unasserted adoption flag, and a latent RBAC arm (P3)
issue: 1180
labels: bug, correctness, severity/P3, audit
---

## What happens

Six guards in `internal/engine/` validate something adjacent to their name, plus one production branch whose only pin is a test that happens to use its tables. All P3: each fails to detect the defect it claims, none breaks a served response today.

**A. The SQL-identifier guard unions every column of every table in the statement.**

`TestRunbookSQLIdentifiersResolve` (`internal/engine/runbook_queries_test.go:171-195`) builds one `known` set from all tables in the statement, so `wrong_table.col` passes whenever `col` exists on any joined table — precisely the mistake the test exists to catch. It also skips any token for which `tok(` appears anywhere in the block (`isFunctionCall`, `:210`), so a column whose name collides with a function name is never checked (`V21-LEG1-S11-01`, P3).

**B. The silent-delete scan matches four shapes it does not recognise, and discards its own count.**

`downFileDeleteStmt` is `(?m)^[ \t]*DELETE[ \t]+FROM[ \t]+([A-Za-z_][A-Za-z0-9_]*)` (`migration_down_populated_test.go:783`): case-sensitive, unquoted, single-line. `delete from t`, `DELETE FROM "t"`, a line-broken `DELETE\nFROM` and `TRUNCATE t` all pass. The match counter is assigned and then **discarded** (`_ = checked`, `:817`); the only non-vacuity check counts *guard files*, not matches, so a migration full of unguarded deletes still satisfies it (`V21-LEG1-S11-02`, P3). `#846` is the regression this scan exists for.

**C. The dead-alias guard counts a sub-package selector as use of a root alias.**

`TestCompat_NoDeadExportedAliases` (`compat_contract_test.go:166-183`) records an identifier that appears only as the `Sel` of a *different package's* selector: `internal/engine/quota_run.go:27` writes `quota.RecommendQuotas(...)`, which marks the root alias `RecommendQuotas` used. Every alias is `name = subpkg.SameName`, so any root-engine caller reaching the sub-package directly grants the alias a free pass. The guard is green today while **12 exported aliases have no engine-qualified reference**: `RecommendQuotas`, `WriteQuotaRecommendations`, the three `*QuotaRecommendationHistory` pairs, `ContainerQuotaAggregate`, `QuotaContainerTerm`, `QuotaContainerEngine`, `GPUDigestRow` (`V21-LEG1-S12-01`, P3, executed).

**D. The compat guard's documented end state fails the guard.**

`compat.go:17` says "the long-term goal is to shrink this file to zero (`#1072`)", but `require.NotEmpty(t, declared)` (`:35`) fails on an empty file and `parser.ParseFile` fails on a deleted one (`:34`, `:58`). The cleanup `#1072` describes requires editing the guard first — which nobody discovers until the last alias is removed (`V21-LEG1-S12-02`, P3).

**E. The PVC-literal duplicate scan reads one file.**

`TestCompat_PVCRecTypeLiteralsNotDuplicated` scans exactly `compat.go` (`:55-83`), while the live duplicates of those four wire values are `internal/api/handlers_pvc_filters.go:25` and `internal/api/queryparams/queryparams.go:467` — the readers where drift would actually change behaviour (`V21-LEG1-S12-03`, P3, executed).

**F. The quality writer's `adoption_detected` has no positive assertion.**

The only fixture that reads the column requires `false`; the second test reads `stability_pct`; the `true` cases call the helper without inspecting a row (`quality_test.go:132-150`). Writing `adoption_detected = false` for an adopted workload — the mistake the column exists to make visible — passes (`V21-LEG5-API-B-03`, P3).

**G. One latent branch pinned only by tests that happen to use its tables.**

`AddRBACFilter`'s `ResourceNode` arm hardcodes `gpu_container_digests.node_name` and `clusters.cluster_uuid` (`internal/rbac/query_builder.go:86-104`). `#1020` made the node path reachable by contract, but no production caller passes `ResourceNode` today (grep: model callers pass `ResourceContainer`/`ResourceProject`). It fails loud — a missing-FROM 500, not an open filter — and its validity is pinned only by tests that happen to join those two tables (`V21-LEG1-S03-03`, P3).

## Why

Review mechanism 9: **the guard is the subject.** `A`, `C` and `D` are the same shape — the guard was written against the *files* present when it was written, and the codebase outgrew that assumption (more tables in the query, sub-package delegation, a file that is supposed to disappear). `B` and `E` are scope holes; `F` is a missing positive case; `G` is a branch with no shape test.

`C` is the one to read first: the guard is **currently failing its own intent** — 12 dead aliases — while being green, which means the `#1072` cleanup has no instrument. `D` makes that worse: finishing `#1072` breaks the test that is supposed to certify it.

This is the engine third of the guard sweep; #1175 was split on 2026-12-09 because its toolchains cannot be worked in parallel.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S11-01` | P3 | `internal/engine/runbook_queries_test.go:171-195,210` | union of all tables' columns; function-call exemption |
| `V21-LEG1-S11-02` | P3 | `internal/engine/migration_down_populated_test.go:783,817` | four DELETE/TRUNCATE shapes unmatched; `_ = checked` |
| `V21-LEG1-S12-01` | P3 | `internal/engine/compat_contract_test.go:166-183` | selector `Sel` marks a same-named alias used |
| `V21-LEG1-S12-02` | P3 | `internal/engine/compat_contract_test.go:33-35` | stated goal (zero aliases) fails the guard |
| `V21-LEG1-S12-03` | P3 | `internal/engine/compat_contract_test.go:55-83` | scans `compat.go`; the duplicates live in `internal/api` |
| `V21-LEG5-API-B-03` | P3 | `internal/engine/quality_test.go:132-150` | no positive `adoption_detected` row |
| `V21-LEG1-S03-03` | P3 | `internal/rbac/query_builder.go:86-104` | node arm hardcodes tables no caller joins |

## Acceptance cases

- [ ] `V21-LEG1-S11-01` — `wrong_table.col` fails, and a column colliding with a function name is checked.
- [ ] `V21-LEG1-S11-02` — each of the four shapes fails the scan, and the test asserts a matched-DELETE count instead of discarding it.
- [ ] `V21-LEG1-S12-01` — the 12 aliases are reported dead (or removed); a root-engine `quota.X` must not mark `engine.X` used.
- [ ] `V21-LEG1-S12-02` — an empty or absent `compat.go` passes, so `#1072` can finish.
- [ ] `V21-LEG1-S12-03` — the scan covers the API filter whitelist (`handlers_pvc_filters.go`) and the query vocabulary (`queryparams.go`).
- [ ] `V21-LEG5-API-B-03` — writing `adoption_detected=false` for an adopted workload fails.
- [ ] `V21-LEG1-S03-03` — either delete the unreachable arm or make the table prefix a parameter, and add a caller-shaped test (a `ResourceNode` caller with a different pair of tables).

`S03-03` is the only one of the seven that changes production code. If the arm is deleted, `#1020`'s contract claim should be re-read first: the branch was made reachable on purpose, so deleting it needs that decision recorded rather than inferred from "no caller today".

## How to prove closure

```bash
go test ./internal/engine/... ./internal/rbac/... -count=1
make test-short
```

Each case is a mutation check: introduce the defect the guard claims to catch and confirm it fails **with a message naming that defect** (`docs/agents/adversarial-fixtures.md`). For `S11-02`, note that the failure must come from the DELETE scan, not from the guard-file floor.

## Cost

`Cost: none at runtime` except `S03-03`, whose fix is either a deleted branch (removes a query shape) or a signature change with one caller.

Two carry an authoring cost: making `S12-01` report the 12 aliases means the suite goes red until `#1072` removes them — that is the intended signal, but it lands as a failing test in the branch that fixes the guard, so sequence it with (or immediately before) the cleanup. Deriving the column set per table in `S11-01` means the test must parse `CREATE TABLE` or carry a schema fixture; name the approach in the commit.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 9 (*the guard is the subject*) and the P3 cluster-2 exception.
- Records: `docs/audit/v21/findings/leg1/S03.jsonl`, `S11.jsonl`, `S12.jsonl`; `leg5/api-b.jsonl`.
- Predecessors to cite, not reopen: `#846` (the silent-delete guard), `#1020` (the node RBAC branch), `#1072` (the zero-compat goal `S12-02` blocks).
- Split from: **#1175** (2026-12-09); siblings are the `internal/api` docs guards, the docsgen guards and the migration/CI guardrails.
