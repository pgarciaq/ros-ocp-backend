---
title: Twenty-two guards report green on the defect they exist to catch — docs parsing, SQL identification, compat aliases, docsgen coverage and migration lint (P3)
issue: 1175
labels: bug, correctness, severity/P3, audit
---

## What happens

Every finding here is a **test or lint that cannot fail for the reason it names**. None is a production defect today. They are filed together because the repair is one discipline — *a guard must fail when the thing it guards is broken* — and because the next person to trust one of these will be trusting a green check that already cannot see the defect.

**A. Docs guards parse a shape the docs do not use.**

- `docsFencedBlock` is anchored to **column 0** (a leading-caret fence pattern under `(?m)`), so only an unindented fence opens a block; an admonition body indented four spaces yields nothing, and `docsRequestLine` requires the whole line to be `METHOD /path`, so a `curl` form is skipped. The anti-vacuity floor is `checked >= 2` against **11** `^GET /api/` examples on the page, so losing 9 of 11 is a pass (`docs_query_examples_test.go:108-111`, `V21-LEG1-S04-01`, P3).
- The operations-runbook guard matches only `https?://…` (`docs_routes_test.go:13-14`, applied per line at `:59`). The docs' table form — `` | Fleet summary | `GET /api/cost-management/v1/...` | `` — has no scheme, so the three scheme-bearing URLs satisfy `checked < 3` while eleven relative paths, including the fleet/savings/container rows, are out of scope (`V21-LEG1-S04-02`, P3).
- The query-spelling golden pins `openapi.json` **to itself**: both sides come from `loadSpellingSpec` (`openapi_query_spellings_test.go:205-234`). The sibling guard compares the spec to `queryvocab`, whose own header says it is a hand-authored over-approximation that may name a key a handler ignores — so the chain never reaches the handler. A refactor that stops reading `engine` keeps every test green (`V21-LEG1-S04-03`, P3).
- `termFamilyByRoute` is checked for set-membership in both directions and for naming a registered `TermProvider`, never for matching the handler's resolution (`openapi_term_family_test.go:190-195`, `V21-LEG1-S04-04`, P3). Its own comment says the map "forces a decision"; a wrong decision is recorded and never refuted.
- `TestGPUSummaryIntegration` asserts `>= 0` on four counts (`handlers_gpu_summary_integration_test.go:75-81`) — true for every value the model can hold, so it distinguishes nothing (`V21-LEG4-S05-01`, P3).

**B. SQL/engine guards validate the schema, not the query.**

- `TestRunbookSQLIdentifiersResolve` unions **every column of every table in the statement** into one `known` set (`runbook_queries_test.go:171-195`), so `wrong_table.col` passes whenever `col` exists on any joined table; it also skips any token for which `tok(` appears anywhere in the block (`isFunctionCall`, `:210`), so a column colliding with a function name is never checked (`V21-LEG1-S11-01`, P3).
- The no-silent-delete scan is `^[ \t]*DELETE[ \t]+FROM[ \t]+([A-Za-z_][A-Za-z0-9_]*)`, case-sensitive, unquoted, single-line (`migration_down_populated_test.go:783`). `delete from t`, `DELETE FROM "t"`, a line-broken `DELETE\nFROM` and `TRUNCATE t` all pass — and the match counter is **discarded** (`_ = checked`, `:817`); the only non-vacuity check counts guards, not matches (`V21-LEG1-S11-02`, P3).
- `TestCompat_NoDeadExportedAliases` is **green today while 12 exported aliases have no engine-qualified reference** — `RecommendQuotas`, `WriteQuotaRecommendations`, the three `*QuotaRecommendationHistory` pairs, `ContainerQuotaAggregate`, `QuotaContainerTerm`, `QuotaContainerEngine`, `GPUDigestRow`. The checker records an identifier that is only the `Sel` of another package's selector: `internal/engine/quota_run.go:27` writes `quota.RecommendQuotas(...)`, which marks `RecommendQuotas` used. Every alias is `name = subpkg.SameName`, so any root-engine caller reaching the sub-package directly grants the alias a free pass — exactly the leftover state each alias is in (`compat_contract_test.go:166-183`, `V21-LEG1-S12-01`, P3, executed).
- The same file's stated goal breaks it: `compat.go:17` says "the long-term goal is to shrink this file to zero (`#1072`)", but `require.NotEmpty(declared)` (`:35`) fails on an empty file and `parser.ParseFile` fails on a deleted one (`:34`, `:58`). The documented end state requires editing the guard (`V21-LEG1-S12-02`, P3).
- `TestCompat_PVCRecTypeLiteralsNotDuplicated` scans exactly one file (`compat.go:57`), while the live duplicates of those four wire values are `internal/api/handlers_pvc_filters.go:25` and `internal/api/queryparams/queryparams.go:467` — the readers where drift would actually take effect (`V21-LEG1-S12-03`, P3, executed).
- The quality writer's `adoption_detected` has no positive persisted assertion: the only fixture requires `false`, the second reads `stability_pct`, and the true cases call the helper without inspecting a row (`quality_test.go:132-150`, `V21-LEG5-API-B-03`, P3).

