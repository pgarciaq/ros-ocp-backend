# #1172 A/B — the served list contract: CSV window, and three filter drops

Status: proposed (awaiting owner review)
Issue: #1172
Slice: A (CSV export window) and B (the filter drops this slice owns)
Related: #1028 (the original six-site census), #1065 (`filter[stale]` validation),
#997 (term include/exclude split), #970 (cluster three-mode contract), #1169
(retired the native zero-row fallback), #1219/#1220/#1221 (P3s from the #1169 slice).

Everything below marked **(verified)** was read or run in this session, not recalled.

## A — the CSV window

### A0. What the contract is

`format=csv` (or `Accept: text/csv`) streams the whole result set up to
`RECORD_LIMIT_CSV` (default 1000); `offset` is ignored. `#1028` wrote this into
`internal/api/csv_page_size_census_test.go`, which AST-checks six handler
functions for guard → `limit = RecordLimitCSV` → `offset = 0` → fetch.

### A1. Why the census needs replacing

The census hand-lists handler names. A new route that declares `format` can ship
without a window and no test notices. The router knows better:
`echo.Route.Name` carries the fully-qualified handler symbol **(verified: a probe
over `routeCensus(t)` printed `.../internal/api.GetVMRecommendationHistory` for
`/vms/:vm_name/history`)**.

27 registered routes declare `format` in `queryvocab.Routes`; they resolve to 22
distinct handler funcs **(verified)**. Classified against today's code:

| # | Routes | Handler | Today |
|---|--------|---------|-------|
| 1 | `clusters`, `cluster-quota`, `history`, `machinesets`, `pvcs`, `quota`, `snapshots`, `vm` | one each | window present (guarded, raised, offset reset) |
| 2 | `gpu/timeslicing` | `GetNodeRecommendations` | window present; persist path caps the window by `ROS_API_MAX_NODE_RESULTS` (`handlers_node_recs_persist.go:150`) |
| 3 | `nodes`, `nodes/utilization` | `GetNodeUtilizationRecs`, `…LegacyPath` → `respondNodeUtilizationRecs` | **no window** — the export is the JSON page (default 100) |
| 4 | `vms/:vm_name/history` | `GetVMRecommendationHistory` | **no window** — the export is the JSON page (default 20) |
| 5 | `gpu/mig` | `GetGPUMIGRecommendations` | raises `pageLimit` for CSV, `opts.Offset` still reaches the query |
| 6 | `quality`, `quality/containers`, `quality/gpu`, `quality/pvcs`, `quality/snapshots`, `quality/vms` | 5 handlers | **no window** — `model.<X>Quality` applies `Offset(opts.Offset).Limit(opts.Limit)` then the handler exports those rows |
| 7 | `recommendations/openshift`, `container`, `namespace`, `namespaces`, `openshift/namespace/recommendations`, `hcp` | 4 handlers | window in the **model**: 6 readers raise `limit = RecordLimitCSV` and still apply `Offset(opts.Offset)` |
| 8 | `clusters/:cluster`, `savings-summary` | `GetClusterDetail`, `GetFleetSavingsSummary` | single object / single aggregate: one CSV row, no page to widen |

So the honest count is **9 routes correct, 18 routes with a gap or a documented
exception** — not the 2 the earlier recon believed. Rows 3, 4, 6 and 7 are the
same defect `#1028` fixed: `format=csv&offset=N` starts at row N+1, and a default
page is exported as if it were the whole set.

### A2. The census (the ratchet)

Replace the hand list with a router + vocabulary driven census:

1. Build the router (`routeCensus`, the existing helper), read `Method`, `Path`
   and `Name` for every v1 route.
2. Take the routes whose `queryvocab.Routes` row declares `format`.
3. Each such route must own a row in an explicit table:

```go
type csvWindowKind int
const (
    csvWindowHandler  csvWindowKind = iota // AST must show guard→raise→offset:=0→fetch
    csvWindowModel                         // AST must show the same in the named model reader
    csvWindowSingle                        // one row by construction (detail/aggregate)
)
```

4. For `csvWindowHandler` / `csvWindowModel`, run `csvPageWindowAssignments`
   (one hop of same-package delegation, so `respondNodeUtilizationRecs` is
   reachable from both node route names) and fail naming the route **and** the
   missing assignment.
5. A format-declaring route with no table row fails with
   `route X declares format but has no CSV window classification`.
6. A table row whose route no longer declares `format` fails too, so the table
   cannot rot in the other direction.
7. `GroupBy` caveat, recorded per route rather than guessed by AST: routes whose
   grouped branch answers JSON for `format=csv` carry
   `groupedCSV: "json-fallback (#NNNN)"`, and the census requires the issue
   number to be present.

