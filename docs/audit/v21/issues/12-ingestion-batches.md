---
title: Ingestion batches — an auxiliary failure kills the primary payload, a wholesale row rejection completes silently, and a denied plugin silently keeps the lossy path (P2)
issue: 1171
labels: bug, ingestion, correctness, severity/P2, audit
---

## What happens

The batch ingestor was built to make large CSVs safe: stage by cardinality, dedupe, keep auxiliary domains from defeating the primary. Twelve findings say it does not hold its own contract. They fall into four groups.

**A. Auxiliary work can defeat the primary payload.**

Business-hours GPU/node prune failures are propagated from the batch constructor (`internal/bhschedule/prune.go:31-38,55-60`), and `processContainerFileBatch` treats constructor failure as setup failure — so the post-commit `AuxiliaryError` handling never runs and **the customer's container digests never land because a prune of obsolete auxiliary rows failed** (`V21-LEG5-DATA-03`, **P2**).

The mirror: when the auxiliary flushes fail *and* `deleteStagedContainerRun` then errors, `Flush` returns the delete error at `internal/ingestion/container_batch.go:380` before the `auxFailures` check at `:383`, so the degradation is reported nowhere — no `ingest_hooks_failed` flag, no `ros_ocp_plugin_hook_errors_total` increment (`V21-LEG1-S17-04`).

**B. Success is reported for a payload that ingested nothing.**

`forEachNamespaceCSVRow` and `forEachCSVRow` count skipped rows and return `(0, nil)` when every row was rejected. `AddFile` returns no error, `Flush` logs "no rows parsed" and returns nil, all the manifest's files are marked done — **the digest tables are silently not updated while the manifest reports success**. The #999/#1086 guard was added to the VM family in this same diff and not to container or namespace (`V21-LEG1-S17-01`).

**C. Denying a plugin degrades the domain instead of disabling it.**

`ROS_DISABLED_PLUGINS=namespace` gates the #1005 batch (`internal/services/parallel_ingest.go:116`). With the plugin denied, namespace CSVs still ingest — one file at a time — through the full-replacement per-file stream. A namespace CSV split at the packaging threshold therefore stores **only the last part's samples**: `sample_count`, p95/p99/max and the ResourceQuota snapshot describe part N, and recommendations are computed from that partial distribution (`V21-LEG1-S18-01`, **P2**; same mechanism at `V21-LEG5-DATA-02`). Denying a plugin is documented as turning the domain off, not as degrading it, and the test at `internal/ingestion/namespace_batch_test.go:176-190` pins the lossy behaviour while calling the path "the standalone ingest used by CLI/tools" — a claim the caller graph contradicts (`internal/services/report_processor.go:630` is a server processor).

**D. Ordering and idempotence in the writers.**

- Namespace quota digests are flushed by ranging a Go map in random order, one autocommit upsert per entry, with no deterministic sort and no `WithDeadlockRetry` — both required by `docs/agents/db-upsert-safety.md`. Two overlapping runs can deadlock `40P01`, costing a whole-manifest retry (`V21-LEG1-S17-02`).
- Business-hours namespace digests count duplicate `(namespace, interval_start)` rows twice while all-hours dedupes them, so the two schedules disagree for the same day (`V21-LEG1-S17-06`).
- `node_gpu_cards` is replaced unconditionally, so a later UUID-less re-drive of the same node-day writes NULL and consumers fall back to allocatable slots — overstating physical cards on time-sliced nodes, the distortion #1094 added the column to remove (`V21-LEG1-S17-03`).
- The four `hosted_*` refresh upserts have no `collected_at` ordering guard, so a stale payload delivered late regresses stored counters; every refresh fixture grows the counter, so no test can see it (`V21-LEG1-S18-03`).

