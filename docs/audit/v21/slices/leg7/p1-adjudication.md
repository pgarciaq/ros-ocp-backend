# V21 Leg 7 — P1 Tie-Break Adjudication (`p1-adjudication`)

- **Campaign:** V21 (`1a5a9e4e..4b9ef1f2`)
- **Leg:** `leg7`
- **Model:** `gemini-4-argon`
- **Lens:** `tie-break`

---

## Claim 1 — `V21-LEG5-API-A-02` (`internal/api/handlers_rbac_scope.go:124-129`)

> "With RBAC enabled, a role granted all projects but no cluster or global grant can receive cluster-wide quota recommendations despite the documented requirement for a cluster grant."

### Files and Line Ranges Read
- `docs/audit/v21/brief.md:1-132`
- `internal/api/handlers_rbac_scope.go:1-131`
- `internal/api/handlers_cluster_quota_recs.go:150-349`
- `internal/api/handlers_quota_detail.go:290-436`
- `internal/api/handlers_fleet.go:35-65`
- `internal/api/handlers_node_recs.go:990-1026`
- `internal/api/cluster_filter_scope.go:140-239`
- `internal/api/middleware/rbac.go:45-100`
- `internal/rbac/eligibility.go:1-91`
- `internal/plugins/cluster-quota/plugin.go:1-78`
- `internal/api/quota_project_scope_regression_test.go:1-260`
- `docs-site/features/cluster-resource-quota.md:365-388`
- `docs-site/plugin-reference/quota.md:65-94`
- `docs/features/cluster-resource-quota.md:350-401`
- `docs/operations/rbac.md:1-106`

### Derived Mechanism
1. When RBAC is enabled (`config.Get().RBACEnabled == true`), an RBAC ACL entry granting `cost-management:openshift.project:read` (or `cost-management:openshift.project:*`) with empty `ResourceDefinitions` is parsed by `appendResourcePermissions` (`internal/api/middleware/rbac.go:53-55`) into `userPerms = map[string][]string{"openshift.project": {"*"}}`, with neither `userPerms["*"]` nor `userPerms["openshift.cluster"]` populated.
2. `rbac.OpenShiftContainerNamespaceEligible(userPerms)` (`internal/rbac/eligibility.go:88-90`) returns `true` because `len(userPerms["openshift.project"]) > 0`, so `workloadGrainDenied(userPerms)` (`internal/api/handlers_rbac_scope.go:25-27`) returns `false`.
3. On `GET /recommendations/openshift/cluster-quota` (`internal/api/handlers_cluster_quota_recs.go:173`), `dataClusterScope` (`internal/api/handlers_rbac_scope.go:47-62`) calls `fleetSummaryNeedsClusterFilter(userPerms)` (`internal/api/handlers_fleet.go:39-48`), which checks `clusterPerms, ok := userPerms["openshift.cluster"]` and returns `false` when the key is absent; `dataClusterScope` therefore returns `(nil, false, nil)` (unscoped across all clusters in the organization). On `GET /recommendations/openshift/cluster-quota/detail` (`internal/api/handlers_quota_detail.go:322`), `detailScopeForRequest` (`internal/api/cluster_filter_scope.go:180-191`) calls `readerClusterAllowed` (`internal/api/handlers_rbac_scope.go:90-101`), which likewise returns `true` when `!fleetSummaryNeedsClusterFilter(userPerms)`.
4. Both handlers rely on `clusterGrainDeniedForProjectOnly(get_user_permissions(c))` (`internal/api/handlers_cluster_quota_recs.go:189`, `internal/api/handlers_quota_detail.go:342`) to deny project-only callers.
5. `clusterGrainDeniedForProjectOnly` (`internal/api/handlers_rbac_scope.go:124-130`) starts with `if _, projectScoped := dataProjectScope(userPerms); !projectScoped { return false }`. Because `dataProjectScope` (`internal/api/handlers_rbac_scope.go:72-83`) returns `(nil, false)` whenever `utils.StringInSlice("*", projectPerms)` is true (line 79), `projectScoped` is `false` for `{"openshift.project": {"*"}}`. `clusterGrainDeniedForProjectOnly` returns `false` at line 126 without ever checking `userPerms["openshift.cluster"]` at lines 128-129.

### Guard Check
- Route registration in `internal/plugins/cluster-quota/plugin.go:48-49` attaches `GetClusterQuotaRecommendations` and `GetClusterQuotaRecommendationDetail` under the standard v1 group without any additional cluster-only middleware.
- `workloadGrainDenied` (`internal/api/handlers_rbac_scope.go:25`) only blocks callers with neither cluster nor project grants (e.g. `openshift.node`-only).
- No other guard inspects `userPerms["openshift.cluster"]` when `userPerms["openshift.project"]` contains `"*"`.
- Public documentation (`docs-site/features/cluster-resource-quota.md:374-376`, `docs-site/plugin-reference/quota.md:78-79`) and internal documentation (`docs/operations/rbac.md:54-56`) explicitly state that with `RBAC_ENABLE=true`, an identity holding `openshift.project` but no `openshift.cluster` grant gets an empty list and `404` on detail.

