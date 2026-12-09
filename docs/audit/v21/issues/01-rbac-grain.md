---
title: RBAC grain is re-decided per handler — project-only, node-only and wildcard identities read cluster and org rows on five surfaces (2 P1)
issue: 1162
labels: bug, security, severity/P1, audit
---

## What happens

#998 taught the quota surfaces to narrow namespace-grain data by `openshift.project` grants, and #1119 taught two builders to deny node-only identities org-wide rows. Both are closed. Both left the same thing behind: **the grain decision is still re-derived at each call site**, and on three surfaces it is derived wrongly.

With RBAC enabled and an identity holding `openshift.project` grants but no `openshift.cluster` grant:

- `GET /api/cost-management/v1/recommendations/openshift/snapshots` (flat, grouped and CSV) and `…/snapshots/summary` return snapshot rows from **every namespace in the org** — snapshot names, source PVC names and costs of projects the grant does not include (`V21-LEG1-S01-01`, **P1**).
- A role granted the project **resource wildcard** (`openshift.project: ["*"]`) but no cluster grant receives **cluster-wide quota recommendations** (`V21-LEG5-API-A-02`, **P1**): `dataProjectScope` returns unscoped for a wildcard, so `clusterGrainDeniedForProjectOnly` returns before requiring a cluster grant, and its list and detail callers keep the unscoped cluster-grain result.
- `GET …/pvc-recommendations/{cluster}/{namespace}/{pvc}` serves a namespace outside the caller's grants, which the same caller cannot see in the PVC list (`V21-LEG1-S01-02`).
- `GET …/clusters` returns every cluster in the org to a **node-only** identity — container counts, estimated savings, namespace status counts — while `GET …/clusters/:cluster` for those same clusters returns 404 (`V21-LEG1-S03-01`).
- The cluster list and detail serve cluster-grain aggregates to a **project-only** identity, the exact widening `clusterGrainDeniedForProjectOnly` exists to deny (`V21-LEG1-S03-02`).

The four surfaces disagree with each other. A caller can be refused the cluster detail and served the cluster list of the same objects; refused the PVC list and served the PVC detail.

## Why

The predicates exist and are correct — `dataProjectScope`, `clusterGrainDeniedForProjectOnly`, `dataClusterScope`. The failure is that some handlers call them and others re-implement their logic inline and drop a case.

`fleetSummaryNeedsClusterFilter` (`internal/api/handlers_fleet.go:42-45`) returns `false` when the identity has no `openshift.cluster` key. Every caller reads that `false` as "unrestricted" rather than "not a cluster grant", so node-only and project-only identities resolve to an unrestricted scope. `dataProjectScope` (`handlers_rbac_scope.go:78-80`) returns unscoped for a project-resource wildcard, so the grain guard that asks it whether a namespace predicate is needed concludes there is none to add. `clusterListRBACScope` (`handlers_clusters.go:411-430`) re-implements `dataClusterScope` inline and omits the `workloadGrainDenied` guard the real one carries (`handlers_rbac_scope.go:51-53`). And the snapshot surface never asks at all: `snapshotRBACClusterFilter` passes the eligibility check and then returns "no clause" for any identity without a cluster grant, so `filterSQL` — shared by list, grouped, summary and CSV — has nothing to filter by.

Patched one route at a time, this recurs. Each of #998 and #1119 closed its own reported case and the next-added route omitted the call.

## Where

| Finding | Sev | Site | What it does |
|---|---|---|---|
| `V21-LEG1-S01-01` | P1 | `internal/api/handlers_snapshot.go:348-381` | no namespace predicate on any of the four snapshot exits |
| `V21-LEG5-API-A-02` | P1 | `internal/api/handlers_rbac_scope.go:124-129` | wildcard is unscoped, so the grain guard never asks for a cluster grant |
| `V21-LEG1-S01-02` | P2 | `internal/api/handlers_pvc_detail.go:93-117` | detail applies no project predicate |
| `V21-LEG1-S03-01` | P2 | `internal/api/router.go:134-138` → `handlers_clusters.go:411-430` | list re-implements the scope builder, drops the node-grain guard |
| `V21-LEG1-S03-02` | P2 | `internal/api/handlers_rbac_scope.go:115-130` | project-only identity reaches cluster-grain rows |

## Acceptance cases

- [ ] `V21-LEG1-S01-01` — project-only identity: snapshot list, grouped, CSV and summary return only `namespace ∈ grants`.
- [ ] `V21-LEG5-API-A-02` — project wildcard, no cluster grant: cluster-quota list and detail denied at cluster grain (same status the cluster detail route already uses for this identity).
- [ ] `V21-LEG1-S01-02` — PVC detail for an out-of-grant namespace is denied, matching the PVC list.
- [ ] `V21-LEG1-S03-01` — node-only identity: cluster list and cluster detail agree (both 404 or both scoped).
- [ ] `V21-LEG1-S03-02` — project-only identity: no cluster-grain aggregate on list or detail.

## How to prove closure

One resolution point, not five patches: a single function that takes the identity and the grain the route serves and returns the SQL predicate (or a denial), which every handler is required to call. The route census in `internal/api/docs_routes_test.go` already enumerates registered routes — extend it to assert that every route declares its grain, so a new route with no decision fails the build rather than silently serving unscoped.

Per case, the probe is the same shape: identity `{"openshift.project":["ns-a"]}` (and separately `["*"]`, and node-only) against each route, asserting the row count and the namespace set.

## Cost

One added `namespace = ANY($n)` predicate on five queries, plus one denial branch. The queries already filter on `org_id` (and `cluster_uuid` on detail), which prefixes the existing indexes. Not measured: the fix PR records `EXPLAIN (ANALYZE, BUFFERS)` before → after for the snapshot list, snapshot summary and PVC detail, and states the delta.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg1/S01.jsonl`, `leg1/S03.jsonl`, `leg5/api-a.jsonl`
- Predecessors, both closed: #998 (quota surfaces), #1119 (node-only org-wide reads). This is the residual grain the two left, and the wildcard case neither covered.
- Cluster 5 of `docs/audit/v21/mechanisms.md`.
