# #1006 + #1005 — Staging Ownership and the Namespace Batch

> Internal implementation record (2026-12-05). Issue bodies are unchanged;
> this file is the design/mechanism handoff. Owner-approved design: **#1006
> run-scoped staging** (no coordination, no held connection, no liveness
> machinery) and **#1005 staged namespace batch** (option A — bounded like
> containers, not the VM in-memory precedent).

## #1006 — staged samples belong to a RUN, not a manifest

**Mechanism at head before the fix (verified `6d9a62c9`):** every staging
statement keyed on `manifest_id`. `NewContainerDigestBatch` deleted the
manifest's rows unconditionally, and both the pre-count and the finalize SELECT
read by manifest. Two runs for one manifest are reachable in production:
`consumeMessagesParallelUntilCancelled` serializes only within a partition, so
a duplicate/legacy message on another partition (or a retry on a second
processor replica) runs concurrently; messages without `metadata.manifest_id`
synthesize the same ID for the same org/cluster/date. The overlap therefore
either aborted on the count check or — when counts happened to line up —
computed a digest over BOTH runs' samples.

**Fix:** `container_metric_samples_staging` gains `run_id UUID` and
`created_at TIMESTAMPTZ` (migration 000231). The batch generates one `run_id`
at construction; every INSERT, pre-count, finalize SELECT and delete is scoped
to it. The constructor no longer deletes by manifest: it sweeps rows older than
24h (crash residue — each run deletes its own rows on stage error, finalize
error and success). An ingest outliving the window fails its own count check
and is retried, which is visible rather than silent. UNLOGGED staging still
truncates on a Postgres restart.

Scope boundaries: no advisory lock, no `manifest_ingest_run` CAS table, no
heartbeat. Overlapping runs each finalize a complete distribution; the last
complete writer wins — the documented replacement contract.

## #1005 — one namespace distribution per manifest

**Mechanism at head before the fix:** `partitionContainerFiles` was the only
manifest carve-out. Namespace files reached `processNativeFile` one file at a
time, each computing digests from its own rows and replacing all ~38 columns
(`upsertNamespaceDigests` is a full-replacement ON CONFLICT). When the operator
split a namespace CSV at its packaging threshold (100 MiB default part size,
`maxSplits = 1000`), only the last part survived — percentiles, `sample_count`,
the peak AND the quota-snapshot columns (`computeNamespaceQuotaSnapshot` runs
over that file's rows only). The separate `daily_namespace_quota_digests` MAX
aggregate was clobbered the same way.

**Fix:** `NamespaceDigestBatch` (`internal/ingestion/namespace_batch.go`)
mirrors the container batch:

- files stream into shared `groupedAll` / `groupedBH` maps plus a small
  in-memory quota MAX aggregate (bounded by quota keys, associative — never
  staged);
- past `ROS_INGEST_FLUSH_BATCH_SIZE` (when explicitly set) or the defaults
  (8192 keys / 1M samples), raw samples stage to the new UNLOGGED
  `namespace_metric_samples_staging` table (migration 000232), **run-scoped
  from birth**;
- `Flush` streams staged rows ordered by key, merges each key's in-memory
  remainder, and upserts in key chunks — flushing only on key transitions so a
  key is never split across two replacement upserts;
- the quota fields are staged too, because the digest's quota-snapshot columns
  are computed from the key's samples (the staged-path-equals-in-memory test
  caught this: without them `cpu_request_used_millicores` came back 0).

Dedupe asymmetry preserved: all-hours keys dedupe by `namespace|interval_start`
(equivalent to the stream's global map, since both fields are fixed by the
key); business-hours keys keep duplicates, as the stream path does.

