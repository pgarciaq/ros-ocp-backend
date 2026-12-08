# Notification codes

> **Last verified:** 2026-12-08

Every ROS recommendation can include **notification codes**: small integers that explain
*why* a row looks the way it does (low confidence, idle workload, orphaned PVC, and so on).
Use this page as a single lookup for **all notification codes** across containers, namespaces, nodes,
GPUs, PVCs, snapshots, virtual machines, and hosted control plane (HCP) containers.

**Maintainer reference** (emitters, constants, migrations): `docs/architecture/notification-codes.md` in the repository.

## How notifications appear in the API

Per [ADR-0293](adrs.md), notifications are emitted **per engine** (cost and performance independently). List endpoints deduplicate codes across engines into a slim `notification_codes` int array; full `notifications` maps and usage `plots` are **detail-only** (or per-engine on detail).

| Resource | List rows | Detail / per-engine |
|----------|-----------|---------------------|
| Containers, namespaces, PVCs, snapshots | `notification_codes` (int array). Code **80** is never on list. Namespace list never nests `business_hours` ([#497](https://github.com/pgarciaq/ros-ocp-backend/issues/497)). | `recommendation_engines.{cost,performance}.notifications` map keyed by code string; map entries include `type`, `message`, `code` (Kruize-compatible shape). Nested container-detail `gpu.{term}.business_hours.notifications` may include **80** (`GPU_BH_OFFICE_WINDOW`) when BH sizing is present — not merged into parent engines or list badges. Namespace **detail** may nest `business_hours` (list omits it). `robne recommend` JSON `business_hours_gpu_recommendations` rows may include **80**; all-hours CLI GPU rows omit `notification_codes`. |
| HCP containers | `notification_codes` (int array, deduplicated across engines — the sibling-row synthesis sets it, [#880](https://github.com/pgarciaq/ros-ocp-backend/issues/880)). Per-engine `notifications` maps never nest on HCP list rows. | `recommendation_terms.<term>.recommendation_engines.{cost,performance}.notifications` map keyed by code string (native detail shape, [#696](https://github.com/pgarciaq/ros-ocp-backend/issues/696) native-first). |
| Nodes | `notification_codes` on list rows (deduplicated across engines). Code **79** is never on list. | `recommendation_terms.<term>.recommendation_engines.{cost,performance}.notifications` map keyed by code string (`"11"`, `"13"`, …). Code **13** may include `suggested_direction`. Code **76** message includes MachineSet name when fleet consolidation applies. Nested **detail** `business_hours.notifications` may include **79** (`NODE_BH_NOT_PEAK_SAFE`) when BH sizing is present — not merged into parent engines. `robne recommend` JSON `business_hours_node_recommendations` rows may include **79** on `notification_codes`; all-hours CLI node rows omit the key. |
| GPU time-slicing | `notification_codes` (int array, typically **36**). Code **81** is never on list. | Nested **detail** `business_hours.notifications` on `GET .../gpu/timeslicing/{node}` may include **81** (`GPU_TS_BH_CLUSTER_WINDOW`) when BH replica sizing is present — not merged into list rows, history, or GPU summary. `robne recommend` JSON `business_hours_gpu_timeslicing_recommendations` rows may include **81**; all-hours CLI timeslicing rows omit `notification_codes`. |
| Virtual machines | `notifications` (JSON array) on list. Code **82** is never on list. | Same JSON **array** on detail. Nested **detail** `business_hours.notifications` is the Kruize **map** and may include **82** (`VM_BH_OFFICE_WINDOW`) when BH sizing is present — not merged into the parent array. `robne recommend` JSON `business_hours_vm_recommendations` rows may include **82** on `notification_codes`; all-hours CLI VM rows omit the key. |

**Optimizations UI ([#493](https://github.com/pgarciaq/ros-ocp-backend/issues/493)):** Peak hours cards (node, timeslicing, VM) and MIG Peak hours columns show the nest `message` for **79–82**. Those codes are **not** merged into parent list/detail notification alerts. Hide Peak hours when the nest is reason-only (no sizing). Lists stay all-hours.

Example (container list row):

```json
"notification_codes": [1, 3, 77]
```

Example (container detail — per engine):

```json
"notifications": {
  "1": { "type": "WARNING", "message": "Less than 4 days of data available for this workload", "code": 1 },
  "3": { "type": "CRITICAL", "message": "OOM kill events detected within the analysis window", "code": 3 }
}
```

**Severity** (for badges and alerts):

| API `type` | Meaning | Suggested UI |
|------------|---------|--------------|
| `CRITICAL` / `critical` | Immediate risk or failure signal | Error / danger badge |
| `WARNING` / `warning` | Review before acting; possible waste or bottleneck | Warning badge |
| `INFO` / `info` | Context or opportunity; often informational | Info badge |

**No cost data (code 25):** Hide dollar savings (`$0.00` is misleading). Show “—” and link to
[Cost integration](cost-integration.md). Fleet summary treats clusters with only code-25 recs as
having no actionable savings.

---

## Quick reference (all codes)

<!-- Generated by `cmd/docsgen` from the code catalog (`internal/notifications`).
The row set, names, severities and messages are code facts; the "What to do"
column is curated in `docs/docsgen/notification-guidance.yaml`. Edit the catalog
or the overlay, never the rows. -->

<!-- docsgen:begin notification-catalog -->
| Code | Severity | Area | Summary | What to do |
|------|----------|------|---------|------------|
| 1 | WARNING | Container, Namespace, Node, PVC | Less than 4 days of data available for this workload | Wait for more data or treat recommendation as tentative |
| 2 | WARNING | Container, Namespace | No new metrics data received for more than 48 hours | Fix operator upload; verify cluster connectivity |
| 3 | CRITICAL | Container | OOM kill events detected within the analysis window | Increase memory request/limit or fix app memory leak |
| 4 | WARNING | Node (reserved) | PodDisruptionBudgets affect workloads on this MachineSet — review before scaling | *Not emitted today* |
| 5 | INFO | Container | Workload uses less than 1% of requested resources | Right-size down, scale to zero, or decommission |
| 6 | INFO | Container | Resource change detected matching a previous recommendation | Confirm change; no action if intentional |
| 7 | INFO | Container, Namespace | Less than 24 hours of data — recommendation may be unstable | Wait before acting; rec may shift |
| 8 | WARNING | Container (reserved) | Workload has zero usage for more than 72 hours | *Not emitted — zero-usage containers are classified `idle_state='zombie'` and emit code 5* |
| 9 | WARNING | Container, Namespace | Memory usage trend suggests capacity risk within 30 days | Plan capacity; watch for OOM |
| 10 | INFO | GPU | GPU utilization below threshold — consider MIG or smaller profile | Consider MIG, smaller profile, or remove GPU |
| 11 | INFO | Node | Node resources underutilized — consider consolidation | Consider consolidation / fewer nodes |
| 12 | WARNING | Node | Node request overcommit ratio exceeds threshold | Reduce requests or add capacity |
| 13 | INFO | Node | Imbalanced CPU/memory utilization — consider different instance family | Consider different instance family / balance workloads |
| 14 | WARNING | Node (reserved) | MachineAutoscaler at maxReplicas sustained — consider increasing | *Not emitted today* |
| 15 | INFO | Node | Node has been idle with minimal utilization over the analysis period | Review idle detection; consider consolidation or decommission |
| 16 | WARNING | Node (reserved) | Frequent scale events — widen stabilization window | *Not emitted today* |
| 17 | INFO | Node (reserved) | MachineSet has variable load but no autoscaler configured | *Not emitted today* |
| 18 | WARNING | VM | VM is idle: CPU and memory usage are consistently below thresholds | Power off, delete, or resize down |
| 19 | WARNING | VM | VM is oversized: recommended resources are significantly below current allocation | Reduce vCPU/memory (may need restart) |
| 20 | WARNING | PVC | PVC has zero usage across all intervals | Delete PVC if truly unused |
| 21 | WARNING | Container (reserved) | HPA at maxReplicas sustained — scaling is bottlenecked | *Not emitted today* |
| 22 | INFO | Container (reserved) | Workload is managed by an HPA — replica count recommendations suppressed | *Not emitted today* |
| 23 | INFO | Node (reserved) | Current instance type is not in the cloud catalog — no resizing needed | *Not emitted today* |
| 24 | INFO | Node (reserved) | Current instance type is deprecated — consider migrating to the recommended type | *Not emitted today* |
| 25 | INFO | Container, Node, PVC | No cost data available — savings estimate not computed | Configure cost model; savings N/A |
| 26 | INFO | GPU | GPU utilization below idle threshold — consider removing GPU request | Remove GPU request or reclaim GPU |
| 27 | INFO | GPU | GPU memory-bound — consider MIG profile with more HBM | Larger MIG profile / more HBM |
| 28 | INFO | GPU | No GPU profiling data available — classification limited to frame buffer | Install DCGM; classification limited |
| 29 | INFO | PVC | PVC capacity significantly exceeds sustained usage — consider shrinking | Shrink via new PVC + migration (cannot shrink in place) |
| 30 | WARNING | PVC | PVC usage approaching capacity — consider expanding or investigate growth | Expand PVC or investigate growth |
| 31 | WARNING | Snapshot | Source PVC was deleted; snapshot may no longer be needed | Delete orphan snapshot |
| 32 | INFO | Snapshot | Snapshot has never been used to restore a volume | Review retention; candidate for deletion |
| 33 | INFO | Snapshot | Newer snapshot exists for the same PVC | Delete redundant older snapshot |
| 34 | INFO | Snapshot | Snapshot older than retention threshold with no known usage | Apply retention policy |
| 35 | INFO | Snapshot | Snapshot is managed by backup tool — review retention policy for cost optimization | Review backup retention for cost |
| 36 | INFO | GPU | GPU time-slicing candidate — workload may benefit from shared GPU scheduling | Enable sharing / replicas on node — see [GPU time-slicing](../features/gpu-time-slicing.md) |
| 37 | WARNING | VM | Virtual machine disk allocation is growing but guest-agent capacity data is unavailable | Plan expansion; install qemu-guest-agent |
| 38 | INFO | VM | QEMU guest agent not installed: recommendations based on hypervisor metrics only (moderate confidence) | Install qemu-guest-agent for better sizing |
| 39 | WARNING | VM | High disk I/O detected: consider storage-optimized instance type or faster storage class | Faster storage class or storage-optimized type |
| 40 | WARNING | VM | Filesystem usage growing toward capacity at current growth rate | Expand disk/filesystem soon |
| 41 | INFO | VM | Recommended instance type available for virtual machine sizing | Consider matching instance type CR |
| 42 | CRITICAL | VM | Filesystem critically full: immediate expansion recommended | Expand immediately |
| 43 | CRITICAL | VM | VM has zero CPU and memory usage — likely abandoned | Delete or power off VM |
| 44 | INFO | VM | Guest agent data interrupted — recommendations use hypervisor metrics | Stabilize agent; rec uses hypervisor metrics |
| 45 | INFO | VM | Insufficient metrics — less than one full day of data available | Wait for ≥1 full day of samples |
| 46 | INFO | VM | Guest OS not detected — using Linux defaults. Install qemu-guest-agent for OS-specific thresholds. | Install guest agent; Linux defaults used |
| 47 | INFO | VM | Periodic usage spikes detected (possibly OS updates); P95 sizing accounts for this | P95 sizing accounts for spikes; optional ignore |
| 48 | WARNING | VM | VM restarted multiple times in the observation window — possible instability or crash loop | Investigate crash loop / instability |
| 49 | INFO | VM | Downsize recommendation suppressed: usage not consistently below threshold | Usage not stable enough to downsize yet |
| 50 | WARNING | VM | GPU is idle — consider removing GPU passthrough/vGPU assignment | Remove GPU assignment |
| 51 | WARNING | VM | GPU underutilized — see recommended_gpu_action and recommended_gpu_profile | Smaller MIG/vGPU or time-slicing |
| 52 | WARNING | VM | GPU memory saturated — consider a larger GPU or additional GPU | Larger GPU or more frame buffer |
| 53 | WARNING | VM | GPU compute saturated — workload may benefit from a more powerful GPU | More powerful GPU |
| 54 | WARNING | VM | One or more GPUs are idle while others are active | Reduce GPU count on VM |
| 55 | WARNING | VM | Network-saturated workload: recommend n1 network-optimized instance type | Consider **n1** network-optimized instance type |
| 56 | INFO | VM | vGPU profile recommended — see recommended_vgpu_profile in GPU details | Apply `recommended_vgpu_profile` on guest |
| 57 | WARNING | VM | GPU time-slicing not safe — frame-buffer usage too high for shared vGPU | Do not time-slice; resize GPU or reduce FB pressure |
| 58 | INFO | VM | Sequential disk I/O pattern detected — consider storage optimized for throughput | Consider storage optimized for throughput |
| 59 | INFO | VM | Random disk I/O pattern detected — consider storage optimized for IOPS | Consider storage optimized for IOPS |
| 60 | WARNING | VM | Redundant VMs co-located on same node — consider adding anti-affinity rules | Set `metadata.is_redundant_placement`; spread HA peers with anti-affinity or topology spread |
| 61 | INFO | VM | Uneven VM distribution across nodes — consider topologySpreadConstraints | Rebalance profile/prefix groups across nodes (skew ratio) |
| 62 | INFO | VM | VM shares storage with other VMs — correlated workload group detected | Review coupled workloads; `metadata.has_shared_storage` (profile proxy until PVC on ROS CSV) |
| 63 | WARNING | VM | VM memory exceeds single NUMA node capacity — NUMA pinning not possible | Reduce memory or use hosts with larger NUMA nodes (`metadata.numa_oversized`) |
| 64 | INFO | VM | VM is idle on many observed days — consider scheduling power-off during inactive periods | Schedule power-off during inactive periods; see `is_power_off_candidate` |
| 65 | INFO | VM | Network-bound VM with high throughput or packet drops — SR-IOV may improve performance | High throughput or packet drops on network-bound VM |
| 66 | INFO | VM | Network-bound VM with high PPS and small packets — DPDK userspace networking may reduce latency | High PPS with small packets on network-bound VM |
| 67 | INFO | VM | VM disk has sustained minimal I/O — consider lower-cost storage tier | Consider lower-cost storage tier |
| 68 | INFO | VM | VM disk shows sustained random high IOPS — IOPS-optimized storage recommended | IOPS-optimized storage recommended |
| 69 | INFO | VM | VM disk shows sustained sequential high throughput — throughput-optimized storage recommended | Throughput-optimized storage recommended |
| 70 | WARNING | Cluster quota, Quota | Namespace ResourceQuota utilization is at or above the high-risk threshold — consider raising limits | Raise the hard limit or reduce namespace usage before admission fails |
| 71 | INFO | Cluster quota, Quota | Namespace ResourceQuota hard limits exceed recommended values — capacity can be reclaimed by tightening | Tighten the hard limit to the recommended value; reclaim the excess capacity |
| 72 | CRITICAL | Cluster quota, Quota | Namespace ResourceQuota used equals hard limit on one or more resources — new workloads may fail admission | Resources sit at the hard limit — new pods may fail admission; raise it now |
| 73 | WARNING | Cluster quota | ClusterResourceQuota utilization is at or above the high-risk threshold | Raise the cluster quota or rebalance namespaces across it |
| 74 | WARNING | Node | Node is near pod scheduling limit — limited headroom for additional pods | Limited headroom for additional pods — review before consolidation |
| 75 | INFO | Node (reserved) | MachineAutoscaler at minReplicas sustained — consider decreasing | *Not emitted today* |
| 76 | INFO | Node | Fleet consolidation recommended for this MachineSet | Review `node_count_reduction` and scale down MachineSet manually |
| 77 | INFO | Container, Namespace, Node, PVC | Recommendation based on limited data; accuracy improves with more observation time | Treat as early signal; accuracy improves with more days |
| 78 | INFO | GPU | Workload requests more than one GPU — MIG and profile recommendations are per device; review GPU count and per-device utilization | MIG/profile advice is per device; review GPU count and per-device utilization on multi-GPU pods |
| 79 | WARNING | Node (detail `business_hours` or robne BH sibling) | Business-hours node sizing is not peak-safe — overnight spikes outside the cluster schedule are excluded | Do not treat BH cores/GiB as 24/7 capacity; overnight spikes are excluded |
| 80 | WARNING | GPU (container detail `gpu.{term}.business_hours` or robne BH sibling) | Business-hours GPU sizing uses the namespace office window — overnight training and off-hours bursts are excluded | Overnight training and off-hours bursts are excluded; do not merge into list badges |
| 81 | WARNING | GPU (timeslicing detail `business_hours` or robne BH sibling) | Business-hours GPU time-slicing uses the cluster office window — overnight training and off-hours bursts are excluded | Overnight training and off-hours bursts are excluded; do not merge into list badges |
| 82 | WARNING | VM (detail `business_hours` or robne BH sibling) | Business-hours VM sizing uses the namespace office window — overnight batch and off-hours bursts are excluded | Overnight batch and off-hours bursts are excluded; thin nest (vCPU/GiB only); do not merge into the parent VM notifications array |
| 83 | INFO | Node | Hosted cluster topology — node recommendations cover worker nodes only | Worker MachineSets are the rightsizing surface; hosted control planes size separately (HCP capacity surface) |
| 84 | INFO | Node | Infrastructure node — apply via the infra MachineSet template (keep N+1, drain in order); smaller instances, never fewer subscriptions | Keep N+1, drain in order; smaller instances, never fewer subscriptions |
| 85 | INFO | Node | Control-plane node — rightsizing via CPMS rolling update only, never below install minimums; quorum protected by mechanism | Never below install minimums; quorum protected by mechanism |
| 86 | WARNING | Container | Container restarted repeatedly in the observation window — possible crash loop; downsize withheld | Investigate crash loop; cost downsize withheld while churning |
| 87 | WARNING | Node | Node pressure conditions observed in window — consolidation withheld, usage baselines untrustworthy | Investigate Memory/Disk/PID pressure; consolidation withheld while pressured |
| 88 | WARNING | Node | Node usage exceeds its allocatable capacity — the reported data is implausible (possible double-counting or misattributed pods upstream); sizing on this node is unreliable until the data is corrected | The reported usage cannot be real; check the producer for double-counting or misattributed pods. Sizing on the node is unreliable until the data is corrected. The code clears by itself once corrected data replaces the window |
| 91 | INFO | Node | Fleet consolidation withheld — the remaining nodes cannot be shown to absorb this node's pods' peak requests and pod slots | `node_count_reduction` stays `0` for this node because the surviving nodes' free CPU/memory requests or pod slots are below the candidate's daily peak. The node's right-sizing values are unaffected. Adding capacity, lowering requests, or spreading pods may make the removal provable |
<!-- docsgen:end notification-catalog -->

#### Why 1%? (code 88's tolerance)

The gate fires when a node's summed p95 usage exceeds its allocatable capacity by more
than **1%**. The threshold is derived, not tuned:

- **Physically impossible for honest data.** An hourly mean of summed usage above the
  node's capacity cannot happen — the node cannot sustain more than 100% of its
  CPU/memory for an hour, and a percentile of values at or below capacity cannot
  exceed capacity. So anything meaningfully above 100% means the *reported* data is
  wrong, not the node: double-counted pods, misattributed usage, or a broken producer
  query.
- **The honest noise floor is roughly zero.** The only genuine measurement artifact is
  kernel/cgroup accounting error, bounded around 1%. (Percentile interpolation cannot
  overshoot, and the digest compares against the largest allocatable seen, which is
  conservative.) A real cluster measured on a lab topped out at 99.6% of allocatable —
  healthy data sits *at or below* the line, not near it.
- **Why not a larger tolerance (15%, 50%)?** Gross breakage (usage at 120%+ of
  capacity) fires at any tolerance — the tolerance only decides the borderline. A
  larger tolerance would miss the 101–105% class: subtle double-counting bugs that
  are otherwise undetectable, which is exactly the failure this code exists to catch.
- **Why not smaller (0%)?** The 1% band absorbs kernel accounting artifacts on real
  fleets so the warning only fires on genuinely implausible data.
- **What it does NOT flag:** requests above allocatable (legitimate overcommit —
  schedulers allow summed requests to exceed capacity after pod changes), and nodes
  whose digest lacks a stored allocatable (the fallback estimate is not a capacity
  fact).
- **Self-clearing:** node notification codes are recomputed from scratch on every
  run, so the code disappears once corrected data replaces the over-capacity days in
  the window — no manual cleanup.

---

## By feature

### Containers and idle detection

<!-- docsgen:begin feature-codes:containers -->Emitted: **1–3**, **5–7**, **9**, **25**, **77**, **86**. Reserved (not emitted today): **8**, **21–22**.<!-- docsgen:end feature-codes:containers --> See [Container recommendations](../features/container-recommendations.md)
and [Idle / zombie detection](../features/idle-detection.md).

- Prefer `idle_state` (`active` / `idle` / `zombie`) over inferring state from notification codes alone; code **5** covers idle and zombie containers.
- Code **2** (stale) means the cluster is not sending fresh ROS metrics — not the same as idle.
- Code **3** (OOM) should drive memory increases before cost-only downsizing.

### Namespaces

<!-- docsgen:begin feature-codes:namespaces -->Emitted: **1–2**, **7**, **9**, **77**.<!-- docsgen:end feature-codes:namespaces --> See [Namespace recommendations](../features/namespace-recommendations.md).

Namespace-level memory trend uses a higher slope threshold than containers (500 KiB/day vs 100 KiB/day).
ResourceQuota codes **70–72** are documented under the [quota plugin](../plugin-reference/quota.md), not here.

### Nodes

<!-- docsgen:begin feature-codes:nodes -->Emitted: **1**, **11–13**, **15**, **25**, **74**, **76–77**, **79**, **83–85**, **87–88**, **91**. Reserved (not emitted today): **4**, **14**, **16–17**, **23–24**, **75**.<!-- docsgen:end feature-codes:nodes --> Code **79** is only on the nested node-detail `business_hours` object and robne `business_hours_node_recommendations` rows. See [Node consolidation](../features/node-recommendations.md).

### GPU (containers) and time-slicing

<!-- docsgen:begin feature-codes:gpu -->Emitted: **10**, **26–28**, **36**, **78**, **80–81**.<!-- docsgen:end feature-codes:gpu --> Code **80** is only on the nested container-detail `gpu.{term}.business_hours` and robne `business_hours_gpu_recommendations`; **81** only on the nested timeslicing-detail `business_hours` and robne `business_hours_gpu_timeslicing_recommendations`. See [GPU MIG](../features/gpu-mig.md) and [GPU time-slicing](../features/gpu-time-slicing.md). Timeslicing **list** stays all-hours.

### PVCs

<!-- docsgen:begin feature-codes:pvcs -->Emitted: **1**, **20**, **25**, **29–30**, **77**.<!-- docsgen:end feature-codes:pvcs --> Code **1** appears when `confidence_level` is below the low-confidence threshold (proportional to `data_days / window_days`). Code **77** appears when absolute `data_days` is at or below `sparse_data_threshold` (default 2). See [PVC plugin reference](../plugin-reference/pvc.md).
Always show `resize_note` for oversized PVCs — Kubernetes cannot shrink volumes in place.

### Snapshots

<!-- docsgen:begin feature-codes:snapshots -->Emitted: **31–35**.<!-- docsgen:end feature-codes:snapshots --> See [Snapshot staleness](../features/snapshot-staleness.md).

### Virtual machines

<!-- docsgen:begin feature-codes:vms -->Emitted: **18–19**, **37–69**, **82**.<!-- docsgen:end feature-codes:vms --> Code **82** is only on the nested VM-detail `business_hours` and robne `business_hours_vm_recommendations`. Full VM notification table also appears in
[Virtual machine recommendations](../features/virtual-machines.md#placement-and-numa).
Abandoned VMs use **43** only (not **18**). Power-off scheduling: **64** (`is_power_off_candidate`,
`power_off_idle_pct`) when mostly idle with occasional activity — not abandoned. Network QoS hints:
**65** (SR-IOV), **66** (DPDK) when `is_network_bound` — see [Network QoS hints](../features/virtual-machines.md#network-qos-hints-6566).
Storage tiering hints: **67**–**69** from multi-day disk I/O — see [Storage tiering hints](../features/virtual-machines.md#storage-tiering-hints-6769).
Placement flags:
`is_redundant_placement` (**60**), `has_shared_storage` (**62**), `numa_oversized` (**63**).

### Quotas

<!-- docsgen:begin feature-codes:quotas -->Emitted: **70–73**.<!-- docsgen:end feature-codes:quotas --> Codes **70–72** come from the [ResourceQuota plugin](../plugin-reference/quota.md); **73** is the ClusterResourceQuota-only code.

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

Configurable via `sparse_data_threshold` on container and namespace Settings API; PVC and node use the same default (2 days).

---

## UI integration

For badge mapping, fleet tiles, and filter hints, see [UI integration guide](../ui-integration-guide.md)
(Section 16 — notification codes). After backend changes, flush API cache and hard-refresh the browser.

---

## Catalog endpoint

`GET /api/cost-management/v1/recommendations/openshift/notification-codes` returns the same
catalog as machine-readable rows (`code`, `name`, `severity`, `description`) built from
`internal/notifications`; see the [Notification codes API](../api-reference/notification-codes.md)
for the response shape and `filter[plugin]` values.
