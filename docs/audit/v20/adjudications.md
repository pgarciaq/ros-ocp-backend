# V20 adjudications — independent verification ledger

Reviewer verification of leg claims at pinned head `1a5a9e4e8268934c87b91058e48f751906e1c39e`
(ros-ocp-backend) and `a909df3f3540226393744f5cc4730efe40f2c387` (koku-ui).
Each entry: claim → what I read → verdict. Severity here is *my* grade, not the leg's.

## Verified P1

### S13-01 — variation sorts drop containers while the count includes them
- Mechanism: `nativeContainerSortExpr` returns `rs.term='…' AND rs.engine='…'` as
  *sort disambiguation* for variation order-bys (`recommendation_set_native.go:58-82`).
  `buildNativeContainerKeysPageQuery` LEFT JOINs `rs`, then applies that predicate as
  `pageKeys.Where(sortFilter)` (`:412-419`). For a container with no matching
  term/engine row the LEFT JOIN yields NULL `rs.*`, and `NULL = 'short'` is NULL →
  false, so the LEFT JOIN behaves as an inner join.
- The count is unaffected: `countQuery` (`:496-508`) joins only `clusters`+`ock`;
  `sortFilter` reaches `pageKeysQuery` alone (`:512`).
- The file's own `#842` comment at `:509-511` states the rule ("detail-only predicates
  must gate ELIGIBILITY — counts and page selection") and applies it to
  `applyNativeContainerDetailEligibility` on both queries — but not to `sortFilter`.
- Observable: container is in `meta.count` and appears on no page; `hasNext`
  terminates cleanly (`:551`). Silent omission, count/items disagreement.
- Verdict: **P1 confirmed**.

### S13-02 — same mechanism on the namespace keys path
- `nativeNSSortExpr` returns `nrs.term='…' AND nrs.engine='…'` for variation sorts
  (`namespace_recommendation_pagination.go:38-62`).
- `native_ns_list_keys.go`: `countQuery` (`:280-292`) never receives `nsSortFilter`;
  `pageKeys` LEFT JOINs and then `pageKeys.Where(nsSortFilter)` (`:310-320`).
- Verdict: **P1 confirmed**, same fix shape as S13-01.

### S27-01 — effective-rates cache key omits the date window (leg graded P2; escalated)
- ROS: `costCacheKey = orgID + "\x00" + clusterID` (`internal/costdata/provider.go:141-143`),
  TTL 5 min (`:23`), one process-global cache.
- Two windows hit the same key: reship resolver `now..now`
  (`internal/reship/provider_resolver.go:80`) and the processor
  `now-MaxLookbackDays..now` (`internal/services/report_processor.go:374`).
- Koku proves the value is window-dependent **by contract**:
  `masu/api/effective_rates.py:283` passes `price_list_effective_on=start_date` to
  `CostModelDBAccessor`; `cost_model_db_accessor.py:71` resolves the price list by that
  date; the docstring states "no price list covers the date => no rates".
  `namespace_aggregates` is separately bound to `[cluster_id, start_date, end_date]`
  (`effective_rates.py:349`).
- Consequence: a resolver that reads only `ProviderUUID` populates a cache entry that
  savings consumers read; wrong/empty rates can be persisted by
  `POST /recalculate-savings`.
- Verdict: **P1 confirmed** (wrong money persisted, not merely displayed).

### S19-01 — every VM usage row is rejected (leg graded P2; escalated)
- Operator: `iterateVector` writes `floatToString(sample.Value)` for any `QueryValue`
  (`internal/collector/collector.go:222-225`); `floatToString` is
  `FormatFloat(…, 'f', 6, 64)` → `"0.000000"` (`:58-61`). `restart_count` is bound as a
  `QueryValue` (`internal/collector/vm_ros_queries.go:180`), and is emitted for running
  VMs (query joins `kubevirt_vmi_info{phase='running'}`).
- ROS parser: `parseOptionalInt32` uses `strconv.ParseInt(s, 10, 32)`
  (`librobne/csv/parse_vm.go:556-570`); `"0.000000"` fails. Any row error aborts the row
  (`:437`).