**C. docsgen guards only see registered blocks.**

- `Generate` builds `paths` **from `blockRegistry`** and calls `os.ReadFile` only inside that loop (`apply.go:345-368`), so a page carrying a `docsgen` marker that nobody registered is never opened — contradicting the registry comment that claims an unlisted marker fails generation. `cmd/docsgen -check`, the byte-compare test and the workflow all stay green while the block drifts (`V21-LEG1-S39-01`, P3, with a reproduction).
- `applyBlock` picks the inline vs block form from **current content** (`strings.Contains(between, "\n")`, `:431`) instead of the rendered output's shape, so one pass on a newline-free region holding a multi-line table writes the inline form and the second pass rewrites it — `-check` reports the just-regenerated page stale (`V21-LEG1-S39-02`, P3, probe at `/tmp/opencode/v21-leg1-s39-idempotency`).
- `TestPluginPageTermRowsMatchRegistry` hardcodes 9 of the 11 registered plugins (`docsgen_test.go:287-297`), omitting `quota` and `cluster-quota` — the only two pages that in fact carry no `| TermProvider |` row (`V21-LEG1-S39-03`, P3).
- Feature-page notification tables (VM 35 rows, quota, idle) are outside every guard: the scan covers only `docs-site/plugin-reference` and only pages mentioning `filter[plugin]` (`:243-272`), so a `Definitions` severity change drifts them silently. Currently in sync — latent (`V21-LEG1-S39-04`, P3).
- `LoadCatalog` takes `area` from the overlay unconditionally (`docsgen.go:137-141`) and `validateGuidance` never compares it to `pluginsOf`, so the one field naming the emitting surface can contradict the code set with no failure (`V21-LEG1-S39-05`, P3).
- `CONTRIBUTING.md:1173-1178` lists the generated block families and omits the six term-block families `render.go:229-300` actually rewrites (60 `term:` markers plus 7 `term-windows` and the rest across 8 pages), so an author hand-edits a generated block (`V21-LEG2-S33-01`, P3).

**D. CI guards with a scope hole.**

- `lint-migrations.sh`'s large-table pattern requires the schema dot **adjacent** to both identifiers (`:50`); `CREATE INDEX … ON public . "node_recommendations"` exits 0 while removing the spaces exits 1 (`V21-LEG5-MISC-01-S37`, P3, executed).
- `docs-drift.yml` neither push nor pull-request paths include `migrations/` (`:5-23`), and `docs.yml` (`:4-21`) excludes migration-only changes too — so a migration that takes a number reserved by a Draft document never runs the drift gate that would report the collision (`V21-LEG5-MISC-02-S37`, P3).
- `000152`'s `RAISE WARNING` reaches only the PostgreSQL **server log**: golang-migrate's postgres driver installs no notice handler and `lib/pq` discards `NoticeResponse` without one (`conn.go:1125-1126`), while `cmd/db.go:75-83` prints only `m.Up()`'s error. The runbook's "watch for the migration's warning" step watches a channel that cannot show it (`V21-LEG1-S22-01`, P3) — the very silence the `DO` block was added to break (`#1077`).
- `migrations/README.md:319-330`'s narrowing-down index omits `000235` (the `window_days` CHECK narrowing down added in the same range), and its coverage pointer names only `migration_down_populated_test.go`, while `000235` is tested elsewhere (`V21-LEG1-S22-03`, P3).

**E. One latent branch with a hardcoded table.**

