---
title: Two surfaces, two identities — variation sorts read the pinned row, a tag exclude folds its arity, UUIDs compare as text, restart_count is a mean, and a tiny weight rounds to zero (P2)
issue: 1174
labels: bug, correctness, severity/P2, audit
---

## What happens

Fifteen findings across `internal/model`, `internal/tags`, `librobne` and `cmd/robne`, with one shape: **two places decide what a row *is*, and disagree.** The sort key names one row while the response shows another; the exclude asks for "neither" and gets "not both"; the duplicate check compares text where PostgreSQL compares bytes; the parser assumes a count that the operator averages.

**A. The compat variation sort reads one row, the response shows another.** `compatContainerVariationColumn` maps all twelve per-term/per-engine variation keys onto `recommendation_sets.variation_cpu_request_pct` (or `_memory_`), and its doc comment states every key "resolves to that row's variation — the value the response displays" (`container_compat_order.go:20-22`). That holds only for the pinned pair: both compat paths pin `term IN ('short','short_term') AND engine='cost'` before ordering (`recommendation_set.go:145-148`, `recommendation_hcp.go:197`), while `RecommendationsJSON` is synthesized from **all** sibling rows (`recommendation_set.go:182-204`). Sorting by `cpu_variation_medium_performance` therefore orders by the short/cost column and displays medium/performance values — the order contradicts the column the client sorted by, for 10 of the 12 keys (`V21-LEG1-S13-01`, **P2**). Before this hunk those keys sorted an all-NULL column; the change makes the order plausible-looking instead of absent.

**B. `exclude` with two filters means "not both".** `composeExistsClauses` splits directions, then passes the **whole** exclude slice to one `build()` and prefixes a single `NOT` (`tag_filters.go:406-437`); `tagFilterAPIExistsClause` ANDs each filter inside that one `EXISTS` (`:480-497`). So `exclude[tag:environment]=production&exclude[tag:team]=legacy` emits `NOT (has_env AND has_team)`, and a row tagged production but not legacy **survives** the exclusion. Every sibling negates per filter — `applyAPITagFiltersToKeys:282-290`, `applyDBTagFiltersToKeys:307-313`, `applyDBTagFiltersToClusterNamespace:376-380` — so API mode and DB mode disagree on identical rows, and the quota/node surfaces disagree with the container/namespace list (`V21-LEG1-S14-01`, **P2**). The test that should catch it counts `EXISTS` blocks, which is 2 for one include plus one exclude and stays 2 for N excludes; no fixture carries two excludes.

**C. Cluster identity is compared as text, persisted as `uuid`.** `validate.go:75-90` keys its duplicate map on `strings.TrimSpace(cluster_uuid) + "\x00" + namespace`; `sync.go` writes the same values through `unnest($2::uuid[])`, which normalises case and accepts braced and hyphenless forms. Two spellings of one UUID pass the check, collapse at the cast, and compete for a single `UPDATE` target — the replay-dependent outcome the check was added to reject (`V21-LEG3-S06-01` P3, `V21-LEG5-API-B-06` **P2**). The validator also trims and the writer does not (`validate.go:76-81` vs `sync.go:117`): a whitespace-only entry passes validation, then fails the uuid cast and kills the **whole org sync** — after `sync.go:123-134` has already wiped `resolved_tags` (`V21-LEG3-S06-02`, P3). The repo already solved this class once: `canonicalClusterUUID` exists because identifiers arrive in non-canonical spellings (`#951`).

**D. The parser assumes a count the operator averages.** `koku-metrics-operator`'s `averageVMSamples` lists `restart_count` in `numericKeys` and writes `floatToString(sum/count)` (`vm_collector.go:199-232`), so the column is a **mean**: 2 then 3 becomes `2.500000`. `parseOptionalInt32` rejects any non-integral value (`parse_vm.go:586-593`), `parseVMRecord` returns the error, and `ScanVM` counts the row skipped and continues (`:350-357`) — the VM loses its CPU, memory and disk usage for the interval, and its restart evidence never reaches the crash-loop notification that exists to catch it (`V21-LEG3-S19-03`, **P2**). If every row of a single-VM payload is affected, `load.go`'s all-rows-unparseable guard turns the file into a hard error.

Three neighbours sit in the same arithmetic:

- Non-finite container counts still slip through: `ParseFloat` accepts `NaN`/`Inf` and `int64(math.Round(f))` converts an unrepresentable value (`parse.go:445-455`, `V21-LEG5-DATA-01`, P3).
- The weighted digest **rounds a valid weight to zero**: `math.Round(weights[i]*10000)` drops any weight below `0.00005`, so the accepted `off_hours_weight: 0.00001` yields P95=0 and zero samples where the all-hours digest reports P95=20 over 21 samples — a uniform-weight parity break that `#1017` was supposed to have closed (`digest.go:118-126`, `V21-LEG5-SVC-A-05-S26`, **P2**).
- `Kinds` is computed but `gpu_container_digests.workload_type` is stamped `deployment` (`pgdigest/write_gpu.go:18,67`), so a statefulset's MIG id and its container recommendation id cannot be joined by id (`V21-LEG3-S19-02`, P3).