- Server path is the same parser: `VMRow = libcsv.VMRow` (`internal/ingestion/vm_rows.go`),
  `forEachVMCSVRow` → `libcsv.ForEachVM`; `ForEachVM` returns `(skipped, nil)` with no
  error when all rows are skipped (`parse_vm.go:320-332`), and `vm_csv.go:28-32` only
  logs a warning. The batch returns `(0, nil)` (`vm_digest_builder.go:663-665`), so the
  file completes and is marked done.
- Verdict: **P1 confirmed** — silent total VM ingest loss on both CLI (hard error) and
  server (warning + success).

### S02-01 — `exclude[term]` becomes a positive selection
- `NormalizeTermFilterValues` → `TermFilterValues` → `AllFilterValues` =
  include + exact + **exclude** (`internal/api/queryparams/queryparams.go:117-119,341,355`).
- The namespace list binds that merged list as a positive predicate:
  `queryParams["ns.term IN ?"] = termVals` (`internal/api/utils.go:969-974`).
- So `exclude[term]=long_term` becomes `ns.term IN ('long')` — the inverse of the
  documented exclude semantics, and a violation of the package's own invariant
  ("an excluded term must never become a positive selection", `:343-346`).
- Verdict: **P1 confirmed** (reproduced by the leg against a DB; structural read agrees).

### S01-08 — quota ignores `openshift.project` grants (security)
- `dataProjectScope` is called from exactly one place: `handlers_pvc.go:175`
  (`grep dataProjectScope(` → one caller).
- Quota applies cluster scope only: `dataClusterScope(...)` at
  `handlers_quota_recs.go:184` and `handlers_cluster_quota_recs.go:170`.
- `dataClusterScope` → `fleetSummaryNeedsClusterFilter` returns **false** when
  `openshift.cluster` is absent (`handlers_fleet.go:42-45`) → unscoped.
- A project-only role (`openshift.project: [ns-a]`, no cluster key) therefore reads every
  namespace's quota rows. `OpenShiftDataAccessEligible` admits project-only identities
  (`internal/rbac/eligibility.go:36-39`).
- Verdict: **P1 confirmed (security)** — confidentiality impact within the org.

## Verified P1 (frontend)

### K2-01 / K2-02 / K2-03 — misspelled `order_by` 400s the list
- UI sends `memory_current_request` / `cpu_current_request`
  (`optimizationsContainersDataTable.tsx:143,156`;
  `optimizationsProjectsDataTable.tsx:100,113`;
  `optimizationsHcpDataTable.tsx:198,211`;
  `optimizationsNamespacesDataTable.tsx:125,138`).
- Backend allowlists use `memory_request_current` / `cpu_request_current`
  (`internal/api/listoptions/list_options.go:82-83,132-133`).
- `ParseOrderBy` returns `invalid order_by value: <key>` on a miss
  (`internal/api/queryparams/queryparams.go:263-266`); `ListAPIOptions` propagates it
  (`list_options.go:252-255`) and the handler serves 400.
- Verdict: **P1 confirmed** (column sort replaces the list with an error page).

### K5-01 — cloud federated build omits ten modules the HCCM host consumes
- `apps/koku-ui-ros/fec.modules.js` exposes 16 modules (RootApp + 15). It omits
  `DecaySettings`, `FleetSummaryCards`, `FleetHeatmap`, `SavingsWaterfallChart`,
  `HistoryExplorer`, `OptimizationsVmsBadge`, `OptimizationsGpuBadge`,
  `QualityDashboard`, `OptimizationsDetails`.
- `webpack-onprem.config.ts:20-43` exposes all of them.
- The HCCM cloud host loads them unconditionally via
  `<AsyncComponent scope="costManagementRos" module="./…" />`:
  `decaySettings.tsx:8`, `fleetSummaryDetails.tsx:14,17,21`, `historyDetails.tsx:16`,
  `optimizations.tsx:112,130`, `qualityDetails.tsx:16`.
- Verdict: **P1 confirmed** — same defect family as #994; the fix is one merged expose
  list, not two hand-maintained ones.

### K5-02 — `addQueryFilter` drops the `group_by?.` optional chaining
- `apps/koku-ui-ros/src/routes/utils/filter.ts:32`:
  `if (filterValue === '*' && newQuery.group_by[filterType] === '*')` — no guard.
  On a group_by-less table `newQuery.group_by` is undefined → TypeError, filter silently
  dropped. Reproduced by the leg from the exact function body.
- Verdict: **P2 confirmed**.

