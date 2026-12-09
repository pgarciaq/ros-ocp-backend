# V21 Leg 7 Tie-Break Read Log — `p2-sample` (C1–C8)

## Summary

| Claim | Claimant ID | Slice | File | Verdict |
|---|---|---|---|---|
| C1 | `V21-LEG5-API-A-05` | S01 | `internal/api/handlers_node_utilization.go:537-597` | `CONFIRMED` |
| C2 | `V21-LEG5-API-B-02` | S29 | `openapi.json:3805-3842` | `CONFIRMED` |
| C3 | `V21-LEG5-DATA-05` | S17 | `internal/ingestion/pvc.go:258-303` | `CONFIRMED` |
| C4 | `V21-LEG5-ENGINE-02-S21` | S21 | `librobne/vm/vm_recommender.go:207-239` | `CONFIRMED` |
| C5 | `V21-LEG5-SVC-A-03-S16` | S20 | `internal/services/manifest_recommendation_debouncer.go:224-242` | `CONFIRMED` |
| C6 | `V21-LEG5-SVC-B-07` | S16 | `cmd/robne/advisory_context.go:55-99` | `CONFIRMED` |
| C7 | `V21-LEG5-MISC-04-S20` | S38 | `cmd/compare/main.go:607-623` | `CONFIRMED` |
| C8 | `V21-LEG5-UI-B-02` | K2 | `apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/optimizationsPvcsTable/optimizationsPvcsDataTable.tsx:188-209` | `CONFIRMED` |

Counts: `8 CONFIRMED / 0 REFUTED / 0 NARROWED`

---

## Per-Claim Adjudication

### C1 — `V21-LEG5-API-A-05` (`internal/api/handlers_node_utilization.go:537-597`)
- **Files and lines read**:
  - `internal/api/handlers_node_utilization.go:118-260, 400-605, 900-1120`
  - `internal/api/handlers_node_utilization_group.go:1-225`
  - `internal/api/csv_page_size_census_test.go:1-64`
  - `internal/api/handlers_pvc.go:104-137`
- **Mechanism trace**:
  - `GetNodeUtilizationRecs` (`handlers_node_utilization.go:119`) and `GetNodeUtilizationRecsLegacyPath` (`line 125`) delegate to `respondNodeUtilizationRecs` (`line 130`).
  - `respondNodeUtilizationRecs` initializes `limit := defaultNodeUtilLimit` (`10`, lines 49, 142) and `offset := 0` (`line 143`), overrides `limit`/`offset` only when query parameters `limit`/`offset` are explicitly passed (`lines 144-159`), and resolves `responseFormat` at line 161.
  - Unlike the 6 list handlers covered by `csv_page_size_census_test.go:28-35`, `respondNodeUtilizationRecs` has no `if responseFormat == listoptions.ResponseFormatCSV { limit = config.GetConfig().RecordLimitCSV; offset = 0 }` branch.
  - While the grouped branch (`getNodeUtilizationRecsGrouped`, `handlers_node_utilization_group.go:73-76, 174-224`) bypasses `limit` via `streamNodeUtilizationGroupedCSV` (`capNodeListLimit(0)`), the ungrouped branch (`handlers_node_utilization.go:420-597`) queries `node_page` with `LIMIT $N` where `pageLimit = limit + 1` (`11`, lines 422-424), slices `pagedRecs = pagedRecs[:limit]` (`[:10]`, line 546), and streams `flattenNodeUtilizationForCSV(pagedRecs)` at lines 592-597.
- **Verdict**: `CONFIRMED` — Ungrouped `GET /recommendations/openshift/nodes?format=csv` (or `Accept: text/csv`) without an explicit `limit` parameter is truncated to the 10-row JSON default page size (and honors any non-zero `offset`) instead of exporting up to `RECORD_LIMIT_CSV` from offset 0.

---

### C2 — `V21-LEG5-API-B-02` (`openapi.json:3805-3842`)
- **Files and lines read**:
  - `openapi.json:3800-3905`
  - `internal/api/openapi_handler.go:1-105`
  - `internal/api/handlers_terms.go:61-120`
  - `internal/plugin/registry.go:87-155`
  - `internal/api/openapi_contract_test.go:3610-3669`
