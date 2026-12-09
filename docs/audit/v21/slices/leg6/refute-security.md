# leg6 — refutation of four security claims (S01/S03)

Read-only. No other `docs/audit/` file opened. No `go test`, no cluster.
Working-tree HEAD `f4d43594` (V21 tooling); files under `internal/` are the pinned code.

Slices: C1/C2 belong to S01, C3 (filed on `router.go`) and C4 to S03 —
`python3 scripts/review/slices.py files S01|S03 --campaign v21`.

## Check order used for every claim

1. route middleware chain (`router.go`, `server.go`) — 2. row post-filter —
3. the org predicate itself — 4. reachability of the permission set —
5. whether the JSON carries the sensitive field.

## C1 — snapshot surface, project-only identity — CONFIRMED

Read: `handlers_snapshot.go` whole file (1-386), `handlers_snapshot_summary.go`
120-179, `plugins/snapshot/plugin.go` 76-90, `rbac/eligibility.go` 29-67,
`api/middleware/rbac.go` whole, `api/utils.go` 1045-1054, `router.go` whole,
`server.go` 255-294.

Guards looked for and not found:

- **Middleware.** `/api/cost-management/v1` group applies Identity →
  Entitlement → RateLimiter → Rbac → QueryKeyGate (`server.go:275-286`).
  `middleware.Rbac` fails closed only when the ACL set is nil/empty
  (`middleware/rbac.go:40-44`); a project-only ACL set is non-nil and passes.
  `plugins/snapshot/plugin.go:76-90` registers the routes on the same group
  with no per-route guard.
- **Post-filter.** None. Rows go `pool.Query` → `scanSnapshotRecommendationRow`
  → `snapshotFinalizePage` (`handlers_snapshot.go:235-277`). `resp.Data` is the
  query result verbatim.
- **Second org predicate.** `WHERE org_id = $1` only (`handlers_snapshot.go:195,
  207`). No stored scope column, no reader table.
- **Handler gate.** `snapshotRBACClusterFilter` (`handlers_snapshot.go:348-381`):
  wildcard → no clause; `!OpenShiftContainerNamespaceEligible` (node-only) →
  deny (359-361); **`!hasCluster` → `return "", nil, nextIdx, false`**
  (362-365) — no clause, no deny. A project-only identity clears the eligibility
  test (`eligibility.go:48-50` counts a non-empty `openshift.project` as
  eligible) and falls into that branch.
- **Sensitive field present.** `SnapshotRecommendationResponse` carries
  `namespace`, `snapshot_name`, `source_pvc_name`, `estimated_monthly_cost`
  (`handlers_snapshot.go:28-41`). Namespace names and sourced PVC names are
  namespace-grain data.
- **All four paths.** Flat list 138-298; grouped 188-193 (passes the same
  `filterSQL`); CSV 293-297 (streams `resp.Data`); summary
  `handlers_snapshot_summary.go:144-152` (same helper, same early-deny shape).
- **Reachability.** `aggregate_permissions` keys permissions independently by
  resource type (`middleware/rbac.go:75-94`); nothing expands a project grant
  into a cluster grant. The repo's own fixtures use
  `{"openshift.project": {"ns-a"}}` as a standalone identity
  (`internal/model/snapshot_quality_rbac_test.go:88-93`).

Counter-evidence found (reported, not suppressed): `snapshot_quality_rbac_test.go:3-8`
declares "project grants neither narrow nor deny" for the snapshot family, and
`docs-site/features/snapshot-staleness.md:196` says project filtering "applies
where configured on shared list patterns". That declaration's stated reason is
that `snapshot_recommendation_quality` is cluster-grain (no namespace column) —
true of that table, **false of `snapshot_recommendation_sets`**, which has
`namespace`/`source_pvc_name` and serves them. So the claim's facts stand; the
conflict with #998's cluster-grain-deny rule is real and is the fixer's decision.

Verdict: **CONFIRMED**. Guard a fixer adds: apply the project scope
(`dataProjectScope`) to the snapshot list/summary SQL, or deny project-only
outright via `clusterGrainDeniedForProjectOnly` — a choice, not both.

## C2 — PVC detail, project-only identity — CONFIRMED

