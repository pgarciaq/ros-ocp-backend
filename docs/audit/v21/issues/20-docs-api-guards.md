---
title: Five docs and API guards accept the shape they were written to reject — an indented fence, a schemeless path, a golden that pins the spec to itself, a family map that never reaches the handler, and two counts that cannot be negative (P3)
issue: 1179
labels: bug, correctness, severity/P3, audit
---

## What happens

Five guards under `internal/api/` test a proxy for the fact they name. None is a production defect today. Each is a green check that cannot see the regression it was written for.

**A. The query-example guard reads fences only in column 0.**

`docsFencedBlock` is anchored with ``^``` `` under `(?m)`, so only a fence starting in column 0 opens a block: an admonition body indented four spaces yields nothing. `docsRequestLine` additionally requires the whole trimmed line to be `METHOD /path`, so a `curl` form is skipped. The anti-vacuity floor is `require.GreaterOrEqual(t, checked, 2)` against **11** `^GET /api/` examples on `docs-site/plugin-reference/query-parameters.md`, so losing 9 of 11 is a pass (`internal/api/middleware/docs_query_examples_test.go:108-111`, `V21-LEG1-S04-01`, P3). The page's examples are exactly the ones a docs editor is most likely to move into a list.

**B. The runbook guard matches only absolute URLs.**

`docsHTTPURL` is `https?://[^\s"'`)]+`, applied per line (`internal/api/docs_routes_test.go:13-14`, `:59`). The table form `docs-site/operations/` uses — `` | Fleet summary | `GET /api/cost-management/v1/...` | `` — carries no scheme, so it never matches; the `checked < 3` floor at `:74` is satisfied by three scheme-bearing URLs while eleven relative paths, including the fleet-summary, savings-summary and container-detail rows, are out of scope. The `#1048` defect (a documented URL that resolves only to a parameterised route) can be reintroduced in the rows operators actually copy, with the guard green (`V21-LEG1-S04-02`, P3).

**C. The spelling golden pins the spec to itself.**

`TestOpenAPI_QueryParameterSpellingsArePinned` builds both sides from `loadSpellingSpec` (`internal/api/openapi_query_spellings_test.go:205-234`): the golden records the document's own set, so a spelling change is reviewed but a *wrong* spelling is not detected. The sibling guard compares the spec to `queryvocab`, whose own header says it is a hand-authored over-approximation that may name a key a handler ignores. The chain never reaches the handler: a refactor that stops reading `engine` keeps every test green (`V21-LEG1-S04-03`, P3). The file's comment is honest about being "a golden, not a derivation" — but the guard it feeds is the one the repository relies on for "no undocumented parameter".

**D. The term-family map is never compared to the handler.**

`openapi_term_family_test.go:186-195` checks `termFamilyByRoute` for set-membership in both directions and that each family names a registered `TermProvider`. It never asks whether the handler resolves that family for that route. The map's own comment says it "forces a decision"; a wrong decision is recorded and never refuted, so pinning `/nodes` to the container family would pass (`V21-LEG1-S04-04`, P3).

**E. Two GPU counts cannot be negative.**

`handlers_gpu_summary_integration_test.go:75-78` asserts `resp.MIG.Count`, `resp.Timeslicing.Count`, `resp.TotalGPUsAnalyzed` and `resp.ClustersWithGPUData` are `>= 0` — true for every value the model can hold. The next two lines do assert `> 0` for the last two, so the surviving gap is the pair of counts: a summary that reports 0 MIG triples and 0 timeslicing triples for a seeded cluster passes (`V21-LEG4-S05-01`, P3).

## Why

Review mechanism 2 and 9: **the guard is the subject.** Each was written in response to a real regression — `#1048` is the runbook URL that resolved to a parameterised route — and each inherited a scope assumption the docs or the code later outgrew.

P3 is deliberate: no reader is served a wrong number today, and `A`, `C` and `D` need a docs or contract edit, not a production change. The cost is that the next regression in these areas ships green, on tests whose names claim otherwise.

This is the `internal/api` third of the guard sweep; #1175 was split on 2026-12-09 because its five toolchains cannot be worked in parallel. The engine guards are one sibling issue, docsgen another, migration/CI the fourth.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S04-01` | P3 | `internal/api/middleware/docs_query_examples_test.go:108-111` | fence anchored to column 0; floor 2 against 11 examples |
| `V21-LEG1-S04-02` | P3 | `internal/api/docs_routes_test.go:13-14,74` | scheme-only matcher; floor 3 of 14 paths |
| `V21-LEG1-S04-03` | P3 | `internal/api/openapi_query_spellings_test.go:205-234` | golden pins the spec to itself; vocab is hand-authored |
| `V21-LEG1-S04-04` | P3 | `internal/api/openapi_term_family_test.go:186-195` | family membership, never the handler's resolution |
| `V21-LEG4-S05-01` | P3 | `internal/api/handlers_gpu_summary_integration_test.go:75-78` | `>= 0` on a type that cannot be negative |

## Acceptance cases

- [ ] `V21-LEG1-S04-01` — move one example into an indented admonition and the guard fails; the floor is derived from the page (count the `^GET /api/` lines) rather than the constant `2`.
- [ ] `V21-LEG1-S04-02` — a relative `` `GET /api/...` `` in a runbook table row is checked; re-introducing the `#1048` row fails.
- [ ] `V21-LEG1-S04-03` — a handler that stops reading a documented parameter fails a test. The check must reach either the handler or the generated vocabulary source the handler is written from; a golden over the document cannot.
- [ ] `V21-LEG1-S04-04` — pinning `/nodes` to the container family fails.
- [ ] `V21-LEG4-S05-01` — `MIG.Count` and `Timeslicing.Count` are asserted against the fixture's known triple counts (currently they are the only two of the four left at `>= 0`).

## How to prove closure

```bash
go test ./internal/api/... -count=1
make test-short
```

Every case is a mutation check: apply the defect the guard claims to catch and confirm it fails **with a message naming that defect** (`docs/agents/adversarial-fixtures.md`). A guard whose failure text is incidental ("read 0 files") has not been fixed.

## Cost

`Cost: none at runtime` — five test files, no production code.

One authoring cost worth naming: deriving the floor from the page (rather than a constant) makes the test fail whenever an example is added or removed, which is the point, but it will be felt on the first docs edit that touches an example block. Say so in the commit rather than surprising a reviewer.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 2 (*a guard that cannot fail*) and the P3 cluster-2 exception.
- Records: `docs/audit/v21/findings/leg1/S04.jsonl`; `leg4/S05.jsonl`.
- Predecessors to cite, not reopen: `#1048` (the runbook URL this guard was written for), `#1116` and `#1154` (the generated vocabulary and term-block work the openapi guards sit beside).
- Split from: **#1175** (2026-12-09); siblings are the engine, docsgen and migration/CI guard issues filed with this one.