## Verified P1 (money)

### S10-02 — partial snapshot-settings PUT freezes out Koku effective rates (leg P2; escalated)
- `UpdateSnapshotSettings` resolves current settings with `nil` costData
  (`internal/engine/snapshot/snapshot_settings.go:264`) then writes **all** columns via
  upsert (`:283-304`).
- `ResolveCostPerGiBMonth` returns `dbValue` first whenever a row exists
  (`:191-192`) — before the env override and before `StorageGBUsageRateFromCostData`.
- So a partial PUT that omits `cost_per_gib_month_usd` persists the compiled $0.05
  default and creates a row; from then on the Koku-derived rate is unreachable without
  another write. Snapshot savings are priced at the default, not the tenant rate.
- Verdict: **P1 confirmed** (wrong money persisted), consistent with S27-01.

### S25-01 — `total_node_savings` multiplies per-GPU savings by container count (leg P1)
- `computeTimeslicingSavings`: `pg = gpuMonthlyRate * (1 - 1/replicas)`,
  `tot = pg * nCandidates` (`librobne/gpu/timeslicing.go:96-103`).
- No node GPU inventory exists in the digest chain, so when several candidates share
  fewer cards, the total exceeds the node's actual GPU cost.
- Persisted as `estimated_savings_cents` (`internal/api/handlers_node_recs_persist.go:31`).
- Verdict: **P1 confirmed with precondition** (candidates > GPUs on the node — the state
  the recommendation itself creates).

## Verified P1→P2 / refuted

### S02-02 — legacy namespace fallback drops four filter families (leg P1; downgraded)
- Mechanism confirmed: `page.Count == 0` (including filter-induced zero) falls through to
  `GetNamespaceRecommendationSetList` unless tag filters are present
  (`handlers.go:772-782`).
- `MapNamespaceQueryParameters` applies `stale` (`utils.go:646`) but has **no**
  `category` / `engine` / `idle_state` / `term` predicate (only cluster, project, tags,
  dates; `utils.go:607-660`).
- Verdict: mechanism real, but this is a wrong-response bug, not data loss or
  cross-tenant exposure. **P2.**

### S23-01 — IngestHook never fires (leg P1; downgraded)
- Premise confirmed: every plugin's `IngestCSV` returns nil rows (container delegates to
  `ParseAndDigestCSV`, which returns `nil, nil` unconditionally at
  `internal/ingestion/pipeline.go:75-79`; all others `return nil, nil`).
  `DispatchCSV` gates on `len(rows) > 0` (`internal/plugin/dispatch.go:47-49`).
- But the hooks' data work is duplicated by the pipeline: node digests are upserted at
  `pipeline_stream.go:305` and `container_batch.go:350`; GPU digests via
  `gpuAccum.flush` (`pipeline_stream.go:279-281`).
- Unique loss: hcp `AfterIngest` tripwire telemetry
  (`HCPNamespaceRowsTotal` / `HCPPinMissTotal`) is permanently zero.
- Verdict: **P2** (observability blind spot), not P1.

### S03-01 — node/project-only role reads org-wide (leg P2; half refuted)
- The **project** half is refuted: `AddRBACFilter` applies the project filter in the
  `hasProject && !hasCluster` branch (`internal/rbac/query_builder.go:112-117`), and
  `ApplyNativeRBAC` applies `col IN (projectPerms)` whenever `hasProject && !projectAll`
  (`internal/model/recommendation_set_native.go:729-731`).
- The **node-only** half holds: with only `openshift.node` set, neither function emits any
  clause, while `OpenShiftDataAccessEligible` admits node grants
  (`internal/rbac/eligibility.go:36-39`) → org-wide container/namespace reads.
- Verdict: **P2, narrowed to node-only grants**; verify realism of that role shape before
  filing as security.

### S22-01 — renumbering strands version-25 databases (leg P1; not reproducible)
- The rename is real (`a9f06558`, 2026-04-26, 000023–000036 → 000024–000037), moving
  files **up** by one. `000024`/`000025` both use `CREATE TABLE IF NOT EXISTS`, so a
  re-run is a no-op; a DB recorded at 25 did not skip a creator.
