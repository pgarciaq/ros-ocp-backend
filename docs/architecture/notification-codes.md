# Notification codes reference (developer)

Canonical catalog of all `notification_code_definitions` codes used by the native ROS-OCP engine.
The catalog defines the notification codes used by the native ROS-OCP engine, currently spanning codes 1–91 (including **SPARSE_DATA**, code 77, **NODE_BH_NOT_PEAK_SAFE**, code 79, **GPU_BH_OFFICE_WINDOW**, code 80, **GPU_TS_BH_CLUSTER_WINDOW**, code 81, **VM_BH_OFFICE_WINDOW**, code 82, **NODE_HOSTED_SCOPE**, code 83, **UNSTABLE_CONTAINER**, code 86, **NODE_PRESSURE**, code 87, **NODE_USAGE_OVER_CAPACITY**, code 88, and **NODE_CONSOLIDATION_BLOCKED**, code 91). Codes **78**, **89** and **90** are not in Definitions — **78** is still appended by the GPU
plugin for multi-GPU workloads without a catalog row (API serves no name or severity;
[#1142](https://github.com/pgarciaq/ros-ocp-backend/issues/1142)), and 89/90 are the planned
Tier 2 MachineSet notifications.
For operator-facing explanations and remediation steps, see
[`docs-site/architecture/notification-codes.md`](../../docs-site/architecture/notification-codes.md)
(published on the developer site under **Architecture → Notification Codes**).

## System overview

| Layer | Location | Role |
|-------|----------|------|
| **Database** | `notification_code_definitions` (`code`, `name`, `severity`, `description`) | Source of truth for names and default messages |
| **Go constants** | [`librobne/types/notifications.go`](../../librobne/types/notifications.go) (canonical), product aliases in [`internal/engine/notifications.go`](../../internal/engine/notifications.go), [`librobne/gpu/timeslicing.go`](../../librobne/gpu/timeslicing.go) (36), [`librobne/vm/vm_notifications.go`](../../librobne/vm/vm_notifications.go) (37–57) | Emitters reference numeric codes |
| **API mapping** | [`internal/notifications/mapping.go`](../../internal/notifications/mapping.go) `Definitions` | Converts `SMALLINT[]` → full `notifications` map for **detail** and per-engine responses only |
| **VM JSONB** | [`librobne/vm/vm_notifications.go`](../../librobne/vm/vm_notifications.go) `vmBuildNotifications` | VM list/detail use lowercase `type` (`info`/`warning`/`critical`) in `vm_recommendations.notifications` |

**Storage by plugin:**

| Plugin | Table / column | List API | Detail / per-engine API |
|--------|----------------|----------|-------------------------|
| Container | `recommendation_sets.notification_codes` | `notification_codes` (int array) | Full `notifications` map |
| HCP containers | `recommendation_sets.notification_codes` (sibling rows; HCP surface) | `notification_codes` (int array, deduped by the blob synthesizer, [#880](https://github.com/pgarciaq/ros-ocp-backend/issues/880)); per-engine maps never nest on HCP list rows | Native-detail shape: full `notifications` map per engine ([#696](https://github.com/pgarciaq/ros-ocp-backend/issues/696) native-first) |
| Namespace | `namespace_recommendation_sets.notification_codes` | `notification_codes` (int array). Nested `business_hours` is never on list ([#497](https://github.com/pgarciaq/ros-ocp-backend/issues/497)). | Full `notifications` map. Nested `business_hours` on **detail** only. |
| Node | `node_recommendations.notification_codes` | `notification_codes` (int array) | Full `notifications` map per engine |
| GPU (container) | Embedded in GPU enrichment / recommendation flow | `notification_codes` on list when present | Full map on detail GPU blocks |
| GPU time-slicing | Node rec + candidate containers | `notification_codes` on list | Code **36** in engine `notifications` |
| PVC | `pvc_recommendation_sets.notification_codes` | `notification_codes` (int array) | Full `notifications` map |
| Snapshot | `snapshot_recommendation_sets.notification_codes` | `notification_codes` (int array) | Full `notifications` map |
| VM | `vm_recommendations.notifications` | `notifications` JSON array. Code **82** is never on list. | Same array on detail. Nested **detail** `business_hours.notifications` is the Kruize **map** and may include **82** when BH sizing is present — not merged into the parent array |
| Quota / ClusterResourceQuota | 70–73 | `notification_codes` (int array) | Full `notifications` map on detail |

**ADR-0293/0294 list contract:** List rows expose `notification_codes` only (slim DTO).
Full `notifications` maps and `plots` are **detail-only**. Per-engine notification
emission follows **A-2 deduplication** (ADR-0293): codes appear on engine blocks in
detail responses, not duplicated at term or list level.

**Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493)):** Peak hours
on node/GPU MIG/timeslicing/VM **detail** shows nest `message` for **79–82**. Do not merge those
codes into parent notification alerts. Hide Peak hours when the nest is reason-only.

**robne CLI ([#492](https://github.com/pgarciaq/ros-ocp-backend/issues/492)):** `robne recommend` JSON BH siblings (`business_hours_node_recommendations`, `business_hours_gpu_recommendations`, `business_hours_gpu_timeslicing_recommendations`, `business_hours_vm_recommendations`) may include codes **79–82** on `notification_codes` when that row has sizing. All-hours CLI node/GPU/VM DTOs omit the key. The array is **only** those BH codes (not the engine catalog). Envelope stays **11**. Container/namespace CLI BH siblings do not use 79–82.

**Reference API:** `GET /api/cost-management/v1/recommendations/openshift/notification-codes` returns the full catalog from [`internal/notifications/Definitions`](../../internal/notifications/mapping.go) (sorted by code). Optional `filter[plugin]` (<!-- docsgen:begin plugin-filter-values -->`cluster-quota`, `container`, `gpu`, `namespace`, `node`, `pvc`, `quota`, `snapshot`, `vm`<!-- docsgen:end plugin-filter-values -->) limits results. No identity header required. DB table `notification_code_definitions` remains the migration source of truth; Go maps must stay in sync (`TestDefinitionsMatchDB`).

### Maintaining codes

When adding a code:

1. Add `INSERT` in a new migration under `migrations/`.
2. Add `Notif*` constant in `librobne/types/notifications.go` (and product aliases if needed) or a domain file (`librobne/vm/vm_notifications.go`, `librobne/gpu/timeslicing.go`).
3. Emit from the appropriate engine function (see table below).
4. Extend `internal/notifications/mapping.go` `Definitions` and `names.go` `CodeNames` — the catalog page's master table and the API catalog both read them.
5. Add the plugin key to `pluginCatalogCodes` in `internal/notifications/catalog.go` when a plugin's `filter[plugin]` should return the code (reserved codes included).
6. Run `go test ./internal/notifications/...` (`TestDefinitionsMatchDB` catches DB/Go drift) and `make docs-generate` (the master table is generated below; the curated remediation goes in `docs/docsgen/notification-guidance.yaml`).

---

## Master table (generated)

<!-- Generated by `cmd/docsgen` from `internal/notifications`: `Definitions` supplies
the code, name, severity and message, `pluginCatalogCodes` the plugin column, and
`docs/docsgen/notification-guidance.yaml` marks reserved codes. Codes **78**, **89**
and **90** are absent because nothing defines them. Edit the Go catalog, never the
rows; emitters and trigger conditions stay in [Per-code detail](#per-code-detail). -->

Severity in DB/API mapping is `INFO` | `WARNING` | `CRITICAL` (uppercase in `Definitions`).
VM JSONB uses lowercase equivalents.

<!-- docsgen:begin notification-catalog-internal -->
| Code | DB name | Severity | Plugin | Emitted? |
|------|---------|----------|--------|----------|
| 1 | `LOW_CONFIDENCE` | WARNING | Container, Namespace, Node, PVC | Yes |
| 2 | `STALE_DATA` | WARNING | Container, Namespace | Yes |
| 3 | `OOM_DETECTED` | CRITICAL | Container | Yes |
| 4 | `PDB_CAVEAT` | WARNING | Node (reserved) | **No** |
| 5 | `IDLE_WORKLOAD` | INFO | Container | Yes |
| 6 | `RECOMMENDATION_APPLIED` | INFO | Container | Yes |
| 7 | `NEW_WORKLOAD` | INFO | Container, Namespace | Yes |
| 8 | `ABANDONED_WORKLOAD` | WARNING | Container (reserved) | **No** |
| 9 | `MEMORY_TRENDING_UP` | WARNING | Container, Namespace | Yes |
| 10 | `GPU_UNDERUTILIZED` | INFO | GPU | Yes |
| 11 | `NODE_UNDERUTILIZED` | INFO | Node | Yes |
| 12 | `NODE_OVERCOMMITTED` | WARNING | Node | Yes |
| 13 | `STRANDED_RESOURCES` | INFO | Node | Yes |
| 14 | `AUTOSCALER_SATURATED` | WARNING | Node (reserved) | **No** |
| 15 | `NODE_IDLE` | INFO | Node | Yes |
| 16 | `AUTOSCALER_FLAPPING` | WARNING | Node (reserved) | **No** |
| 17 | `AUTOSCALER_RECOMMENDED` | INFO | Node (reserved) | **No** |
| 18 | `VM_IDLE` | WARNING | VM | Yes |
| 19 | `VM_OVERSIZED` | WARNING | VM | Yes |
| 20 | `PVC_ORPHANED` | WARNING | PVC | Yes |
| 21 | `HPA_SATURATED` | WARNING | Container (reserved) | **No** |
| 22 | `HPA_ACTIVE` | INFO | Container (reserved) | **No** |
| 23 | `INSTANCE_TYPE_NOT_IN_CATALOG` | INFO | Node (reserved) | **No** |
| 24 | `INSTANCE_TYPE_DEPRECATED` | INFO | Node (reserved) | **No** |
| 25 | `NO_COST_DATA` | INFO | Container, Node, PVC | Yes |
| 26 | `GPU_IDLE` | INFO | GPU | Yes |
| 27 | `GPU_MEMORY_BOUND` | INFO | GPU | Yes |
| 28 | `GPU_NO_PROFILING_DATA` | INFO | GPU | Yes |
| 29 | `PVC_OVERSIZED` | INFO | PVC | Yes |
| 30 | `PVC_NEAR_FULL` | WARNING | PVC | Yes |
| 31 | `SNAPSHOT_ORPHANED` | WARNING | Snapshot | Yes |
| 32 | `SNAPSHOT_NEVER_RESTORED` | INFO | Snapshot | Yes |
| 33 | `SNAPSHOT_REDUNDANT` | INFO | Snapshot | Yes |
| 34 | `SNAPSHOT_STALE` | INFO | Snapshot | Yes |
| 35 | `SNAPSHOT_MANAGED` | INFO | Snapshot | Yes |
| 36 | `GPU_TIMESLICING_CANDIDATE` | INFO | GPU | Yes |
| 37 | `VM_DISK_GROWING_NO_CAPACITY` | WARNING | VM | Yes |
| 38 | `VM_NO_GUEST_AGENT` | INFO | VM | Yes |
| 39 | `VM_HIGH_IO` | WARNING | VM | Yes |
| 40 | `VM_DISK_FILLING` | WARNING | VM | Yes |
| 41 | `VM_INSTANCE_TYPE` | INFO | VM | Yes |
| 42 | `VM_DISK_CRITICAL` | CRITICAL | VM | Yes |
| 43 | `VM_ABANDONED` | CRITICAL | VM | Yes |
| 44 | `VM_GUEST_AGENT_INTERRUPTED` | INFO | VM | Yes |
| 45 | `VM_INSUFFICIENT_DATA` | INFO | VM | Yes |
| 46 | `VM_UNKNOWN_OS` | INFO | VM | Yes |
| 47 | `VM_WINDOWS_UPDATE_SPIKE` | INFO | VM | Yes |
| 48 | `VM_CRASH_LOOP` | WARNING | VM | Yes |
| 49 | `VM_DOWNSIZE_HELD` | INFO | VM | Yes |
| 50 | `VM_GPU_IDLE` | WARNING | VM | Yes |
| 51 | `VM_GPU_UNDERUTILIZED` | WARNING | VM | Yes |
| 52 | `VM_GPU_MEMORY_SATURATED` | WARNING | VM | Yes |
| 53 | `VM_GPU_COMPUTE_SATURATED` | WARNING | VM | Yes |
| 54 | `VM_GPU_MIXED_IDLE` | WARNING | VM | Yes |
| 55 | `VM_NETWORK_SATURATED` | WARNING | VM | Yes |
| 56 | `VM_VGPU_PROFILE_RECOMMENDED` | INFO | VM | Yes |
| 57 | `VM_GPU_TIMESLICE_UNSAFE_FB` | WARNING | VM | Yes |
| 58 | `VM_IO_SEQUENTIAL` | INFO | VM | Yes |
| 59 | `VM_IO_RANDOM` | INFO | VM | Yes |
| 60 | `VM_REDUNDANT_COLOCATION` | WARNING | VM | Yes |
| 61 | `VM_UNEVEN_NODE_DISTRIBUTION` | INFO | VM | Yes |
| 62 | `VM_SHARED_STORAGE` | INFO | VM | Yes |
| 63 | `VM_NUMA_OVERSIZED` | WARNING | VM | Yes |
| 64 | `VM_POWER_OFF_SCHEDULE` | INFO | VM | Yes |
| 65 | `VM_NETWORK_QOS_SRIOV` | INFO | VM | Yes |
| 66 | `VM_NETWORK_QOS_DPDK` | INFO | VM | Yes |
| 67 | `VM_STORAGE_TIER_COLD` | INFO | VM | Yes |
| 68 | `VM_STORAGE_TIER_IOPS` | INFO | VM | Yes |
| 69 | `VM_STORAGE_TIER_THROUGHPUT` | INFO | VM | Yes |
| 70 | `QUOTA_NEAR_CAPACITY` | WARNING | Cluster quota, Quota | Yes |
| 71 | `QUOTA_OVERSIZED` | INFO | Cluster quota, Quota | Yes |
| 72 | `QUOTA_BLOCKING` | CRITICAL | Cluster quota, Quota | Yes |
| 73 | `CLUSTER_QUOTA_AT_CAPACITY` | WARNING | Cluster quota | Yes |
| 74 | `NODE_POD_SCHEDULING_LIMIT` | WARNING | Node | Yes |
| 75 | `AUTOSCALER_MIN_REPLICAS_RESERVED` | INFO | Node (reserved) | **No** |
| 76 | `NODE_FLEET_CONSOLIDATION` | INFO | Node | Yes |
| 77 | `SPARSE_DATA` | INFO | Container, Namespace, Node, PVC | Yes |
| 79 | `NODE_BH_NOT_PEAK_SAFE` | WARNING | Node (detail `business_hours` or robne BH sibling) | Yes |
| 80 | `GPU_BH_OFFICE_WINDOW` | WARNING | GPU (container detail `gpu.{term}.business_hours` or robne BH sibling) | Yes |
| 81 | `GPU_TS_BH_CLUSTER_WINDOW` | WARNING | GPU (timeslicing detail `business_hours` or robne BH sibling) | Yes |
| 82 | `VM_BH_OFFICE_WINDOW` | WARNING | VM (detail `business_hours` or robne BH sibling) | Yes |
| 83 | `NODE_HOSTED_SCOPE` | INFO | Node | Yes |
| 84 | `NODE_INFRA_SCOPE` | INFO | Node | Yes |
| 85 | `NODE_CP_SCOPE` | INFO | Node | Yes |
| 86 | `UNSTABLE_CONTAINER` | WARNING | Container | Yes |
| 87 | `NODE_PRESSURE` | WARNING | Node | Yes |
| 88 | `NODE_USAGE_OVER_CAPACITY` | WARNING | Node | Yes |
| 91 | `NODE_CONSOLIDATION_BLOCKED` | INFO | Node | Yes |
<!-- docsgen:end notification-catalog-internal -->

---

## Per-code detail

### Container plugin (`container`)

| Code | Constant | Trigger conditions | Message (DB / mapping) |
|------|----------|-------------------|------------------------|
| 1 | `NotifLowConfidence` | `confidence_level < low_confidence_threshold` (default 0.5) and `data_days > 0` | Less than 4 days of data available for this workload |
| 77 | `NotifSparseData` | `data_days > 0` and `data_days <= sparse_data_threshold` (default 2) | Recommendation based on limited data; accuracy improves with more observation time |
| 2 | `NotifStaleData` | `stale == true` — cluster not reported within `ROS_STALENESS_THRESHOLD_HOURS` (default 48h). See [`docs/operations/stale-detection.md`](../operations/stale-detection.md) | No new metrics data received for more than 48 hours |
| 3 | `NotifOOMDetected` | `oom_count_sum > 0` in term window | OOM kill events detected within the analysis window |
| 5 | `NotifIdleWorkload` | `IsIdle` or `idle_state` idle/zombie, or legacy abandoned path (see `recommend_all.go`) | Workload uses less than 1% of requested resources |
| 6 | `NotifRecApplied` | Current requests within 5% of prior recommendation ([`FindAdoptedContainers`](../../internal/engine/adoption.go) / [`MarkAdopted`](../../internal/engine/adoption.go)) | Resource change detected matching a previous recommendation |
| 7 | `NotifNewWorkload` | `data_days < 1` | Less than 24 hours of data — recommendation may be unstable |
| 8 | `NotifAbandonedWorkload` | Removed — zombie classification via `idle_state='zombie'` supersedes it ([Issue #86](https://github.com/pgarciaq/ros-ocp-backend/issues/86)) | Zero-usage containers are now classified as zombie and emit code 5 |
| 9 | `NotifMemoryTrendingUp` | `mem_trend_slope > mem_trend_slope_threshold` (container default 100 KiB/day) | Memory usage trend suggests capacity risk within 30 days |
| 21 | `NotifHPASaturated` | — | Not emitted |
| 22 | `NotifHPAActive` | — | Not emitted |
| 25 | `NotifNoCostData` | No Koku cost rates for cluster ([`applyContainerSavings`](../../internal/engine/savings.go)) | No cost data available — savings estimate not computed |
| 86 | `NotifUnstableContainer` | `restart_count_sum` ≥ crash threshold (default 3) in term window ([`EvaluateNotificationsWithThresholds`](../../librobne/container/notifications.go)) — cost downsize withheld while churning | Container restarted repeatedly in the observation window — possible crash loop; downsize withheld |

**Idle classification** ([`ClassifyIdleState`](../../internal/engine/idle_classification.go)) drives `idle_state` and complements codes 5/8. Defaults: idle when CPU and memory utilization vs requests fall below configured `%`; zombie when P95 and peak CPU near zero.

### Namespace plugin (`namespace`)

| Code | Constant | Trigger |
|------|----------|---------|
| 1 | `NotifLowConfidence` | Same as container, namespace aggregates |
| 77 | `NotifSparseData` | Same as container — absolute `data_days` at or below `sparse_data_threshold` |
| 2 | `NotifStaleData` | `stale == true` — same cluster staleness as containers ([`docs/operations/stale-detection.md`](../operations/stale-detection.md)) |
| 7 | `NotifNewWorkload` | `data_days < 1` |
| 9 | `NotifMemoryTrendingUp` | Namespace slope threshold **500 KiB/day** ([`MemTrendSlopeThreshold`](../../librobne/namespace/types.go)) |

Emitter: [`EvaluateNamespaceNotificationsWithThresholds`](../../librobne/namespace/notifications.go) during namespace recommendation write.

### Node plugin (`node`)

| Code | Constant | Trigger |
|------|----------|---------|
| 11 | `NotifNodeUnderutilized` | Avg CPU P95 and mem P95 both &lt; `UnderutilThreshold` |
| 12 | `NotifNodeOvercommitted` | `max(requests) / allocatable CPU > OvercommitThreshold` |
| 13 | `NotifStrandedResources` | EMA of CPU vs mem imbalance &gt; `StrandedImbalanceThreshold` (default 0.6) for ≥2 days |
| 1 | `NotifLowConfidence` | [`evaluateNodeNotifications`](../../librobne/node/recommend.go) — `confidence_level < 0.5` and `data_days > 0` |
| 77 | `NotifSparseData` | [`evaluateNodeNotifications`](../../librobne/node/recommend.go) — `data_days > 0` and `data_days <= 2` (default) |
| 25 | `NotifNoCostData` | [`applyNodeSavings`](../../internal/engine/node/savings.go) |
| 15 | `NotifNodeIdle` | `idle_state` is `idle` or `zombie` ([`ClassifyNodeIdleState`](../../librobne/node/recommend.go)) |
| 74 | `NotifNodePodSchedulingLimit` | `pod_scheduling_headroom` below `pod_headroom_notification_threshold` (default 10%) |
| 76 | `NotifNodeFleetConsolidation` | Fleet consolidation assigned `node_count_reduction` for this node |
| 87 | `NotifNodePressure` | [`classifyNode`](../../librobne/node/recommend.go) — worst `PressureState` > 0 across window days; consolidation removal withheld while pressured |
| 88 | `NotifNodeUsageOverCapacity` | [`classifyNode`](../../librobne/node/recommend.go) — p95 usage > stored allocatable × 1.01 (#890 plausibility gate; rationale on the public codes page) |
| 91 | `NotifNodeConsolidationBlocked` | [`assignGroupNodeCountReduction`](../../librobne/node/recommend.go) — the survivor capacity screen (#981) withheld this node's `node_count_reduction`; a missing pod capacity or requests value makes a dimension unknown and does **not** block |
| 79 | `NotifNodeBHNotPeakSafe` | Nested `business_hours` sizing on node **detail** engines — overnight spikes outside the cluster schedule are excluded. Not on list or parent engine maps. Reason-only insufficient-data blocks omit 79. Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493)): nest `message` on the Peak hours card only |
| 4, 14–17, 23–24 | — | Reserved (14–17 MachineAutoscaler Tier 3; **75** reserved for future minReplicas) |

Emitter: [`classifyNode`](../../librobne/node/recommend.go) and [`applyNodeIdleClassification`](../../librobne/node/recommend.go) → persisted in [`PersistRecommendations`](../../internal/engine/node/recommend.go).

### GPU plugin (`gpu`)

| Code | Constant | Trigger |
|------|----------|---------|
| 10 | `NotifGPUUnderutilized` | Classification `underutilized` or `compute_bound_underutil` |
| 26 | `NotifGPUIdle` | Classification `idle` |
| 27 | `NotifGPUMemBound` | Classification `memory_bound` |
| 28 | `NotifGPUNoProfilingData` | No DCGM profiling metrics in digests |
| 78 | `NotifGPUMultiDevice` | `gpu_count > 1` — appended alongside the classification code. **Not in Definitions**, so the API serves no name or severity for it; see [#1142](https://github.com/pgarciaq/ros-ocp-backend/issues/1142) |
| 36 | `NotifGPUTimeSharingCandidate` | Node passes time-slicing heuristics ([`ComputeNodeTimeslicingRec`](../../librobne/gpu/timeslicing.go)); appended to candidate containers |
| 80 | `NotifGPUBHOfficeWindow` | Nested `business_hours` sizing on container **detail** `gpu.{term}` — overnight training and off-hours bursts are excluded. Not on list, MIG list, timeslicing, or parent GPU maps. Reason-only insufficient-data blocks omit 80. Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493)): MIG breakdown extra-fetches container detail; **80** is nest `message` once (not merged into parent GPU maps) |
| 81 | `NotifGPUTSBHClusterWindow` | Nested `business_hours` replica sizing on **GET .../gpu/timeslicing/{node}** — overnight training and off-hours bursts are excluded. Not on list, history, summary, or parent `notification_codes`. Reason-only insufficient-data blocks omit 81. Heterogeneous windows omit the nested object. Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493)): nest `message` on the Peak hours card |

Thresholds: [`GPUThresholds`](../../librobne/gpu/recommend.go) / Settings API `gpu` section. See [`gpu-classification.md`](gpu-classification.md).

### PVC plugin (`pvc`)

| Code | Constant | Trigger |
|------|----------|---------|
| 1 | `NotifLowConfidence` | `confidence_level < low_confidence_threshold` and `data_days > 0` |
| 77 | `NotifSparseData` | `data_days > 0` and `data_days <= sparse_data_threshold` (container defaults) |
| 20 | `NotifPVCOrphaned` | All intervals zero usage, ≥ `MinDataDays` |
| 29 | `NotifPVCOversized` | `usage_ratio < OversizedThreshold`, recommended size &lt; capacity |
| 30 | `NotifPVCNearFull` | `usage_ratio > NearFullThreshold` or `days_to_full < DaysToFullAlert` |
| 25 | `NotifNoCostData` | [`applyPVCSavings`](../../internal/engine/pvc/pvc_savings.go) |

Emitter: [`ComputePVCRecommendation`](../../librobne/pvc/recommend.go). Feature doc: [`docs/features-f27-pvc-rightsizing.md`](../features-f27-pvc-rightsizing.md).

### Snapshot plugin (`snapshot`)

Priority order in [`classifySnapshot`](../../librobne/snapshot/classify.go): orphaned → managed → redundant → stale → never_restored → active (no code).

| Code | Constant | Trigger |
|------|----------|---------|
| 31 | `NotifSnapshotOrphaned` | Source PVC deleted, age &gt; `OrphanAgeDays` |
| 35 | `NotifSnapshotManaged` | Backup-tool annotation detected |
| 33 | `NotifSnapshotRedundant` | Older snapshot when newer ones exist for same PVC |
| 34 | `NotifSnapshotStale` | Age &gt; `StaleDays`, never restored |
| 32 | `NotifSnapshotNeverUsed` | Age &gt; `NeverRestoredDays`, `RestoredPVCCount == 0` |

### VM plugin (`vm`)

VM messages are built in [`vmBuildNotifications`](../../librobne/vm/vm_notifications.go) and [`vmNotificationForGPUCode`](../../librobne/vm/vm_gpu.go); may differ slightly from DB `description` (runtime `fmt.Sprintf`).

| Code | Constant | Trigger (summary) |
|------|----------|-------------------|
| 18 | `NotifVMIdle` | CPU+memory P95 below OS idle thresholds; not abandoned |
| 19 | `NotifVMOversized` | Recommended vCPU/memory below current by resize threshold |
| 37 | `NotifVMDiskGrowingNoCapacity` | Hypervisor disk growth, no guest agent capacity |
| 38 | `NotifVMNoGuestAgent` | Never stable guest agent (and not 44) |
| 39 | `NotifVMHighIO` | Total P95 IOPS above high threshold |
| 40 | `NotifVMDiskFillingGuest` | Guest `days_until_full < 90` |
| 41 | `NotifVMInstanceTypeRec` | `recommended_instance_type` set |
| 42 | `NotifVMDiskCritical` | Filesystem &gt; 90% used (guest agent) |
| 43 | `NotifVMAbandoned` | Zero CPU+memory max for N days — **replaces 18** |
| 44 | `NotifVMGuestAgentInterrupted` | Agent present in window but latest day &lt; 80% stable |
| 45 | `NotifVMInsufficientData` | `confidence == low` |
| 46 | `NotifVMUnknownOS` | `guest_os` empty |
| 47 | `NotifVMWindowsUpdateSpike` | Windows periodic spike heuristic |
| 48 | `NotifVMCrashLoop` | `restart_count_sum` ≥ threshold |
| 49 | `NotifVMDownsizeHeld` | Performance engine: downsize suppressed for stability |
| 50–54 | `NotifVMGPU*` | [`analyzeVMGPU`](../../librobne/vm/vm_gpu.go) / mixed-idle |
| 55 | `NotifVMNetworkSaturated` | [`RecommendVM`](../../librobne/vm/vm_recommender.go) — network-bound n1 recommendation |
| 56 | `NotifVMVGPUProfileRecommended` | [`analyzeVMGPU`](../../librobne/vm/vm_gpu.go) — vGPU profile in `recommended_vgpu_profile` |
| 57 | `NotifVMGPUTimeSliceUnsafeFB` | [`RecommendVMTimeSlicingForDevice`](../../librobne/vm/vm_gpu_timeslicing.go) — FB above safety threshold |
| 58 | `NotifVMIOSequential` | [`ClassifyIOPattern`](../../librobne/vm/vm_io_classification.go) — average I/O size ≥ sequential threshold |
| 59 | `NotifVMIORandom` | [`ClassifyIOPattern`](../../librobne/vm/vm_io_classification.go) — average I/O size &lt; random threshold |
| 60 | `NotifVMRedundantColocation` | [`DetectSameNodeRedundancy`](../../librobne/vm/vm_placement.go) — co-located redundant peers (`is_redundant_placement`) |
| 61 | `NotifVMUnevenNodeDistribution` | [`DetectSameNodeRedundancy`](../../librobne/vm/vm_placement.go) — uneven node spread for profile group |
| 62 | `NotifVMSharedStorage` | [`DetectSharedPVCs`](../../librobne/vm/vm_pvc_correlation.go) — correlated workload group (`has_shared_storage`) |
| 63 | `NotifVMNUMAOversized` | [`CheckNUMAFit`](../../librobne/vm/vm_numa_check.go) — memory &gt; single NUMA node cap (`numa_oversized`) |
| 64 | `NotifVMPowerOffSchedule` | [`DetectPowerOffCandidate`](../../internal/engine/vm/vm_power_schedule.go) — periodically idle VM (`is_power_off_candidate`) |
| 65 | `NotifVMNetworkQoSSRIOV` | [`EvaluateNetworkQoS`](../../librobne/vm/vm_network_qos.go) — network-bound VM with high throughput or packet drops |
| 66 | `NotifVMNetworkQoSDPDK` | [`EvaluateNetworkQoS`](../../librobne/vm/vm_network_qos.go) — network-bound VM with high PPS and small average packet size |
| 67 | `NotifVMStorageTierCold` | [`EvaluateStorageTiering`](../../librobne/vm/vm_storage_tiering.go) — sustained minimal daily I/O (cold-storage candidate) |
| 68 | `NotifVMStorageTierIOPS` | [`EvaluateStorageTiering`](../../librobne/vm/vm_storage_tiering.go) — sustained random high IOPS |
| 69 | `NotifVMStorageTierThroughput` | [`EvaluateStorageTiering`](../../librobne/vm/vm_storage_tiering.go) — sustained sequential high throughput |
| 82 | `NotifVMBHOfficeWindow` | [`EnrichVMDetailWithBusinessHours`](../../internal/engine/vm/vm_business_hours.go) — nested VM-detail `business_hours` when sizing is present (thin nest; not merged into parent array). Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493)): nest `message` on the Peak hours card (vCPU/GiB only) |

Design detail: [`docs/design/vm-recommendations.md`](../design/vm-recommendations.md#notifications) and [placement (60–63)](../design/vm-recommendations.md#placement-correlated-workloads-and-numa-codes-6063).

---

## Reserved codes (defined, not emitted)

<!-- Generated by `cmd/docsgen` from the `reserved` flag in
`docs/docsgen/notification-guidance.yaml`; the catalog has no such flag.
Marking a code reserved there adds it here and flips its row in the master
table, so the two cannot disagree. -->

<!-- docsgen:begin reserved-codes -->
| Code | Name | Intended surface |
|------|------|------------------|
| 4 | `PDB_CAVEAT` | MachineSet / PDB — see `docs-site/known-issues.md` |
| 8 | `ABANDONED_WORKLOAD` | Container abandoned — retired in favour of `idle_state='zombie'` (code 5); the code and name stay defined |
| 14 | `AUTOSCALER_SATURATED` | MachineAutoscaler — Tier 3 autoscaler advice (not node idle) |
| 16 | `AUTOSCALER_FLAPPING` | MachineAutoscaler — Tier 3 autoscaler advice (flapping) |
| 17 | `AUTOSCALER_RECOMMENDED` | MachineAutoscaler — Tier 3 autoscaler advice (no autoscaler on variable load) |
| 21 | `HPA_SATURATED` | HPA — replica display exists, scaling advice does not |
| 22 | `HPA_ACTIVE` | HPA — managed-workload notice; replica advice suppressed |
| 23 | `INSTANCE_TYPE_NOT_IN_CATALOG` | Cloud instance catalog — MachineSet tier 2 |
| 24 | `INSTANCE_TYPE_DEPRECATED` | Cloud instance catalog — MachineSet tier 2 |
| 75 | `AUTOSCALER_MIN_REPLICAS_RESERVED` | MachineAutoscaler — min-replicas reservation advice |
<!-- docsgen:end reserved-codes -->

---

### SPARSE_DATA vs LOW_CONFIDENCE

These two notifications answer different questions and are orthogonal:

| | LOW_CONFIDENCE (code 1) | SPARSE_DATA (code 77) |
|---|---|---|
| Question | "How reliable is this recommendation *relative to the term's window*?" | "Is there enough *absolute* data to trust any recommendation?" |
| Trigger | `confidence_level < 0.5` (data covers less than half the term window) | `data_days <= sparse_data_threshold` (default 2) |
| Example: fires | Medium term (7-day window), 2 days of data → confidence = 0.29 | Any term, 1 day of data |
| Example: does NOT fire | Short term (1-day window), 1 day of data → confidence = 1.0 | Any term, 3+ days of data |
| Severity | WARNING | INFO |

A recommendation can be:

- **Neither**: 10 days of data in a 15-day window (plenty of data, good coverage)
- **SPARSE_DATA only**: 1 day in a 1-day window (full coverage but objectively sparse)
- **LOW_CONFIDENCE only**: 3 days in a 15-day window (not sparse, but poor coverage)
- **Both**: 1 day in a 7-day window (sparse AND low coverage)

---

## Related documentation

- Native engine notification mapping: [`docs/archive/native-engine-notification-gap.md`](../archive/native-engine-notification-gap.md)
- UI integration (partial table): [`docs-site/ui-integration-guide.md`](../../docs-site/ui-integration-guide.md)
- Consolidated feature notes: [`docs-site/known-issues.md`](../../docs-site/known-issues.md) (notification sections)
- Migrations: `migrations/000027_*.sql` through `migrations/000098_*.sql`