Discovered while reading, needs a decision below: the grouped branches of
`/gpu/timeslicing` (`getGPUTSRecsGrouped`) and `/gpu/mig`
(`getGPUMIGRecsGroupedSQL`) have no CSV branch at all, and
`/savings-summary?group_by[tag:…]` answers JSON too. Building CSV exporters for
grouped rows is **new surface** (new column sets), not a window fix — so it wants
its own P2, recorded as the `groupedCSV` caveat above.

### A3. The fixes

| Site | Change |
|------|--------|
| `respondNodeUtilizationRecs` | resolve the format before the query; when CSV, `limit = capNodeListLimit(RecordLimitCSV)`, `offset = 0` (precedent: `handlers_node_recs_persist.go:150`) |
| same handler | the `len(allowedClusters) == 0` early return answers JSON on `format=csv`; stream the header-only CSV instead (the RBAC-empty branch at `:310` already does) |
| `GetVMRecommendationHistory` | the CSV branch gets the standard window before `vm.ListVMRecommendations` |
| 5 quality handlers | window before the model read (`opts.Limit`/`opts.Offset`) |
| `GetGPUMIGRecommendations` | zero `opts.Offset` when CSV |
| 6 model readers | `offset := opts.Offset` → when CSV `offset = 0`, bound by `RecordLimitCSV` |

Served-contract change: on those 12 routes `format=csv` stops honouring
`offset`. That is the documented contract, but it is a body change for a caller
that sends both — so it lands in `docs-site`, `openapi.json` and the cheatsheet
in the same commit.

`Cost:` JSON paths unchanged. CSV exports do more work by design (the point of
the fix): rows fetched per export 20–100 → ≤ `RECORD_LIMIT_CSV` (1000 default),
so peak memory for the in-memory quality readers rises ~10× on a CSV export only
(≈0.5 MB at ~500 B/row with the default). Census: one extra `go/parser` pass over
`internal/api/*.go` + `internal/model/*.go` at test time; no runtime cost.

## B — the three filter drops

### B1. Cluster detail drops `exclude[term]`

`MapNativeNamespaceQueryParameters` binds `ns.term NOT IN ?`
(`utils.go:1001`), and `clusterNamespaces` deletes that key
(`handlers_clusters.go:471`) to pin the projection. **(verified: read both.)**
`filter[exact:term]` is likewise dropped: the projection reads
`FirstFilter(c,"term")` (include only).

Fix: keep the projection as the include form, and
- `exclude[term]=X` narrows `namespaces[]` and `namespaces_total` only — the
  documented rule for namespace-scoped filters (`savings-estimations.md`: the
  scalars stay the projection). If `X` is the projection term the nest is
  legitimately empty, not "every term".
- `filter[exact:term]=X` sets the projection. For `term` include and exact are
  the same question (closed vocabulary, bound as `term IN ?`), so honouring
  exact removes a drop without inventing a mode. Include + exact naming two
  different terms → 400 naming both.

`Cost:` none at runtime — the deleted clause is restored, not added to.

### B2. `node` is read include-only

Both node list routes declare `node` in their vocabulary (`FilterParamNames`
maps it to `node,node_name`), so `filter[exact:node]`, `exclude[node]` and the
`node_name` spelling all pass the gate and are then dropped by
`FirstFilter(c,"node")` — the #970 defect on a different column.
**(verified: `handlers_node_utilization.go:244`, `handlers_node_recs.go:135`.)**

Fix: one resolver in `internal/api` that reads include + exact + exclude over
both aliases and returns `(include, exclude []string)`; each SQL builder binds
`node = ANY($n)` / `node <> ALL($n)`.

Breadth is a decision (below): the node-rec (GPU time-slicing) surface threads
`nodeNameFilter string` through 4 functions and `engine.ListNodeGPUTriplesPage`,
so covering it means a `[]string` signature change there; the node-utilization
surface builds its SQL in the handler and is local.

`Cost:` none at runtime — same predicate count, `= $n` becomes `= ANY($n)`.

### B3. `stale` is read include-only, first value only

`applyRecommendationStaleFilter` (`utils.go:1028`) reads `FirstFilter`, so:

- `filter[stale]=true,only` answers 200 on `true` (a silently different
  question),
- `filter[exact:stale]=true` passes the gate and is dropped (answers as
  `false`, i.e. stale excluded),
- `exclude[stale]=false` passes the gate and is dropped (answers as `false`,
  i.e. non-stale — the opposite of what was asked).

Fix (the settled design): one predicate built from all three modes over the
`stale` boolean.

| Form | `false` | `true` | `only` | anything else |
|------|---------|--------|--------|---------------|
| `filter[stale]` / `?stale=` | requires non-stale | no clause | requires stale | 400 |
| `filter[exact:stale]` | requires non-stale | requires stale | 400 (`only` is a set selector, not a boolean) | 400 |
| `exclude[stale]` | requires stale | requires non-stale | requires non-stale | 400 |