`AddRBACFilter`'s `ResourceNode` arm hardcodes `gpu_container_digests.node_name` and `clusters.cluster_uuid` (`query_builder.go:90-104`). `#1020` made the node path reachable by contract, but no production caller passes `ResourceNode` today (grep: model callers pass `ResourceContainer`/`ResourceProject`). It fails loud (missing-FROM → 500), not open — recorded because the branch's validity is pinned only by tests that happen to use those two tables (`V21-LEG1-S03-03`, P3).

## Why

Review mechanism: **the guard is the subject**. In each case the guard was written in response to a real regression (the `#1048` URL, the `#846` silent delete, the `#1033` lint branch, the `#1116` catalog), and each inherited a scope assumption that the docs or the code later outgrew. The P3 severity is deliberate: no reader is served a wrong number today. The cost is that the next regression in these areas ships green.

`S12-01` is the one to read first: it is **currently failing its own intent** — 12 dead aliases — while being green, which means the `#1072` cleanup has no instrument.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S04-01` | P3 | `internal/api/middleware/docs_query_examples_test.go:108-111` | floor 2 vs 11 examples; parser sees column-0 fences only |
| `V21-LEG1-S04-02` | P3 | `internal/api/docs_routes_test.go:13-14` | only scheme-bearing URLs checked; 3 of 14 paths |
| `V21-LEG1-S04-03` | P3 | `internal/api/openapi_query_spellings_test.go:205-234` | golden pins the spec to itself |
| `V21-LEG1-S04-04` | P3 | `internal/api/openapi_term_family_test.go:190-195` | family map membership, never the handler |
| `V21-LEG4-S05-01` | P3 | `internal/api/handlers_gpu_summary_integration_test.go:75-81` | four `>= 0` assertions |
| `V21-LEG1-S11-01` | P3 | `internal/engine/runbook_queries_test.go:171-195` | union of all tables' columns; function-call exemption |
| `V21-LEG1-S11-02` | P3 | `internal/engine/migration_down_populated_test.go:783-817` | four DELETE/TRUNCATE shapes unmatched; `_ = checked` |
| `V21-LEG1-S12-01` | P3 | `internal/engine/compat_contract_test.go:166-183` | selector `Sel` marks a same-named alias used |
| `V21-LEG1-S12-02` | P3 | `internal/engine/compat_contract_test.go:33-35` | stated goal (empty file) fails the guard |
| `V21-LEG1-S12-03` | P3 | `internal/engine/compat_contract_test.go:55-83` | scans `compat.go`; duplicates live in `internal/api` |
| `V21-LEG5-API-B-03` | P3 | `internal/engine/quality_test.go:132-150` | no positive `adoption_detected` row |
| `V21-LEG1-S39-01` | P3 | `internal/docsgen/apply.go:345-368` | unregistered marker page never read |
| `V21-LEG1-S39-02` | P3 | `internal/docsgen/apply.go:430-435` | inline/block chosen from current content |
| `V21-LEG1-S39-03` | P3 | `internal/docsgen/docsgen_test.go:287-297` | pages map omits the two violating plugins |
| `V21-LEG1-S39-04` | P3 | `internal/docsgen/docsgen_test.go:243-272` | feature-page code tables outside every guard |
| `V21-LEG1-S39-05` | P3 | `internal/docsgen/docsgen.go:137-141` | overlay `area` never validated against the plugin set |
| `V21-LEG2-S33-01` | P3 | `CONTRIBUTING.md:1173-1178` | generated-block list omits the term families |
| `V21-LEG5-MISC-01-S37` | P3 | `scripts/lint-migrations.sh:38-55` | schema dot must be adjacent |
| `V21-LEG5-MISC-02-S37` | P3 | `.github/workflows/docs-drift.yml:5-23` | migration-only change skips the drift gate |
| `V21-LEG1-S22-01` | P3 | `migrations/000152_normalize_workload_type_lowercase.up.sql:47-54` | `RAISE WARNING` has no channel in `rosocp db migrate up` |
| `V21-LEG1-S22-03` | P3 | `migrations/README.md:319-330` | index omits `000235` |
| `V21-LEG1-S03-03` | P3 | `internal/rbac/query_builder.go:90-104` | node branch hardcodes tables no caller joins |

## Acceptance cases

- [ ] `V21-LEG1-S04-01` — move one example into an indented admonition and the guard fails; the floor is derived from the page, not a constant.
- [ ] `V21-LEG1-S04-02` — a relative `` `GET /api/...` `` in the runbook tables is checked; a re-introduced `#1048` row fails.
- [ ] `V21-LEG1-S04-03` — a handler that stops reading a documented parameter fails a test (the check must reach the handler or its vocabulary source of truth, whichever is generated).
- [ ] `V21-LEG1-S04-04` — pinning `/nodes` to the container family fails.
- [ ] `V21-LEG4-S05-01` — the four counts are asserted against known fixture values.
- [ ] `V21-LEG1-S11-01` — `wrong_table.col` and a column colliding with a function name both fail.
- [ ] `V21-LEG1-S11-02` — each of the four shapes fails the scan, and the test asserts a matched-DELETE count.
- [ ] `V21-LEG1-S12-01` — the 12 aliases are reported dead (or removed); a root-engine `quota.X` must not mark `engine.X` used.
- [ ] `V21-LEG1-S12-02` — an empty or absent `compat.go` passes, so `#1072` can finish.
- [ ] `V21-LEG1-S12-03` — the scan covers the API filter whitelist and the query vocabulary.
- [ ] `V21-LEG5-API-B-03` — writing `adoption_detected=false` for an adopted workload fails.
- [ ] `V21-LEG1-S39-01` — an unregistered marker fails `-check`.
- [ ] `V21-LEG1-S39-02` — two `applyBlock` passes are byte-identical.
- [ ] `V21-LEG1-S39-03` — `quota.md` and `cluster-quota.md` are in the map and fail until they carry the row.
- [ ] `V21-LEG1-S39-04` — a `Definitions` severity change fails a feature-page check, or those tables become generated.
- [ ] `V21-LEG1-S39-05` — an `area` naming a plugin outside `pluginsOf` fails `-check`.
- [ ] `V21-LEG2-S33-01` — the list matches what `render.go` registers (derive it, or generate the paragraph).
- [ ] `V21-LEG5-MISC-01-S37` — the spaced form exits non-zero.
- [ ] `V21-LEG5-MISC-02-S37` — a migration-only PR runs the drift check.
- [ ] `V21-LEG1-S22-01` — the warning reaches the operator's terminal (install a notice handler, or have the migration write a row the command reads, or change the runbook to `psql` + log). Any of the three; the current pair is not a channel.
- [ ] `V21-LEG1-S22-03` — `000235` is listed; the coverage pointer names both test files.
- [ ] `V21-LEG1-S03-03` — either delete the unreachable arm or make the table prefix a parameter, and add a caller-shaped test.

