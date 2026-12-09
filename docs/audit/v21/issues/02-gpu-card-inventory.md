---
title: GPU card inventory has no single definition — MAX-over-window, per-model and per-term bounds let a saving exceed the cost of the cards that exist (P1)
issue: 1163
labels: bug, correctness, severity/P1, epic:gpu, native-engine, audit
---

## What happens

A node that dropped from four GPUs to one during the lookback can still be shown **$2,000/month** of time-slicing savings at a $1,000/card rate, because the bound on "how many cards can this save" is taken from the window's **maximum** rather than the current inventory (`V21-LEG5-SVC-A-01-S10`, **P1**).

Three independent multipliers sit on top of that one:

1. **The bound is stale.** `QueryNodeGPUCards` selects `MAX(node_gpu_cards)` across the window, so an earlier four-card digest overrides the latest one-card digest. The processor hands four to the group; `min(4 candidates, 4 historical cards) × $500` is persisted and served.
2. **The bound is applied per group and per term.** A node carrying two GPU models is bounded by the node-wide card count *once per model* (`V21-LEG1-S10-02`: up to two cards' worth of savings on a one-card node). The same bound is applied once per term, and the grouped cluster list sums the three term rows with no term predicate, so the cluster total is roughly 3× the achievable saving (`V21-LEG1-S10-01`).
3. **The number has no fixed unit.** `node_gpu_cards` is physical cards on node-days that carried a `gpu_uuid` and advertised slots (`cards × replicas`) on days that did not, so a window straddling the operator rollout sums two units into one denominator (`V21-LEG3-S19-01`, and the CLI reproduces the same defect row-by-row rather than on the aggregate: `V21-LEG3-S16-04`). MIG slice UUIDs are counted as physical cards, dividing the Tier-B per-card rate by the slice count (`V21-LEG1-S10-03`). A latest row with an empty `GPUModelName` overwrites a valid earlier model and loses the MIG recommendation outright (`V21-LEG1-S25-01`, reproduced).

The invariant the code already states — *a node cannot save more GPU spend than its cards are worth* — holds per row and is broken by every aggregate above it.

## Why

There is no single owner of "how many cards does this node have now". `QueryNodeGPUCards` (`internal/engine/gpu/query.go:276-313`) answers with a window maximum and no model dimension; `GroupGPURecsByNodeAndModel` copies that one number onto every model group (`librobne/gpu/group.go:48`); `computeTimeslicingSavings` caps each group independently (`librobne/gpu/timeslicing.go:125-132`); `ComputeAndPersistNodeGPUTimeSlicingRecs` runs the whole computation once per term (`timeslicing_persist.go:57-66`); `ClusterGPUCountMonths` sums the column across the window (`tierb_rate.go:24`) whatever unit each row carried. The CLI answers the same question a third way, preferring `NodeGPUCards` per row and then maxing across rows (`cmd/robne/recommend.go:517-528`), while the server prefers per aggregate — the divergence is pinned by the parity test at `cmd/robne/pg_integration_test.go:1633`, whose fixture varies the two columns across nodes but never across days.

Fixing one reader moves the defect to the next reader. Four legs found these independently, from the engine, the parquet boundary, the CLI and the CSV parser.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-SVC-A-01-S10` | **P1** | `internal/engine/gpu/query.go:285-295` | `MAX` over window after card removal |
| `V21-LEG1-S10-01` | P2 | `internal/engine/gpu/timeslicing_persist.go:57-66` | bound applied per term, cluster sums the terms |
| `V21-LEG1-S10-02` | P2 | `internal/engine/gpu/query.go:276-313` | node-wide card count applied to every model group |
| `V21-LEG1-S10-03` | P2 | `internal/engine/gpu/tierb_rate.go:13-35` | MIG slice UUIDs counted as cards |
| `V21-LEG1-S25-01` | P2 | `librobne/gpu/recommend.go:351-354` | empty latest `GPUModelName` overwrites a valid model |
| `V21-LEG1-S25-02` | P2 | `librobne/gpu/timeslicing.go:236` | cap by stale window max, above current physical cost |
| `V21-LEG3-S19-01` | P2 | `librobne/csv/digest_node.go:190-200` | cards on some days, slots on others, one column |
| `V21-LEG3-S16-04` | P2 | `cmd/robne/recommend.go:517-528` (pinned at `cmd/robne/pg_integration_test.go:1633`) | CLI prefers per row, server per aggregate |

## Acceptance cases

- [ ] `V21-LEG5-SVC-A-01-S10` — a node that loses cards mid-window reports savings ≤ `current_cards × per_card_rate`.
- [ ] `V21-LEG1-S10-01` — the grouped cluster total is not the sum of three independently bounded terms.
- [ ] `V21-LEG1-S10-02` — a two-model, one-card node never claims more than one card.
- [ ] `V21-LEG1-S10-03` — a MIG-partitioned node contributes its card count, not its slice count, to the Tier-B denominator.
- [ ] `V21-LEG1-S25-01` — an empty latest model does not erase an earlier valid model (probe exists).
- [ ] `V21-LEG1-S25-02` — total savings never exceed current physical card cost.
- [ ] `V21-LEG3-S19-01` — a window with `gpu_uuid` on half its days yields the same denominator as all-days-with-uuid.
- [ ] `V21-LEG3-S16-04` — CLI and server compute the same card count for a window where the columns disagree across days.

## How to prove closure

One authoritative read: a single function that answers "how many cards does this node have, as of its latest digest, in physical cards" — `ORDER BY interval_start DESC LIMIT 1` (or a lateral) rather than `MAX` over the window, one unit enforced at write time, and MIG slice UUIDs excluded. Every reader in the table above consumes it; the model dimension stays a *grouping*, never a second multiplier; the term dimension is a *presentation*, never a second bound.

Property test, not fixture test: for any digest window and any mix of idle/active devices, `Σ_nodes min(candidates, cards_now) × rate ≤ Σ_nodes cards_now × rate`, evaluated at node, model-group, term and cluster grain. Plus the two existing probes (`/tmp/opencode/probe_s25_gpu_empty_model.go`, the S25-02 calculation) as regressions.

**This is the correctness prerequisite for #943.** That issue changes the denominator's unit to gpu-hours; shipping it on top of a window-maximum, unit-ambiguous denominator would move the same error into the new unit. Land this first, then #943.

## Cost

`QueryNodeGPUCards` currently aggregates every digest row in the window through `MAX`. A latest-row read replaces that with one indexed row per node (`(node, interval_start)` lookup), so the expected change is cheaper, not dearer: fewer rows aggregated, one sort avoided. The tier-B sum (`ClusterGPUCountMonths`) keeps scanning the window and is unaffected. The fix PR records `EXPLAIN (ANALYZE, BUFFERS)` for `QueryNodeGPUCards` before → after and states both numbers.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg1/{S10,S25}.jsonl`, `leg3/{S16,S19}.jsonl`, `leg5/svc-a.jsonl`
- Introduced by `f63d4356` and `d2c7d7a0` for the P1; the rest predates or accompanies the same range.
- Cluster 3 of `docs/audit/v21/mechanisms.md` — the only cluster four legs reached independently.
- Related, not the same: #943 (consume gpu-hours), #787 (DRA-allocated GPUs).