- ADR-0285 documents merge-time renumbering as accepted practice.
- Two side findings are real and stronger than the P1:
  1. `scripts/renumber-migrations.sh` (named by ADR-0285 as the tooling) does not exist;
     `git ls-files | grep -i renumber` returns the ADR only.
  2. `docs-site/operations/upgrade-runbook.md:128` expects `version=193`; head is 000227.
- Verdict: **P1 refuted at the cited boundary**; file the two side findings (P3/P2) with
  S31's runbook leg.

## Verified P2 (spot-checked, held)

### S13-06 — snapshot quality RBAC emits `rs.namespace` into a `q`-aliased query
- `GetSnapshotRecommendationQuality` builds `Table("snapshot_recommendation_quality q")` then
  `ApplyNativeRBAC(baseQuery, userPerms, "")` (`snapshot_recommendation_quality.go:41,49`).
- `ApplyNativeRBAC` defaults `col = "rs.namespace"` when `nsColumn[0] == ""`
  (`recommendation_set_native.go:710-713`) and emits `col IN (?)` for project grants
  (`:729-731`).
- The query has no `rs` alias → Postgres "missing FROM-clause entry for table rs" → 500.
  Cluster-scoped grants are fine (`c.cluster_uuid` exists).
- Verdict: **P2 confirmed** — the quality endpoint is unusable for project-scoped users.
  Fix shape: pass `"q.namespace"`.

### S15-01 — implicit-plugin robne run silently drops all future-dated HCP capacity rows
- `computeHCPCapacity` raises the clock-skew error only when
  `len(series) == 0 && fl.pluginsExplicit && len(skewDrops) > 0`
  (`cmd/robne/recommend_hcp_capacity.go:148`); `skewDrops` is otherwise discarded.
- Verdict: **P2 confirmed** (exit 0 + version-12 envelope with no `hcp_recommendations`),
  with a clock-skew precondition.

### S01-05 — VM CSV export truncated to the JSON page limit
- `handlers_vm_recs.go` never raises `limit` to `config.RecordLimitCSV` before the CSV
  branch (`:425-450`); the CSV streams the already-truncated `data` slice.
- Contrast: `handlers_gpu_mig.go:152` and `handlers_machinesets.go:81` do raise it.
- Verdict: **P2 confirmed** (contract drift + silent truncation).

### S31-01 — upgrade runbook health check hits a route the API does not serve
- No `/recommendations/openshift/status` registration (`internal/api/server.go:31-45`);
  `registerDisabledPluginRouteGuards` has no status case, so the request matches
  `/recommendations/openshift/:recommendation-id` and `uuid.Parse("status")` fails →
  400 `bad recommendation_id` (`handlers.go:129-133`).
- Verdict: **P2 confirmed** (operator sees a failure during a healthy upgrade).

### S08-01 — cluster-quota savings recalc truncates freed CPU to whole cores
- Writer persists `savings_cpu_cores_freed = CPUMillicores/1000` (integer division),
  recalc rebuilds `CPUMillicores = coresFreed*1000`
  (`internal/engine/savings_recalculate.go:494-520`).
- A rec freeing 1500 MC shifts by 500 MC; one freeing 900 MC loses its whole CPU
  component.
- Verdict: **P2 confirmed**, same integer-truncation family as S01-02/S25-01; not P1
  because the persisted field is an estimate input for one rec family, not a rate.

### S26-01 — weighted percentiles are not scale-invariant (accuracy)
- `ComputeWeightedDigest` takes the unweighted branch only when every weight is exactly
  1.0; a uniformly weighted off-hours day routes to `weightedPercentilesFromPairs`
  (inclusive nearest-rank) instead of the `floor(pct*(n-1))` convention
  (`librobne/digest/digest.go:128,263`).
- Identical samples therefore yield different P95/P98/P99 between the all-hours and BH
  streams.
- Verdict: **P2 confirmed, accuracy-class.** Per the repo's accuracy rule this needs an
  explicit owner decision on the percentile convention (it is not a threshold to pick
  silently).

### S13-03 / S13-04 / S10-01 / S16-01 — read, mechanism stands
- S13-03: `nativeContainerKeysDistinctOnOrder` puts the sort expression before
  `rs.term ASC/rs.engine ASC` while `assembleNativeResults` displays `rowGroup[0]`; the
  namespace side's #923 fix was not ported. List sorted by a value it does not show.
