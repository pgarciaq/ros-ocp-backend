# Adversarial review V21 — the phase17 delta, findings only

**Last verified:** 2026-12-09. Tracking issue: #1159 (on `pgarciaq/ros-ocp-backend`).
Plan: `docs/plans/v21-phase17-polish-review.md` (§17 Revision 1 records the
38 → 43 slice correction).

This pass reviews the phase17 delta for **defects, not style**, files nothing, and
repairs nothing. Every claim below traces to one line of one leg's JSONL under
`docs/audit/v21/findings/`; the mechanism grouping is in
`docs/audit/v21/mechanisms.md`; the counter-reads are in
`docs/audit/v21/adjudication.md`.

**Supersession.** V21 is a delta review with a delta's blind spot: it can see a
regression the range introduced and cannot see a defect the range inherited and
left alone. A full-tree pass after #944 lands (v22) supersedes this document for
anything it did not touch. Roughly a tenth of this campaign's findings already
sit on files the range never changed, which is the shape of the gap.

---

## 1. Scope and exact revisions

| Tree | Range | Commits | Files |
|---|---|---|---|
| `ros-ocp-backend` | `1a5a9e4e..4b9ef1f2` | 162 | 1,014 |
| `koku-ui` | `a909df3f..f1efa6d0` | 26 | 195 |

43 in-scope slices covering 884 files and 65,825 added lines. Four slices were
excluded from the breadth reading and the exclusion is recorded, not implied:
`S34`–`S36` (prose with no executable claim) and `K7` (koku-ui files outside the
ROS boundary).

The fix audit is not bound by that list, because its unit is the V20 issue rather
than the file, and it widened into two excluded slices where the fix it was
judging actually lives: `V21-LEG5-MISC-03-S34` (an archive page that repeats a
claim its own correction retracts) and `V21-LEG5-MISC-06-S36` (Grafana panels
that never flag a below-80% success ratio in red). Both are filed; neither
changes the breadth coverage figure.

koku-ui was read **at the ROS boundary only**. This pass does not attest the
HCCM application, its data layer, or anything the ROS federated modules do not
reach.

## 2. Method

**Slices by subsystem, never by line count.** A slice is a set of files that
share an owner and a failure mode, so a leg can read a whole mechanism rather
than a diff window. `scripts/review/slices.py` resolves every file in the range
to exactly one slice and fails when one is unmapped; that gate is not advisory.

**Seven legs, assigned by independence.**

| Leg | Lens | What it may not do |
|---|---|---|
| 1 | saboteur — how does production break this? | see any other leg's output |
| 2 | contract/coherence — does every artifact still describe the code? | see any other leg's output |
| 3 | boundary — does the other side send what we parse? | audit the other repository; judge our assumption about it |
| 4 | breadth — fixtures, goldens, test guards | see any other leg's output |
| 5 | fix audit — did the V20 fix close the mechanism? | read V20 finding text for any slice it had not been given |
| 6 | refutation — try to kill the claim | see the claimant's reasoning |
| 7 | tie-break — derive the mechanism from claim + file + line | see the claimant's reasoning, or any other leg's output |

Legs 1–4 and 6 were given **no** V20 finding text and were barred from
`docs/audit/`; leg 5 was given the finding text because judging a fix requires
knowing what it was supposed to fix; leg 7 was given claim, file and line only.
That asymmetry is the anti-anchoring control, and it is why two legs can find
the same defect with different wording and neither is copying the other.

**Disposition never infers.** A V20 fix is `complete` only when the code read
shows the mechanism closed; `partial`, `bypassed` (the mechanism moved rather
than closed) and `unfixed` are distinct verdicts, and
`scripts/review/merge-dispositions.py` refuses to call the leg done until each
of the 89 V20 findings has exactly one.

**Dedupe by claim, never by vote.** Two findings are one finding when they name
the same mechanism at the same site. That test is applied by hand at merge time,
because the automatic grouping is deliberately conservative (same file, within
five lines) and misses real duplicates: `V21-LEG1-K3-01` and `V21-LEG1-K5-01`
were one defect six lines apart in one file and were merged by hand, with the
reason recorded in both read logs.

**Checkpoint discipline.** A leg writes its read log after three files and each
finding as it is confirmed, and stops reading at turn 18. This was adopted
mid-campaign for a reason worth recording: the review ran under a provider that
timed out long sessions at the transport layer — *"Timed out waiting for
response headers"* — and every leg that deferred writing lost its whole read to
one dropped response, while every leg that checkpointed lost at most three
files. Roughly twenty sessions died that way; no finding was lost, because none
of the dead sessions had written yet.