## How to prove closure

```bash
go test ./internal/api/... ./internal/engine/... ./internal/docsgen/... -count=1
make test-short
make docs-generate docs-check-generated docs-lint docs-drift docs-pdf-nav-check
./scripts/lint-migrations.sh migrations/000152_normalize_workload_type_lowercase.up.sql
```

Each case is a mutation check: apply the defect the guard claims to catch and confirm the guard fails **with a message naming that defect** (`docs/agents/adversarial-fixtures.md`). A guard whose failure text is incidental ("read 0 files") has not been fixed.

## Cost

`Cost: none at runtime` — every change here is test, lint, workflow, docs or a docstring. The only runtime surface is `S03-03`, and its fix is a signature change with no caller.

Two carry an authoring cost worth naming: deriving the CSV/docs site lists from the registry (rather than hardcoding) makes those tests fail when a route is added, which is the point but will be felt on the first route add; and generating the CONTRIBUTING paragraph removes a hand-written sentence. Both are cheaper than the class of regression they prevent, but they will surface in a normal PR — say so in the commit rather than surprising a reviewer.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 9 (*the guard is the subject*) and the P3 cluster-2 exception.
- Records: `docs/audit/v21/findings/leg1/S04.jsonl`, `S11.jsonl`, `S12.jsonl`, `S22.jsonl`, `S39.jsonl`, `S03.jsonl`; `leg2/S33.jsonl`; `leg4/S05.jsonl`; `leg5/misc.jsonl`, `leg5/api-b.jsonl`.
- Predecessors to cite, not reopen: `#846` (the silent-delete guard), `#1033` (the lint branch that was dead), `#1048` (the runbook URL), `#1072` (the zero-compat goal this guard blocks), `#1077` (the large-table warning), `#1116` and `#1154` (the generated-block work `S33-01` extends), `#1020` (the node RBAC branch).