- **Mechanism trace**:
  - `getRecommendationType` (`internal/api/handlers_terms.go:61-70`) validates `recommendation_type` on `GET`, `PUT`, and `DELETE /recommendations/openshift/settings/terms` via `isValidTermPlugin(rt)` (`lines 72-79`).
  - `isValidTermPlugin` iterates over `plugin.ByTrait[plugin.TermProvider]()` (`line 73`), which filters by `Enabled()` (`internal/plugin/registry.go:121-129`, calling `p.Enabled()` at line 97). When a `TermProvider` plugin such as `vm` is disabled via `ROS_DISABLED_PLUGINS=vm` (or `ROS_ENABLED_PLUGINS`), `isValidTermPlugin("vm")` returns `false` and the handler returns HTTP 400 (`"recommendation_type must be a plugin that supports terms"`).
  - `ServeFilteredOpenAPI` (`internal/api/openapi_handler.go:45-53`) calls `filterSpecByPlugins` (`lines 55-105`), which only removes whole path items under `spec["paths"]` whose operations carry `x-plugin-required` for a disabled plugin. Because `/recommendations/openshift/settings/terms` is a core route without `x-plugin-required`, its `recommendation_type` parameter `schema.enum` (`["cluster-quota","container","namespace","node","pvc","vm"]`, `openapi.json:3816-3823, 3859-3866, 3893-3900`) is served unmodified even when one or more of those plugins are disabled.
- **Verdict**: `CONFIRMED` — `ServeFilteredOpenAPI` strips disabled plugin paths by `x-plugin-required` but leaves disabled `TermProvider` plugin names in the served `/recommendations/openshift/settings/terms` `recommendation_type` enum, advertising parameter values that `getRecommendationType` rejects with HTTP 400.

---

### C3 — `V21-LEG5-DATA-05` (`internal/ingestion/pvc.go:258-303`)
- **Files and lines read**:
  - `internal/ingestion/pvc.go:1-332`
  - `internal/services/report_processor.go:37-65, 300-368, 791-807`
  - `internal/services/parallel_ingest.go:57-135, 604-700`
  - `internal/services/report_file_tracker.go:30-150, 199-223`
- **Mechanism trace**:
  - `UpsertPVCDigests` (`internal/ingestion/pvc.go:273-303`) wraps the per-file `ordered` slice of `PVCDigestResult` rows in a single PostgreSQL transaction, eliminating partial-file commits when a statement fails mid-loop.
  - However, `upsertPVCDigestSQL` (`pvc.go:239-260`) still executes an additive `ON CONFLICT (bucket_date, org_id, cluster_uuid, namespace, persistentvolumeclaim) DO UPDATE` for `usage_bytes_avg` (`lines 258-259`) and `sample_count = daily_pvc_digests.sample_count + EXCLUDED.sample_count` (`line 260`).
  - In `processNativeFile` (`internal/services/parallel_ingest.go:689-698`), `processStorageCSVIngest` commits `UpsertPVCDigests` before `markFileDone(ctx, pool, log, manifestID, filename)` runs as a separate DB statement (`report_file_tracker.go:199-203`, which logs and drops any DB error). If the process crashes or `MarkReportFileDone` fails after `tx.Commit` (`pvc.go:298`), or if `GetReportFileStatus` in `shouldSkipProcessedFile` (`report_file_tracker.go:143-149`) errors on retry, or if the same storage CSV is re-ingested under a different/re-synthesized `manifest_id`, `UpsertPVCDigests` runs again on the already-committed rows and doubles `sample_count`.
- **Verdict**: `CONFIRMED` — Single-transaction wrapping in `UpsertPVCDigests` prevents mid-file partial commits, but because `upsertPVCDigestSQL` remains additive on conflict and commits separately from `markFileDone`, any post-commit retry before `report_file_status='done'` persists (or any replay under a new `manifest_id`) still double-counts `sample_count`.

---

### C4 — `V21-LEG5-ENGINE-02-S21` (`librobne/vm/vm_recommender.go:207-239`)
- **Files and lines read**:
  - `librobne/vm/vm_recommender.go:1-310`
  - `librobne/vm/vm_instance_catalog.go:1-160`