**E. Coverage claims that count the wrong thing.**

- `GroupGPURecsByNodeAndModel` takes `min` of `DataDays` but **skips zero** (`group.go:55-58`), so a group of `[0, 7]` reports 7. The comment names the trade-off deliberately (`#1076`: a rec built without the field must not zero the group) — the finding's ask is to distinguish *unset* from *observed zero*, not to reverse the decision (`V21-LEG1-S25-03`, P3).
- `windowDigests` with `windowDays == 0` computes `cutoff = latest + 1 day` and takes nothing; `ComputePVCRecommendation` then early-returns healthy with `DataDays 0` for a series whose max usage is 90% (`pvc/recommend.go:62-78`, `V21-LEG1-S25-04`, P3). The replica target got the `#1076` zero-fallback; the PVC window did not. Config validation rejects 0 at entry, so this bites embedding/library callers.
- The reship tenant-scope guard uses **one org** for all four fixture manifests (`report_file_status_test.go:65-90`); dropping the `org_id` predicate from the surviving `DELETE` (`report_file_status.go:181`) would not fail it (`V21-LEG5-DATA-04`, P3).
- API tag exclusion has a cross-org include test but no cross-org **exclude** test (`tag_filters.go:334-351`); the production predicate is correct today (`V21-LEG5-DATA-07`, P3).

**F. Two latent keyset incoherences** in the container reader, both currently unreachable — recorded because the guard that keeps them unreachable is a hardcoded `true`:

- `getNativeRecommendationsDistinct` puts the variation pin in a `WHERE` where the keys path puts it in a `LEFT JOIN` (`recommendation_set_native.go:649-656` vs `:414-424`), so re-routing it would silently drop pin-less containers the other path keeps (`#996`/`#850` semantics; `V21-LEG1-S13-02`, P3).
- The keys seek passes raw `opts.OrderHow` while the page orders with the defaulted value (`container_recommendation_pagination.go:140-153` vs `recommendation_set_native.go:444-446`), so an empty `OrderHow` plus a cursor orders DESC and seeks ASC (`V21-LEG1-S13-03`, P3). `ListAPIOptions` always defaults it today.

## Why

Mechanism 5 of the review: **identity by convention**. A sort key, a dedupe key, a container id, a "days observed" count — each is a stand-in for a row's identity, and each is computed at a second site with a different rule. The two P2s are the ones where the disagreement is **visible in a served response** (wrong order, wrong exclusion); the rest mis-size or mis-join a data set.

