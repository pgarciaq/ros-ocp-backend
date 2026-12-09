# V21 phase17 polish review — plan

**Status: plan only. Nothing dispatched, nothing committed, no branch touched.**
On approval this is committed byte-identical and the campaign gets its tracker
issue. Findings only: this plan fixes nothing (repair is a separate track, §13).

**Goal:** polish phase17 before phase18 — bugs, incoherencies, inconsistencies
and gaps, in **ros-ocp-backend first**, with other repositories read only at the
ROS boundary. Two tiers: the delta since V20 and V20's own remediation (decisive,
must land before #944), then an independent full-tree pass by a lineup that has
never read the tree (catches what V20's lineup missed).

---

## 1. Why this shape — and the correction to the first proposal

My first recommendation sized the review against the budget and argued a
full-tree pass was unaffordable. **That was wrong**, and V20's own plan says so:
one full pass over the 6.3M-token non-vendor diff at list price is **$12.56**
(`docs/plans/v20-full-delta-review.md:239`). At $100 the money does not decide
the scope; **wall clock does**. So the plan buys both, in an order that pays off
if it has to stop early:

| Tier | Target | Why it comes first |
|---|---|---|
| **A** | the delta since V20 + all 89 closed findings' fixes | The delta *is* the remediation: 75 of V20's issue numbers appear in 162 commits. That code has never been read adversarially, and #944 replays it onto upstream next week — a defect here gets carried forward, not fixed |
| **B** | the full non-vendor tree, restricted to T1 code + T2 contracts | Independent lineage: neither Gemini 4 model has read any of it. This is the only arm that can find what V20's three-model lineup missed |

Tier A is small enough to be decisive (§3) and is the part the rebase depends on.
Tier B is the completeness arm your "polish phase17" goal actually asks for.

### Not in scope

- **Full audits of other repositories.** koku, koku-metrics-operator and nise are
  read only where they produce or consume ros-ocp-backend's inputs and outputs
  (§2.3). Their own backlogs are not this campaign.
- Re-litigating a closed campaign (#780, #833, #849, v15–v20). A V21 finding may
  cite a closed one **only** with a line that changed since that close, and then
  it cites the fix commit.
- Security certification, penetration testing (#178), live-cluster incidence,
  exploitation, or performance claims (those belong in `docs/performance/`).
- The rebase itself (#944) and repair (§13).

---

## 2. Scope

### 2.1 Pinned revisions (measured, not assumed)

| Repository | Branch | Reviewed HEAD | Range | Size |
|---|---|---|---|---|
| ros-ocp-backend | `pgarciaq-rosocp-superpowers-phase17` | `4b9ef1f2` | `1a5a9e4e..4b9ef1f2` | 162 commits · 1,014 files · +71,121 / −28,688 |
| koku-ui (ROS-consumed paths only) | `pgarciaq-rosocp-superpowers-phase17` | `f1efa6d0` | `a909df3f..f1efa6d0` | 26 commits · 195 files · +8,800 / −5,348, of which **157 files / +7,429 are under `apps/koku-ui-ros/`, `routes/optimizations/` or `api/ros/`** |

Excluded from every leg, with the reason recorded:

| Path | Churn | Why excluded |
|---|---|---|
| `vendor/` | 21,842 (133 files) | third-party; a dependency audit, not a code review |
| `docs/audit/` | 10,172 (108 files) | V20's own output — it is this campaign's input, not its target |
| `CHANGELOG.md`, `docs-site/changelog.md` | 3,252 | derived/generated prose; reviewed as contracts in S33 only |
| koku-ui `other` 38 files | 1,371 / −1,105 | not ROS-consumed; out of scope unless a path also serves ROS |

A branch name is not acceptable for any leg. Every leg cites the two SHAs.

### 2.2 Tier A size

Real code churn in the delta, after the exclusions: **≈27k additions**, dominated
by `internal/api` (15.9k churn / 139 files), `internal/engine` (7.1k / 94),
`internal/model` (3.6k / 44), `internal/ingestion` (2.2k / 31), plus
`internal/config` (1.2k), `internal/services` (1.2k), `cmd/` (1.7k),
`librobne/` (1.8k), `migrations/`, `internal/docsgen` (1.5k) and `scripts/review`
(1.3k). `openapi.json` (+12,235, one file) is a **contract** read — diff and
schema table, not prose.

### 2.3 The ROS boundary rule for other repositories

Read only where our code's assumptions depend on the other side:

| Repository | Read when | Concretely |
|---|---|---|
| koku | it produces our inputs | `masu/processor/ros_tag_sync.py`, effective_rates payload shape, gpu-hours column, the reship path — the producer side of contracts our `internal/ingestion` and `internal/model` consume |
| koku-metrics-operator | it writes to our Kafka topics | the `ros:` query set and the CSV columns our parser expects |
| nise | fixtures only | if a V21 finding's reproduction needs the fixture shape |
| koku-ui | always, but only ROS surfaces | the 157-file subset in §2.1 |

Reading these is **one boundary leg** (§6, leg 2b), not four audits.

---

## 3. The fix leg — all 89 findings, including the 14 without a delta commit

V20 filed 250 findings as 89 issues (#996–#1084); **all 89 are closed today**.
75 of those issue numbers appear in commit messages inside the pinned range. The
remaining ~14 fixes either landed before V20's HEAD `1a5a9e4e` or are referenced
only in their issue thread — so the register must be rebuilt from the issue
comments, not from `git log` alone.

For each of the 89 the leg records one disposition:

| Disposition | Meaning |
|---|---|
| `complete` | the mechanism in the finding's claim is closed; the cited line no longer produces it |
| `partial` | closed on the named path, still reachable on another (record the other path) |
| `bypassed` | the fix is present but a caller reaches the old behaviour |
| `reverted` | the fix is gone |
| `no-fix-found` | the issue closed without a code change — acceptable only if the close comment says why (duplicate, accepted risk, upstream) |

And, for every `complete`/`partial`, whether the accompanying test **fails
pre-fix for the named mechanism** (the repo's mutation rule,
`docs/agents/adversarial-fixtures.md`). A remediation test that passes before the
fix is a finding of its own — that is how "asserted, not verified" ships.

---

## 4. Depth tiers

| Tier | Content | Depth |
|---|---|---|
| T1 code | `internal/`, `librobne/`, `cmd/`, `migrations/`, `scripts/` | **Deep** — changed regions plus callers |
| T2 contracts | `openapi.json`, `docs-site/`, `docs/adr/`, derived pages, `CHANGELOG.md` | **As contracts** — does the artifact still describe the code |
| T3 internal prose | `docs/plans`, `docs/audit`, `docs/operations`, `docs/archive`, dashboards | **Drift only**, sampled by mechanism (Tier B only) |

Tests are in scope: a test that cannot fail is a finding.

---

## 5. Slices

**Tier A** — generated, not hand-listed: intersect the pinned changed-file set
with V20's `scripts/review/slices.tsv` globs, then add globs for paths V20 had no
slice for (`cmd/compare`, `internal/docsgen`, `librobne/tags`, `scripts/review`).
Output `scripts/review/slices-v21.tsv`, first-match-wins, with a gate that
**every changed file maps to exactly one slice** (V20 measured zero unmapped; V21
asserts the same number, it does not assume it). Estimated 14–16 slices.

**Tier B** — reuse V20's 41-slice map unchanged (`S01–S36`, `K1–K5`), so the
result is comparable to V20 slice by slice. Scope: **S01–S33 + K1–K5 (38)** —
decided 2026-12-09. T3 (S34–S36) is sampled by mechanism only, because 109k
lines of internal prose is the lowest-yield reading in the tree and you asked for
bugs, incoherencies and gaps rather than prose polish.

---

## 6. Legs and models

| Leg | Model (exact id) | Lens | Tier | Cost |
|---|---|---|---|---|
| 1 | `enmaas/rits/zai-org/glm-5-3` | **Saboteur** — how does production break: adversarial input, failure path, concurrency | A | $0 |
| 2 | `enmaas/rits/zai-org/glm-5-3` (fresh context) | **Contract/coherence** — openapi ↔ handlers ↔ cheatsheet ↔ docs-site ↔ ADR; does the artifact still describe the code | A + T2 | $0 |
| 2b | same, fresh context | **Boundary** — the producer/consumer sides in §2.3: does koku send what we parse, does the operator write what we read | A | $0 |
| 3 | `enmaas/rits/deepseek-ai/DeepSeek-V4.1-Flash-1017` | **Coverage gate + refutation** — enumerate, then try to kill each candidate. Never a judge | A | $0 |
| 4 | `enmaas/rits/meta-models/Muse-Spark-Open-816B-A42B-NVFP4` | **Breadth + blind spot** — mechanical classes over every changed file; handed **nothing** from V20 | A | $0 |
| 5 | `openai/gpt-6.2-sol` | **Fix-completeness** over all 89, then **adjudication** of contested P1/P2 | A | ≈$8–15 |
| 6 | `enmaas/gemini-4-neon` | **Independent full-tree deep set** — never read the tree; coherence and invariant hunting | B | list price, ≈$10–14 |
| 7 | `enmaas/gemini-4-argon` | **Tie-break**, contested P1/P2 only — claim, file, line. No producing leg's reasoning | A/B | list price, ≈$2–5 |

Gemini 4 models are **list price, not unbilled** (owner, 2026-12-09); ids are
`enmaas/gemini-4-{argon,carbon,neon,hydrogen}`. Only GLM 5.3, DeepSeek V4.1
Flash and Muse Spark Open are free — they therefore carry all the breadth, and
the paid seats are three: Sol, Neon, and Argon on contested items only.

**Astra is dropped.** `gpt-6.2-astra` is the same family as Sol, so its
disagreement is weak evidence. Neon buys *cross-family* independence at roughly
the same price, which is the property the second seat exists to provide. If a
slice later needs more depth than Neon gives, Astra can be added at the cap —
no replanning needed.

**Why DeepSeek is not a judge:** it runs the session that authors and will
execute this plan. Agreement with work this lineage wrote is close to no evidence.
Enumeration, drift and refutation are where correlated priors do not matter.

### Anti-anchoring rules (binding)

- Legs 1–4 and 6 are **forbidden to open `docs/audit/`** and receive no V20
  finding text. Prior reports anchor a reviewer into the previous pass's model.
- Leg 5 gets the finding text it is verifying — that is its input — and nothing
  from legs 1–4.
- Leg 7 gets claim, file and line only: never the producing leg's reasoning, and
  never its model name.

---

## 7. Output contract (reused, not reinvented)

Per slice, per leg:

- `docs/audit/v21/slices/<leg>/<slice>.md` — **read log**: what was opened, what
  was probed, and explicitly what was found fine. A slice with no findings is
  legitimate; a slice with no read log is not.
- `docs/audit/v21/findings/<leg>/<slice>.jsonl` — V20's schema, plus one field
  for the fix leg:

```json
{"id":"V21-LEG1-S09-01","slice":"S09","leg":"leg1","model":"glm-5-3","lens":"saboteur",
 "severity":"P2","title":"…","file":"internal/engine/correlate/sleep.go","line_start":214,
 "line_end":243,"claim":"When <condition>, <observable wrong outcome>",
 "mechanism":"why the code produces it","evidence_kind":"code-path",
 "reproduction":"command or probe","verification":"asserted","supersedes":null,
 "affects":{"v20_issue":1023,"disposition":"partial"}}
```

`evidence_kind` ∈ `code-path | executed | doc-only`; `verification` ∈
`asserted | reproduced`; a `reproduced` claim without a runnable reproduction is
rejected by the validator.

---

## 8. Task 0 — tooling before any dispatch

| File | Responsibility |
|---|---|
| `scripts/review/slices-v21.tsv` | Tier A slices; generated from the pinned range, never hand-maintained |
| `scripts/review/slice_diff_v21.sh <slice>` | emits the pinned diff for one slice; fails on any other range |
| `scripts/review/v20_fix_register.py` | for each of #996–#1084: closing comment → fix commit → changed files; flags the ~14 with no delta commit |
| `scripts/review/validate_findings.py` | reused from V20: schema, enums, file-exists, line-in-range, `reproduced`-requires-reproduction |
| `scripts/review/merge_findings.py` | reused: dedupe by (file, ±5 lines, normalised claim); emits `docs/audit/v21/merge.md` |

Each is built test-first against a hand-written fixture (valid finding; line
outside the file; `reproduced` with no reproduction; a fix-register row whose
issue has no commit). No leg invents its own format.

---

## 9. Adjudication and filing

1. `merge_findings.py` → three buckets per claim: found by ≥2 legs, found once,
   contested (one leg's finding, another's refutation).
2. Leg 3 refutes every candidate from a fresh context.
3. Leg 5 (and leg 7 when it is a P1) adjudicates survivors — a code read or an
   executed probe, never a vote, never a preference between models.
4. I re-verify every P1/P2 myself before filing. P2 needs demonstrated user
   impact; `security` needs confidentiality or integrity impact, not auth-path
   proximity.
5. One issue per verified P1/P2; P3 batched by mechanism.
6. Nothing is filed before step 4.

**Counting trap:** three models agreeing is not three pieces of evidence when two
share priors with each other and with the author. Dedupe by claim, never by vote.

---

## 10. Budget and guardrails

| Item | Plan |
|---|---|
| Paid seat — Sol (leg 5) | fix-completeness over 89 + adjudication: expected **$8–15**, sub-cap **$20** |
| Paid seat — Gemini 4 Neon (leg 6) | one full-tree pass over 38 slices: expected **$10–14**, sub-cap **$16** |
| Paid seat — Gemini 4 Argon (leg 7) | contested P1/P2 only: expected **$2–5**, sub-cap **$6** |
| Total expected | **≈$20–34** of $100, hard cap **$40** |
| Kill switch | stop and report at $40 cumulative, or $5 in one slice |
| Free legs | GLM 5.3, DeepSeek V4.1 Flash, Muse Spark Open: $0, throttled by EnMaaS concurrency |
| Session count | Tier A ≈ 20–28; Tier B ≈ 38–50 (one leg each unless contested) |
| Wall clock | Tier A is a session's work; Tier B is the long pole — 1–2 days of dispatch, not a single sitting |
| Slice size | ~110k tokens of content per slice, as V20 measured |
| Turn cap | 25 turns per slice; a leg that hits it reports partial coverage rather than looping |

Anchor: $12.56 per full-tree pass at list price (V20). Because Gemini bills,
**Tier B breadth is now a wall-clock decision, not a money one**: 38 slices ≈ $13,
28 ≈ $9.50 — the ~$4 difference buys an afternoon, so choose by coverage need.

---

## 11. Safety rules (binding)

- **Read-only.** No writes to tracked files, no commits, no `git stash`, no
  branch changes. Legs emit only their two output files under `docs/audit/v21/`.
- **No `go test`, no containers, no `make test`, no mutation runs** during the
  review: the mutation procedure edits the same files, and the testcontainer
  keyring budget (#902) is shared. Legs cite existing mutation tables; I run any
  new mutation check afterwards, one at a time.
- **No cluster access** from any leg — no `oc`, no sshuttle, no live probes.
- A leg that cannot complete a slice says so; it does not pad.

---

## 12/13. Repair

Findings are filed, not fixed, inside this campaign — the review must stay
independent of the repair (D4). But the *purpose* is a polished phase17 before
#944, so repair gets its own track with its own gates:

1. Findings land → triage → each verified P1/P2 becomes its own fix issue.
2. P1/P2 fixes target landing **before #944**; P3 is batched by mechanism and may
   ride after the rebase.
3. #944's acceptance already carries two such items (#1156, #1157) — the repair
   track is where the rest of V21's P1/P2 queue joins them.

---

## 14. Acceptance criteria (the close gate)

- [ ] Task 0 tooling exists and passes its fixture tests
- [ ] Every changed file maps to exactly one Tier A slice (measured, zero unmapped)
- [ ] All 89 V20 findings carry a disposition (complete / partial / bypassed / reverted / no-fix-found), including the 14 with no delta commit
- [ ] Every slice in both tiers has a read log, including zero-finding slices
- [ ] `validate_findings.py` exits 0 on every findings file
- [ ] Every candidate has an adjudication row: verified / refuted / asserted-unverified-with-next-step
- [ ] `merge.md` lists ≥2-leg claims and contested ones
- [ ] Report at `docs/audit/adversarial-review-v21-<date>.md`, with pinned SHAs, per-leg coverage, and an appended V20 status table (the V20 document is not rewritten)
- [ ] Tracker distinguishes **verified** from **asserted**, naming the check behind each verified claim
- [ ] A "nothing found" verdict is acceptable only with the read logs and probes that evidence the negative

---

## 15. Decisions baked in — review these

| # | Decision | Why | Alternative |
|---|---|---|---|
| D1 | Two tiers, A before B | A is what #944 replays; B is the completeness arm | Delta only, or full-tree only |
| D2 | ros-ocp-backend primary; other repos at the ROS boundary only | Your rule: our code matters, theirs only where it touches ours | Full koku/KMO/nise audits (3× volume, no owner) |
| D3 | Astra dropped; Gemini 4 Neon/Argon for cross-family independence | Same-family disagreement is weak evidence, and cross-family costs about the same at list price | 4 seats, correlated where it matters |
| D4 | Findings only; repair is a separate track | Review stays independent of the fix; each fix keeps its gate | Fix-as-you-go |
| D5 | DeepSeek = coverage/refutation, not judge | Shares priors with the author's lineage | Equal judges |
| D6 | All 89 fixes verified, not sampled | The fix is the new code; sampling would miss exactly the interesting failures | Sample 20 |
| D7 | Tier B skips T3 prose (S34–S36) | 109k lines, lowest yield for "bugs and inconsistencies" | Read all 41 slices |
| D8 | `docs/audit/` excluded as a target, used as input | It is V20's output, not branch code | Review our own report |
| D9 | Legs 1–4, 6 forbidden `docs/audit/` | Anti-anchoring — the failure mode of sequential review | Sequentially informed passes |
| D10 | Cap $40 of $100 | Leaves headroom if Tier B needs Astra or a re-run | Spend to the cap |
| D11 | One campaign issue whose body is this plan; findings filed only after verification | V20's shape: body is the reviewed artifact, then the per-wave and completion records | Pre-file the 89 child issues, or no tracker |

---

## 16. Open questions

None outstanding. Decided 2026-12-09:

1. **Tier B breadth** — 38 slices (code + contracts), §5.
2. **Tracker** — one campaign issue whose body is this plan, V20 shape (§15 D11).
3. **Gemini 4 billing** — list price, three paid seats, §10; ids are
   `enmaas/gemini-4-{argon,carbon,neon,hydrogen}`.

---

## 17. Revision 1 (2026-12-09) — slice manifest reality: 43, not 38

§5 scoped **38 slices** by taking V20's *plan text* ("41 slices: S01–S36,
K1–K5"). The manifest on disk (`scripts/review/slices.tsv`) is larger than that
text described: it gained **S37** (shared config/CI/build), **S38**
(`cmd/compare`, `cmd/newplugin`, `cmd/bench`) and **K6–K8** (ROS locales, module
exposure, hccm/onprem) during V20's own remediation, after its plan was written.

Measured against the V21 range, V20's manifest leaves **7** files unmapped
(`internal/docsgen/*`, `internal/plugintest/register.go`,
`.opencode/skills/cut-robne-cli-release/SKILL.md`,
`apps/koku-ui-ros/fed-modules.manifest.js`). `slices-v21.tsv` adds **S39** for
the two Go packages and claims the rest in existing slices.

Applying the same decision — code and contracts in, T3 prose out — the scope is
**43 slices, not 38**: S01–S33, S37, S38, S39 and K1–K6, K8. The five slices the
stale arithmetic omitted are **code** (CLI tooling, CI/build config, docsgen,
ROS locales, module exposure); dropping them to preserve the number would have
left our own code unread. Out of scope: S34–S36 (T3 prose) and K7 (koku-ui
non-ROS surfaces). Mapping stays complete: 47 slices, **0 unmapped**
(`docs/audit/v21/coverage.md`, gate command in §8).

The tracker body on #1159 is **Revision 0** and is not edited. This section is
the record of the change, per the repo rule that an issue body is never
overwritten; the correction is also posted as a comment there.