### Verdict
- **Verdict:** `CONFIRMED` (`internal/api/handlers_rbac_scope.go:125` paired with `internal/api/handlers_rbac_scope.go:79`).
- This behavior is reachable today on both `/recommendations/openshift/cluster-quota` and `/recommendations/openshift/cluster-quota/detail` whenever RBAC is enabled and a caller holds a wildcard `openshift.project` grant without an `openshift.cluster` or global `"*"` grant, and it does **not** predate the V21 range (`clusterGrainDeniedForProjectOnly` was introduced in commit `7d11a6c1` inside `1a5a9e4e..4b9ef1f2`).

---

## Claim 2 — `V21-LEG5-API-A-03` (`migrations/000228_cluster_quota_savings_cpu_millicores.up.sql:13-19`)

> "If a cost-model update reprices a pre-upgrade cluster-quota recommendation that freed 1500 mC before a new recommendation cycle rewrites it, the customer receives CPU savings priced at 1000 mC."

### Files and Line Ranges Read
- `migrations/000228_cluster_quota_savings_cpu_millicores.up.sql:1-20`
- `migrations/000228_cluster_quota_savings_cpu_millicores.down.sql:1-22`
- `migrations/000087_cluster_quota_recommendations.up.sql:1-30`
- `internal/engine/savings_recalculate.go:340-360`, `490-540`, `670-710`
- `internal/engine/quota/recommend_cluster_quota.go:1-150`
- `librobne/pgrec/quota.go:122-212`
- `librobne/quota/cluster.go:1-177`
- `internal/engine/migration_cluster_quota_millicores_test.go:1-73`
- `internal/engine/savings_recalculate_test.go:550-610`

### Derived Mechanism
1. Before commit `f9cafc97` (`#1096`, inside `1a5a9e4e..4b9ef1f2`), `WriteClusterQuotaRecommendations` (`librobne/pgrec/quota.go:96` pre-`f9cafc97`) persisted `nullablePositiveInt64(r.CapacityFreed.CPUMillicores / 1000)` into `cluster_quota_recommendation_sets.savings_cpu_cores_freed` (`BIGINT`), while storing `estimated_savings_cents` priced from the exact `r.CapacityFreed.CPUMillicores` (`internal/engine/quota/recommend_cluster_quota.go:99`) and storing `cpu_request_hard` and `cpu_request_recommended` in millicores (`librobne/pgrec/quota.go:193`). For a recommendation that freed `1500` mC, `savings_cpu_cores_freed` stored `1500 / 1000 = 1`.
2. Migration `000228_cluster_quota_savings_cpu_millicores.up.sql:10-19` renames `savings_cpu_cores_freed` to `savings_cpu_millicores_freed` and runs:
   ```sql
   UPDATE cluster_quota_recommendation_sets
      SET savings_cpu_millicores_freed = savings_cpu_millicores_freed * 1000
    WHERE savings_cpu_millicores_freed IS NOT NULL;
   ```
   Rather than recomputing `cpu_request_hard - cpu_request_recommended` (both already present in millicores on the row per `librobne/quota/cluster.go:146-156`), the migration multiplies the truncated whole-core integer `1` by `1000`, setting `savings_cpu_millicores_freed = 1000` (and leaving tighten rows that freed `< 1000` mC at `NULL`).
3. If a cost-model update triggers `RecalculateSavingsForCluster` → `recalculateClusterQuotaSavings` (`internal/engine/savings_recalculate.go:341-352`) before the next recommendation cycle rewrites `cluster_quota_recommendation_sets`, `loadClusterQuotaRecsForSavingsRecalc` (`internal/engine/savings_recalculate.go:501-515`) reads `COALESCE(savings_cpu_millicores_freed, 0)` (`1000`) into `rec.CapacityFreed.CPUMillicores`, `ApplyClusterQuotaSavings` (`internal/engine/quota/recommend_cluster_quota.go:98-100`) prices `1000` mC instead of `1500` mC, and `updateClusterQuotaSavings` (`internal/engine/savings_recalculate.go:682-690`) overwrites `estimated_savings_cents` with that truncated price.

### Guard Check
- `loadClusterQuotaRecsForSavingsRecalc` (`internal/engine/savings_recalculate.go:501-515`) selects only `COALESCE(savings_cpu_millicores_freed, 0)` and does not read `cpu_request_hard` or `cpu_request_recommended`.
- No post-migration hook forces a full cluster-quota recommendation pass before `/internal/recalculate-savings` can run.