- **Mechanism trace**:
  - In `RecommendVM` (`librobne/vm/vm_recommender.go:208`), `currentInstanceType := RecognizeInstanceTypeExact(input.VCPUCount, currentMemGiB, clusterTypes)` searches `clusterTypes` before `vmInstanceCatalog` (`vm_instance_catalog.go:124-137`) and returns the first entry with `t.VCPU == vcpu && t.MemoryGiB == memoryGiB`, regardless of `t.GPUs`.
  - When a GPU-attached VM has idle GPUs (`gpuMaxUtil < cfg.GPUIdleThresholdPct`), `analyzeVMGPU` (`vm_recommender.go:212`) returns `gpuAnalysis` with `Action: vmGPUActionRemoveGPU` and `RequireGPUInstance: false`, and lines 291-294 append `NotifVMGPUUnused` (`320007`).
  - However, when the VM's CPU and memory are already right-sized (`recommendedVCPU == input.VCPUCount && recommendedMemGiB == currentMemGiB`), the fast path at `vm_recommender.go:221-225` (`if recommendedVCPU == input.VCPUCount && recommendedMemGiB == currentMemGiB && currentInstanceType != nil && !hasPreferenceOverride`) sets `recommendedInstanceType = currentInstanceType` without checking `gpuAnalysis.RequireGPUInstance` or `gpuAnalysis.Action == vmGPUActionRemoveGPU` ( or `currentInstanceType.GPUs > 0`). It therefore skips `MatchSmallestInstanceType(..., gpuAnalysis.RequireGPUInstance, ...)` (`lines 228-235`) and recommends keeping the GPU-bearing `currentInstanceType` while simultaneously emitting `NotifVMGPUUnused` (`remove_gpu`).
- **Verdict**: `CONFIRMED` — The unchanged-CPU/memory fast path at `librobne/vm/vm_recommender.go:221-225` copies `currentInstanceType` without checking whether `gpuAnalysis` requires removing GPUs (`!gpuAnalysis.RequireGPUInstance`), preserving a GPU instance type on a `remove_gpu` recommendation whenever `currentInstanceType` resolved to a GPU type.

---

### C5 — `V21-LEG5-SVC-A-03-S16` (`internal/services/manifest_recommendation_debouncer.go:224-242`)
- **Files and lines read**:
  - `internal/services/manifest_recommendation_debouncer.go:1-250`
  - `internal/services/manifest_recommendations.go:1-119`
  - `internal/services/report_processor.go:300-368`
  - `internal/services/report_file_tracker.go:30-141`
  - `cmd/start.go:86-153`
- **Mechanism trace**:
  - In `processReport` (`internal/services/report_processor.go:316-328`), once `parallelIngestFiles` completes for a synthesized manifest (`synth-...`), `scheduleManifestRecommendations` (`manifest_recommendation_debouncer.go:117-124`) calls `deferSynthManifestRecommendations` (arming an in-memory `time.AfterFunc` for the 30s quiet period) and returns `nil` immediately, after which `settleKafkaMessage` (`report_processor.go:326, 356`) commits the Kafka offset.
  - Although `#1075` added `retrySynthManifestRecommendations` (`manifest_recommendation_debouncer.go:186-202`) so failed runs re-arm `entry.timer` with exponential backoff (`5s` to `2m`), all pending state lives solely in the process-memory `synthManifestDebouncers` `sync.Map`.
  - When the processor receives `SIGTERM`/`SIGINT`, `InitSynthManifestDebouncer`'s watcher (`lines 98-105`) and the `asyncjobs` shutdown hook (`line 22`) invoke `ShutdownSynthManifestDebouncers()` (`lines 225-242`), which sets `debouncerShutdown.Store(true)`, cancels `debouncerLifecycleCtx`, stops every pending quiet-period or retry timer, and deletes all entries from `synthManifestDebouncers` (and any in-flight `fireSynthManifestRecommendations` whose `ctx` is cancelled also deletes its entry at lines 189-192). On restart (`cmd/start.go:86-113`), nothing scans `report_file_status` for completed `synth-%` manifests to resume their recommendation run.
- **Verdict**: `CONFIRMED` — Because the Kafka message offset is already committed before the quiet-period timer or `#1075` retry timers fire, `ShutdownSynthManifestDebouncers()` on processor shutdown/restart drops all pending and retrying synthesized-manifest recommendation runs from memory with no startup recovery from `report_file_status`.

