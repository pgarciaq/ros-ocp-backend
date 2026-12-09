# V21 Leg 7 Tie-Break Adjudication — `V21-LEG1-S28-01`

## 1. Files Read

- `docs/audit/v21/brief.md:1-132` — Campaign contract, dimensions, severity bar, output rules.
- `internal/bhschedule/pending_marker.go:1-47` — `PendingMarkerTimezone`, `PendingMarkerStart`, `PendingMarkerEnd`, `PendingMarkerDays`, and `IsPendingMarkerStub(sched Schedule, reshipPending bool)`.
- `internal/bhschedule/cache.go:1-300` — `LoadSchedules`, `LoadSchedulesForClusters`, `HasAnyEnabled`, `ProducesBusinessHoursDigests`, `ProducesNodeBusinessHoursDigests`, `ResolveCluster`, `Resolve`, `ResolveWithSource`.
- `internal/bhschedule/store.go:1-104` — `UpsertSchedule`, `LoadScheduleAtScope`, `DeleteSchedule`.
- `internal/bhschedule/pending_marker_test.go:1-121` — Unit and DB tests for `IsPendingMarkerStub` and `LoadSchedules`.
- `internal/reship/store.go:1-221` — `MarkReshipPending`, `ClearReshipPending`, `MarkReshipForwardOnly`, `ListPendingClusters`, `GetClusterReshipStatus`.
- `internal/reship/service.go:1-279` — `TriggerReship`, `doReship`, `RetryPending`.
- `internal/api/handlers_business_hours_settings.go:1-737` — `PutOrgDefault`, `DeleteOrgDefault`, `GetCluster`, `GetEffective`, `putSettings`, `deleteSettings`, `reshipClusterIDs`, `listClusterUUIDsForOrg`.
- `internal/ingestion/pipeline.go:110-169` — `UpsertGPUDigests` and `pruneBusinessHoursDigests` on `!ProducesBusinessHoursDigests()`.
- `internal/ingestion/pipeline_stream.go:130-209` — Streaming ingestion `ProducesBusinessHoursDigests()` / `ProducesNodeBusinessHoursDigests()` checks and pruning.
- `internal/engine/recommend_business_hours.go:250-329` — GET-time business-hours recommendation enrichment (`cache.Resolve(r.Project)` and `if !sched.Enabled { continue }`).
- `internal/config/config.go:210-259, 1020-1079` — Default configuration (`ROS_BUSINESS_HOURS_ENABLED` defaults to `true`).

## 2. Mechanism (Derived from Code)

1. **Org-level PUT or DELETE selects all clusters in the org:**
   In `internal/api/handlers_business_hours_settings.go:167-173`, `PutOrgDefault` and `DeleteOrgDefault` call `putSettings` / `deleteSettings` with `orgLevel = true`. At lines `381` (PUT) and `466` (DELETE), `h.reshipClusterIDs(ctx, pool, orgID, clusterUUID, orgLevel)` is called. When `orgLevel` is `true` (`:514-515`), it calls `listClusterUUIDsForOrg(ctx, pool, orgID)` (`:693-716`), which queries `SELECT DISTINCT c.cluster_uuid::text FROM clusters c WHERE c.org_id = $1`. Thus, every cluster in the org is selected regardless of whether it has a row in `business_hours_schedules`.

2. **`MarkReshipPending` inserts a disabled cluster-scope stub row for clusters without an override:**
   For each cluster returned, `reship.MarkReshipPending(ctx, pool, orgID, clusterID)` is called (`:388`, `:473`). In `internal/reship/store.go:25-46`, `MarkReshipPending` executes an `INSERT INTO business_hours_schedules` at cluster scope (`cluster_uuid = $2::uuid, namespace = ''`) with the placeholder values:
   - `timezone = 'UTC'` (`PendingMarkerTimezone`)
   - `days = {'monday'}` (`PendingMarkerDays`)
   - `start_time = '00:00'`, `end_time = '23:59'` (`PendingMarkerStart`, `PendingMarkerEnd`)
   - `off_hours_weight = 0.0`
   - `enabled = false`
   - `reship_pending_since = NOW()`

3. **`ClearReshipPending` (and `MarkReshipForwardOnly`) clears the timestamp without deleting the stub row:**
   When the reship completes (`internal/reship/service.go:113, 189`) or is skipped due to permanent provider resolution failure `ErrNoProvider` (`:170`), `ClearReshipPending` (`internal/reship/store.go:49-65`) runs:
   ```sql
   UPDATE business_hours_schedules
   SET reship_pending_since = NULL,
       reship_forward_only_since = NULL
   WHERE org_id = $1
     AND (cluster_uuid = $2::uuid OR cluster_uuid = $3::uuid)
   ```
   (Similarly, if retries are exhausted with `ROS_BUSINESS_HOURS_RESHIP_FORWARD_ONLY_FALLBACK=true`, `MarkReshipForwardOnly` at `store.go:68-84` sets `reship_pending_since = NULL`.)
   The inserted cluster-scope stub row remains in `business_hours_schedules` with `enabled = false` and `reship_pending_since = NULL`.

