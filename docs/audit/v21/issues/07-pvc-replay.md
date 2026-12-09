---
title: PVC digest replay doubles sample_count — the upsert is additive and has no file identity, and #1074's own test commits zero rows before it re-drives (P2)
issue: 1166
labels: bug, ingestion, correctness, severity/P2, audit
---

## What happens

A storage file that **committed successfully** can be ingested again and its contribution is added twice.

`upsertPVCDigestSQL` has no replacement column:

```sql
sample_count = daily_pvc_digests.sample_count + EXCLUDED.sample_count
```

and `usage_bytes_avg` is re-weighted by the pre-existing count. So for every `(pvc, day)` in the re-driven file, `sample_count` doubles and the average is pulled toward the second delivery's mean.

Two windows reach it:

1. **Crash between `tx.Commit` and `markFileDone`** — the next manifest message re-drives a file whose digests are already durable.
2. **Two handlers past the Done check before either commits** — Processing is not an exclusive claim, so a duplicate manifest message can deliver the same file concurrently.

Container and namespace digests are replacement upserts keyed on the day, so they are replay-safe. **PVC is the one additive domain**, and the crash window is already acknowledged for the container batch (`internal/services/parallel_ingest.go:525-533`) — which is why the inconsistency matters.

## Why the existing test cannot see it

`internal/ingestion/retry_concurrency_1074_test.go` was written to prove exactly this property, and its header says so (`:7-9`, "the file now commits atomically, so a re-drive is one application"). But its poison trigger aborts the **first attempt entirely**, so `committed == 0` and the second call is a genuine first insert. The assertion at `:156` reads `4`, never `8`.

The test is `TestUpsertPVCDigests_FailedFileCommitsNothingAndRedriveLandsOnce` (`:104`). Its name is accurate about what it proves — a *failed* file commits nothing — and the property in this issue is about a file that **succeeded**. Atomicity (#1074) guarantees the former; it does not make the latter re-drivable, and the fixture shape cannot distinguish the two.

## Design constraint — do not "fix" this with a replacement upsert

The addition is not accidental: a day can legitimately span split parts, so replacing on conflict would keep only the last part's samples and lose the first. **The code already says so, and already records this exact window as open:**

```
// The remaining window (a full commit followed by a crash before the file is
// marked done) is recorded on #1074 as a per-file idempotency decision, not
// silently claimed fixed here.
```

`#1074` is **closed**, so the deferral is orphaned: the decision it named was never taken up. The fix needs **file identity** — either a `(file, pvc, day)` ledger summed on read, or an applied-files marker consulted before the accumulation. Which one is an implementation decision that must be made against the writer and the read path, not guessed here.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-DATA-05` | P2 | `internal/ingestion/pvc.go:258` | additive conflict update, no file identity; commit and Done are separate operations |
| `V21-LEG1-S18-04` | P2 | `internal/ingestion/retry_concurrency_1074_test.go:104` | the redrive test's first attempt commits zero rows, so it proves an insert, not a replay |

## Acceptance cases

- [ ] `V21-LEG5-DATA-05` — re-driving a **committed** file before its Done marker leaves `sample_count` unchanged; `usage_bytes_avg` is not re-weighted.
- [ ] `V21-LEG1-S18-04` — the redrive test commits on attempt 1, fails only the Done marker, and then asserts equality (not `2N`). The test must fail pre-fix **for this reason**: read the failure message and confirm it names the doubled count, not an incidental fixture error.
- [ ] Two parts of one `(pvc, day)` still sum (24 samples, not 12) — the split-part case that the addition exists to serve.
- [ ] Concurrent duplicate delivery of one file applies once.

## How to prove closure

```bash
go test ./internal/ingestion/ -run 'TestUpsertPVCDigests' -count=1 -v
make test-short
```

The pattern is the existing test's real name (`TestUpsertPVCDigests_FailedFileCommitsNothingAndRedriveLandsOnce`), so the run is not vacuous — check that the output says `ok` with a non-zero test count, not `no tests to run`.

The new replay case must fail on the parent commit. Vary the fixture so the two deliveries cannot be confused: give part 1 and part 2 different `sample_count` values (e.g. 5 and 7) and assert `12`, then re-drive part 1 and assert `12` again — a same-value fixture would pass under a replacement fix that silently drops the second part.

## Cost

`Cost: +1 bookkeeping row (or +1 conflict-key column) per storage file; read path unchanged.` The alternative fix — replacement — has no write cost and is wrong, because it drops split-part accumulation. The chosen mechanism's cost is quantified at implementation.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159), mechanism 4.
- Records: `docs/audit/v21/findings/leg5/data.jsonl`, `docs/audit/v21/findings/leg1/S18.jsonl`.
- Cross-leg agreement: found independently by the boundary leg and the fix audit (judging #1074), from different directions. This is the campaign's strongest evidence class, and it is the reason this unit ranks above its P2 label.
- Predecessor: #1074 (atomic commit — correct, and not the property this issue is about). **Its own body deferred this window to #1074 and #1074 is closed**, which is why the gap is still open rather than a duplicate.
