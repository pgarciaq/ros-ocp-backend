# Adversarial review V20 — full delta of phase17 (ros-ocp-backend + koku-ui)

**Date:** 2026-11-30
**Reviewers:** three independent models, one lens each — GLM 5.3 (saboteur + contract legs),
DeepSeek-V4.1-Flash-1017 (coverage and refutation legs), GPT-6.2 Sol (independent deep set on eight
risk slices, plus adjudication).
**Verdict:** **CONCERNS — 250 findings; every one read at its decisive line, 20 of them also confirmed
by a read-only probe.**
**Findings:** 13 P1, 79 P2, 158 P3. Filed as **89 issues** (#996–#1084), tracked on #995.
**State of every finding:** verified mechanism, **no fix applied**.

No repository test suite, database, container, cluster, publish, or migration was run for any finding in
this pass. Of the 250 records, **230 are `asserted`** from a code or document read and **20 are
`reproduced`** by a standalone read-only probe outside the work tree — small Go programs (`go run` over
a copied module for the query-builder, money-splitter, weighted-percentile and duplicate-JSON-key
cases), a `formatjs extract` probe plus catalog scans for the koku-ui message findings, a node probe of
the onprem Unleash shim, and the repo's own `scripts/lint-migrations.sh` on `/tmp` fixtures. Fourteen of
the 20 carry `evidence_kind: executed`; the other six are code-path claims whose static probe script
was run. Every probe was read-only: no tracked file modified, no service started. "Verified" in this
document means *read at the line that decides the claim*, and "reproduced" means *a probe showed the
mechanism*, never *observed in a running system*.

The tracker (#995) carries the plan (`docs/plans/v20-full-delta-review.md`), the per-wave filing
records, and the completion report with the issue→claim table. This document is the durable summary.

---

## 1. Scope and exact revisions

| Repository | Branch | Reviewed HEAD | Range | Size |
|---|---|---|---|---|
| ros-ocp-backend | `pgarciaq-rosocp-superpowers-phase17` | `1a5a9e4e` | `9632aa16..1a5a9e4e` | 2,556 non-vendor files · 448,691 `+` |
| koku-ui | `pgarciaq-rosocp-superpowers-phase17` | `a909df3f` | `2b167201..a909df3f` | 620 files · 55,765 `+` |

Excluded from every leg: `vendor/` (4,922 files, 1,633,032 `+` — dependency audit, not a code review)
and `package-lock.json`. The coverage gate measured **3,174 changed files / 500,429 `+`** mapped to the
46 slices with **zero unmapped paths**; `scripts/review/slices.tsv` is first-match-wins, so the mapping
is deterministic.

This is the first **full-delta** pass since the 2026-11-11 branch review (HEAD `3757cc63`, #849,
closed). Every review between then and now was a narrow slice (v17/v18 cluster filter, v19 seven
commits). Two things made a re-read worth its cost: 211 commits and 539 files landed since `3757cc63`,
and five of #849's nine findings were fixed afterwards — a fix is new code, and new code had not been
read adversarially.

### Not in scope

Re-litigating a closed campaign (#780, #833, #849, v17/v18/v19); security certification or penetration
testing; live-cluster incidence or performance claims; repair. This pass files findings. Each fix is
its own issue with its own approval gate.

---

## 2. Method

### 2.1 Slices by subsystem, never by line count

46 slices: 38 `S` slices over ros-ocp-backend (T1 code, T2 contracts, T3 internal prose), 8 `K` slices
over koku-ui. A slice is a unit one reviewer can hold in one head — `internal/api` recommendation
handlers, `internal/engine` correlate, `migrations/`, `openapi.json`, the ADR corpus, the Grafana
ConfigMap, koku-ui exposure lists — not a line budget. Two recorded deviations from the 41-slice plan:
**S38 was added** (scaffolding/compare tooling, `cmd/newplugin` + `cmd/compare`), and **koku-ui needed
8 slices, not 5**.

### 2.2 Legs assigned by independence

| Leg | Model | Lens | Reads first |
|---|---|---|---|
| 1 | GLM 5.3 | **Saboteur** — how does production break | changed lines, then every consumer |
| 2 | GLM 5.3, fresh context | **Contract** — does the artifact still describe the code | migration → ADR § → goldens → implementation |
| 3 | DeepSeek-V4.1-Flash | **Coverage** — enumeration and drift, not judgment | inventory + greps, then targeted reads |
| 3b | DeepSeek-V4.1-Flash, fresh context | **Refutation** — "this finding is wrong, here is why" | the claim and its file only |
| 4 | GPT-6.2 Sol | **Independent depth** on eight risk slices + adjudication | diff-first, then callers |

Anti-anchoring was binding: legs 1–3 were forbidden to open `docs/audit/`; leg 4's independent task
received no prior report and no leg 1–3 output; the adjudication task received only the claim, its file
and its line — never the producing leg's reasoning or model name.

Model assignment followed independence, not availability: the session model (DeepSeek) was given the
coverage and refutation legs precisely because its blind spots correlate with the author's, and
agreement from a correlated model is close to no evidence. Enumeration, drift, dead code, duplicates and
parity are where correlated priors do not matter.

### 2.3 Dedupe by claim, never by vote

`scripts/review/merge_findings.py` merges by (file, ±5 lines, normalized claim). Result: **250 groups
from 250 candidates**, of which **0 were found by two or more legs** and **0 contested**. That is not a
signal of consensus — it is a consequence of disjoint slices, and it is stated here so nobody reads the
absence of a section as agreement. Cross-leg agreement is reported by **mechanism family** instead (e.g.
an identity key that omits `workload_type` appears in #1068's adoption fan-out, #1071's tag match and
#1082's compare join; a `DO UPDATE`→`DO NOTHING` blind test appears in #1007 and #1061).

### 2.4 Refutation before filing

The whole P2 pool (79 claims) went through four refutation legs — 3b-1 API (19), 3b-2 engine/ingest
(22), 3b-3 koku-ui (16), 3b-4 deploy/migrations/docs (19). Each refuter got the claim, its file and its
mechanism, nothing else; every verdict required reading the deciding code. Result: **1 refutation in 76
claims, 4 corrections** (§4).

---

## 3. Results

| Leg | Findings | P1 | P2 | P3 |
|---|---|---|---|---|
| 1 (saboteur) | 178 | 12 | 64 | 102 |
| 2 (contract) | 48 | 1 | 13 | 34 |
| 3 (coverage) | 24 | 0 | 2 | 22 |
| **total** | **250** | **13** | **79** | **158** |

koku-ui carries 43 of the 250 (4 P1, 16 P2, 23 P3) — a much higher P1 density than the backend delta,
because the UI's defects are user-visible by construction (a 400 on a sort click replaces the page).

Slice concentration: S31 (docs-site operations/testing/plugin-reference) 13, S01 (API list/detail
handlers) 12, S22 (migrations) 11, S13 (model + SQL builders) 10, S35 (internal prose) 10, K2
(optimizations tables) 9, S05 (API integration tests) 9. All 46 slices produced findings; none was a
rubber stamp, and the per-slice read logs record what was opened and found **fine**, not only what
failed.

### 3.1 The 13 P1 claims (9 issues)

| Issue | Claim |
|---|---|
| #996 | Container/namespace variation sorts drop rows the count still keeps (LEFT JOIN behaves as inner join on the sort predicate; the count query never receives it) |
| #997 | `exclude[term]` returns only the excluded term — identifier negation applied backwards |
| #998 | Quota recommendations ignore `openshift.project` grants: a project-scoped role reads every namespace's quota |
| #999 | VM ingest silently discards every row: operator emits float strings, parser requires ints |
| #1000 | Effective-rates cache key omits the date window; a reship poisons the 30-day fetch |
| #1001 | A partial snapshot-settings PUT permanently pins `cost_per_gib_month` at the `0.05` default |
| #1002 | GPU time-slicing `total_node_savings` multiplies per-GPU savings by candidate count |
| #1003 | Five UI `order_by` keys misspell the backend allowlist; a column click 400s and replaces the list |
| #1004 | PVC drill-down 400s: `filter[term]` is not in the `/pvcs/detail` vocabulary, so a normal list→detail click always fails |

Plus one conditional P1 on #994: `V20-LEG1-K5-01` — the cloud federated build does not expose ten
modules the HCCM host consumes, so the affected surfaces render "Error loading component". It stays a
question because whether the cloud pair is served is unverified; on-prem is complete.

Two P1 candidates were refuted or regraded on read (§4), which is the refutation layer doing its job:
the granting of P1 must survive someone trying to kill it.

---

## 4. Adjudication

`docs/audit/v20/adjudications.md` is the full ledger (every verdict, with the lines read). The four
things that changed the review's conclusions:

**One refutation.** `V20-LEG2-S33-01` (stale migration ceilings) was refuted **on outcome**: the
CHANGELOG paragraph names no command, and the runbook step it points at runs `migrate -path migrations/
up`, which `cmd/db.go` implements as `m.Up()` with no target version; `deploy/` pins none. Following the
documented steps lands on 000227, so no operator reaches a short schema by following the docs. The
author's own P2 escalation was withdrawn; the residual — docs stating a ceiling 87–93 migrations behind
head, so a *correct* upgrade reads as failed — is filed P3 (#1055). Recorded as
`V20-LEG3B-S33-01-R`.

**Four corrections** (each is in the filed text, not in a footnote):

| Claim | The leg said | Read at the line |
|---|---|---|
| `S01-02` VM savings cursor (#1022) | "dollars vs cents" | **Worse**: pgx describes the statement, learns `int8`, and narrows the `float64` through `Int64Value()`. A `[5000, 2000]` page stores `20.0`; page 2 seeks `< 20` **cents**. Two orders of magnitude, not two units |
| `S03-01` node-only grants (#1020) | node **and project**-only roles read org-wide | **Narrower**: `AddRBACFilter` and `ApplyNativeRBAC` both scope a project-only grant. Only a node-only grant reads the org |
| `S22-02..07` unguarded downs (#1046) | recovery is `force <file number>` | **Dirty version is the down file's target** — recovery is `force 65` after a failed `000065`-down. Dirty targets: 64/67/128/199/201/44 |
| `K2-07` breakdown toolbar (#1035) | the Optimize-for/Type control is inert | **Scoped**: the page-level control is inert, but the Containers card's own toolbar still renders and mutates the shared query |

**Two P2→P3 regrades**, both recorded so the demotion is not silent: `S25-02` (`Expl.DataDays` reports a
container count in a field named for days — the explanation is wrong, the amount is not) and `S26-02`
(`managed_by` follows Go map order when two managed-tool labels match — the label varies, no amount
does). One P1→P2 downgrade: `S23-01` (plugin ingest hooks never fire — the data work is duplicated in
the pipeline, so what is lost is the HCP tripwire telemetry, an observability blind spot; filed #1083).

**Two P1 downgrades by the same reasoning**: `S14-01`/`S14-02` (deleting the org predicate leaves the
test green) are *test-gap* P2s, because the production predicate is present. They are recorded on #1054
with the two isolation guards that issue already fixes.

---

## 5. Filing — 250 claims, 89 issues, zero unaccounted

Grouping convention: one issue per **fix unit** — same file and same class share an issue, distinct
pages/files get their own.

| Severity | Claims | Issues | Ranges |
|---|---|---|---|
| P1 | 13 | 9 | #996–#1004 |
| P2 | 79 | 51 | #1005–#1054, #1083 |
| P3 | 158 | 29 | #1055–#1082, #1084 |
| **total** | **250** | **89** | 12 claims comment-only; 3 shape the issue they sit in |

The accounting is machine-checked, not asserted: a scan extracts every `V20-*` claim id (including
`…`-ranges) from all issue bodies and comments, diffs it against `merge.md`'s 250 rows, and reports
**250 accounted, 0 missing** at 13/79/158. The per-claim index is `docs/audit/v20/coverage.md`, and
`scripts/review/coverage.py` regenerates it and fails when a claim is missing. The gate deliberately
ignores the tracker's own body — #995 quotes `V20-LEG1-S09-01` as a schema example, and the first
pass counted that quotation as a filing; excluding it surfaced that claim as unfiled, and it is now
**#1084**. **Twelve** claims are recorded only in a comment and **three** shape the body of an issue
other than their own (`S03-01` → #1020, `S23-01` → #1083 at P2, `S33-01` → #1055) — each with its
reason on #995 (refuted, conditional, regraded, downgraded, or the same fix unit as an existing
issue).

Each issue follows one shape: **Symptom** (observable), **Mechanism** (pinned head, file:line),
**Fix shape** (with acceptance and an explicit non-goal), **Provenance** (the claim ids, and whether the
row was verified by read or asserted from the slice leg). The asserted rows name the check the
implementing change must run first — the honest limit, written into the artifact rather than the
release note.

---

## 6. What this pass does not attest

- **No live behaviour.** Nothing here was observed in a running API, processor, cluster or browser. A
  claim of the form "the request 400s" is a statement about the code path plus the allowlist it
  consults, not about a captured response.
- **No reproduction of a money-scale outcome on real data.** The P1s about savings, effective rates and
  snapshot pricing are read from the write and read paths; no database was seeded.
- **No dependency audit.** `vendor/` is excluded. A vulnerability in a vendored module is out of scope,
  and govulncheck remains the tool for it.
- **No claim about the cloud deployment.** The one cloud-facing P1 (#994 family) is filed as a question
  precisely because whether the affected pair is served was not verified.
- **Correlated-model risk is reduced, not eliminated.** The coverage and refutation legs ran on the same
  model as the session author, and the author performed the final read of the leg claims when filing.
  The independent deep set (leg 4) and the separate contract leg are the counterweight; they do not
  make the author's own reads independent.
- **Severity is judgement.** The bar used: "wrong money persisted" is P1; a broken-but-scoped response
  is P2; a mechanism that needs an operator to invent a step, or that costs accuracy in a label or a
  doc, is P3. Where a call was close it is argued in the adjudication ledger.

---

## 7. Residual and next steps

- **Nothing is closed.** 89 open issues, unassigned, labelled `bug` + `severity/*` + `audit` (plus
  `epic:*`, `security`, `native-engine`, `ingestion` where the surface calls for it). The V20 tracker
  #995 stays open until the P1 set is dispositioned.
- **Review artifacts** are `docs/audit/v20/` (per-slice read logs, per-leg findings JSONL, the 250-row
  merge table, the four refutation logs, the adjudication ledger, `coverage.md`) and
  `docs/plans/v20-full-delta-review.md`. Tooling is committed as `8f3b8e7f` (slices, validator, merge)
  and `c0f9a9c6` (the coverage gate); the artifacts and this document are committed together.
- **#994 remains the open question** and should be resolved before the next koku-ui rebase: the
  expose/consumption lists disagree in both directions, so the fix is one generated list checked from the
  consuming side, not two hand-kept lists kept in sync.
- **Next campaign input**: the issue set is now the branch's defect inventory. A fix should land with the
  regression test its issue specifies, mutation-checked per `docs/agents/adversarial-fixtures.md`, and the
  five P1s are the ones where a wrong number reaches a customer.