- S13-04: keyset seek precedes DISTINCT ON → re-served containers across pages.
- S10-01: `vmSortValue` returns nil for a NULL savings row → `HasSort=false` → tie-breaker-only
  seek; the correct NULL-block predicate in `vmSeekClause` is unreachable.
- S16-01: `overlayYAMLFile` replaces a whole top-level `idle:` key and only `sizing:` has a
  completeness guard (`cmd/robne/config.go:320-324`) → omitted idle fields zero out
  (including `enabled`).
- All four: **P2 confirmed by mechanism read**.

## Cross-leg convergence found by mechanism, not by claim

The merge script groups by file±5 lines / claim Jaccard. Because the slices are disjoint by
subsystem, that grouping yields **zero** 2-leg groups — by construction, not by agreement.
Grouping by *mechanism* instead surfaces these, and they are the campaign's real signal:

### Exposure parity (#994 family) — K5-01 (leg1, P1) + K8-03 (leg2, P3)
- K5-01 cites `apps/koku-ui-ros/src/fed-modules/fleetSummaryCardsWrapper.tsx:1`;
  K8-03 cites `apps/koku-ui-ros/fec.modules.js:15-33`. Same defect, two slices, different
  lines — so the claim matcher misses it.
- Confirmed by me: `fec.modules.js` exposes 16 modules; `webpack-onprem.config.ts:20-43`
  exposes all 23 consumed ones; HCCM loads ten of them unconditionally via
  `AsyncComponent` (`decaySettings.tsx:8`, `fleetSummaryDetails.tsx:14,17,21`,
  `historyDetails.tsx:16`, `optimizations.tsx:112,130`, `qualityDetails.tsx:16`).
- `apps/koku-ui-ros/fec.config.js:9` requires `./fec.modules` — the cloud artifact's expose
  list *is* that file.