More than one value in `filter[stale]` → 400 naming the single-value contract.
Requirements that contradict each other (`filter[stale]=false&exclude[stale]=false`)
→ 400 naming both, matching the include/exclude collision rule for the other
params.

`Cost:` none at runtime.

## Gates

Red-first: every new test fails before its fix, naming its own mechanism — the
census fails per route with the route key and the missing assignment; B1 fails
with "exclude[term] returned rows carrying the excluded term"; B2 with
"exclude[node] returned the excluded node"; B3 with the three spellings above.
Then `go test ./internal/api/ ./internal/model/`, `make test-short`, `make lint`,
`make docs-lint docs-drift`, `make docs-check-generated`.

Docs follow the served contract: `openapi.json`, `docs-site/features/{savings-estimations,node-recommendations,history-and-quality,container-recommendations,namespace-recommendations}.md`
as each is touched, plus the cheatsheet `.adoc` + `bruno/` requests.

## Implementation (confirmations and corrections)

Mechanism details were hypotheses at lock time; these are the ones the code
confirmed, corrected, or extended.

**A — confirmed, with one mechanism choice.** The census is a router walk, not a
per-handler allowlist: it enumerates every GET route from the `native` and
`kruize` sets, skips `disabledPluginRoute404`, resolves one hop of delegation,
and requires each CSV-capable handler to call `applyCSVPageWindow`. The reverse
check is part of the same test — a handler that claims the window but never
binds `RECORD_LIMIT_CSV` fails. **Correction to the plan's site list:** the model
readers were a second, independent family of drops (six functions zeroed neither
`offset` nor a window cap), so the census gained a package-wide model scan
(`TestModelCSVReadersZeroTheOffset`) rather than covering handlers only. Both
scans fail pre-fix naming the function, which is the ratchet the issue asked for.

**A — the grouped caveat became a pin, not a comment.** The plan left grouped
branches as a "caveat row". A caveat in a comment cannot fail, so the census now
pins a disposition for every route that declares both `format` and `group_by`
(`TestGroupedCSVDispositionsArePinned`): `csv`, `400`, or the issue that owns the
silence. Enumerating it corrected the plan's assumption that the caveat was one
shape — of the eleven such routes, five answer JSON for a CSV request (pinned as
#1222), five serve CSV, and `savings-summary` already refuses the pair with a
named `400`. A new grouped branch now has to state its disposition, and closing
#1222 moves its rows here instead of deleting the test.

**B1 — confirmed.** `MapNativeNamespaceQueryParameters` does bind `exact:term`
into `ns.term IN ?` (`TermFilterValues` = include + exact), so honouring the
exact spelling required no new mode: the handler was overwriting the bound value,
not failing to read it. `pinNamespaceProjection` therefore pins the projection
and leaves the mapper's `ns.term NOT IN ?` in place instead of deleting it.
`clusterProjectionTerm` is new and handles the single-value rule (repeats and
disagreeing spellings → 400 naming both). **Correction:** the projection is
resolved *before* the namespace query is mapped, so a 400 leaves no partial work.

**B2 — confirmed, extended to a served-contract fix.** One resolver
(`resolveNodeSelection`) plus one predicate builder (`nodePredicateSQL`) serve
both lists and the persisted detail filter; the GPU time-slicing path threads
`nodeSelection` through four functions and the engine's triple query, which now
takes `nodeInclude, nodeExclude []string` (the GPU summary's count caller passes
`nil, nil` — no behaviour change there). **Extension the plan did not name:** the
triple query's node predicate was `LOWER(TRIM(g.node_name)) = LOWER(TRIM($n))`,
i.e. the compute-at-read fallback was the ninth site that disagreed with #958's
exact, case-sensitive rule, and with the persisted path. It is now
`g.node_name = ANY($n)`, so a case variant answers the same empty result on both
paths. This is a behaviour change on a fallback path, not a new filter mode.

**B3 — confirmed as designed.** Requirements are collected as `[]*bool` with a
`specified` flag so that a mode stating "no requirement" (`filter[stale]=true`)
clears the backwards-compatible `stale = false` default rather than colliding
with it.

**Cost:** none at runtime on any leg. A is test-only plus one helper call per
export; B1 restores a clause it had deleted; B2 keeps the same predicate count
(`= $n` → `= ANY($n)`); B3 builds one string instead of reading one query value.
The census and the filter matrices run in `go test`, not in a request.

## Out of scope

- Grouped-branch CSV (A2 caveat) → P2.
- The #944 rebase (owner: not now).
- Any further `FirstFilter` sites not named here; the census is the ratchet for
  CSV, and B1/B2/B3 are the filter drops this issue owns.
