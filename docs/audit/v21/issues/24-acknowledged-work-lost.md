---
title: Acknowledged work is still dropped without a signal — the HCP tripwire skips the fallback path, a rollout discards pending manifest retries, and a replayed Sources destroy loses the Kruize experiments of the batch it already committed (P2)
issue: 1183
labels: bug, correctness, severity/P2, audit
---

## What happens

Three paths where the system says "handled" and then loses either the work or the observation that would have surfaced it. Two are P2; the third is the same class one step smaller.

**A. The HCP tripwire is blind to the fallback path it exists to cover (P2).**

`#1083` made HCP's `AfterIngest` hook fire by giving it a non-empty coverage payload, and hooks fire only in the container **batch** path (`parallel_ingest.go:468-478`, `plugin.RunIngestHooks`). When the container plugin is disabled and native ingest serves the CSV, `DispatchCSV` finds no enabled container ingestor and `nativeCSVIngestViaPlugins` returns `handled=false` before any hook (`report_processor.go:71-83`), and `processContainerDigestFallback` (`:130-143`) discards the coverage `ParseAndDigestCSV` returns (`_, err := …`) and never runs the HCP hook.

With `hcp` enabled and `container` disabled — a supported combination — a successful fallback ingest carrying an **unpinned** HCP workload leaves the pin-miss counter unchanged. The tripwire reads zero for the exact scenario it was built to detect (`V21-LEG5-DATA-06`, **P2**).

**B. A rollout discards manifest retries it has already acknowledged (P2).**

The synth-manifest debouncer schedules its retry **in memory** — a `time.Timer` on the `sync.Map` entry (`manifest_recommendation_debouncer.go:214-241`) — while the Kafka offset is committed on receipt (`report_processor.go:317-326,351-361`). `ShutdownSynthManifestDebouncers` stops and deletes every pending timer, and startup initialises an empty map and consumes without rehydrating (`cmd/start.go:111-112`).

A processor restart between "attempt failed" and "retry fires" loses the retry permanently: the upload is committed, so it is not replayed, and the cluster's recommendations stay stale until another upload or an explicit replay. This is `#1087`'s acknowledged-then-dropped class on the failure path (`V21-LEG5-MISC-04-S20`, **P2**).

**C. A replayed Sources destroy loses the Kruize experiments of the batch it already committed (P3).**

`cleanupDestroyedCluster` resolves experiment names before the cleanup — that is the `#1008` fix (`sourcesCleaner.go:117-131`) — but the workload DELETEs commit in **independent batches** (`deleteMatchingInBatches`, `:40-71`, called per step). On a later failure the helper returns before the `deleteExperiment` loop, and the names live only in memory.

A replay re-queries `GetWorkloadsByClusterID` **after** the first batches committed, so those rows' names are gone and their Kruize experiments are never deleted (`V21-LEG5-SVC-A-02-S20`, P3). Orphaned experiments keep consuming Kruize's reconcile capacity for a cluster that no longer exists.

## Why

Mechanism 10: **the instrument is not the outcome**, and its sibling — work that is acknowledged somewhere other than where it is retried.

`A` and `B` are the pair worth naming together: both are work that **succeeded enough to be acknowledged** (a committed ingest, a committed offset) and then lost the signal or the retry. Neither loses data on the happy path; both make the unhappy path invisible.

This is the services third of #1176, split on 2026-12-09. The dashboard, the pre-normalisation script and the money splitter are filed separately because each is an independent repair.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-DATA-06` | **P2** | `internal/services/report_processor.go:71-83,130-143` | fallback returns before hooks and discards coverage |
| `V21-LEG5-MISC-04-S20` | **P2** | `internal/services/manifest_recommendation_debouncer.go:214-241` | retry is an in-memory timer; offset already committed; shutdown drops it |
| `V21-LEG5-SVC-A-02-S20` | P3 | `internal/services/housekeeper/sourcesCleaner.go:40-71,117-131` | names only in memory; batches commit independently |

## Acceptance cases

- [ ] `V21-LEG5-DATA-06` — run the `#1083` HCP CSV fixture with `hcp` enabled and `container` disabled: an unpinned HCP workload must increment the pin-miss counter after a successful fallback. The fallback must pass the real coverage to the **same** hook dispatch the batch path uses (`plugin.RunIngestHooks`), not a second implementation.
- [ ] `V21-LEG5-MISC-04-S20` — a restart between a failed attempt and its retry replays the work. Either persist the pending manifest ids (a table, or the existing manifest state) and rehydrate at startup, or do not commit the offset until the retry resolves. State which, because the second changes the at-least-once/latency trade-off.
- [ ] `V21-LEG5-SVC-A-02-S20` — a failure between batches, then a replay, deletes the Kruize experiments for the committed batches. Collect the names durably (or delete the experiments in the same transaction as the rows that name them).

## How to prove closure

```bash
go test ./internal/services/... -count=1
make test-short
```

`DATA-06` and `MISC-04` need integration fixtures, not unit mocks: a real `DispatchCSV` with the plugin set changed, and a real restart (construct, shut down, re-construct) around a failed attempt. A mocked timer proves nothing about what survives a process boundary, and a mocked hook proves nothing about which path dispatches it.

`SVC-A-02` needs a failure injected *between* batches, which the existing `clusterAnalyticsCleanup` seam already allows — use it rather than adding a new one.

## Cost

`Cost: none on the ingest path`.

- `DATA-06` adds one hook dispatch on a path that currently does nothing after the upsert — the same work the batch path already does per ingest.
- `MISC-04` costs either one durable write per **failed** attempt (bounded by failures, not by ingests) or a later offset commit (latency on the success path). Pick with the number named; do not leave it implicit.
- `SVC-A-02` adds one durable write per destroyed cluster (a `workloads`-keyed row or an outbox), not per workload, if the names are staged together.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 10 (*the instrument is not the outcome*).
- Records: `docs/audit/v21/findings/leg5/data.jsonl`, `leg5/misc.jsonl`, `leg5/svc-a.jsonl`.
- Predecessors to cite, not reopen: `#1083` (the hook that never fired — this is the fallback half), `#1087` (acknowledged-then-lost work), `#1008` (the name-before-delete ordering `SVC-A-02` shows is not sufficient).
- Related: **#1171** (the ingestion-batch paths, including the auxiliary-failure/deny-degrade behaviour the fallback shares) and **#1161** (the reship marker — the other acknowledged-then-lost path).
- Split from: **#1176** (2026-12-09).