**Model allocation.** Free seats (`glm-5-3`, `deepseek-v4.1-flash`,
`muse-spark-open`) carried the breadth reading: 132 of 186 findings. The paid
seat (`gpt-6.2-sol`) carried the fix audit — 54 findings, all 89 dispositions —
because that leg had to hold a V20 verdict and a 2026 code read in one head. The
tie-break seat was used for adjudication only, never for discovery.

## 3. Results

186 findings: 132 from the breadth and refutation legs across 38 slices, and 54 from the fix audit across 9 batches, in 58 record files.

| Severity | Count | Meaning applied |
|---|---|---|
| P1 | **6** | data loss, wrong money, or a silent wrong answer at scale |
| P2 | 65 | demonstrated user impact below that bar |
| P3 | 115 | latent, cosmetic, or a guard that cannot fail |

| Verification | Count | What it means |
|---|---|---|
| `reproduced` | 17 | a probe, a snippet, or a command was run and its output recorded |
| `asserted` | 166 | a code read, with the settling check named |
| `refuted` | 3 | a counter-read overturns the claim; recorded with the chain |

Every finding in this campaign is a **code read**. No leg ran `go test`, no leg
touched a container or a cluster. That is the campaign's central limitation and
§6 states its size.

**Ten findings sit on files the reviewed range never changed** (5 P2 · 5 P3).
They are not regressions and the #944 replay neither introduces nor fixes them —
but they are real, and a delta review would have missed them entirely if a leg
had not read the surrounding file rather than the diff.

## 4. The six P1s

All six were adjudicated under a hostile read and all six survived. **Five were
introduced by phase17's own commits**, which is the single most important
sentence in this report: they are not inherited debt that a rebase leaves
unchanged, they are regressions the #944 replay would carry forward.

| # | Finding | Mechanism in one line | Introduced by |
|---|---|---|---|
| 1 | `V21-LEG1-S21-01` `librobne/vm/vm_gpu.go:155` | a VM with one idle and one active GPU ranks the idle device `worst`, clears `RequireGPUInstance`, and is resized to a CPU-only instance while `GPUCount` still says 1 | `1324586f` — `fix(#1076)` |
| 2 | `V21-LEG1-S28-01` `internal/bhschedule/pending_marker.go:26` | the reship marker row survives `ClearReshipPending` and then reads as an explicit disabled cluster override, silently ending business-hours digests for every cluster without its own row | `ee68f961` — `fix(#1068)` |
| 3 | `V21-LEG5-API-A-02` `internal/api/handlers_rbac_scope.go:124` | `openshift.project: ["*"]` makes `dataProjectScope` return false, so the cluster-quota grain check returns early | `7d11a6c1` |
| 4 | `V21-LEG5-API-A-03` `migrations/000228_…up.sql:13` | the backfill multiplies an already-truncated core count (`1500/1000 = 1 → 1000`) instead of deriving `hard − recommended` | `f9cafc97` (the truncating writer predates the range) |
| 5 | `V21-LEG5-SVC-A-01-S10` `internal/engine/gpu/query.go:285` | `MAX(node_gpu_cards)` over the window rather than the latest bucket, so a saving can exceed the full cost of the cards that remain | `f63d4356`, `d2c7d7a0` |
| 6 | `V21-LEG1-S01-01` `internal/api/handlers_snapshot.go:348` | snapshot list, grouped, CSV and summary filter on `org_id` alone, so a project-only identity receives every namespace in the org | pre-existing; #1119 hardened this function for node-only and stopped one grain short |

**Two of the five self-inflicted ones are a fix that overshot.** #1068 taught the
marker predicate to trust the pending timestamp and left the stub row behind when
reship cleared; #1076 cleared `RequireGPUInstance` for an all-idle VM and cleared
it for a VM that still has an active GPU. Both closed the reported case correctly
and broke an adjacent one. That is the campaign's most transferable lesson, and
it is why mechanism 1 below is stated as a review habit rather than a bug class.

**Fix order.** `S21-01` first (it hands a user a resize that removes a GPU in
use), then `S28-01` (silent, default-on, one line, and its repair closes
`S28-02` as well).

## 5. Eleven mechanisms

The report is organised by mechanism because the fix track repairs mechanisms.
One guard change usually closes a cluster, and knowing the cluster is what stops
the same shape recurring in the next range. Full member lists with file and line
live in `mechanisms.md`; this is the index.

| # | Mechanism | Rows | Worst |
|---|---|---|---|
| 1 | The fix landed on one of N sibling sites | 5 | P1 |
| 2 | A guard that cannot fail | 4 | P3 |
| 3 | GPU card accounting — one inventory, many readers, no current bound | 6 | P1 |
| 4 | Replay is safe everywhere except one table | 2 | P2 |
| 5 | RBAC grain decided per handler instead of once | 2 | P1 |
| 6 | The served contract drifts from the handler | 3 | P2 |
| 7 | One intended semantic, two consumer exits | 6 | P2 |
| 8 | The teaching path outlived the interface it teaches | 4 | P2 |
| 9 | The guard is on the wrong variable, path, or level | 4 | P1 |
| 10 | The runbook is executable and it executes wrong | 4 | P2 |
| 11 | The state the user requested is not the state the fetch used | 5 | P2 |

