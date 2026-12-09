---
title: The served list contract still leaks through four holes — CSV exports one page, accepted filters are not applied, cursors encode the pre-projection rank, and a disabled plugin answers detail (P2)
issue: 1172
labels: bug, correctness, severity/P2, audit
---

## What happens

Seven P2 findings and four P3s in `internal/api` share one shape: the route **accepts** a request shape and then serves something else. They group into five mechanisms.

**A. CSV still streams one JSON page — and the guard that exists to catch it enumerates six handlers.**

`internal/api/csv_page_size_census_test.go:19-37` states "every CSV export must query with `RECORD_LIMIT_CSV` and no offset", then iterates a closed list of six handlers. **VM history and node utilization are not in the list**, and both have the defect the test claims to rule out:

- `GET /recommendations/openshift/vms/{vm_name}/history?format=csv` with an offset mid-set returns the 20-row JSON page; the handler never resets offset and never raises the limit (`handlers_vm_history.go`, `vm_rec_history.go:59` applies `LIMIT/OFFSET` directly).
- `GET …/node-utilization?format=csv` starts at `defaultNodeUtilLimit` (10), resolves CSV without resetting the window, binds window+1, cuts at the JSON limit and streams the cut page (`handlers_node_utilization.go:537-597`). A cluster with more than ten nodes for one term/engine exports ten even though `RecordLimitCSV` is 1000.

This is the `#1028` class, and the census is the `partial fix is invisible` failure it was written to prevent (`V21-LEG1-S02-01`, **P2**; `V21-LEG5-API-A-05`, **P2**).

**B. Filters the gate accepts are never read.**

The query gate accepts `filter[x]`, `filter[exact:x]` and `exclude[x]` for every route whose vocabulary lists `x`. Three readers then read only the include spelling, or delete the predicate:

- **Cluster detail drops term exclusion.** The vocabulary accepts term exclusions and `MapNativeNamespaceQueryParameters` emits `ns.term NOT IN`; `clusterNamespaces` deletes that predicate (`handlers_clusters.go:468`) and pins the positive term (`:467`). Excluding `medium_term` still returns medium-term namespaces (`V21-LEG5-API-A-01`, **P2**).
- **Node utilization skips the alias readers.** `respondNodeUtilizationRecs` calls `FirstFilter(node)` only (`handlers_node_utilization.go:241-273`); an accepted `exact:node_name` alias or `exclude` alias returns the unfiltered page (`V21-LEG5-API-A-07`, **P2**).
- **`filter[stale]` validation reads one of four spellings.** `applyRecommendationStaleFilter` uses `queryparams.FirstFilter(c,"stale")` (`utils.go:1028-1043`), so `exclude[stale]=false` (asking for only-stale) and `filter[exact:stale]` pass the gate and are never read — the response is the default `stale=false`, the **opposite** of the request — and a second `filter[stale]` value never reaches the new 400 (`V21-LEG1-S02-02`, P3). This is the `#1030` accepted-then-dropped mechanism that the alias fix closed for other callers.

**C. Cursors encode a rank the response no longer shows.**

- **Risk-sorted quota cursors.** Non-default projections lower a boundary row from persisted `high` to displayed `low`, but `quotaSortValue`/`clusterQuotaSortValue` run on the **reprojected** struct. A projected rank `1` is bound as the seek boundary for persisted rank `3`, so the unseen rank `2` row fails a descending seek and the page skips it (`handlers_quota_projection.go:219-239`, `V21-LEG5-API-A-04`, **P2**).
- **GPU digest-fallback cursor cannot tell nil from `0.00`.** The sort treats missing savings as a distinct `NULLS LAST` block; the cursor maps both nil and `"0.00"` to `0`, compares `0 == 0` as equal and falls through to the tie-breaker, so the walk cannot see the block boundary the sort created (`handlers_node_recs.go:930-943`, `V21-LEG1-S01-03`, P3).

**D. The digest fallback resurrects a superseded GPU model.**

`expandNodeGPURecsFromTriples` passes `GPUModelExact`/`NodeNameExact` into the digest query, which removes the newer H100 row **before** `LatestGPUDigest` runs. A rescheduled container with enough eligible V100 days before moving to H100 still clears the freshness and minimum-days gates, so the list fallback returns V100 as a current time-slicing group with that container in its candidates (`handlers_node_recs.go:371-393`, `V21-LEG5-SVC-A-04-S01`, **P2**).

**E. Two single-field contracts.**

- `capacity_freed.cpu_cores_freed` divides millicores by 1000 in integer arithmetic at three sites (`handlers_quota_detail.go:564`, `handlers_cluster_quota_recs.go:450,537`), so 400 mC is reported as `0` cores while memory/storage/pods freed are non-zero (`V21-LEG1-S01-04`, P3). **Same truncation family as #1164** — that issue fixes the migration's reprice; this is the read side, and both must change for the number to be right.
- Cluster detail maps a namespace-filter user error to **503** (`handlers_clusters.go:287-293` logs and returns server-failure for any `nsErr`) although the identical parameter on `/namespaces` is a 400 with the validation message; `respondClusterFilterScopeError` already exists to map `ParamError.UserErr` (`V21-LEG1-S01-05`, P3).

**F. A disabled plugin still answers its detail route** (filed here because the repair is a route-registration guard, not an engine change): with `ROS_ENABLED_PLUGINS=kruize`, `NamespacePlugin.Enabled` is true, so `APIProviders` registers the legacy parameterized detail; the disabled-plugin guard replaces the static list path and supplies only a **wildcard** for detail (`server.go:146-149`), and Echo prefers the parameter route — so a reader holding an id gets `200` on detail while the list is `404` (`V21-LEG5-API-B-04`, **P2**). The record's reproduction (in-process route registration with `ROS_ENABLED_PLUGINS=kruize`) is written but **not yet run** — treat this one as asserted.