- Severity split resolved: **P1 conditional on the cloud HCCM+ROS pair being served**
  (K8's P3 rests on the fork having no cloud deployment today). On-prem is complete.
  The fix is #994's coverage guard; note both legs agree the current guard checks
  file existence, not *consumption*, so the class stays unguarded either way.
- Verdict: **P1 (cloud precondition named), fold into #994.**

### Term/engine pinning applied to N−1 of N sites — S13-01, S13-02, S13-05
Three sites, one rule: a per-term sort predicate applied as a row filter while the count
query omits it. S13-05 is the namespace DISTINCT path.
Verdict: **one issue, three call sites.**

### Sort-key spelling with no shared constant — K2-01/02/03/05/06
Five UI sort keys absent from four backend allowlists
(`cpu_current_request`/`memory_current_request` ×3 tables, `gpu_variation_short_cost`,
`cluster_uuid` on VM). Verified: `NodeRecsAllowedOrderBy` has no variation key
(`list_options.go:104-113`); `vmRecAllowedOrderBy` has no `cluster_uuid`
(`handlers_vm_recs.go:152-166`).
Verdict: **one issue + a parity test over the allowlists.**

### Guard-of-the-guard blind spots — S04-01, K8-02, S37-01, K6-01/02
The automated check cannot fail for the defect it was written for: the OpenAPI duplicate-key
detector misses string-valued duplicates; `checkTranslations.js` scans only the first
select/plural construct per message; `lint-migrations.sh` cannot match a quoted table name;
the two intl selects have no branch for the new keys.
Verdict: **one issue: make each guard fail a mutation test.**

### Integer truncation of units — S01-02, S08-01, S25-01, S28-02
Dollars vs cents in a cursor, millicores → whole cores, per-GPU savings × container count,
`%.2f` vs `math.Round` on half-cents.
Verdict: **the money/unit family; separate issues where the fix is separate, one shared test
idea (property round-trip).**

### Docs promising behaviour the code lacks — S30-01…06, S31-01…13
19 findings, 8 of them operator-fatal (env spellings the validator rejects, a health-check
route that 400s, `ROS_DB_*` vars nothing reads, a removed kill switch).
Verdict: **one docs-contract issue with a table, plus a `make docs-drift` gap note: the
drift checker does not cover env-var spellings.**

## Severity re-grades I made

### S34-06 stays P3 (queued re-grade resolved)
- The public page is `docs-site/architecture/performance-analysis.md`, but it opens with a
  `!!! note "Historical"` "Frozen documentation — not maintained as current product docs"
  block and a staleness notice that names the resolution ("streaming pipeline") of the very
  hotspot. Internal `docs/archive/` carries the `ROS_USE_NATIVE_ENGINE` text.
- Verdict: **P3 confirmed** — the page disclaims currency; no escalation.

### S13-07 — GPU explanation map keyed in DB form while its filter uses API form
- Same function returns two maps with different key conventions: `result.Recommendations`
  uses `termKey := r.Term + "_term"` → `"short_term"` (`recommendation_set_native.go:945`),
  while `result.GPU` uses `termKey := r.Term` → `"short"` (`:1011`).
- `ListResponseOptions.TermFilter` is documented as the API key (`list_response.go:68`) and
  `filterGPUByTerm` does `gpu[opts.TermFilter]` (`detail_response.go:564-572`); a miss
  returns nil, so `?filter[term]=short_term` deletes the `gpu` block from the detail.
- Verdict: **P2 confirmed** — an intra-function key-convention inconsistency.

### S21-01 — VM recommendations computed on a stale window, stamped as current
- `filterVMDigestsByWindow` sets `endDay` from `latestVMDigest(rows)` rather than an as-of
  date (`librobne/vm/vm_recommender.go:380-397`), and `RecommendVM` stamps
  `LastRecommendedAt = time.Now().UTC()` (`:299`).
- Verdict: **P2 confirmed** — a VM that stopped reporting keeps a term-labelled
  recommendation refreshed daily; the term window ends at the last data day.

### S22-02 (and the five siblings) — down migrations re-add a narrow PK with no guard
- `migrations/000065_org_recommendation_terms_add_type.down.sql` drops
  `org_recommendation_terms_pkey` and re-adds `(org_id, term_ord)` with no
  `IF NOT EXISTS` and no duplicate pre-check, so it fails on any populated table holding
  rows that differ only by the dropped column. Same shape at 000068, 000129, 000200,
  000202, 000045.
- Verdict: **P2 confirmed** (one guard, six files) against the fail-loud standard in
  `docs/plans/846-populated-down-migration-safety.md`.
- **Recovery-command correction (leg 3b-4, verified in the library):** golang-migrate v4.19.1
  sets the version **before** executing each file, to that file's *target*
  (`migrate.go:738` `SetVersion(migr.TargetVersion, true)`). A failed `000065`-down therefore
  leaves the database dirty at **64**, not 65, and the recovery is `force 65` (the source
  version) — exactly as `migrations/README.md:336-347` states. The dirty targets are
  64/67/128/199/201/44 for the six files; the issue text must use those, not the file numbers.

### K1-01 — every PVC drill-down 400s (leg P2; escalated)
- `pvcRecommendationsBaseQuery.term = Interval.medium_term`
  (`apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/usePvcRecommendationsReport.ts:20`);
  `getLinkState` copies the whole query into the location state
  (`optimizationsTable/utils.tsx:134-144`), and
  `encodePvcDetailFetchQuery` sends `filter[term]=medium`
  (`api/ros/recommendations.ts:462-464`).
- The `/pvcs/detail` vocabulary row accepts filters `cluster, cluster_uuid, project` only
  (`internal/api/queryvocab/vocab.go:263-266`), and `QueryKeyGate` is registered on the whole
  v1 group (`internal/api/server.go:238`); `ruleAcceptsFilterKey` → 400
  (`middleware/query_gate.go:55-70,82-90`).
- The detail handler never reads `filter[term]` — it returns all terms ordered by term
  (`handlers_pvc_detail.go:110-115`). So the gate is right and the client is wrong.
- Verdict: **P1 escalated from P2** — a normal list→detail click always produces the
  400 and the blank page K3-06 describes.

### S29-01 — OpenAPI omits the required `recommendation_type` on /settings/thresholds
- The `/settings/thresholds` block has no `parameters` array (`openapi.json:5511-5564`),
  while `validateThresholdRecommendationType` 400s when the param is absent and is called by
  GET (`handlers_threshold_settings.go:39`), PUT (`:80`) and DELETE (`:160`).
- Verdict: **P2 confirmed** — a spec-generated client cannot call the route at all.

### Stale migration ceilings in operator docs — S33-01 + S31-10 (filed P3; escalated to P2, then **reverted to P3**)
- `CHANGELOG.md:4724` Migration Reference stops at 000140 (mirrored into
  `docs-site/changelog.md`); `docs-site/operations/upgrade-runbook.md:128` expects
  `version=193`. Head ships 227 migrations (`migrations/000227_*.up.sql`).
- My escalation argued an operator "following either" stops short. **Leg 3b-4 refuted that
  outcome** (`V20-LEG3B-S33-01-R`) and the refutation holds on my own re-read: the CHANGELOG
  paragraph names no command, and the only operative instruction it points at —
  `docs-site/operations/upgrade-runbook.md` Step 4 — runs `migrate -path migrations/ up`
  (`:101`) or leaves it to the chart's init container (`:103-105`). `cmd/db.go:69-78`
  implements `up` as `m.Up()` with **no target version**, and `deploy/` pins none. Following
  the documented steps lands on 000227 — a superset of "through 000140". Reaching the
  87-short schema requires an operator to invent a `goto 140` that no doc asks for.
- The residual is real but P3: `upgrade-runbook.md` Step 5 tells the operator to expect
  `version=193` and asserts "latest as of this doc is 000193" (`:127-130`), so a **correct**
  upgrade reads as a failed one. Same class as the CHANGELOG's stale "through **000140**"
  sentence: stale reference text, no schema outcome.
- Verdict: **P3**, one issue, three sites, mechanically checkable (`make docs-lint` can
  compare the documented ceiling to `migrations/*.up.sql`). The escalation is withdrawn.

## Verified test-strength findings (P1→P2)

### S14-01 / S14-02 — mutation-survival P1s (leg P1; downgraded)
- S14-01: `nativeNamespaceDetailQuery` **does** carry `Where("ns.org_id = ?", orgID)`
  (`namespace_recommendation_set_native.go:322-331`). Production is correctly scoped; the
  test merely fails to detect its removal.
- Verdict: **P2** (mutation-check gap). Same reasoning applies to S14-02 pending a read of
  the reship clear statement; a surviving mutation with correct production code is a test
  gap, not demonstrated user impact.

## Reproduced independently

### S37-01 — migration lint escapes quoted table names
- `scripts/lint-migrations.sh:43` uppercases the statement (`upper="${stmt^^}"`) then
  matches `ON[[:space:]]+\"${table}\"` against a lowercase pattern.
- Reproduced: unquoted `ON node_recommendations` → exit 1; identical
  `ON "node_recommendations"` → `migration lint: OK`, exit 0.
- Verdict: **P2 confirmed** (CI gate escape on large-table indexes).

## Leg 3b refutation legs (the P2 pool)

76 P2 claims split four ways — 3b-1 API (19), 3b-2 engine/ingest (22), 3b-3 koku-ui (16),
3b-4 deploy/migrations/docs (19). Each part received the claim, its file and its mechanism and
nothing else; a verdict required reading the deciding code, not the claim's prose.

**Result: one refutation in 76 claims** (`V20-LEG2-S33-01`, recorded as
`V20-LEG3B-S33-01-R`) and **four corrections** that keep the defect while fixing its
explanation or its bound. The P2 pool survives at 75/76. Nothing was filed on a claim whose
decisive line I had not re-read myself.

### 3b-1 — API (17 upheld, 2 corrected, 0 refuted)
- `S01-02` **is wider than filed.** The VM savings cursor is written in dollars
  (`handlers_vm_pagination.go:28-30`: `float64(cents)/100.0`) and compared against the
  `BIGINT` column (`vm_api_pagination.go:42-52`: `(estimated_savings_cents) < ?`). The leg's
  point is the bind, not the SQL: pgx describes the statement, learns `int8`, and narrows the
  `float64` through `Int64Value()` (`pgtype/builtin_wrappers.go:359-365`) — verified on both
  sides here. A `[5000, 2000]` page therefore stores `20.0` and page 2 seeks `< 20` **cents**,
  so every row between 20 and 2000 cents is skipped, not just the boundary row. Same fix; the
  issue text must say the boundary shrinks by two orders of magnitude.
- `S03-01` **is narrower than filed**, and this matches the ledger entry above: the
  project-only half is already refuted, and what stands is **node-only** grants reading
  org-wide.
- `/snapshots` (`S01-06`): truncation is real (`handlers_snapshot.go:296-300`), but that route
  has no row in the documented CSV table, so the contract premise rests on the general
  `RecordLimitCSV` sentence; the other three endpoints in the claim hold outright.
- Verdicts are code-path verdicts. The DB-seed counts in S01-03..07, S02-02, S10-01/03 and
  S13-03..07 follow from limit arithmetic against `RECORD_LIMIT_CSV`'s default of 1000, not
  from observed responses. IQE coverage for these surfaces was not assessed — that is the
  implementing leg's obligation.

### 3b-2 — engine / ingestion (22 upheld, 0 corrected, 0 refuted)
Decisive lines re-read here before filing (not sampled): `S08-02`'s `> 0` overlay guard,
`S15-01`'s `fl.pluginsExplicit` gate, `S17-01`'s `DO UPDATE SET … = EXCLUDED` replacement,
`S20-01`'s workload delete before `GetWorkloadsByClusterID`, `S20-02`'s unconditional
`deleteStagedContainerSamples`, `S23-02`'s folded flush errors, `S24-01`'s empty-assoc early
return, `S25-03`'s unguarded denominator, `S25-04`'s `digests[0]` over an `interval_start ASC`
query, and `S26-01`'s two percentile conventions. Sixteen claim-units became **#1005–#1019**
plus a comment on **#999** (the GPU-device CSV is the same producer bug as VM).
- **Sharpened mechanism for `S26-01` (#1017):** the all-ones branch ranks at
  `floor(pct*(n-1))` while the weighted branch ranks at `ceil(pct*n)-1` — at n = 5, P95 is
  index 3 versus 4. The issue's "nearest-rank" wording is directionally right; the exact pair
  of formulas is the fix target.
- **Re-graded to P3, not filed as P2:**
  - `S25-02` — `Expl.DataDays = len(group.Containers)` (`librobne/gpu/recommend.go`), a
    container count in a field named for days; node/namespace/PVC twins use telemetry days.
    A wrong number in an explanation, no recommendation consequence.
  - `S26-02` — `detectManagedTool` ranges the labels map and returns the first match
    (`librobne/snapshot/classify.go:186-198`); `ManagedBy` is served, so two matching backup
    labels make the API answer depend on Go map order. Real, but needs that input shape.

### 3b-3 — koku-ui (15 upheld, 1 corrected, 0 refuted)
- **One correction: `K2-07`.** The page-level Optimize-for / Type toolbar on the OCP breakdown
  is genuinely inert — `optimizationsOcpBreakdown.tsx:42-43` discards the setters and the
  toolbar reads `query.interval` / `query.optimizationType`, keys that never exist on the
  `term` / `engine` query (`2b167201` wired real state the tables consumed). But the claim's
  last clause is wrong: the **Containers card's own toolbar still renders** (`isToolbarHidden`
  is set on the Projects table only) and its selects mutate the shared query, so both cards
  respond to it. Only the page-level control is inert — the issue must say so or a fix will
  "restore" a control that already works.
- Preconditions worth keeping in the issue text: `K2-05` (`gpu_variation_short_cost`) and
  `K2-06` (`cluster_uuid` on VM) presume the gpu/vm plugins are registered; a disabled plugin
  would answer 404/`<NotConfigured>` instead of 400/`<NotAvailable>`.
- `K7-01` was verified from source plus the committed host bundle (no build was run): the
  `typeof process === 'undefined'` gate precedes the DefinePlugin literal and no `process`
  shim exists in any onprem config.

### 3b-4 — deploy / migrations / docs (12 upheld, 6 upheld-corrected, 1 refuted)
- The six narrowing down-migrations (`S22-02..07`) are upheld with the **dirty-version
  correction already recorded above**: golang-migrate sets the version to the file's *target*
  before executing it, so the recovery `force` values are 64/67/128/199/201/44.
- The leg also closed the ways the claim could have been wrong: no later migration re-adds a
  narrow unique key that would legalise the rollback, the collision shapes are what production
  writes (`handlers_terms.go:226-252`, `quality.go:186,248`, `slo.go:59-72`,
  `000042_*.up.sql`), and `migrations/README.md:303-353` enumerates the guarded set
  (000012/000028/000064/000125/000189/000067/000182/000183/000185) — none of the six.
- `S33-01` refuted; the escalation is withdrawn and the residual filed as P3 (see above).
