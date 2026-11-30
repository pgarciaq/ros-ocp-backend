# V20 full-delta adversarial review of phase17 — plan

**Status: plan only. Nothing dispatched, nothing committed, no branch touched.**
This body is the reviewed plan. On approval it is committed byte-identical to
`docs/plans/v20-full-delta-review.md`, and this issue becomes the campaign tracker.

**Goal:** the first multi-model, full-delta adversarial pass over the phase17
branch in ros-ocp-backend and koku-ui, producing verified findings with a
disposition for every candidate and per-finding issues for anything P1/P2.

---

## 1. Why a new campaign — and what it is not

The last **full-delta** pass over this branch was the 2026-11-11 integration
review (GPT-6.1 Sol, single model, one context):
`docs/audit/branch-review-phase17-2026-11-11.md`, 9 findings, tracked in #849,
CLOSED 2026-11-14.

Every review since has been a **narrow slice**:

| Campaign | Scope | Result |
|---|---|---|
| v17 / v18 | batch H / batch G (cluster filter) | #951–#956 |
| v19 (2026-11-27) | 7 commits of cluster-filter work @ `6b78a7b0` | #972, #973 |

None of them re-read the branch. Three things make a second full-delta pass
worth its (mostly free) cost:

1. **211 commits, 539 files, 44,386 insertions** have landed since the reviewed
   HEAD `3757cc63`. No full-delta review has seen any of them.
2. **The fixes are unreviewed.** Five of #849's nine findings were dispositioned
   after that pass. A fix is new code, and new code has never been read
   adversarially.
3. **Independence.** The Nov-11 pass was one model with one reading order. Two
   of the three models available now were not in it, and the paid leg is a
   different model from the one that ran it.

### Not in scope

- Re-litigating a closed campaign (#780 v15, #833 v16, #849 branch review,
  v17/v18/v19). A V20 finding may reference a closed finding **only** if it
  shows the code changed after that close, or that the fix is itself the defect
  — and then it must cite the fix commit.
