---
title: The robne CLI re-decides five advisories the server suppresses — sleep tier, API-tax window, and three zombie association rules (P2)
issue: 1167
labels: bug, correctness, severity/P2, audit
---

## What happens

`robne` and the server share the **builder** of each advisory but not the **gate** that decides whether to emit it. Nothing compares the two outputs end to end, so the same payload produces a recommendation from the CLI that the service would never serve — and in the sleep case the direction of the error is unsafe.

Five P2 disagreements, all in `cmd/robne`:

**1. Sleep tier scope.** The server loads the declared tier and returns without firing unless it is exactly `non-prod` (`internal/engine/correlate/sleep.go:486-488`), then stamps that constant into the evidence (`:440`). The CLI gates only on an empty tier (`cmd/robne/advisory_context.go:158`) and hands the shared builder the resolved topology label (`:176`), so a `prod` hosted cluster gets `schedule_nonprod_sleep` with evidence `declared_tier:prod` (`V21-LEG2-S24-01`). The published page says the envelope matches the server's serving contract, so a reader is misled toward scaling production node pools to zero.

**2. API-tax evaluation range.** `EvaluateAPITax` feeds every CSV totals row to the accumulator; `WindowP99` bounds only the histogram. The server filters rollup windows before `Observe`. Totals of `(100,0)` one day back, `(200,30)` an hour before, and `(300,30)` in-window give **15% offline and 0% on the server's range**. Reproduced with a probe (`V21-LEG5-ENGINE-03-S24`).

**3. Zombie association — empty `hostedClusterID`.** The CLI's guard is `e.Complete && e.HCPNamespace != ""` (`cmd/robne/advisory_context.go:62`). The server's `ResolveHCAssociation` (`librobne/pgrec/hcp_snapshot.go:62-85`) requires `Complete && HostedClusterID != ""`, `proven > 0`, so a namespace-bearing entry with an empty ID contributes nothing server-side. The CLI flips `hcAssocMapNonEmpty`, its per-HC list is empty, `evalZombieStillOn` returns unknown, and the **medium** branch fires where the server writes nothing (`V21-LEG3-S16-01`).

**4. Zombie association — conflicts.** The server rejects a namespace seen against two hosted IDs and keeps the unrelated mapping, so the cluster reaches the medium branch. The CLI appends every matching entry without reconciling, and a zero-request digest then makes its still-on leg known-and-false — silence where the server emits medium (`V21-LEG5-SVC-A-03-S16`).

**5. `compare` leaves the Kruize network attached.** `GenericContainer` returns a partly started handle on failure; `startKruize` reads logs but never terminates it, then removes the network and ignores that error. It returns no teardown, so `main`'s cleanup has nothing to clean and a later run cannot create the fixed network (`V21-LEG5-SVC-B-07`).

## Why

This is cluster 7 of the review: *one intended semantic, two consumer exits*. Parity is tested per shared function, never end to end, so every one of these divergences sits in the gap between a correct builder and a correct-looking caller.

The zombie pair is the sharper case: both are the same predicate written one condition short, and the server's `ResolveHCAssociation` is the only place the rule is stated. The CLI re-implements it from memory.

## Where