## Why

Every one of these is a **two-writer disagreement about what a request is**: the gate says accepted, the reader reads a different spelling; the sort says ordered by the projected value, the cursor seeks on the persisted one; the census says every CSV export, the list says six. The review's mechanism 3 and 6.

The census test is the sharpest case: it is the guard for this class, and its own structure (a hand-written site list) is why the class survives.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG1-S02-01` | P2 | `internal/api/csv_page_size_census_test.go:19-37` | census enumerates six handlers; VM history and node utilization missing |
| `V21-LEG5-API-A-05` | P2 | `internal/api/handlers_node_utilization.go:537-597` | CSV resolves without resetting the 10-row window |
| `V21-LEG5-API-A-01` | P2 | `internal/api/handlers_clusters.go:459-477` | `ns.term NOT IN` deleted, positive term pinned |
| `V21-LEG5-API-A-07` | P2 | `internal/api/handlers_node_utilization.go:241-273` | only `FirstFilter(node)`; exact/exclude aliases unread |
| `V21-LEG5-API-A-04` | P2 | `internal/api/handlers_quota_projection.go:219-239` | cursor binds reprojected rank against persisted order |
| `V21-LEG5-SVC-A-04-S01` | P2 | `internal/api/handlers_node_recs.go:371-393` | model filter applied before latest-digest selection |
| `V21-LEG5-API-B-04` | P2 | `internal/plugins/namespace/plugin.go:82-86`; `internal/api/server.go:146-149` | `Enabled` true in Kruize mode registers the parameterized detail; the guard supplies only a wildcard |
| `V21-LEG1-S01-03` | P3 | `internal/api/handlers_node_recs.go:930-943` | cursor maps nil and `0.00` to the same value |
| `V21-LEG1-S01-04` | P3 | `internal/api/handlers_quota_detail.go:562-568` | millicores/1000 integer truncation at three read sites |
| `V21-LEG1-S01-05` | P3 | `internal/api/handlers_clusters.go:287-293` | any `nsErr` becomes 503, bypassing the 400 helper |
| `V21-LEG1-S02-02` | P3 | `internal/api/utils.go:1028-1043` | `FirstFilter` reads 1 of 4 accepted spellings |

## Acceptance cases

- [ ] `V21-LEG1-S02-01` — `?format=csv` on VM history with `offset=40` returns the whole history, not 20 rows; the census test discovers handlers from the router rather than a hand-written list (that is the structural fix: a site added without CSV handling must fail it).
- [ ] `V21-LEG5-API-A-05` — >10-node cluster exports every node under `RECORD_LIMIT_CSV`.
- [ ] `V21-LEG5-API-A-01` — `exclude[term]=medium_term` removes medium-term namespaces from cluster detail.
- [ ] `V21-LEG5-API-A-07` — `filter[exact:node_name]=…` and the exclude alias both narrow the node page.
- [ ] `V21-LEG1-S02-02` — `exclude[stale]=false` returns only-stale rows or a 400, never the default; `filter[stale]=true,only` answers 400.
- [ ] `V21-LEG5-API-A-04` — a descending risk page under a lowering projection contains the persisted-`medium` row the boundary would have skipped.
- [ ] `V21-LEG1-S01-03` — a page whose boundary row has nil savings and whose next row has `0.00` (and the reverse) walks once with no duplicate or drop.
- [ ] `V21-LEG5-SVC-A-04-S01` — the V100→H100 reschedule fixture returns the H100 group only.
- [ ] `V21-LEG5-API-B-04` — with the allowlist set to Kruize, the legacy namespace detail answers 404 like the list.
- [ ] `V21-LEG1-S01-04` — 400 mC freed reports `0.4` cores (or a millicore field), never `0`.
- [ ] `V21-LEG1-S01-05` — `start_date=garbage` on cluster detail answers 400 with the validation message.

## How to prove closure

```bash
go test ./internal/api/... -count=1
make test-short
```

Every case needs a fixture the current tests do not have: an org with >10 nodes for one term, a lazy projection that lowers a boundary row, and a route registered with `ROS_ENABLED_PLUGINS=kruize`. Build the CSV census from `e.Routes()` (or the plugin registry) — asserting against a hand-written list is what let this survive.

## Cost

`Cost: none at runtime` for the filter, cursor, error-class and guard fixes. The CSV fixes change response size only: VM history and node utilization now export up to `RECORD_LIMIT_CSV` rows instead of 10–20 (that is the contract, and the same as the six already-fixed exporters). `cpu_cores_freed` may need a millicore field or a decimal type — a response-shape decision that also touches `costmgmt-api-cheatsheet` and the UI, so it is flagged, not slipped in.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanisms 3 and 6.
- Records: `docs/audit/v21/findings/leg1/S01.jsonl`, `leg1/S02.jsonl`, `leg5/api-a.jsonl`, `leg5/api-b.jsonl`, `leg5/svc-a.jsonl`.
- Predecessors to cite, not reopen: `#1028` (the original one-page CSV defect), `#1030` (accepted-then-dropped filters), `#1065` (the stale validation this issue finds single-spelling), `#874` (legacy fallback), `#1014` (cluster-detail error class family).
- Sibling: **#1164** — the same millicore truncation on the write/migration side.