### Verdict
- **Verdict:** `CONFIRMED` (`migrations/000228_cluster_quota_savings_cpu_millicores.up.sql:14`).
- This behavior is reachable today after applying migration `000228` on a database containing pre-upgrade `cluster_quota_recommendation_sets` rows when savings recalculation runs before the next recommendation cycle; while the underlying writer truncation (`CapacityFreed.CPUMillicores / 1000`) predated `1a5a9e4e`, migration `000228` itself was introduced in commit `f9cafc97` inside the V21 range and carried the truncated value into `savings_cpu_millicores_freed` instead of deriving it from the row's millicore `cpu_request_hard - cpu_request_recommended` columns.

---

## Claim 3 — `V21-LEG5-SVC-A-01-S10` (`internal/engine/gpu/query.go:285-295`)

> "After a node drops from four physical GPUs to one during the lookback, four eligible containers on its remaining time-sliced GPU can still be reported as saving $2,000/month at a $1,000/card rate and a two-replica recommendation, exceeding the remaining card's full cost."

### Files and Line Ranges Read
- `internal/engine/gpu/query.go:270-315`
- `internal/engine/gpu/timeslicing_persist.go:18-119`
- `internal/api/handlers_node_recs.go:334-629`
- `internal/engine/recommend_gpu_timeslicing_business_hours.go:18-150`
- `internal/engine/gpu/node_gpu_cards_test.go:1-221`
- `librobne/gpu/timeslicing.go:1-284`
- `librobne/gpu/group.go:1-73`

### Derived Mechanism
1. `QueryNodeGPUCards` (`internal/engine/gpu/query.go:285-295`) queries `daily_node_digests` over the full recommendation lookback window `[start, end]` (`core.MaxWindowDays(terms, 30)` = 30 days in `ComputeAndPersistNodeGPUTimeSlicingRecs` at `internal/engine/gpu/timeslicing_persist.go:31,60` and in `internal/api/handlers_node_recs.go:362,573`):
   ```sql
   SELECT node, COALESCE(MAX(node_gpu_cards), MAX(node_gpu_count))
   FROM daily_node_digests
   WHERE org_id = $1
     AND cluster_uuid = $2
     AND bucket_date >= $3 AND bucket_date <= $4
     AND schedule_type = 'all_hours'
     AND (node_gpu_cards > 0 OR node_gpu_count > 0)
   GROUP BY node
   ```
2. Because the query takes `MAX(node_gpu_cards)` across all `bucket_date` rows in `[start, end]` rather than the latest observed `bucket_date` for the node, a node that had `node_gpu_cards = 4` earlier in the 30-day lookback and `node_gpu_cards = 1` on recent days resolves to `cards[node] = 4`.
3. `GroupGPURecsByNodeAndModel` (`librobne/gpu/group.go:42-50`) assigns `GPUCards: nodeGPUCards[nodeName]` (`4`).
4. In `ComputeTimeslicingRecommendation` (`librobne/gpu/timeslicing.go:130-149`), with `gpuMonthlyRate = 1000` ($1,000/card/month), `replicas = 2`, and `len(candidates) = 4` eligible containers running on the node's single remaining time-sliced GPU:
   - `perGPU = 1000 * (2 - 1) / 2 = 500` ($500/month per GPU),
   - `cards = group.GPUCards` (`4`),
   - `effectiveGPUs = min(len(candidates), cards) = min(4, 4) = 4`,
   - `total = perGPU * float32(effectiveGPUs) = 500 * 4 = 2000` ($2,000/month).
5. `TotalNodeSavings` ($2,000/month) is persisted to `node_gpu_timeslicing_recommendation_sets.estimated_savings_cents` and served on the API, exceeding the remaining single physical card's $1,000/month cost.

### Guard Check
- Neither `QueryNodeGPUCards` (`internal/engine/gpu/query.go:285-313`), `GroupGPURecsByNodeAndModel` (`librobne/gpu/group.go:18-72`), nor `ComputeTimeslicingRecommendation` (`librobne/gpu/timeslicing.go:49-160`) filters `node_gpu_cards` to the latest `bucket_date` or within `NodeGPUFreshnessDays`.

### Verdict
- **Verdict:** `CONFIRMED` (`internal/engine/gpu/query.go:287`).
- This behavior is reachable today across persistence, API list/detail, business-hours detail enrichment, and the `robne` CLI whenever a node's physical GPU count decreases within the lookback window, and it does **not** predate the V21 range (`QueryNodeGPUCards` was introduced in commit `f63d4356` and updated to `MAX(node_gpu_cards)` in commit `d2c7d7a0`, both inside `1a5a9e4e..4b9ef1f2`).