| Finding | Sev | Site | Divergence |
|---|---|---|---|
| `V21-LEG2-S24-01` | P2 | `cmd/robne/advisory_context.go:158,176`; `internal/engine/correlate/sleep.go:440,486`; `librobne/advisory/sleep.go:216` | server loads the tier and rejects anything but `non-prod` (`internal/engine/correlate/sleep.go:486`) and stamps that constant (`:440`); the CLI gates only on empty (`cmd/robne/advisory_context.go:158`) and hands the shared builder the resolved topology label (`:176`) |
| `V21-LEG5-ENGINE-03-S24` | P2 (reproduced) | `librobne/advisory/apitax.go:127` | totals rows outside the server's window reach the accumulator |
| `V21-LEG3-S16-01` | P2 | `cmd/robne/advisory_context.go:62` | association counts entries with no `hostedClusterID`; server requires `proven > 0` |
| `V21-LEG5-SVC-A-03-S16` | P2 | `cmd/robne/advisory_context.go:55` | conflicted association kept, suppressing the server's medium advisory |
| `V21-LEG5-SVC-B-07` | P2 | `cmd/compare/main.go:607` | failed Kruize start leaves the container on the network; no teardown returned |
| `V21-LEG3-S16-02` | P3 | `cmd/robne/advisory_context.go:73` | no incarnation-consistency rule (`len(seen)==1`) |
| `V21-LEG3-S15-01` | P3 | `cmd/robne/recommend.go:500` | gpu-only Path-A run has no node card inventory; server always reads it |
| `V21-LEG3-S15-03` | P3 | `cmd/robne/recommend.go:1202` | file-path BH GPU digests drop workload kinds |
| `V21-LEG3-S16-03` | P3 | `cmd/robne/terms.go:155` | out-of-range replica target aborts the CLI, server clamps to 70 |
| `V21-LEG3-S16-05` | P3 | `cmd/robne/robne.yaml.sample:17` | sample still says term windows never slide |
| `V21-LEG2-S24-02` | P3 | `librobne/advisory/apitax.go:130` | rows assumed chronological, never sorted |
| `V21-LEG2-S24-03` | P3 | `librobne/advisory/zombie.go:497` | `min_data_minutes` tenant-settable in CLI, fixed floor server-side |
| `V21-LEG2-S24-06` | P3 | `librobne/advisory/zombie.go:234` | documented precedence is a mutable exported slice |
| `V21-LEG2-S24-05` | P3 | `librobne/advisory/zombie_test.go:245` | legacy-source assertion matches any source value |
| `V21-LEG2-S24-04` | P3 | `librobne/types/docs_contract_test.go:1` | reserved-code guard pins only 88 |
| `V21-LEG5-SVC-B-08` | P3 | `cmd/compare/main.go:1124` | workload kinds joined case-sensitively |

The CLI node-card-count finding is **not** here — it is the same card-inventory invariant as #1163 and rides there (see #1163's acceptance cases, not this list).

## Acceptance cases

- [ ] `V21-LEG2-S24-01` — a `prod` topology emits no sleep advisory from the CLI; a `non-prod` one still does.
- [ ] `V21-LEG5-ENGINE-03-S24` — the reproduction probe's old-rejection fixture yields silence, matching the server's filtered range.
- [ ] `V21-LEG3-S16-01` — a complete entry with an empty `hostedClusterID` does not set the association map; medium does not fire.
- [ ] `V21-LEG5-SVC-A-03-S16` — a namespace seen against two hosted IDs is dropped, and medium fires as the server does.
- [ ] `V21-LEG5-SVC-B-07` — with Ryuk disabled, a failed Kruize start terminates the container before network removal and returns a teardown.
- [ ] The P3 cases above, where the fix touches the same predicate: `S16-02` shares the association resolver with `S16-01`/`SVC-A-03`, and `S24-02` shares the accumulator with `ENGINE-03-S24`.

## How to prove closure

```bash
go test ./cmd/robne/... ./librobne/advisory/... ./cmd/compare/... -count=1
make test-short
```

The structural acceptance is the one this cluster keeps asking for: **one resolver, two callers.** The CLI should consume the server's association decision (`pgrec.ResolveHCAssociation` semantics) rather than re-deriving it, so `S16-01`, `S16-02` and `SVC-A-03-S16` close together instead of one predicate at a time.

For `compare`, the acceptance is a stubbed container provider that returns a non-nil attached handle plus a start error — assert `Terminate` precedes network removal.

## Cost

`Cost: none at runtime for the CLI` — these are gate corrections on an offline tool. The `compare` fix adds one terminate call on a failure path only. If the zombie fix routes the CLI through the shared resolver, it replaces an O(entries) loop with an O(entries) grouping — same complexity, no measurable change; quantified at implementation if the grouping differs.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 7.
- Records: `docs/audit/v21/findings/leg2/S24.jsonl`, `docs/audit/v21/findings/leg3/S15.jsonl`, `docs/audit/v21/findings/leg3/S16.jsonl`, `docs/audit/v21/findings/leg5/svc-a.jsonl`, `docs/audit/v21/findings/leg5/svc-b.jsonl`, `docs/audit/v21/findings/leg5/engine.jsonl`.
- Two independent legs filed against `cmd/robne/advisory_context.go` (`S24-01` and `SVC-B-07`), which is why this unit exists as one repair rather than five.
- Neighbour: #1014 (the same guard fixed one predicate short).
