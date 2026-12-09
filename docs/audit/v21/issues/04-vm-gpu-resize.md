---
title: A VM with one idle and one active GPU is resized to a CPU-only instance — the worst-device ranking decides RequireGPUInstance before the active count is consulted (P1)
issue: 1160
labels: bug, correctness, severity/P1, epic:vm, native-engine, audit
---

## What happens

A VM with **two** GPUs, one idle and one at 60% SM utilisation, is recommended for `remove_gpu` — correct, the idle card is the one to drop — and is *also* resized to a **CPU-only instance type** (`u1.large`, 0 GPUs) while the recommendation object reports `gpu_count: 1` (`V21-LEG1-S21-01`, **P1**, reproduced).

Applying that recommendation removes the GPU the workload is still using. The concurrency notice on the same object says only "reduce GPU count".

The same object therefore asserts two contradictory things: *one GPU is still needed* (`GPUCount = activeCount = 1`, two lines below) and *the target instance has no GPU*.

## Why

`vm_gpu.go` picks the **worst** device by severity, and the severity ladder ranks `idle` (1) above `well_utilized` (0). With one idle and one busy device, `worst` is the idle one, so `worst.action == removeGPU`. Line 155 then sets

```go
RequireGPUInstance = worst.action != removeGPU && out.GPUCount > 0
```

which is `false` — it consults the *action on the worst device*, never `activeCount`. But `activeCount` is 1, and lines 160-162 rewrite `out.GPUCount = activeCount`. The two fields disagree, and nothing downstream reconciles them: `vm_recommender.go:228` calls `MatchInstanceType(..., requireGPU=false, ...)`, and `smallestFitInCatalog` skips every GPU type (`vm_instance_catalog.go:107-109`), so a non-GPU family member is pinned.

The second path is independent of the first: **the equal-size branch never consults the flag at all** (`vm_recommender.go:221-225`). An all-idle-GPU VM right-sized at its current 64 vCPU/256 GiB keeps `recommended_instance_type = gn1.16xlarge` (2 GPUs) beside `recommended_gpu_action = remove_gpu`, because `RecognizeInstanceTypeExact` matches on vCPU and memory only and finds the GPU type first (`V21-LEG1-S21-02`, `V21-LEG5-ENGINE-02-S21`, both reproduced). The #1076 fixture always falls into the `else` branch, so no test covers this.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S21-01` | **P1** | `librobne/vm/vm_gpu.go:96-162` | `worst.action` decides `RequireGPUInstance`; `activeCount` ignored |
| `V21-LEG1-S21-02` | P2 | `librobne/vm/vm_recommender.go:219-246` | equal-size branch copies current type, no GPU check |
| `V21-LEG5-ENGINE-02-S21` | P2 | `librobne/vm/vm_recommender.go:207-239` | same branch, 4 vCPU/16 GiB exact match |

## Acceptance cases

- [ ] `V21-LEG1-S21-01` — one idle + one active GPU: `remove_gpu` is allowed, but the recommended type **has** at least one GPU; `gpu_count` and the instance's GPU count agree.
- [ ] `V21-LEG1-S21-02` — all-idle GPUs, recommended size == current size, current type resolves only from the GPU catalog: no GPU instance type alongside `remove_gpu`.
- [ ] `V21-LEG5-ENGINE-02-S21` — same, at 4 vCPU/16 GiB with a custom GPU type in the catalog.

The invariant, stated once: **`recommended_instance_type` carries a GPU if and only if the recommendation still requires one** — `instanceGPUs > 0 ⇔ (gpu_action ≠ remove_gpu ∨ activeGPUCount > 0)`. Both branches must satisfy it; the equal-size shortcut is not exempt.

## How to prove closure

Both probes already exist and are recorded in the findings:

```bash
GOFLAGS=-mod=mod go run /tmp/opencode/s21probe.go    # mixed idle+active
GOFLAGS=-mod=mod go run /tmp/opencode/s21probe2.go   # all-idle, equal size
```

Close when `s21probe.go` prints `requireGPUInstance=true` (and a GPU-bearing instance), and `s21probe2.go` prints `instanceGPUs=0` or does not print `remove_gpu` beside a GPU type.

Add a table test over the device mixes — `(idle,active)` ∈ `(0,0)`, `(1,0)`, `(0,1)`, `(1,1)`, `(2,0)`, `(2,1)` — asserting the invariant above for each, and run it through **both** branches by varying the recommended size against the current one. The pre-fix run must fail on the mixed case, and the failure message must name `RequireGPUInstance`/`activeCount`, not an incidental field.

## Cost

`Cost: none at runtime` — pure recommendation math, no query, no allocation added. The change reads a field already computed (`activeCount`) in the same function.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg1/S21.jsonl`, `leg5/engine.jsonl`
- **Introduced by `1324586f` (`fix(#1076)`)** — the fix that closed "an idle GPU VM still recommends a GPU instance" and overshot to "a VM with a live GPU recommends none".
- Cluster 1 of `docs/audit/v21/mechanisms.md` (a fix landed on one of N sibling sites: the guard was added to one branch and not the other).