---

### C6 — `V21-LEG5-SVC-B-07` (`cmd/robne/advisory_context.go:55-99`)
- **Files and lines read**:
  - `cmd/robne/advisory_context.go:1-250`
  - `cmd/robne/advisory_context_test.go:300-449`
  - `internal/engine/correlate/zombie.go:504-545`
  - `internal/engine/correlate/zombie_short.go:130-160`
  - `internal/engine/hcp_association.go:18-65`
  - `librobne/pgrec/hcp_snapshot.go:54-90`
  - `librobne/advisory/zombie.go:180-225, 450-506`
- **Mechanism trace**:
  - On the server, `evaluateZombieForHC` (`internal/engine/correlate/zombie.go:518-527`) and `evaluateZombieShortForHC` (`zombie_short.go:133-142`) resolve `hcMap` through `engine.LoadHCAssociationForRun` -> `pgrec.ResolveHCAssociation` (`librobne/pgrec/hcp_snapshot.go:61-90`). `ResolveHCAssociation` groups snapshot rows by `HCPNamespace`, ignores rows with `!r.Complete || r.HostedClusterID == ""`, records distinct `[2]string{r.HostedClusterID, r.HcUID}` keys in `seen`, and only associates `out[ns] = hc` when `proven > 0 && len(seen) == 1` (`lines 74-87`). Any namespace with conflicting `HostedClusterID` or `HcUID` observations is excluded from `out`.
  - In the CLI (`cmd/robne/advisory_context.go:55-99`), `loadAdvisoryContext` never calls `pgrec.ResolveHCAssociation`: lines 62-64 set `fl.hcAssocMapNonEmpty = true` on any complete entry with `e.HCPNamespace != ""` (even if `e.HostedClusterID == ""` or every namespace in the snapshot is conflicted so `ResolveHCAssociation` would return an empty map), and lines 75-78 append every complete `e.HCPNamespace` matching `primaryClusterID` into `fl.hcAssocNamespaces` without checking whether another complete entry assigns that same `HCPNamespace` to a different `HostedClusterID` or a different `HcUID`.
  - As a result, on conflicted snapshot entries where the server either returns early (`len(hcMap) == 0` -> silence) or passes an empty `namespaces` slice for `c.hcID` (`stillKnown = false` -> `"medium"` confidence), `robne` passes the conflicted namespace(s) into `AssocNamespaces` and evaluates `evalZombieStillOn` against their management digests (firing `"high"` confidence or silencing if their CP requests are below floor).
- **Verdict**: `CONFIRMED` — `loadAdvisoryContext` in `cmd/robne/advisory_context.go:55-99` bypasses `pgrec.ResolveHCAssociation`'s per-namespace `(HostedClusterID, HcUID)` unanimity filter when populating `fl.hcAssocMapNonEmpty` and `fl.hcAssocNamespaces`, breaking server parity whenever context snapshots contain conflicting namespace associations or empty `HostedClusterID` entries.

---

### C7 — `V21-LEG5-MISC-04-S20` (`cmd/compare/main.go:607-623`)
- **Files and lines read**:
  - `cmd/compare/main.go:195-245, 550-635`
- **Mechanism trace**:
  - `main()` (`cmd/compare/main.go:209`) sets `os.Setenv("TESTCONTAINERS_RYUK_DISABLED", "true")`, disabling testcontainers' Ryuk reaper container.
  - `startKruize` (`lines 555-630`) creates the `kruize-compare-net` Docker network (`lines 557-563`), starts `kruizePG` (`lines 566-589`), and calls `testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{..., Started: true})` for `kruize-compare` (`lines 607-610`), which creates and starts the container on `kruize-compare-net` and then waits up to 2 minutes for HTTP 200 on `/health` (`lines 602-605`).
  - When container creation succeeds but the `/health` wait fails, `GenericContainer` returns both a non-nil `kruizeC` and a non-nil `err`. Lines 613-618 check `if kruizeC != nil` to read container logs, confirming `kruizeC` is non-nil on this path, but the cleanup block at lines 620-622 only executes `_ = kruizePG.Terminate(ctx)` and `_ = net.Remove(ctx)` without calling `_ = kruizeC.Terminate(ctx)`.
  - Because `kruizeC` is still running and attached to `kruize-compare-net` (with Ryuk disabled), `net.Remove(ctx)` fails on the active endpoint and both `kruize-compare` and `kruize-compare-net` leak, blocking subsequent `cmd/compare` runs.
