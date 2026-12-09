---
title: The operator's signals report success while work is lost — a tripwire that never fires, retries dropped at rollout, an inverted dashboard threshold, and a batch unbounded across partitions (P2)
issue: 1176
labels: bug, correctness, severity/P2, audit
---

## What happens

Six findings on the **operational** surface: the counters, dashboards, retries and maintenance scripts an operator uses to decide the system is healthy. Four are P2 because each one is a case where the instrument says "fine" and the work is not.

**A. The HCP tripwire is blind to the fallback path it exists to cover.**

`#1083` made HCP's `AfterIngest` hook fire by giving it a non-empty coverage payload. Hooks fire only in the container **batch** path (`parallel_ingest.go:473`). When the container plugin is disabled and native ingest serves the CSV, `DispatchCSV` finds no enabled container ingestor and returns **before** hooks (`report_processor.go:68-83`), and `processContainerDigestFallback` (`:130-143`) discards the coverage `ParseAndDigestCSV` returns and never runs the HCP hook. So with `hcp` enabled and `container` disabled — a supported combination — a successful fallback ingest carrying an **unpinned** HCP workload leaves the pin-miss counter unchanged. The tripwire reads zero for the exact scenario it was built to detect (`V21-LEG5-DATA-06`, **P2**).

**B. A rollout discards manifest retries it has already acknowledged.**

The synth-manifest debouncer schedules its retry **in memory** — a `time.Timer` on the `sync.Map` entry (`manifest_recommendation_debouncer.go:218-241`) — while the Kafka offset is committed on receipt (`report_processor.go:317-326,351-361`). `ShutdownSynthManifestDebouncers` stops and deletes every pending timer, and startup initialises an empty map and consumes without rehydrating (`cmd/start.go:111-112`). A processor restart between "attempt failed" and "retry fires" loses the retry permanently: the upload is committed, so it is not replayed, and the cluster's recommendations stay stale until another upload or an explicit replay. This is the same class as `#1087`'s acknowledged-then-dropped work, on the failure path (`V21-LEG5-MISC-04-S20`, **P2**).

**C. The success-ratio panels cannot show a failure as red.**

Both panels set `thresholdsStyle.mode: "off"` and store absolute steps `green` (base) then `red` at `0.8` — with the panel's unit `percentunit` and range 0–1, red is the **top** interval. A ratio of 0.75 therefore renders **green**, and lowering the threshold into range would not change the shading because the style is off. The regression test asserts the panel's range, not the colour (`dashboards/grafana-dashboard-insights-rosocp-general.configmap.yaml:1048-1068`; the namespace twin at `:1280-1298`; `V21-LEG5-MISC-06-S36`, **P2**). An on-call engineer's first dashboard reports a 75% success ratio as healthy.

**D. The documented pre-normalisation step can exceed its own batch size.**

`scripts/pre-normalize-workload-type.sh` batches on bare `ctid` and joins the `UPDATE` on `ctid` alone (`:62-71`). A tuple address is local to its **physical relation** and repeats in every monthly partition; the parent `UPDATE` reaches all of them. On a pre-lowercase installation with several populated digest partitions, one "batch" updates and locks far more rows than `ROS_NORMALIZE_BATCH_SIZE`, and the target's `workload_type` is not re-checked, so already-normalised rows at the same addresses are rewritten too (`V21-LEG5-ENGINE-04-S37`, **P2**). The script is the operator's instructed way to make `000152` cheap — being unbounded defeats the reason it exists.

**E. A replayed Sources destroy loses the Kruize experiments of the batch it already committed.**

The workload deletes commit in independent batches (`sourcesCleaner.go:46-61,68-70`). On a later failure the helper exits before calling Kruize, and the names it collected live only in memory (`:119-129`). A replay re-queries `GetWorkloadsByClusterID` — **after** the first batch committed — so those rows' names are gone and their Kruize experiments are never deleted (`V21-LEG5-SVC-A-02-S20`, P3). Orphaned experiments keep consuming Kruize's reconcile capacity for a cluster that no longer exists.

**F. The hardened dollar splitter still accepts a sign in the fraction.**

`SplitDollarsAndCents` counts the leading sign as a second character and then `ParseInt`s the fraction, which accepts a sign, so `"12.+5"` returns `(12, 5, nil)` and renders `$12.05` (`internal/money/format.go:140-155`). `#1079` closed the tenfold one-digit error and the ignored-`ParseInt` path; the signed fraction slipped through the same length checks (`V21-LEG5-MISC-05-S28`, P3, with a one-file probe reproduction).

## Why

