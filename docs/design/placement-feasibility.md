# Placement Feasibility for MachineSet Scale-Down (Investigation)

**Status:** Investigation complete — recommendation in [§9](#9-recommendation).
**Follow-up landed:** Option B (the survivor capacity screen) shipped in
[#981](https://github.com/pgarciaq/ros-ocp-backend/issues/981).
**Issue:** [#710](https://github.com/pgarciaq/ros-ocp-backend/issues/710)
**Last updated:** 2026-11-29
**Related:** [#709](https://github.com/pgarciaq/ros-ocp-backend/issues/709) (PDB eviction feasibility) ·
[machineset-recommendations.md](../features/machineset-recommendations.md) (Tier 2 scope) ·
[hpa-vpa-deployment-modes.md](../architecture/hpa-vpa-deployment-modes.md) (advisory posture)

---

## 1. Question

Can ROS predict whether the pods on candidate nodes can be placed on the
remaining nodes after a MachineSet scale-down, focusing on required
affinity/anti-affinity and topology constraints?

**Short answer: no — not with what ROS has, and not with what the operator can
cheaply add.** The honest split is:

- ROS **can** rule out a *total-capacity* obstruction — the only sound
  direction available from daily maxima — and today does not: the gate looks at
  the nodes being removed, never at the nodes that must absorb their pods
  (§2, §5).
- ROS **can** learn two constraint classes cheaply: node pod slots (already in
  the digest) and — after a collection change — failure-domain labels
  (`region`/`zone`) and taints, both of which the operator already touches or
  could scrape in its existing cycle.
- ROS **cannot** decide required affinity/anti-affinity, topology-spread
  skew, volume topology, priority/preemption, hostPort conflicts, or
  bin-packing fragmentation from a **daily digest**. A heuristic that guesses
  these is wrong in exactly the cases that matter.
- **True placeability is provable only on the cluster, at apply time**, by the
  scheduler itself. The durable shape is therefore: ROS says whether a
  *total-capacity* obstruction exists and names the constraints it evaluates,
  and the removal is confirmed by an operator-side pre-flight — not by a
  ROS-side scheduler simulation.

---

## 2. What the current gate actually checks

Three mechanisms exist today; none of them places pods.

| Mechanism | Location | What it evaluates | What it does not |
|---|---|---|---|
| Pod-headroom gate | `librobne/node/recommend.go:756` (`podSchedulingBlocksConsolidation`) | The **candidate** node's own `pod_scheduling_headroom = (pod_capacity − max_pod_count) / pod_capacity` against `pod_headroom_consolidation_gate` (default `0.15`, `librobne/node/types.go:152`) | Whether the **remaining** nodes have pod slots |
| Group reduction | `librobne/node/recommend.go:848` (`computeGroupNodeCountReduction`) | `n − minimumNodesForWorkload(Σ P95 CPU, Σ P95 memory, max node capacity, target util)` | Per-pod identity, requests distribution, survivor pod capacity, any constraint |
| Performance spare-node rule | `librobne/node/recommend.go:914` (`hasFullSpareNodeHeadroom`) | Whether one node's capacity is ≥ 2× the right-sized capacity | Same |

So "consolidation" today means *aggregate CPU/memory arithmetic over a group*,
with a per-node pod-count sanity check on the candidates. It is a capacity
statement, not a placement statement.

### The gap, in arithmetic

**Gap A — survivor pod slots.** The gate reads the candidate's headroom, never
the survivor's occupancy. Four `worker` nodes in one MachineSet at 110 pods
capacity: three candidates at 10 pods each, one busy survivor at 110/110. The
candidates pass the 15% gate (91% headroom), and the group arithmetic, which
compares summed P95 *usage* against one node's capacity, has no reason to stop
at one — at 8% CPU (memory behaving similarly in this fixture) it lands on a
single node, so all three are flagged. Thirty pods then have to be "placed"
onto a node with zero free slots.

Whether those thirty pods actually coexist to the last one is not knowable from
a daily digest — `MaxPodCount` is a maximum, not a floor. What *is* knowable is
that no data ROS holds rules the case out, and the screening rule that would
(§5) is not implemented. The recommendation is therefore unsafe by
construction, not merely unverified, and detecting it needs only fields ROS
already stores.

**Gap B — constraints.** Zone/region, taints/tolerations, affinity, volume
topology, PDBs, priority: none are inputs (`buildColumnIndex` in
`librobne/csv/parse.go:86-218` is the complete accepted-column list; there is
no `zone`, `region`, `taint`, label, affinity, or priority case).

---

## 3. Constraint inventory

Availability is measured against **what ROS receives today** (the operator's ROS
CSV) and **what the operator already has or could add without new privileges**.

| Constraint | Effect on placement | In ROS today | Where it would come from | Freshness | Permission |
|---|---|---|---|---|---|
| CPU / memory **requests** | primary bin-packing dimension | ✅ per container (`cpu_request_container_avg`, `memory_request_container_avg`) and node allocatable/capacity | existing CSV | hourly samples → daily digest | none new |
| **Pod count vs pod capacity** | hard per-node limit (`maxPods`) | ✅ `pod_capacity` + distinct pod count per hour | existing CSV | daily max | none new |
| **DaemonSet pods** | recreated on *every* survivor; must leave the move set and be added to each survivor's load | ⚠️ `workload_type` exists on container rows (`librobne/types/idle_classification.go:43` already excludes `daemonset`) but the node digest aggregates pod identity away | existing CSV | hourly | none new |
| **Zone / region** | failure domain for spread and anti-affinity; also where a MachineSet's machines live | ❌ absent from the ROS CSV | operator already scrapes `kube_node_labels` with `label_*` (`koku-metrics-operator/internal/collector/queries.go:232`); `label_topology_kubernetes_io_zone` appears in its own test fixtures (`internal/controller/suite_data_test.go:13`) | scrape interval | none new (same scrape) |
| **Taints / tolerations** | node admits only tolerated pods | ❌ both sides | taints: `kube_node_spec_taint` is a kube-state-metrics family the cluster already serves (not currently queried — 0 hits in the operator); tolerations: pod spec only, via API | taints: scrape; tolerations: point-in-time | taints: none new; tolerations: pods `list` |
| **nodeSelector / required node affinity** | pod runs only on matching nodes | ❌ | pod spec via API — **not exported by kube-state-metrics** | point-in-time | pods `list` |
| **Pod (anti-)affinity, required** | co-location constraints across pods | ❌ | pod spec via API | point-in-time | pods `list` |
| **topologySpreadConstraints** | `maxSkew` per domain; `whenUnsatisfiable` decides hard vs soft | ❌ | pod spec via API | point-in-time | pods `list` |
| **Volume topology / local storage** | a pod on a node-local PV or a zone-pinned volume cannot move | ❌ | PV `nodeAffinity` + PVC→pod mapping (the cost path already collects PV/PVC data) | point-in-time | existing scrape + API |
| **Priority / preemption** | placement "succeeds" by evicting something else — disruptive, not infeasible | ❌ | pod spec (`priorityClassName`) / priority metrics | point-in-time | API |
| **hostPort / hostNetwork** | two pods cannot share a node port | ❌ | pod spec | point-in-time | API |
| **PodDisruptionBudget** | gates *voluntary eviction*, not placement — orthogonal to this issue, tracked in [#709](https://github.com/pgarciaq/ros-ocp-backend/issues/709) | ❌ | `kube_poddisruptionbudget_*` | scrape | none new |
| **Extended resources / NUMA / hugepages / GPU** | special resources are not fungible with CPU/mem | ⚠️ GPU count only (`node_allocatable_gpu_count`) | KSM | scrape | none new |
| **Fragmentation** | aggregate capacity can suffice while no assignment fits | ❌ by construction | — (a property of the model, not data) | — | — |
| **Scheduler plugins / extenders / node readiness** | cluster-specific admission the scheduler applies | ❌ | not exposed as data | — | — |

Two notes on accuracy:

- `kube_node_spec_taint` and `kube_poddisruptionbudget_*` are documented
  kube-state-metrics families; that they are served with the operator's current
  collector set is **asserted, not verified** here (the operator currently
  queries neither). Verify against the deployed KSM version before relying on
  them.
- The operator does hold an API client already (`internal/collector/snapshot.go`
  reads PVCs and snapshots through `kubernetes.Interface`), so a pod-spec read
  fits an existing pattern — but pods `list` cluster-wide should be checked
  against the operator's ClusterRole before assuming no RBAC change.

---

## 4. A tri-state vocabulary, not a boolean

Every statement below is one of three, and the distinction is the point:

| Outcome | Meaning | How it can be established |
|---|---|---|
| **infeasible** | no assignment can satisfy the modelled capacity | a pod's requests exceed every survivor's allocatable (pod-level data), or per-interval coincidence shows the moved load above capacity. **Not derivable from daily maxima** — see §5 |
| **feasible** | a packing exists under the modelled constraints | a constructive packing (first-fit-decreasing over per-pod requests, with exact survivor allocatable and slots). A totals screen pass is *necessary but not sufficient* |
| **unknown** | cannot be decided from available data | the totals screen fails (the peaks may not coincide); a constraint class not modelled (affinity, volumes, taints not collected); missing allocatable/pod capacity; stale node data |

**`unknown` is not `infeasible`, and not `feasible` either.** With taints,
local storage and anti-affinity common in real fleets, folding unknown into
infeasible would delete valid recommendations cluster-wide; folding it into
feasible is the over-claim ROS makes today. The practical answer is to withhold
only the *consolidation* claim (one field, `node_count_reduction`) and say why,
which keeps the node's right-sizing value intact.

---

## 5. What a bounded model can and cannot prove

The digest stores **daily maxima**, and that fixes what is provable. A daily
maximum is reached at some instant and cannot be exceeded at another, so:

- a surviving node's **free** allocatable is at least `allocatable − max_requests`,
  and its free pod slots at least `pod_capacity − max_pods`;
- a candidate node's simultaneous load is at most its own daily maximum.

Therefore a screen **pass** rules out a *total* capacity violation at every
instant of the observed day:

```
Σ max_pods(candidates)      ≤ Σ (pod_capacity − max_pods)(survivors)      (slots)
Σ max_requests(candidates)  ≤ Σ (allocatable  − max_requests)(survivors)  (quantity)
```

That is a **necessary** condition for any packing — not a sufficient one:
per-node fragmentation and every unmodelled constraint can still make an
assignment impossible (§6). So a pass supports the claim "no total-capacity
obstruction found", which is weaker than "feasible" and should be worded that
way.

A screen **failure** proves nothing at all, because maxima of different nodes
need not coincide in time. That is why `infeasible` is listed as underivable in
§4: from daily maxima the only sound verdict is `unknown`, and the only
positive one comes from a constructive packing. A true infeasibility verdict
needs one of:

1. **Pod-level requests** against survivor allocatable — "this pod is larger
   than any remaining node", which is decidable from the container digest,
   though not from the node digest; or
2. **per-interval coincidence** (the per-hour sums the ingest already computes
   while building the daily maximum), if they were retained.

Two notes on the existing arithmetic: it compares **P95 usage** (not requests)
against **one** node's capacity, which is neither a lower nor an upper bound on
placement; and `pod_capacity` is the node's *capacity*, so treating it as
`allocatable` would ignore the kubelet's reserved headroom.

**A constructive pack** is what turns "not obstructed" into "fits".
Request-based first-fit-decreasing over per-pod requests, with per-survivor
allocatable and pod slots, is the cheapest model that is sound when it
succeeds. Two rules make it honest:

- **DaemonSet pods are not moved.** They are excluded from the moved set and
  their requests are added to every survivor. Without this the model
  double-counts the cluster's most predictable load, and the screen above would
  reject fleets that run many DaemonSets.
- **FFD failure is `unknown`, not `infeasible`.** FFD is a heuristic; failure
  proves only that *this* assignment did not fit.

**What no bounded model here can decide:** required node affinity and pod
anti-affinity (the issue's focus), topology-spread skew, volume binding, and —
crucially — whether the cluster still resembles the digest *at apply time*.
Node recommendations are computed from daily digests over 7/15/30/90/365-day
terms (`docs/architecture/recommendation-engines.md`), so a placement claim is
at least one bucket-date stale; pods are created, deleted, and rescheduled
continuously.

---

## 6. False positives and false negatives

| Risk | Direction | Trigger | Mitigation |
|---|---|---|---|
| Unmodelled anti-affinity / spread | **false positive** (recommends an impossible removal) | two replicas of a required-anti-affinity workload on candidates, one survivor | state the constraint set on the recommendation ("no total-capacity obstruction found; placement constraints not evaluated"); collect zone + taints; leave required affinity to the pre-flight |
| Local-storage pod moved across nodes | **false positive** | pod's PV is node-local | volume topology is not modelled → never claim `feasible` for it; surface as caveat |
| Fragmentation | **false positive** if a totals pass is read as "feasible" | pods of 70 and 70 onto survivors of 100 and 40: totals 140 ≤ 140, no packing exists | only claim "fits" from a constructive packing; word a totals pass as "no total-capacity obstruction" |
| FFD failure treated as infeasible | **false negative** (suppresses a valid rec) | fragmented but placeable | map FFD failure to `unknown` |
| DaemonSet double-count | **false negative** | DaemonSet-heavy fleet | exclude from moved set, add to survivors |
| Stale digest | both | node unreported for days | existing staleness handling downgrades confidence; placement claims inherit it |
| Multi-zone fleet, survivor set in one zone | **false positive** | MachineSet spans 3 zones, removal leaves one zone | after collecting `zone`, check domain coverage for the MachineSet's own domains |
| Preemption | **false positive** semantically | low-priority pod displaced | out of scope; note as non-infeasible-but-disruptive |

---

## 7. Representative test scenarios

Fixtures should vary the *mechanism* each case exercises, not just magnitudes.

| # | Scenario | Expected classification | Fails on today's code? |
|---|---|---|---|
| 1 | Single-node group | reduction 0 (existing test) | no |
| 2 | 3 candidates at 10 pods, survivor at 110/110 slots | totals screen fails → **unknown**, consolidation withheld | **yes** — the case this investigation exists for |
| 3 | Candidates' summed max requests exceed survivors' free allocatable | totals screen fails → **unknown** | partly — today only P95 usage vs one node's capacity |
| 4 | DaemonSet-only candidate (all pods `daemonset`) | removing it moves 0 pods; DS requests added to survivors | **yes** — no workload-type awareness in the node path |
| 5 | Two candidates at 60% of a survivor each, one survivor | totals fit, FFD fails → **unknown**, not `feasible` | n/a (model not written) |
| 6 | 3 zones, anti-affinity across zones, survivors in one zone | **unknown** before zone collection; **infeasible** after, if hard anti-affinity is modelled | n/a |
| 7 | Pod on node-local PV | **unknown** / caveat, never `feasible` | n/a |
| 8 | Node stale beyond threshold | downgraded / `unknown` | inherits existing staleness path |
| 9 | Pod capacity absent (old producer) | `unknown`, not blocked | today: `PodSchedulingHeadroom = -1` skips the gate (`recommend.go:348-357`) — behaviour worth pinning |

Scenario 2 is the smallest test that fails **for the right reason** (survivor
slots), so it is the regression test to land with any implementation.

---

## 8. Options

| Option | Content | Cost | Verdict |
|---|---|---|---|
| **A. Status quo + honest wording** | keep the aggregate gate; stop calling the output a placement verdict | documentation only | necessary but insufficient — Gap A is a case a totals screen would reject and the gate cannot see |
| **B. Totals screen only** | add the survivor slot and request totals screen ahead of `computeGroupNodeCountReduction`; a failure withholds the consolidation claim, not the node recommendation; no new collection | small; data already in `daily_node_digests` | **shipped** — [#981](https://github.com/pgarciaq/ros-ocp-backend/issues/981): `capReductionToSurvivorCapacity` in `librobne/node/recommend.go`, notification 91 |
| **C. B + cheap constraints** | add `zone`/`region` (existing `kube_node_labels` scrape) and taints (`kube_node_spec_taint`) to the ROS node CSV; add domain-coverage and taint checks | medium; producer column work coordinated with koku/NISE, plus digest + engine | good second increment, only if a consumer needs multi-zone correctness |
| **D. B/C + pod-spec API read** | `nodeSelector`, required affinity/anti-affinity, tolerations, priority from one pods `list` per cycle | larger; new RBAC check, new payload, new digest; point-in-time semantics that the daily digest cannot represent honestly | defer until demand; the operator is the better place for a live check |
| **E. Full scheduler simulation in ROS** | reproduce filtering, scoring, preemption, volume binding, extenders | very large, and still wrong at apply time | **not recommended** |

A note on where E's work belongs: a cluster-local pre-flight (the operator
creating a dry-run pod, or a descheduler-style simulation against live API
state) is the only construct that proves placeability. ROS producing a
stale simulation would compete with that and lose.

---

## 9. Recommendation

1. **Rename the claim, then screen it.** Today's output is a capacity
   statement. Land **Option B**: the survivor slot and request totals screen,
   from data already stored, with scenario 2 as the regression test. Its
   failure withholds `node_count_reduction` only, and the wording stays
   "no total-capacity obstruction found" — never "placeable".
   **Landed in [#981](https://github.com/pgarciaq/ros-ocp-backend/issues/981)**:
   `capReductionToSurvivorCapacity` keeps the largest reduction the remainder
   can absorb, withholds the rest, and marks each withheld node with
   `NODE_CONSOLIDATION_BLOCKED` (code 91, migration 000226). Scenario 2 is
   `TestRecommendNodes_WithholdConsolidationWhenSurvivorPodSlotsFull`; the
   missing-capacity case pins that an unevaluable dimension does not block.
2. **Do not simulate affinity in ROS.** Model availability as tri-state and let
   unmodelled constraints yield `unknown` + a "placement constraints not
   evaluated" caveat on the recommendation, rather than a guessed verdict.
3. **Option C only on demand.** `zone`/`region` and taints are cheap because
   the operator already scrapes node labels and could scrape
   `kube_node_spec_taint` in the same cycle, but it is producer-side work with
   a cross-repo column contract — gate it on a consumer asking for multi-zone
   correctness.
4. **Placement belongs to an operator-side pre-flight.** Track it separately
   (see follow-up issue). ROS stays advisory, as
   [hpa-vpa-deployment-modes.md](../architecture/hpa-vpa-deployment-modes.md)
   already specifies for this plugin.
5. **#709 stays orthogonal.** PDBs govern whether the removal may *proceed*,
   not whether the pods *fit*; the two investigations answer different
   questions and should not be merged into one model.

### What would change this recommendation

- A real consumer asking for "will this apply cleanly?" → push work to the
  pre-flight, not into ROS.
- Evidence that pod-slot or aggregate-capacity gates produce most real
  mis-claims on customer clusters → prioritise Option B measurement first.
- KSM exposing pod affinity in a future version → revisit Option D's cost.

---

## 10. Open questions

- What is the operator's actual ClusterRole surface for pods `list`? (Verify
  before any Option D work.)
- Is `kube_node_spec_taint` served by the KSM version in OpenShift's
  user-workload monitoring bundle? (Not queried today; unverified.)
- Does the chart/on-prem ingest path preserve a new node CSV column end to
  end (koku → ROS payload), as it did for `node_capacity_pods`?
- Should `unknown` downgrade `confidence_level`, or surface as a new
  notification code? (Touches the documented notification contract.)