The tag-exclude case is worth naming as the sharpest: three sibling implementations get it right, one gets it wrong, and the shared test only counts blocks. That is not a missing feature — it is a diverged copy.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S13-01` | **P2** | `internal/model/container_compat_order.go:25-54` | every variation key maps to the pinned row's column; response shows each row's own |
| `V21-LEG1-S14-01` | **P2** | `internal/model/tag_filters.go:406-437` | one `NOT` over the exclude *conjunction*; siblings negate per filter |
| `V21-LEG5-API-B-06` | **P2** | `internal/tags/validate.go:75-89` | duplicate key is trimmed text; persistence is `uuid[]` |
| `V21-LEG3-S19-03` | **P2** | `librobne/csv/parse_vm.go:583-601` | `restart_count` is a mean; fractional → whole row dropped |
| `V21-LEG5-SVC-A-05-S26` | **P2** | `librobne/digest/digest.go:108-132` | `weights*10000` rounds a valid weight to 0 and drops it |
| `V21-LEG3-S06-01` | P3 | `internal/tags/validate.go:75-90` | same as `API-B-06`, from the tag-sync side |
| `V21-LEG3-S06-02` | P3 | `internal/tags/validate.go:76-81` | validator trims, writer does not; whitespace entry kills the org sync after the reset |
| `V21-LEG5-DATA-01` | P3 | `librobne/csv/parse.go:445-455` | non-finite count accepted |
| `V21-LEG3-S19-02` | P3 | `librobne/csv/digest_gpu.go:178-184` | `Kinds` computed, `workload_type` hard-coded `deployment` |
| `V21-LEG1-S25-03` | P3 | `librobne/gpu/group.go:55-58` | group `DataDays` skips zero → reports the strongest container |
| `V21-LEG1-S25-04` | P3 | `librobne/pvc/recommend.go:62-78` | `windowDays 0` → empty window → healthy |
| `V21-LEG5-DATA-04` | P3 | `internal/model/report_file_status_test.go:65-90` | reship scope guard is single-org |
| `V21-LEG5-DATA-07` | P3 | `internal/model/tag_filters.go:334-351` | exclude has no cross-org negative control |
| `V21-LEG1-S13-02` | P3 | `internal/model/recommendation_set_native.go:649-656` | pin as `WHERE` vs `LEFT JOIN` — divergent populations |
| `V21-LEG1-S13-03` | P3 | `internal/model/container_recommendation_pagination.go:140-153` | seek uses raw `OrderHow`, order uses the defaulted one |

## Acceptance cases

- [ ] `V21-LEG1-S13-01` — for each of the 12 variation keys, the served order matches the value shown in that column. The cheap honest options are (a) sort by the sibling row for that term/engine, or (b) remove the non-representative keys from the compat sort whitelist and document it. Pick one; do not leave the comment claiming what the code does not do.
- [ ] `V21-LEG1-S14-01` — `exclude[tag:environment]=production` + `exclude[tag:team]=legacy` drops a row tagged production-only, and matches the db-mode result on the same fixture; the test asserts **per-filter** negation (e.g. one `NOT EXISTS` per exclude, or execute it).
- [ ] `V21-LEG5-API-B-06` / `V21-LEG3-S06-01` — one duplicate check, keyed by parsed UUID, used by the validator on both sides.
- [ ] `V21-LEG3-S06-02` — a whitespace-only entry is rejected by the validator (400), or normalised by the writer; either way the org reset and the `UPDATE` agree on what an empty value is.
- [ ] `V21-LEG3-S19-03` — a row with `restart_count=2.500000` parses (round or keep as a mean), and the VM keeps its usage and its crash-loop evidence. Coordinate with `koku-metrics-operator` if the field is to become an integer there instead — that is a producer contract change, not a parser tweak.
- [ ] `V21-LEG5-SVC-A-05-S26` — `off_hours_weight: 0.00001` over a fully observed off-hours day gives the same digest as the all-hours sample set (uniform parity), or the accepted minimum is raised and documented. Test with the smallest accepted value, not `0.5`.
- [ ] `V21-LEG5-DATA-01` — `NaN`/`Inf` in a container count is rejected or treated as missing, never converted.
- [ ] `V21-LEG3-S19-02` — a statefulset GPU container's persisted digest carries `workload_type=statefulset` and its MIG id matches its container recommendation id.
- [ ] `V21-LEG1-S25-03` — an unset `DataDays` is distinguishable from `0`; the group reports the weakest *known* value or "unknown", never the strongest.
- [ ] `V21-LEG1-S25-04` — `windowDays 0` is either an error at the library boundary or falls back like the replica target.
- [ ] `V21-LEG5-DATA-04` — drop the `org_id` predicate from the reship `DELETE` and the suite fails.
- [ ] `V21-LEG5-DATA-07` — an exclusion executed with a second org's fixture retains the caller's row.
- [ ] `V21-LEG1-S13-02` / `V21-LEG1-S13-03` — either delete the dead path / make `OrderHow` a required parameter, or add the test that pins the divergence. A hardcoded `true` is not a guard.

## How to prove closure

```bash
go test ./internal/model/... ./internal/tags/... ./librobne/... ./cmd/robne/... -count=1
make test-short
```

Four of these need fixtures the current suites lack: two excludes in one api-mode request; a payload with two UUID spellings of one cluster; a VM row with a fractional `restart_count`; and the minimum accepted `off_hours_weight`. Each is a mutation-check test — remove the fix and the named case must fail for that reason (see `docs/agents/adversarial-fixtures.md`).

## Cost

`Cost: none at runtime` for the identity comparisons (text → parsed UUID is the same order of work on a payload that is already bounded by the request), the `restart_count` parse (same call), the digest weight (an extra `> 0` after rounding, already there), and `DataDays`/`windowDays` (integer branches).

The exclude fix changes predicate **shape**: `N` exclude filters become `N` `NOT EXISTS` blocks instead of one. That is the shape the db branch and the sibling helpers already emit, and `N` is bounded by the request's filter count — a query-plan concern to confirm with `EXPLAIN` on the largest supported request, not a silent regression.

`V21-LEG1-S13-01` may add a join per sorted request if option (a) is chosen; option (b) removes work. Measure whichever lands with `EXPLAIN (ANALYZE, BUFFERS)` on a container list at the 4K tier before calling it free.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 5 (identity by convention).
- Records: `docs/audit/v21/findings/leg1/S13.jsonl`, `leg1/S14.jsonl`, `leg1/S25.jsonl`, `leg3/S06.jsonl`, `leg3/S19.jsonl`, `leg5/data.jsonl`, `leg5/api-b.jsonl`, `leg5/svc-a.jsonl`.
- Predecessors to cite, not reopen: `#996` and `#850` (the pin-as-left-join product decision), `#951` (`canonicalClusterUUID`), `#999` (the float-string parser this finding extends), `#1017` (uniform weight parity), `#1076` (the `DataDays`/`windowDays` zero decision).
- Sibling: **#943** — the GPU card inventory, whose identity questions (`S10-04`, `S10-05`) are the same class and are folded into `#1163`.