- Security certification, penetration testing (#178), or a formal review cadence
  (#177).
- Live-cluster incidence, exploitation, or performance claims.
- **Repair.** This pass files findings. It fixes nothing. Each fix is its own
  issue with its own approval gate.

---

## 2. Pinned revisions (measured, not assumed)

| Repository | Branch | Reviewed HEAD | Range | Size |
|---|---|---|---|---|
| ros-ocp-backend | `pgarciaq-rosocp-superpowers-phase17` | `1a5a9e4e` | `9632aa16..1a5a9e4e` | 2,556 non-vendor files · 448,691 `+` |
| koku-ui | `pgarciaq-rosocp-superpowers-phase17` | `a909df3f3` | `2b167201..a909df3f3` | 620 files · 55,765 `+` |

Excluded from every leg: `vendor/` (4,922 files, 1,633,032 `+` — 74% of all
changed bytes; a dependency audit, not an adversarial review) and
`package-lock.json`.

A branch-name reference is not acceptable for any leg. Every leg receives the
two SHAs above and must cite them in its output.

---

## 3. Depth tiers

| Tier | Content | Lines | Depth |
|---|---|---|---|
| T1 code | `internal/`, `librobne/`, `cmd/`, `migrations/` | 246,816 (1,697 files) | **Deep** — full read of changed regions plus callers |
| T2 contracts | `openapi.json`, `docs-site/`, `docs/adr/`, derived pages | 86,450 | **As contracts** — does the artifact still describe the code? |
| T3 internal prose | `docs/plans`, `docs/audit`, `docs/archive`, `docs/operations`, dashboards | 109,204 | **Drift only**, sampled by mechanism |

Tests are 130,144 of the T1 lines (29%). They are in scope: a test that cannot
fail is a finding, and `docs/agents/adversarial-fixtures.md` defines what
"cannot fail" means here.

---

## 4. Slices — 41, sliced by subsystem, never by line count

A slice is a coherent unit a reviewer can hold in one head. Line counts are
measured from `git diff --numstat` over the pinned range.

### T1 code (28 slices)

| # | Area | ≈ lines | # | Area | ≈ lines |
|---|---|---|---|---|---|
| S01 | `internal/api` recommendation handlers (list, detail, nodes) | 18,000 | S15 | `cmd/robne` recommend + output | 9,000 |
| S02 | `internal/api` query layer: native list keys, allowlist, splitter, utils | 12,000 | S16 | `cmd/robne` pg/serve + tests | 7,000 |
| S03 | `internal/api` auth, RBAC, tenant scoping | 6,000 | S17 | `internal/ingestion` CSV + digest upserts | 10,000 |
| S04 | `internal/api` OpenAPI contract tests + docs handlers | 8,000 | S18 | `internal/ingestion` tests | 5,000 |
| S05 | `internal/api` integration tests (handlers, node recs, HCP) | 10,000 | S19 | `librobne/csv` | 9,934 |
| S06 | `internal/api` business-hours settings, cost groups, dashboards | 8,000 | S20 | `internal/services` | 7,520 |
| S07 | `internal/api` remainder: tags, metrics, health, async jobs | 8,000 | S21 | `librobne/vm` | 7,155 |
| S08 | `internal/engine` core math | 12,000 | S22 | `migrations/` (414 files) | 6,221 |
| S09 | `internal/engine` correlate + sleep (BH veto) | 11,000 | S23 | `internal/plugins` + `internal/plugin` | 5,371 |
| S10 | `internal/engine` VM, GPU, quota | 10,000 | S24 | `librobne` recommendation core: advisory, types, engine, hcp, quota | 11,554 |
| S11 | `internal/engine` tests and fixtures | 10,000 | S25 | `librobne` input: node, gpu, container, pvc, namespace, topology | 8,904 |
| S12 | `internal/engine` compat/legacy + types | 4,000 | S26 | `librobne` persistence + fixed point: pgdigest, pgrec, digest, snapshot, fixedpoint | 5,906 |
| S13 | `internal/model` native model + SQL builders | 13,000 | S27 | Server subsystems: reship, costdata, kafka, notifications, db, cache, metrics, utils, testutil | 14,010 |
| S14 | `internal/model` tests | 5,000 | S28 | Scheduling/config: bhschedule ×2, config, tags, money, rbac, costgroups, clustercache | 6,000 |

### T2 contracts (5)

| # | Area | ≈ lines |
|---|---|---|
| S29 | `openapi.json` | 11,067 |
| S30 | `docs-site/architecture` + `docs-site/features` | 25,050 |
| S31 | `docs-site/operations`, `testing`, `plugin-reference`, `planned-features`, `changelog` | 17,466 |
| S32 | `docs/adr/` corpus (352 files) — decision-index consistency | 19,496 |
| S33 | Derived pages: `docs-site/contributing.md`, `docs-site/changelog.md`, root `CHANGELOG.md`/`CONTRIBUTING.md` | 9,476 |

### T3 internal prose (3)

| # | Area | ≈ lines |
|---|---|---|
| S34 | `docs/plans` + `docs/superpowers` + `docs/archive` | 41,564 |
| S35 | `docs/audit` + `docs/operations` + `docs/performance` + `docs/design` + `docs/features` + `docs/architecture` | 33,000 |
| S36 | `dashboards/grafana-*.configmap.yaml` | 3,994 |

### koku-ui (5)

| # | Area | ≈ lines |
|---|---|---|
| K1 | `apps/koku-ui-ros/src/api/ros` | 1,062 |
| K2 | Optimizations routes: tables, HCP table, breakdowns (vm, gpuMig) | 6,000 |
| K3 | Quality dashboard + decay settings | 1,500 |
| K4 | `locales/*.json` + `src/locales/messages.ts` — key/placeholder integrity, not prose | 6,200 |
| K5 | Exposure lists (`fec.modules.js`, `webpack-onprem.config.ts`) + `deploy/frontend.yaml` | 500 |

---

## 5. Legs — assigned by independence, not by availability

| Leg | Model | Lens | Reads first | Slices | Cost |
|---|---|---|---|---|---|
| 1 | `enmaas/rits/zai-org/glm-5-3#high` | **Saboteur** — how does production break | changed lines, then every `grep` consumer | S01–S28 | $0 |
| 2 | same, **fresh context** | **New Hire + contract** — does the contract describe the code | migration → ADR § → goldens → implementation | S01, S02, S03, S13, S17, S22, S29, S30, S32, S33, K1, K5 | $0 |
| 3 | `enmaas/rits/deepseek-ai/DeepSeek-V4.1-Flash-1017#high` | **Coverage** — enumeration and drift, not judgment | inventory + greps, then targeted reads | S34, S35, S36, K4 + 4 machine sweeps | $0 |
| 3b | same, **fresh context** | **Refutation** — "this finding is wrong, here is why" | the claim and its file only | all candidates, ≤6 per agent | $0 |
| 4 | `openrouter/openai/gpt-6.2-sol#high` | **Verification + independent depth** | diff-first, then callers | 8 risk slices + adjudication | ~$25–30 |

**Leg 4's independent deep set** (chosen for severity of failure, not size): S03
auth/RBAC/tenant scope, S09 sleep veto, S13 SQL builders, S22 migrations, S17
upserts, S02 list keys, S29 OpenAPI, K5 exposure parity.

### Anti-anchoring rules (binding on every leg)

- Legs 1–3 are **forbidden to open `docs/audit/`**. Prior reports anchor a
  reviewer into the previous pass's mental model; that is the failure mode this
  campaign exists to avoid.
- Leg 4's independent deep task receives **no** prior report and **no** leg 1–3
  output.
- Leg 4's adjudication task receives **only** the claim, file and line — never
  the producing leg's reasoning, and never the producing leg's model name.

### Why DeepSeek is the coverage leg, not a third judge

DeepSeek V4.1 Flash 1017 is the model running the session that will execute this
plan. Its blind spots correlate with the author's, so its agreement on work this
lineage wrote is close to no evidence. Enumeration, drift, dead code, duplicate
helpers and parity are where correlated priors do not matter and tirelessness
does.

---

## 6. Output contract — machine-checked, not prose

Each leg writes, per slice:

- `docs/audit/v20/slices/<leg>/<slice>.md` — **read log**: what was opened, what
  was probed, and explicitly what was found to be fine. This is the
  anti-rubber-stamp artifact. A slice with no findings is legitimate; a slice
  with no read log is not.
- `docs/audit/v20/findings/<leg>/<slice>.jsonl` — one finding per line:

```json
{"id":"V20-LEG1-S09-01","slice":"S09","leg":"leg1","model":"glm-5-3","lens":"saboteur",
 "severity":"P2","title":"…","file":"internal/engine/correlate/sleep.go","line_start":214,"line_end":243,
 "claim":"When <condition>, <observable wrong outcome>","mechanism":"why the code produces it",
 "evidence_kind":"code-path","reproduction":"command or probe that shows it",
 "verification":"asserted","supersedes":null}
```

`evidence_kind` ∈ `code-path | executed | doc-only`. `verification` ∈
`asserted | reproduced`. A finding claiming `reproduced` without a runnable
reproduction is rejected by the validator.

### Task 0 — tooling, before any dispatch

| File | Responsibility |
|---|---|
| `scripts/review/slices.tsv` | the 41 slices: id, repo, path globs |
| `scripts/review/slice_diff.sh <slice-id>` | emits the pinned diff for one slice; fails if the range is not the pinned range |
| `scripts/review/validate_findings.py <file>` | schema, enum, file-exists, line-in-range, `reproduced`-requires-reproduction |
| `scripts/review/merge_findings.py <dir>` | dedupe by (file, ±5 lines, normalized claim); emits `docs/audit/v20/merge.md` |

Built test-first against a hand-written fixture: one valid finding, one with a
line outside the file, one claiming `reproduced` with no reproduction. Each must
behave as specified before any leg is dispatched. No leg invents its own format.

---

## 7. Adjudication and filing

1. `merge_findings.py` produces three buckets per claim: **found by ≥2 legs**,
   **found once**, **contested** (one leg's finding, another leg's refutation).
2. Leg 3b refutes every candidate with a fresh context.
3. Leg 4 adjudicates survivors against the code. Adjudication is a code read or
   an executed probe — never a preference between models, and never a vote.
4. I re-verify every P1/P2 myself before filing. Severity bar: P2 needs
   demonstrated user impact; `security` needs confidentiality or integrity
   impact, not auth-path proximity.
5. Filing: one issue per verified P1/P2, labels per the existing scheme; P3
   batched by mechanism, one issue per mechanism, not per instance.
6. No finding is filed before step 4 completes.

**Counting trap, stated up front:** three models agreeing is not three pieces of
evidence when two share priors with each other and with the author. Dedupe by
claim, not by vote.

---

## 8. Budget and guardrails

| Item | Plan |
|---|---|
| Paid spend | Leg 4 only. Expected $25–30, hard cap **$60** |
| Kill switch | Stop and report if cumulative Sol spend passes $60, or if one slice passes $8 |
| Free legs | $0. Throttled by EnMaaS concurrency, not by price |
| Session count | ≈76 (`28 + 12 + 8 + 8 + 8 + ~12`) |
| Slice size | ~110k tokens of content so the conversation stays under the 272k price tier |
| Turn cap | 25 per slice; a leg that hits it reports partial coverage rather than looping |

Measured anchor: one full pass over the 6.3M-token non-vendor diff at list price
is $12.56. The paid legs are verification, not breadth — breadth is free.

---

## 9. Safety rules (binding)

- **Read-only.** No writes to tracked files, no commits, no `git stash`, no
  branch changes. Legs emit only their two output files.
- **No `go test`, no containers, no `make test`.** The mutation procedure
  stashes and edits the same files; two agents doing it concurrently corrupt the
  working tree and each other's results, and the testcontainer keyring budget
  (#902) is shared. Legs may cite the existing mutation table; new mutation
  checks are run by me, one at a time, afterwards.
- **No cluster access** from any leg. No `oc`, no sshuttle, no live probes
  against the lab beyond the read-only bench queries I run myself.
- Any leg that cannot complete a slice says so; it does not pad.

---

## 10. Acceptance criteria (the close gate)

- [ ] Task 0 tooling exists and passes its fixture tests
- [ ] All 41 slices have a read log, including slices with zero findings
- [ ] `validate_findings.py` exits 0 on every findings file
- [ ] Every candidate has an adjudication row: verified / refuted / asserted-unverified-with-next-step
- [ ] `merge.md` lists the ≥2-leg claims and the contested ones
- [ ] Report committed at `docs/audit/adversarial-review-v20-2026-11-30.md`, with the reviewed SHAs and per-leg coverage
- [ ] Every verified P1/P2 has its own issue; P3 batched by mechanism
- [ ] No finding restates a closed finding without citing code changed since that close
- [ ] Tracker table distinguishes **verified** from **asserted**, naming the check behind each verified claim
- [ ] A "nothing found" verdict is acceptable **only** with the read logs and probes that evidence the negative

---

## 11. Decisions baked in — review these

| # | Decision | Why | Alternative |
|---|---|---|---|
| D1 | Slice by subsystem (41), not by line count | Reviewer coherence; callers stay with callees | ~58 arbitrary 11k-line chunks |
| D2 | Exclude `vendor/` | 74% of bytes; generated third-party code | Include it and add ~$45 of noise |
| D3 | Include koku-ui (5 slices) | Never covered by any full-delta pass | ros-ocp-backend only |
| D4 | Findings only, no repair in this campaign | Keeps the review independent of the fix; each fix keeps its own gate | Fix-as-you-go |
| D5 | DeepSeek = coverage/refutation, not judgment | Shares priors with the author | Three equal judges |
| D6 | Sol cap $60 of the $180 | Verification is the only thing money buys here | Uncapped, or skip paid legs |
| D7 | P3 batched by mechanism | Avoids a backlog of one-line issues | One issue per instance |
| D8 | Legs forbidden to read `docs/audit/` | Anti-anchoring — the failure mode of sequential review | Sequentially-informed passes |

**Open question for you:** T3 (109,204 lines of internal prose) is scoped to
drift only. If you want the plan corpus (`docs/plans`, 71 files) read properly
rather than sampled, say so — it is free, it is just more wall clock.

---

## 12. What happens on approval

1. Commit the tooling and this plan (`docs/plans/v20-full-delta-review.md`).
2. Dispatch legs 1–3 in parallel against the pinned SHAs.
3. Leg 3b on their candidates; leg 4's independent deep in parallel with 3b.
4. Adjudicate, verify, file, write the report, and update this tracker with the
   verified/asserted table.

No step of this plan touches a branch, a cluster, or an existing issue body.