Read: `handlers_pvc_detail.go` whole file, `handlers_pvc.go` 130-249,
`handlers_quota_detail.go` 140-165, `cluster_filter_scope.go` 453-604,
`handlers_rbac_scope.go` whole.

- **Middleware.** same group, no per-route guard.
- **Post-filter.** none: `WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3
  AND persistentvolumeclaim = $4` with the namespace straight from the query
  string (`handlers_pvc_detail.go:112-117`), and the same for the history query
  at 187-192.
- **Cluster gate only.** `detailScopeForRequest` → `detailScopeForIdentity` →
  `detailScopeForNodeGrainIdentity`: project-only is not workload-denied
  (`handlers_rbac_scope.go:93`), `fleetSummaryNeedsClusterFilter` returns false
  when there is no `openshift.cluster` key (`handlers_fleet.go:42-45`), so
  `unrestricted = true` (`cluster_filter_scope.go:594`) and the caller's
  `cluster_uuid` binds any org cluster (`cluster_filter_scope.go:516-520`).
- **The missing guard.** `readerProjectAllowed` exists
  (`handlers_rbac_scope.go:107-113`) and is called on exactly two routes —
  `handlers_quota_detail.go:155` and `handlers_quota_trend.go:89` — never on PVC
  detail. The list applies `dataProjectScope` (`handlers_pvc.go:180-184`).
- **Sensitive field present.** `namespace`, `persistentvolumeclaim`,
  `capacity_bytes`, `terms[].estimated_monthly_savings`, `historical_usage`.
- **Tests do not cover it.** `pvc_project_scope_regression_test.go:54-119`
  exercises list/group/CSV only. `resource_reader_scope_regression_test.go:375-393`
  calls PVC detail with *cluster-A* perms, not project-only.
  `node_only_grant_scope_regression_test.go:365` covers node-only, which the
  workload-grain predicate already denies.
- **Reachability.** as C1.

Verdict: **CONFIRMED**. Guard: `if !readerProjectAllowed(c, id.namespace) → 404`
after `id.clusterUUID` is resolved, the same call quota detail already makes.

## C3 — cluster list, node-only identity — NARROWED

Read: `handlers_clusters.go` 1-279, 400-500, `handlers_fleet.go` 28-47,
`handlers_node_recs.go` 987-1026, `handlers_rbac_scope.go` whole,
`cluster_filter_scope.go` 453-604, `handlers_savings_summary.go` 55-90,
`handlers_clusters_integration_test.go` 355-410,
`node_only_grant_scope_regression_test.go` 315-391, 396-517.

The mechanism is exactly as claimed:

- `clusterListRBACScope` (`handlers_clusters.go:411-430`) gates only on
  `fleetSummaryNeedsClusterFilter` (412) — false for a node-only identity
  because there is no `openshift.cluster` key (`handlers_fleet.go:42-45`) — and
  with no client cluster filter returns `(nil, false, nil)` at 417-418: no
  restriction. It never calls `workloadGrainDenied`, which `dataClusterScope`
  applies first (`handlers_rbac_scope.go:51-53`). `filterClustersByRBAC` would
  also pass every cluster for a missing cluster key
  (`handlers_node_recs.go:1002-1005`), so even the restricted branch is inert.
- `GetClusterDetail` goes through `detailScopeForIdentity`, whose
  `workloadGrainDenied` branch empties the scope
  (`cluster_filter_scope.go:566-568`) → 404 at `handlers_clusters.go:257-259`.
  The list/detail asymmetry is real.
- No test pins the node-only cluster list:
  `handlers_clusters_integration_test.go:357-410` covers a cluster grant and a
  non-matching grant only; the #1119 matrix
  (`node_only_grant_scope_regression_test.go:324-345`) omits `/clusters`.

Why narrowed — the named sensitive payload is not what the claim says:

- **"Savings" is by design on a sibling route.** `GET .../savings-summary`
  returns `by_cluster[]` with `cluster_uuid`, `cluster_alias`,
  `estimated_monthly_savings`, `has_cost_data` (`handlers_savings_summary.go:58-64`)
  for *every* cluster to a node-only identity, pinned as intentional:
  "the fleet aggregates are the documented exception (#789 owner decision,
  2026-11-20) … pinned here so a later 'fix' cannot drift them"
  (`node_only_grant_scope_regression_test.go:498-517`), documented at
  `docs-site/features/savings-estimations.md:271-278`.