4. **`IsPendingMarkerStub` returns `false` once `reship_pending_since` is `NULL`:**
   In commit `ee68f961` (`internal/bhschedule/pending_marker.go:25-28`), `IsPendingMarkerStub(sched Schedule, reshipPending bool)` was changed to check:
   ```go
   if !reshipPending {
       return false
   }
   ```
   In `LoadSchedules` (`internal/bhschedule/cache.go:29, 85`) and `LoadSchedulesForClusters` (`cache.go:113, 167`), `reshipPending` is scanned from `reship_pending_since IS NOT NULL AS reship_pending`. Once `ClearReshipPending` sets `reship_pending_since = NULL`, `reshipPending` is `false`, so `IsPendingMarkerStub(sched, false)` returns `false`.

5. **The leftover stub row acts as an explicit disabled cluster override:**
   Because `IsPendingMarkerStub` returns `false`, `LoadSchedules` (`cache.go:88-89`) and `LoadSchedulesForClusters` (`cache.go:170-171`) populate `cache.cluster = &s` with `Enabled: false`.
   - In `cache.ProducesBusinessHoursDigests()` (`cache.go:236-238`) and `cache.ProducesNodeBusinessHoursDigests()` (`cache.go:252-254`), `if c.cluster != nil { return c.cluster.Enabled }` returns `false` (unless a namespace-level enabled schedule exists for container/GPU/namespace digests), blocking inheritance of `c.org`.
   - During ingestion (`internal/ingestion/pipeline_stream.go:155-174`, `internal/ingestion/pipeline.go:139-160`, `container_batch.go:125-143`, `namespace_stream.go:159`, `namespace_batch.go:100`, `vm_digest_builder.go:650`, `vm_gpu_device_db.go:66`), `ProducesBusinessHoursDigests()` is `false`: existing business-hours digests for the cluster are pruned (`pruneBusinessHoursDigests`) and only `all_hours` digests are flushed.
   - At recommendation read time (`internal/engine/recommend_business_hours.go:297-300`), `cache.Resolve(r.Project)` returns the disabled cluster stub (`cache.go:293-295`), so no business-hours detail nest is computed or attached.
   - Reship status (`GetClusterReshipStatus`, `internal/reship/store.go:191-217`) reports `complete` because both `reship_pending_since` and `reship_forward_only_since` are `NULL`, surfacing no error or warning.

## 3. Guards Checked

- **Does `ClearReshipPending` delete the row rather than null one column in some branch?**
  No. `ClearReshipPending` (`internal/reship/store.go:49-65`) is a single unconditional `UPDATE ... SET reship_pending_since = NULL, reship_forward_only_since = NULL`. The only `DELETE FROM business_hours_schedules` in production code is `bhschedule.DeleteSchedule` (`internal/bhschedule/store.go:83-96`), called exclusively by the explicit `DELETE` HTTP endpoints.
- **Does `IsPendingMarkerStub` take a second argument whose value differs on the path the claim describes?**
  `IsPendingMarkerStub(sched Schedule, reshipPending bool)` takes `reshipPending`, which both `LoadSchedules` (`cache.go:29, 85`) and `LoadSchedulesForClusters` (`cache.go:113, 167`) bind to `reship_pending_since IS NOT NULL`. After `ClearReshipPending` runs, `reshipPending` is `false` at every call site.
- **Is a stub row filtered out of `LoadSchedules` before it can act as an override, by a predicate other than `IsPendingMarkerStub`?**
  No. The SQL query in `LoadSchedules` (`cache.go:24-33`) and `LoadSchedulesForClusters` (`cache.go:108-117`) has no filter on `enabled` or stub columns, and the Go switch statements (`cache.go:84-90`, `166-171`) check only `IsPendingMarkerStub(sched, reshipPending)`.
- **Does the org-level reship actually enqueue clusters that have no cluster-scope row, or only ones that do?**
  It enqueues all clusters in the `clusters` table for the org via `listClusterUUIDsForOrg` (`internal/api/handlers_business_hours_settings.go:514-515, 693-716`), including every cluster that has no cluster-scope row in `business_hours_schedules`.

## 4. Verdict, Deciding Line, Reachability, and Range

- **Verdict:** `CONFIRMED` (holds as stated at P1).
- **Deciding line:** `internal/bhschedule/pending_marker.go:26` (`if !reshipPending { return false }`), paired with `internal/reship/store.go:51-53` (`UPDATE business_hours_schedules SET reship_pending_since = NULL ...` instead of deleting marker stub rows).
- **Reachability in default configuration:** **Reachable.** `ROS_BUSINESS_HOURS_ENABLED` defaults to `true` (`internal/config/config.go:219`, `internal/config/config_business_hours_test.go:25-31`). Any org-level `PUT /recommendations/openshift/settings/business-hours` in a standard deployment with `KOKU_MASU_URL` configured marks all org clusters pending and triggers async reship; as soon as reship finishes (or skips with `ErrNoProvider`), `ClearReshipPending` nulls `reship_pending_since` and permanently strands the cluster on the disabled stub row.
- **Predates V21 range (`1a5a9e4e..4b9ef1f2`)?** **No — introduced in the V21 range.** Prior to commit `ee68f961aa7c373f6c3e96d10e642c9fe3da7376` (`fix(#1068): reach every resolver call site`, inside `1a5a9e4e..4b9ef1f2`), `IsPendingMarkerStub(sched Schedule)` checked only the schedule's field values and ignored `reship_pending_since`, so leftover marker rows were still skipped by `LoadSchedules` after `ClearReshipPending`. Commit `ee68f961` added the `if !reshipPending { return false }` gate without changing `ClearReshipPending` to delete stub rows.