"Rows" counts table rows, not findings: a row may name two records that agree
(cluster 3 does, for the CLI/server card-count pair), and clusters 5 and 6 also
draw on the refutation legs' counter-reads, which are prose rather than records.

**Three clusters are cross-leg agreements**, which is this campaign's strongest
evidence class because the legs could not see each other:

- **Replay (#4).** `V21-LEG1-S18-04` and `V21-LEG5-DATA-05` independently found
  that the PVC digest upsert *adds* where its container and namespace siblings
  *replace*, so a crash between `tx.Commit` and `markFileDone` doubles
  `sample_count`. The repo's own comment claims atomicity is solved; the fix's
  own test cannot see it because its first attempt commits zero rows.
- **GPU accounting (#3).** Four legs reduce to one invariant — *the number of
  cards used to bound a saving is not the number of cards that exist now* — and
  `V21-LEG3-S19-01` names its root cause: `node_gpu_cards` carries **physical
  cards on days whose rows hold a `gpu_uuid` and advertised slots (cards ×
  replicas) on days that do not**, so a window straddling the operator rollout
  sums two units into one column. Every reader-side fix will close one member
  and leave the rest.
- **CLI parity (#7).** `V21-LEG2-S24-01`, `V21-LEG3-S16-01` and
  `V21-LEG5-SVC-B-07` all land on `cmd/robne/advisory_context.go`: the CLI
  re-derives a decision the server already made, and the parity tests compare
  builders rather than the gates that decide whether to emit.

**The cheapest structural countermeasure** is the one the boundary leg named for
cluster 1 and cluster 5: move the scope decision *into* the shared helper so no
handler can omit it. Applied per mechanism, not per route — the snapshot P1 is
what happens when the hardening is applied per route.

## 6. What this pass does not attest

Stated plainly, because a review that only counts its own findings measures its
own confidence.

- **No execution.** 166 of 186 findings are code reads with a named settling
  check; 17 were reproduced with a command, and 3 were refuted by a counter-read.
  The legs ran no `go test`, processor, database or cluster — one finding
  (`V21-LEG2-S38-04`) was reproduced afterwards, during the tranche-2 filing
  pass, by scaffolding a plugin in a throwaway worktree and running `go vet` on
  it. A finding marked `asserted` is a claim about code, not an observation of
  behaviour.
- **Single-read dispositions.** Leg 5 judged 89 V20 fixes: 43 `complete`, 40
  `partial`, 6 `bypassed`, 0 `unfixed`. The 46 non-complete verdicts are one
  read each, and a single read can be wrong in either direction. The
  counter-check was a stratified sample of eight P2s (8 confirmed, 0 refuted,
  0 narrowed) plus the three P1s. Eleven adjudicated claims with zero
  refutations bounds the true refutation rate at **≲24% at 95% confidence**
  (exact binomial, zero failures in eleven) — which is a real bound and not a
  small one. Do not read "8/8 confirmed" as "the other 78 hold".
- **S04 is partially read.** The OpenAPI contract-test slice was read to 200 of
  4,328 lines in `openapi_contract_test.go`; its `type`/`enum`/`nullability`
  assertions are unread, and that is precisely where the defect this slice exists
  to prevent would live. The slice's four filed findings are about the guards it
  did read.
- **koku-ui at the ROS boundary only**, with no `npm`/`jest` run.
- **Two paid-seat dependencies.** The fix audit and the adjudication are the two
  legs a free seat did not carry; if either seat's output were systematically
  agreeable, this report would not show it. The mitigation is structural
  (blind claim-only inputs to leg 7, no V20 text to legs 1–4) rather than
  statistical.

## 7. Residual and next steps

1. **Fix the two silent P1s before #944.** `S21-01` and `S28-01` are
   user-facing, default-on, and touched by the rebase's conflict resolution.
2. **Rebase (#944), then run v22 as a full-tree pass.** v22 supersedes this
   document for everything the delta did not touch — including the 10 findings
   that already sit on untouched files.
3. **Review #944 with mechanism 11 in hand.** The rebase resolves conflicts in
   the files this campaign found unguarded; a conflict resolved toward the
   unguarded sibling reintroduces the defect with no test failing.
4. **Two observations recorded but not filed as findings**, because each is a
   relation between two issues rather than a defect in one:
   - `docs/audit/v21/observations.md` — the `docsgen` `apply.go:390` atomicity
     pair, and the `#1084` two-write-paths relation that
     `merge-findings.py` cannot group.
5. **Do not fix cluster 3 member by member.** It needs one authoritative
   inventory read (latest bucket, one column, one place) or the next range
   rediscover it at the next reader.

**Cost: none at runtime.** This pass changed no production code. Its own tooling
(`scripts/review/*.py` and the Go tests that drive them) runs in seconds, is
invoked only by tests, and adds no code path to the processor, the API or the
CLI.

---

## Appendix A — findings by slice and by fix batch

Two tables rather than one, because the two halves of the campaign count
different units. The breadth legs read a **slice**; the fix audit judged a **V20
issue**, so its records name a batch and the file it read.

`f` = findings, `P1/P2/P3` = severity split, `rep` = reproduced.

### A.1 Breadth and refutation legs (1–4, 6, 7) — 132 findings, 38 slices

| Slice | f | P1/P2/P3 | rep |
|---|---|---|---|
| K1 | 2 | 0/0/2 |  |
| K2 | 4 | 0/2/2 |  |
| K3 | 3 | 0/2/1 |  |
| K4 | 6 | 0/2/4 |  |
| K5 | 1 | 0/0/1 |  |
| K6 | 1 | 0/0/1 |  |
| S01 | 6 | 1/1/4 |  |
| S02 | 2 | 0/1/1 |  |
| S03 | 3 | 0/2/1 |  |
| S04 | 4 | 0/0/4 |  |
| S05 | 1 | 0/0/1 |  |
| S06 | 4 | 0/0/4 |  |
| S07 | 3 | 0/2/1 |  |
| S08 | 3 | 0/0/3 |  |
| S09 | 5 | 0/1/4 |  |
| S10 | 6 | 0/3/3 |  |
| S11 | 2 | 0/0/2 |  |
| S12 | 3 | 0/0/3 | 2 |
| S13 | 3 | 0/1/2 |  |
| S14 | 1 | 0/1/0 |  |
| S15 | 3 | 0/0/3 |  |
| S16 | 5 | 0/2/3 |  |
| S17 | 7 | 0/0/7 |  |
| S18 | 4 | 0/2/2 |  |
| S19 | 4 | 0/2/2 |  |
| S21 | 3 | 1/1/1 | 2 |
| S22 | 3 | 0/0/3 |  |
| S23 | 4 | 0/1/3 |  |
| S24 | 6 | 0/1/5 |  |
| S25 | 4 | 0/2/2 | 2 |
| S28 | 3 | 1/1/1 |  |
| S29 | 7 | 0/1/6 |  |
| S30 | 3 | 0/0/3 |  |
| S31 | 2 | 0/1/1 | 1 |
| S32 | 3 | 0/2/1 |  |
| S33 | 1 | 0/0/1 |  |
| S38 | 2 | 0/1/1 | 1 |
| S39 | 5 | 0/0/5 | 1 |
| **132** | **132** | **3/35/94** | **8** |
Slices absent from this table were read and filed nothing: `S20`, `S26`, `S27`,
`S37`, `K8`. `S34`–`S36` and `K7` were excluded (see §1).

### A.2 Fix audit (leg 5) — 54 findings, 9 batches

| Batch | f | P1/P2/P3 |
|---|---|---|
| `api-a` | 7 | 2/5/0 |
| `api-b` | 6 | 0/5/1 |
| `data` | 7 | 0/3/4 |
| `engine` | 5 | 0/3/2 |
| `misc` | 6 | 0/2/4 |
| `svc-a` | 5 | 1/3/1 |
| `svc-b` | 8 | 0/2/6 |
| `ui-a` | 3 | 0/3/0 |
| `ui-b` | 7 | 0/4/3 |
| **54** | **54** | **3/30/21** |

The batch labels group files by the subsystem the V20 fix touched; the record's
`file`/`line` fields are the authoritative location. Three of these 54 are P1s
and are listed in §4 (entries 3–5); the other P1 in that table,
`V21-LEG1-S01-01`, is a breadth finding.

## Appendix B — where to check any claim

| Question | File |
|---|---|
| What exactly is claimed, at what line, with what settling check? | `docs/audit/v21/findings/<leg>/<slice>.jsonl` |
| What did the leg read, and what did it not reach? | `docs/audit/v21/slices/<leg>/<slice>.md` |
| Did a hostile read survive the claim? | `docs/audit/v21/adjudication.md` |
| Which findings are one mechanism? | `docs/audit/v21/mechanisms.md` |
| Did the V20 fix close its mechanism? | `docs/audit/v21/fix-dispositions.md` |
| Which V20 finding did a fix target? | `docs/audit/v21/fix-register.md` |
| Is every file in the range assigned to a slice? | `make` / `python3 scripts/review/slices.py coverage --campaign v21` |
| Are the finding records well-formed? | `python3 scripts/review/validate-findings.py --campaign v21` |