- **"Container counts" are not in the payload.** `ClusterListItem`
  (`handlers_clusters.go:33-66`) carries `recommendation_count`, `stale_count`,
  `no_cost_count`, `idle_state`, `category`; container counts live only on
  `/fleet-summary`.

Surviving claim: a node-only identity reads every cluster's
`recommendation_count`/`stale_count`/`idle_state`/`category` from `/clusters`
while `/clusters/:cluster` 404s it. The cluster identities and per-cluster
savings it "gains" are already served by a documented, test-pinned route, and
the guard it is missing would contradict #789 unless #789 is restated — the
asymmetry is a coherence gap between #789 and #1119, not an established new
confidentiality breach. Severity is the adjudicator's call; the code-path facts
are not in dispute.

## C4 — `clusterGrainDeniedForProjectOnly` applied only to quota — CONFIRMED

Read: `handlers_rbac_scope.go` whole, `handlers_cluster_quota_recs.go` 160-220,
`handlers_quota_detail.go` 330-350, `handlers_quota_trend.go` 10-100,
`handlers_clusters.go` 253-279, `handlers_snapshot.go` 348-381,
`handlers_fleet.go` 28-47, `rbac/eligibility.go` whole.

- Definition: `handlers_rbac_scope.go:124-130`.
- Whole-tree call sites: exactly two — `handlers_cluster_quota_recs.go:192`
  (`AND 1 = 0`) and `handlers_quota_detail.go:342`. `grep -rn` over `internal/`
  finds no third caller, no shared wrapper, and no `1 = 0` deny outside the
  model builders and those two handlers.
- Reaching routes without it, for `{"openshift.project": {"ns-a"}}`:
  - `GET .../clusters/:cluster` — `detailScopeForIdentity` has no project-only
    branch (`handlers_rbac_scope.go:90-100`, `cluster_filter_scope.go:566-569`);
    `fleetSummaryNeedsClusterFilter` is false without a cluster key, so
    `unrestricted = true` and the cluster resolves. The response carries
    cluster-grain `recommendation_count`, `by_plugin`, `by_status.namespaces`
    counts and cluster-wide `estimated_monthly_savings`
    (`handlers_clusters.go:89-98`). `namespaces[]` itself is project-filtered by
    the namespace builder, so the aggregate scalars are the disclosure.
  - `GET .../snapshots` / `/snapshots/summary` — C1 above.
  - `GET .../quality/snapshots` — `model/snapshot_recommendation_quality.go:60,70`
    deny workload-denied identities only; the fixture pins project-only to 1 row
    (`snapshot_quality_rbac_test.go:88-93`).
- Contract conflict, both in-tree: `docs-site/features/cluster-resource-quota.md:375`
  ("`openshift.project` but no `openshift.cluster` … empty list and a `404` on
  detail") vs `docs-site/features/snapshot-staleness.md:196` ("applies where
  configured"). #998's rule (`handlers_rbac_scope.go:115-123`: "a project grant
  does not imply its parent cluster") is enforced on two surfaces and stated as
  a lattice rule.
- Reachability: as C1.

Verdict: **CONFIRMED**, as a coherence gap with a concrete instance (cluster
detail scalars; snapshot list rows). Guard a fixer adds: call
`clusterGrainDeniedForProjectOnly` in `dataClusterScope`'s unrestricted branch
(so every caller inherits it) and in the resolved-detail entry point, rather
than per handler.

## Findings written

One record: C3 as NARROWED — `V21-LEG6-S01-01`, supersedes `V21-LEG1-S03-01`.
The record's `slice` is `S01` because it cites
`internal/api/handlers_clusters.go`, which `slices.py` assigns to S01; the
claimant filed on `router.go` (S03). Validator: OK.
C1, C2 and C4 stand as claims; nothing filed for them.

## Not checked

- No execution: no `go test`, no DB, so none of the four is reproduced at
  runtime — every statement above is a code read against the pinned tree.
- `openapi.json` / `docs-site` entries for `/clusters` node-only behavior beyond
  the sections cited; the `plugin-reference` pages for snapshot/quota RBAC were
  not read in full.
- Whether the UI hides `/clusters` from node-only identities (koku-ui is out of
  this back-to-back read).