Mechanism 10 of the review: **the instrument is not the outcome.** A tripwire counter, a retry timer, a dashboard threshold, a batch limit — each is a promise about what the system will notice or bound. Each of these promises is made somewhere other than where the work happens, and the two were never joined.

`DATA-06` and `MISC-04` are the pair worth naming together: both are about work that **succeeded enough to be acknowledged** (a committed ingest, a committed offset) and then lost the signal that would have surfaced it. Neither loses data on the happy path; both make the unhappy path invisible.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-DATA-06` | **P2** | `internal/services/report_processor.go:126-143` | fallback discards coverage and skips enabled `AfterIngest` hooks |
| `V21-LEG5-MISC-04-S20` | **P2** | `internal/services/manifest_recommendation_debouncer.go:224-241` | retry is an in-memory timer; offset already committed; shutdown drops it |
| `V21-LEG5-MISC-06-S36` | **P2** | `dashboards/grafana-dashboard-insights-rosocp-general.configmap.yaml:1048-1068` | `thresholdsStyle: off`; red is the top interval |
| `V21-LEG5-ENGINE-04-S37` | **P2** | `scripts/pre-normalize-workload-type.sh:62-71` | `ctid` batch joined across partitions; no target predicate |
| `V21-LEG5-SVC-A-02-S20` | P3 | `internal/services/housekeeper/sourcesCleaner.go:119-129` | Kruize names only in memory; batches commit independently |
| `V21-LEG5-MISC-05-S28` | P3 | `internal/money/format.go:140-155` | `ParseInt` accepts a signed fraction |

## Acceptance cases

- [ ] `V21-LEG5-DATA-06` — run the `#1083` HCP CSV fixture with `hcp` enabled and `container` disabled: an unpinned HCP workload must increment the pin-miss counter after a successful fallback. The fallback must pass the real coverage to the same hook dispatch the batch path uses — not a second implementation.
- [ ] `V21-LEG5-MISC-04-S20` — a restart between a failed attempt and its retry replays the work. Either persist the pending manifest ids (a table or the existing manifest state) and rehydrate at startup, or do not commit the offset until the retry resolves. State which, because the second changes the at-least-once/latency trade-off.
- [ ] `V21-LEG5-MISC-06-S36` — at a 0.75 ratio the panel renders red; the test asserts the resolved colour (or at minimum that the red step is **below** the green base), not just the axis range.
- [ ] `V21-LEG5-ENGINE-04-S37` — two partitions with one uppercase row each at the same `ctid`, `LIMIT 1`, updates exactly one row; the `UPDATE` re-applies the `workload_type != lower(workload_type)` predicate to the target.
- [ ] `V21-LEG5-SVC-A-02-S20` — a failure between batches, then a replay, deletes the Kruize experiments for the committed batch. Collect the names before the first commit, or record them durably.
- [ ] `V21-LEG5-MISC-05-S28` — `"12.+5"` is an error; `"-12.50"` stays `(-12, 50)`.

## How to prove closure

```bash
go test ./internal/services/... ./internal/money/... -count=1
make test-short
# dashboard: re-render the configmap and assert the resolved thresholds, per S36
# script: the two-partition ctid fixture in a disposable database, per ENGINE-04
```

`DATA-06` and `MISC-04` need integration fixtures, not unit mocks: a real `DispatchCSV` with the plugin set changed, and a real restart (construct, shut down, re-construct) around a failed attempt. A mocked timer proves nothing about what survives a process boundary.

## Cost

`Cost: none on the hot path`.

- `DATA-06` adds one hook dispatch on a path that currently does nothing after the upsert — the same work the batch path already does per ingest.
- `MISC-04` costs either one durable write per failed attempt (bounded by failures, not by ingests) or a later offset commit (latency on the success path). Pick with the number named; do not leave it implicit.
- `MISC-06` and `MISC-05` are config/parse only.
- `ENGINE-04` changes the `ctid` batch to carry a partition qualifier, which may turn one scan into one per partition — measured by the script's own `updated` counter, and bounded by the batch size instead of by partitions × batch.
- `SVC-A-02` moves the name collection before the first commit; same query, earlier.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 10 (the instrument is not the outcome), plus the operations/observability residual.
- Records: `docs/audit/v21/findings/leg5/data.jsonl`, `leg5/misc.jsonl`, `leg5/svc-a.jsonl`, `leg5/engine.jsonl`.
- Predecessors to cite, not reopen: `#1083` (the hook that never fired — this is the fallback half), `#1087` (acknowledged-then-lost work), `#1079` (the money splitter), `#1077` and `#1076` family for the `000152` normalisation path.
- Related: **#1171** (the ingestion-batch paths, including the aux-failure/deny-degrade behaviour the fallback shares) and **#1161** (the reship marker, the other acknowledged-then-lost path).