`services.processNamespaceFileBatch` partitions namespace files in
`parallelIngestFiles` (after VM and container), marks files done only after a
successful Flush, re-processes the whole set when any file is un-done (the
#758 crash-window rule), and threads a transient error the same way the other
groups do. The plugin's `IngestCSV` and `ProcessNamespaceCSVToDigests` keep the
standalone per-file last-writer semantics (CLI/tools/tests).

## Test matrix (all mutation-checked)

| Test | Asserts | Mutation that breaks it |
|---|---|---|
| `TestContainerBatch_SecondRunDoesNotDeleteFirstRunsStagedSamples` | run A finalizes its own sample; run B's staging does not enter A | constructor delete by manifest → "this run's staging lost"; manifest-scoped read → count mismatch |
| `TestContainerBatch_StagedPathEqualsInMemoryPath` | staged finalize == in-memory for the same file set | chunking/remainder merge loss |
| `TestNamespaceSplitParts_EqualSingleFileIngest` | two half-day parts == the single-file reference at count/p95/p99/max/mean/quota | per-file replace (the pre-fix path) → 12 vs 24, 120 vs 12000, quota 0 vs 5000 |
| `TestNamespacePerFileIngest_LastPartReplacesWholeDay` | standalone path keeps last-writer | pins the documented asymmetry |
| `TestNamespaceBatch_StagedPathEqualsInMemoryPath` | staged (threshold 1) == in-memory | staging without quota columns → quota 0 |
| `TestNamespaceBatch_SecondRunDoesNotSeeFirstRunsStagedSamples` | run scope on the new table | per-manifest delete/read |
| `TestParallelIngestFiles_NamespaceFilesSameDayAccumulate` | end-to-end: both files done + complete digest + replay no-op | namespace partition removed → per-file numbers |
| `TestParallelIngestFiles_PartialDoneNamespaceReplayReprocessesWholeBatch` | partially-done replay re-digests the whole set | per-file skip would keep part 2 only |

Fixtures are adversarial by construction: the high-usage half and the only
quota snapshot live in part one, so `max`/`p95`/quota (not just
`sample_count`) separate "kept both parts" from "kept the last one".

## Verification

- `go test ./internal/ingestion/ ./internal/services/ ./internal/engine/` —
  green (DB-backed testcontainers; engine includes the migration sequence and
  roundtrip guards).
- `make test-short`, `make lint` (parent + `librobne`), migration lint for
  both new migrations.
- `make docs-generate docs-check-generated docs-lint docs-drift`.
- `latestMigrationVersion` bumped to 232 (the sequence test pins it).

### Live lab verification (2026-12-05, SNO arm64, image `…20261205-085817-6d9a62c9-wt1005`)

Migrations 000231/000232 applied by job `ros-migrate-1005` (schema version
232; both staging tables and their `run_id`/`created_at` columns present).
Payloads were real ROS CSVs in MinIO, delivered as Kafka upload messages with
presigned URLs, so the full download → parse → digest path ran.

**#1005 — split namespace payload.** Three namespaces on one day; part one
carries 10 high-usage rows plus the only quota-used cells, part two carries
2 low-usage rows. A separate single-file control used its own namespaces
(digests are keyed by namespace, so a shared name would confound the result).

| Image | Payload | sample_count | p50 | p95 | max | cpu_request_used |
|---|---|---|---|---|---|---|
| pre-fix | split (2 files) | **10** | **5000** | 9000 | 10000 | 5000 |
| pre-fix | single file | 12 | 4000 | 9000 | 10000 | 5000 |
| fixed | split (2 files), staged (`ROS_INGEST_FLUSH_BATCH_SIZE=2`) | 12 | 4000 | 9000 | 10000 | 5000 |
| fixed | single file | 12 | 4000 | 9000 | 10000 | 5000 |
| fixed | split (2 files), default in-memory path | 12 | 4000 | 9000 | 10000 | 5000 |

Pre-fix, the two per-file streams raced and one part's replacement upsert won:
the stored digest described 10 of the 12 samples (the surviving part is
whichever finished last, not a stable choice). Post-fix, split and single are
identical. The staged run logged five namespace staging batches and
`finalized 36 rows`; both staging tables were empty afterwards.

**#1006 — concurrent same-manifest runs.** Eight duplicate copies of a
20,000-row container CSV were produced with distinct keys (distinct
partitions) under one manifest id, with staging forced.

| Image | Result |
|---|---|
| pre-fix | every copy failed the staged-count invariant — `staged sample count mismatch: wrote 19901, staged 59502 (staging lost — retrying)` — exhausted retries into the DLQ, and no container digests were written |
| fixed | three runs overlapped, each logged `finalized 20000 rows`; zero count mismatches, zero DLQ; final table holds exactly one complete distribution (200 keys × 100 samples), staging tables empty |

The pre-fix `wrote 19901` (one row set short of its own 20,000) is the
cross-run delete removing rows mid-run; the `staged 59502` is the
manifest-scoped read of other runs' rows.

## Known gaps

- No IQE fixture splits a CSV, and the observable outcome needs a real split
  ingest. Coverage is in-repo (testcontainers) plus the live split-payload leg
  above; the IQE gap stays recorded on both issues.