**E. Two guards that cannot fail** (cluster 2, filed here because they sit in this unit's files): the sibling-node GPU assertion builds its lookup key with a 10:00 `BucketDate` against a midnight-truncated map, so the guarded assert is skipped (`V21-LEG1-S18-02`); and `b.coverage` / `b.quotaAggs` are never staged, so row-unique keys grow them for the whole manifest and defeat the staging memory bound (`V21-LEG1-S17-05`).

## Why

Each rule was written for one path and not applied to its siblings — cluster 1 of the review, in the ingestion layer. The auxiliary-failure rule exists (post-commit `AuxiliaryError`) but the constructor runs before it; the row-rejection guard exists (VM family) but not for the other two families; the plugin-off fallback exists but nobody asked whether the remaining path is lossless.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-DATA-03` | **P2** | `internal/ingestion/container_batch.go:119` | auxiliary prune error propagated before post-commit handling |
| `V21-LEG1-S18-01` | **P2** | `internal/ingestion/namespace_batch_test.go:176`, `internal/services/parallel_ingest.go:678` | plugin deny silently routes to the per-file replacement path |
| `V21-LEG5-DATA-02` | P3 | `internal/services/parallel_ingest.go:678` | same, across split parts |
| `V21-LEG1-S17-01` | P3 | `internal/ingestion/namespace_batch.go:127`, `internal/ingestion/csvparser.go:102-123` | `(0, nil)` on wholesale row rejection |
| `V21-LEG1-S17-02` | P3 | `internal/ingestion/namespace_batch.go:265` | map-iteration upsert, unsorted, no deadlock retry |
| `V21-LEG1-S17-04` | P3 | `internal/ingestion/container_batch.go:378` | aux failures dropped when the staged-run delete errors |
| `V21-LEG1-S17-05` | P3 | `internal/ingestion/container_batch.go:84` | `coverage`/`quotaAggs` never staged |
| `V21-LEG1-S17-06` | P3 | `internal/ingestion/namespace_batch.go:416` | duplicate intervals double-count in BH only |
| `V21-LEG1-S17-07` | P3 | `internal/ingestion/container_batch.go:278` | log prints `queued`, not `staged` |
| `V21-LEG1-S17-03` | P3 | `internal/ingestion/node_digest.go:384` | `node_gpu_cards` replaced with NULL |
| `V21-LEG1-S18-02` | P3 | `internal/ingestion/node_digest_test.go:415` | dead assertion (10:00 key vs midnight map) |
| `V21-LEG1-S18-03` | P3 | `internal/ingestion/apitax_test.go:36` | refresh fixtures only grow; stale redelivery untested |

## Acceptance cases

- [ ] `V21-LEG5-DATA-03` — with only the auxiliary prune failing, primary container digests still commit and the file status reflects success plus a recorded auxiliary degradation.
- [ ] `V21-LEG1-S18-01` — `ROS_DISABLED_PLUGINS=namespace` stores **nothing** for namespace CSVs (domain off), or the batch path still runs (domain on). Part-N-only storage is not a third outcome.
- [ ] `V21-LEG1-S17-01` — a container/namespace CSV whose every row fails parsing returns an error and the manifest marks the file failed. Same guard the VM family got in #999/#1086.
- [ ] `V21-LEG1-S17-02` — quota upserts are sorted by key and wrapped in the shared deadlock retry.
- [ ] `V21-LEG1-S17-04` — both the delete error and the auxiliary failures are reported on the same attempt.
- [ ] `V21-LEG1-S17-05` — staging clears `coverage`/`quotaAggs` at the threshold, or their bound is documented and enforced.
- [ ] `V21-LEG1-S17-06` — BH and all-hours digests agree on a duplicated-interval fixture.
- [ ] `V21-LEG1-S17-07` — a 1,500-sample stage logs `1500`, not `500`.
- [ ] `V21-LEG1-S17-03` — a UUID-less re-drive does not clear an existing `node_gpu_cards`.
- [ ] `V21-LEG1-S18-02` — the sibling-node assertion fails when gpu-b's card is folded into gpu-a (mutation-checked).
- [ ] `V21-LEG1-S18-03` — a redelivered **older** snapshot does not regress a `hosted_*` counter.

## How to prove closure

```bash
go test ./internal/ingestion/... ./internal/services/... -count=1
make test-short
```

Two of these need fixtures that do not exist yet: a constructor-time auxiliary failure (for `DATA-03`) and a split namespace CSV with the plugin denied (for `S18-01`). Build them from the #1005 two-part fixture rather than inventing a new one — `DATA-02`'s record names that fixture and the expected `sample_count` (24, not 12).

Mutation-check `S18-02`: fold gpu-b's card into gpu-a and confirm the test fails. Today it passes, which is the finding.

## Cost

`Cost: none at runtime` for the failure-path and logging fixes. The staging-map bound (`S17-05`) trades peak heap for one extra flush boundary and is quantified with the benchmark at implementation; the `S17-02` sort is O(k log k) on the quota-key count, already bounded by the file.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanisms 1, 2 and 4.
- Records: `docs/audit/v21/findings/leg1/S17.jsonl`, `docs/audit/v21/findings/leg1/S18.jsonl`, `docs/audit/v21/findings/leg5/data.jsonl`.
- Predecessors to cite, not reopen: #858 (staged-sample accounting — the log line repeats it), #999/#1086 (the VM row-rejection guard), #1005 (batch path), #1006 (runID overlap), #1007 (fixtures replay identical bytes, which is why stale redelivery is invisible), #1083 (row gate), #1094 (`node_gpu_cards`).
- Rule the unit violates as a class: `docs/agents/db-upsert-safety.md` (map-driven upserts need a deterministic order and a deadlock retry).