- **Verdict**: `CONFIRMED` — The error branch at `cmd/compare/main.go:611-623` reads logs from non-nil `kruizeC` but omits `kruizeC.Terminate(ctx)` before `net.Remove(ctx)`, leaking the `kruize-compare` container and `kruize-compare-net` network when `/health` startup fails with Ryuk disabled.

---

### C8 — `V21-LEG5-UI-B-02` (`optimizationsPvcsDataTable.tsx:188-209`, `optimizationsVmsDataTable.tsx:214-235`)
- **Files and lines read**:
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/optimizationsPvcsTable/optimizationsPvcsDataTable.tsx:1-255`
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/optimizationsPvcsTable/optimizationsPvcsTable.tsx:1-238`
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/optimizationsVmsTable/optimizationsVmsDataTable.tsx:1-304`
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/optimizationsVmsTable/optimizationsVmsTable.tsx:1-258`
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsBreakdown/pvcBreakdown/pvcBreakdown.tsx:1-120`
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsBreakdown/vmBreakdown/vmBreakdown.tsx:1-120`
  - `koku-ui/apps/koku-ui-ros/src/routes/optimizations/optimizationsBreakdown/useBreakdownProjection.ts:1-23`
  - `koku-ui/apps/koku-ui-ros/src/routes/utils/paths.ts:42-77`
  - `koku-ui/apps/koku-ui-ros/src/api/ros/recommendations.ts:450-487, 586-615`
  - `internal/api/handlers_vm_recs.go:504-575`
- **Mechanism trace**:
  - While `getOptimizationsBreakdownPath` (`routes/utils/paths.ts:42-77`) was updated for `#1062` to serialize `term` and `engine` into breakdown URLs for container/namespace/node/HCP links so `useBreakdownProjection` (`useBreakdownProjection.ts:10-23`) can read `params.get('term')` and `params.get('engine')` when router state is absent, PVC and VM tables construct `breakdownPath` inline instead of calling `getOptimizationsBreakdownPath`.
  - In `optimizationsPvcsDataTable.tsx:188-191`, `breakdownPath` is built as `` `${linkPath}?id=${encodeURIComponent(item.persistentvolumeclaim)}&cluster_uuid=${encodeURIComponent(item.cluster_uuid)}&namespace=${encodeURIComponent(item.namespace)}` `` without `term` (or `breadcrumb_label`), placing `term` only in `Link` router `state`.
  - In `optimizationsVmsDataTable.tsx:214-217`, `breakdownPath` is built as `` `${linkPath}?id=${encodeURIComponent(item.vm_name)}&cluster_uuid=${encodeURIComponent(item.cluster_uuid)}&namespace=${encodeURIComponent(item.namespace)}${breadcrumbLabel ? `&breadcrumb_label=${encodeURIComponent(breadcrumbLabel)}` : ''}` `` without `term` or `engine` (even though `term` and `engine` are passed as props to `OptimizationsVmsDataTable`). Moreover, `vmBreakdown.tsx:67, 85-90` only reads `{ term } = useBreakdownProjection(queryStateName)` and never passes `engine` to `encodeVmDetailFetchQuery` (which defaults `engine` to `"cost"` on the backend at `handlers_vm_recs.go:534-536`).
  - Consequently, opening a PVC or VM breakdown link in a new tab or sharing/bookmarking the URL loses `location.state` and lacks `term`/`engine` in `location.search`, causing `useBreakdownProjection` to fall back to `ROS_LIST_TERM` (`short_term`) and `ROS_LIST_ENGINE` (`cost`), and even in-tab navigation to `VmBreakdown` drops a non-default `engine` selection (`performance`).
- **Verdict**: `CONFIRMED` — Neither `optimizationsPvcsDataTable.tsx:188-191` nor `optimizationsVmsDataTable.tsx:214-217` serializes `term` (or `engine` for VMs) into `breakdownPath` (and `vmBreakdown.tsx:67, 85-90` also drops `engine` on the detail fetch), so shared/new-tab PVC and VM breakdown URLs revert to `short_term`/`cost`.
