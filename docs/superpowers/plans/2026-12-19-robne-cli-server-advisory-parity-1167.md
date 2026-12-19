# robne CLI ↔ Server Advisory Parity Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close the four P2 CLI/server parity divergences in #1167 (sleep tier gate, API-tax evaluation range, and two zombie-association rules), plus the P3 findings that ride the same predicates. The two `cmd/compare` findings are deferred to #65, which owns removing or repairing that developer tool.

**Architecture:** The CLI keeps its offline shape but stops re-deciding gates the server owns. Sleep gets a caller-side tier gate in front of the shared builder. API tax gets the server's rollup-window predicate and `ORDER BY webhook_name, le, collected_at` semantics before histogram and totals observation. Zombie association is delegated to `pgrec.ResolveHCAssociation` independently per management-cluster context scope, with exactly one candidate scope selected and ambiguity failing closed (one resolver, two callers — without pooling farms).

**Tech Stack:** Go 1.26 (root module + nested `librobne` module), testify, testcontainers-go v0.43 (stubbed in unit tests), PostgreSQL integration via `internal/testutil`.

**Spec:** `docs/audit/v21/issues/08-cli-parity.md` (issue #1167, including its acceptance cases, P3 table, and cost statement).

**Issue:** #1167. **Branch:** `pgarciaq-rosocp-superpowers-phase17`. **Plan status:** approved for inline execution on 2026-12-19 with the management-scoped correction and compare deferral recorded in [the superseding comment](https://github.com/pgarciaq/ros-ocp-backend/issues/1167#issuecomment-7868231603). Production code may proceed; commits and pushes remain approval-gated.

## Global Constraints

- Work only on `pgarciaq-rosocp-superpowers-phase17`. Do not perform the #944 rebase. Push only to the `pgarciaq/ros-ocp-backend` fork, never upstream, and only on explicit instruction.
- Approval gate: each task below is a commit boundary, but do not `git commit` or `git push` without explicit instruction for that change. Skill-directed commits wait for a go-ahead.
- TDD is mandatory. Every regression test must be run against the pre-fix code and fail **for the stated mechanism**; record the failure text in the implementation comment. A test that only fails to compile because the new helper is absent is not a mutation check.
- Use adversarial fixtures per `docs/agents/adversarial-fixtures.md`: distinct totals/UIDs/kinds so same-value collisions cannot green a test, and input orders that differ from the server's canonical order.
- `librobne` is a separate Go module. Root builds use `vendor/`. After any `librobne` edit run `go mod vendor` and include `vendor/github.com/redhatinsights/ros-ocp-backend/librobne` in the change. `make vendor-librobne-check` only passes after the change is committed (it runs `go mod vendor` then `git diff --exit-code`).
- No IQE tests in this change: the touched surface is the offline CLI, not gateway-served API responses, RBAC scoping, processor outcomes, or UI flows. Record that classification on #1159 rather than silently skipping it.
- Do not edit the #1167 issue body. Plans, lock notes, and completion reports go in comments.
- `Cost:` lines are required per task and are summarized at the end.

## Review Focus

1. **Association semantics are management-scoped.** Each context manifest's `cluster_id` owns an independent snapshot+digest scope. Feed every entry in the selected scope to `ResolveHCAssociation` (no primary pre-filter). Exactly one complete/fresh primary-naming candidate scope is required; zero or multiple scopes are silent. Set `hcZombieAssocMapNonEmpty = len(resolved) > 0` and derive primary namespaces only from resolved entries whose value equals the primary. Tier latest-wins, snapshot UID tracking, worker-node sums, and headroom's existing inputs must keep their current behavior.
2. **API-tax parity is two-dimensional.** Filtering only totals is insufficient: the server filters the rollup rows that feed both the histogram and the totals. Sorting must reproduce `ORDER BY webhook_name, le, collected_at ASC` within each webhook; CSV slice order is not a contract.
3. **The sleep end-to-end test passes pre-fix.** `SleepCandidateWithCoverage` already rejects non-`non-prod` tiers. The mutation-bearing test is the caller-gate seam proving `prod` never reaches the builder; the end-to-end test is the permanent regression guard.
4. **Do not broaden the P3 fixes.** `S16-03` stays a non-goal. Node-card aggregation (`S15-02`/`S16-04`) is #1163's scope.
5. **`cmd/compare` is deferred, not fixed.** `V21-LEG5-SVC-B-07` and `V21-LEG5-SVC-B-08` belong to #65. Do not include compare code or tests in this change's verification or completion claims.

## Findings and Dispositions

| Finding | Sev | Disposition | Task |
|---|---|---|---|
| `V21-LEG2-S24-01` sleep tier | P2 | Fix caller gate + permanent tests | 1 |
| `V21-LEG5-ENGINE-03-S24` API-tax range | P2 | Fix rollup filter | 3 |
| `V21-LEG3-S16-01` empty `hostedClusterID` | P2 | Fix via shared resolver | 2 |
| `V21-LEG5-SVC-A-03-S16` conflicted association | P2 | Fix via shared resolver | 2 |
| `V21-LEG5-SVC-B-07` Kruize network leak | P2 | **Deferred to #65.** Retire `cmd/compare`, or fix teardown if it survives. | — |
| `V21-LEG3-S16-02` incarnation consistency | P3 | Rides resolver | 2 |
| `V21-LEG2-S24-02` totals ordering | P3 | Rides API-tax fix | 3 |
| `V21-LEG3-S15-01` GPU-only node inventory | P3 | Fix both load paths | 4 |
| `V21-LEG3-S15-03` file BH GPU kinds | P3 | Fix one-line omission | 5 |
| `V21-LEG5-SVC-B-08` case-sensitive kind join | P3 | **Deferred to #65** with the compare tool. | — |
| `V21-LEG2-S24-06` mutable precedence | P3 | Fix with internal list + compat copy | 6 |
| `V21-LEG2-S24-04` reserved-code guard | P3 | Test-only hardening | 7 |
| `V21-LEG3-S16-05` stale sample comment | P3 | Docs-only correction | 8 |
| `V21-LEG3-S16-03` replica-target clamp | P3 | **Non-goal.** CLI hard-errors outside 10–95 by design (`validateReplicaTargetPct`); server clamps to 70. Changing CLI validation is a UX/contract decision, not a parity bug fix. | — |
| `V21-LEG2-S24-03` `min_data_minutes` | P3 | **False positive.** `zombieAdvisoryYAML` has no `min_data_minutes` field and `zombiePolicyFromYAML` never sets `MinDataMinutes`; the CLI always uses the compiled default 30. | — |
| `V21-LEG2-S24-05` legacy-source assertion | P3 | **False positive.** `got.Evidence` is `[]string`; testify's `assert.Contains` on a slice is exact-element equality, so `"api_source:"` matches only the empty-source entry, not `api_source:kubernetes`. | — |
| `V21-LEG3-S15-02`, `V21-LEG3-S16-04` node-card aggregation | P3/P2 | **Out of scope.** Same card-inventory invariant as #1163; tracked there. | — |

## File Structure

| File | Responsibility in this change |
|---|---|
| `cmd/robne/advisory_context.go` | Sleep caller gate + builder seam; per-management snapshot/digest scopes; selected-scope `pgrec.ResolveHCAssociation`; zombie inputs |
| `cmd/robne/recommend.go` | `fileLoad` zombie-only selected-scope fields; GPU-only node-inventory loading in both `loadPathADigests` and `loadFiles`; file BH GPU kinds |
| `cmd/robne/advisory_context_test.go` | Sleep tier/gate tests; association regression fixtures |
| `cmd/robne/recommend_test.go` | GPU-only node-inventory file test; BH GPU kind assertion |
| `cmd/robne/pg_integration_test.go` | GPU-only Path-A node-inventory test |
| `cmd/robne/zz_sleep_probe_test.go` | Deleted after its case moves into `advisory_context_test.go` |
| `cmd/robne/robne.yaml.sample` | Correct the term-window wording |
| `librobne/advisory/apitax.go` | Server-range filter + canonical ordering before `Observe` |
| `librobne/advisory/apitax_test.go` | Out-of-range and ordering regressions |
| `librobne/advisory/zombie.go` | Unexported precedence list + independent exported compatibility copy |
| `librobne/advisory/zombie_test.go` | Mutation-resistance test for precedence |
| `librobne/types/docs_contract_test.go` | Registered-code parser + reserved-code collision guard |
| `vendor/github.com/redhatinsights/ros-ocp-backend/librobne/...` | Regenerated via `go mod vendor` |

---

## Task 1: Sleep tier gate — `prod` stops before the builder (S24-01)

**Files:**
- Modify: `cmd/robne/advisory_context.go` (`computeSleepAdvisory`, add package-level seam)
- Modify: `cmd/robne/advisory_context_test.go`
- Delete: `cmd/robne/zz_sleep_probe_test.go`

**Interfaces:**
- New package variable in `cmd/robne/advisory_context.go`:
  ```go
  // sleepCandidateWithCoverage is a test seam. Production always uses the
  // shared builder; tests replace it to prove the caller gate runs first.
  var sleepCandidateWithCoverage = advisory.SleepCandidateWithCoverage
  ```
- `computeSleepAdvisory` gate becomes:
  ```go
  if !fl.bhEnabled || !fl.hcContextLoaded || fl.hcTier != advisory.TierNonProd {
      return nil
  }
  ```
  and the builder call becomes `sleepCandidateWithCoverage(...)` with unchanged arguments.
- New test `TestComputeSleepAdvisory_CallerGateStopsBeforeBuilder` replaces the builder with a fake of the exact `SleepCandidateWithCoverage` signature, returning `&advisory.Advisory{Verdict: "schedule_nonprod_sleep"}` and counting calls.

- [ ] **Step 1: Add and wire the test seam without changing behavior**

Add the `sleepCandidateWithCoverage` package variable from the Interfaces block, still pointing at `advisory.SleepCandidateWithCoverage`, **and replace the existing direct `advisory.SleepCandidateWithCoverage(...)` call in `computeSleepAdvisory` with `sleepCandidateWithCoverage(...)`**. Leave the tier gate unchanged. This is behavior-preserving scaffolding so the regression test exercises the fake and fails on the caller gate, not because the seam is bypassed.

- [ ] **Step 2: Write the failing caller-gate test**

Add to `cmd/robne/advisory_context_test.go` (imports gain `librobne/advisory`, `librobne/bhschedule`, `librobne/types`):

```go
func TestComputeSleepAdvisory_CallerGateStopsBeforeBuilder(t *testing.T) {
	orig := sleepCandidateWithCoverage
	t.Cleanup(func() { sleepCandidateWithCoverage = orig })

	calls := 0
	sleepCandidateWithCoverage = func(
		hcID, tier string,
		sums map[string]map[advisory.DayKey]advisory.DaySum,
		cov advisory.DayCoverage,
		sched bhschedule.Schedule,
		pol advisory.SleepPolicy,
		workerNodes int,
		syncedExact map[string]bool,
		syncedPrefixes []string,
		now time.Time,
	) *advisory.Advisory {
		calls++
		return &advisory.Advisory{Verdict: "schedule_nonprod_sleep"}
	}

	base := fileLoad{
		bhEnabled:       true,
		hcContextLoaded: true,
		sleepBHLegs:     []types.KeyedDigest{{}},
		sleepOffLegs:    []types.KeyedDigest{{}},
		now:             time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC),
	}

	prod := base
	prod.hcTier = "prod"
	assert.Nil(t, computeSleepAdvisory(prod))
	assert.Zero(t, calls, "prod must stop at the caller gate, before the builder")

	nonProd := base
	nonProd.hcTier = advisory.TierNonProd
	assert.Len(t, computeSleepAdvisory(nonProd), 1)
	assert.Equal(t, 1, calls, "non-prod must still reach the builder (positive control)")
}
```

- [ ] **Step 3: Run it against pre-fix code and record the failure**

Run: `go test ./cmd/robne -run TestComputeSleepAdvisory_CallerGateStopsBeforeBuilder -count=1`

Expected pre-fix: FAIL. `calls` is 1 for `prod` and `computeSleepAdvisory` returns the fake advisory, because the only tier check is `fl.hcTier == ""`. The failure must name the caller-gate mechanism, not a fixture problem.

- [ ] **Step 4: Move the end-to-end probe into a permanent test**

Add this test to `advisory_context_test.go`, then delete `cmd/robne/zz_sleep_probe_test.go` (the temporary probe this replaces):

```go
func TestComputeSleepAdvisory_ProdTierIsSilent(t *testing.T) {
	guestDir, mgmtDir := writeAdvisoryFixture(t, "prod")
	cfgPath := filepath.Join(t.TempDir(), "adv.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`business_hours:
  enabled: true
  timezone: UTC
  days: [monday, tuesday, wednesday, thursday, friday, saturday, sunday]
  start_time: "09:00"
  end_time: "17:00"
`), 0o600))
	f := commonFlags{inputs: []string{guestDir, mgmtDir}, configPath: cfgPath, noUserConfig: true, now: "2026-10-30T00:00:00Z"}
	result, err := executeRecommend(f)
	require.NoError(t, err)
	require.Empty(t, result.HCPAdvisories, "prod tier must be silent, matching the server gate")
}
```

`TestComputeSleepAdvisory_AssemblyFires` is the non-prod positive control. This end-to-end test passes pre-fix because the shared builder already rejects `prod`; it is a regression guard for the unsafe direction, not the mutation proof.

- [ ] **Step 5: Implement the caller gate**

Change only the tier condition in `cmd/robne/advisory_context.go` to `fl.hcTier != advisory.TierNonProd`; the seam was already wired in Step 1.

- [ ] **Step 6: Run the task tests**

Run: `go test ./cmd/robne -run 'TestComputeSleepAdvisory_(CallerGateStopsBeforeBuilder|ProdTierIsSilent|AssemblyFires|HourGrainOffActivityVetoes)$' -count=1`

Expected: PASS.

- [ ] **Step 7: Mutation-check and commit boundary**

Temporarily revert only the gate to `fl.hcTier == ""`, rerun Step 2's test, confirm it fails with `calls == 1`, restore the gate. Do not commit until authorized.

**Cost:** none at runtime — one string comparison replaces one empty-string comparison; the seam is a package variable read once per call.

---

## Task 2: Zombie association — one resolver per management scope (S16-01, S16-02, SVC-A-03)

**Files:**
- Modify: `cmd/robne/advisory_context.go`
- Modify: `cmd/robne/recommend.go` (`fileLoad`)
- Modify: `cmd/robne/advisory_context_test.go`

**Interfaces:**

`loadAdvisoryContext` accumulates context facts per management cluster, using the context manifest's `cluster_id` (case-normalized). Multiple payloads for one management cluster share a scope. A scope without a management-cluster identity cannot prove an association.

```go
// zombieContextScope is one management cluster's association inputs.
// It is local to loadAdvisoryContext; only the selected scope reaches fileLoad.
type zombieContextScope struct {
	snapshots []pgrec.SnapshotRow
	digests   []types.KeyedDigest
}
```

`fileLoad` gains zombie-only selected-scope fields; the existing association/digest fields remain headroom inputs so this fix does not silently change headroom:

```go
// Zombie association scope (#1167): selected only when exactly one
// management scope is a candidate for the primary.
hcZombieContextDigests   []types.KeyedDigest
hcZombieAssocNamespaces  []string
hcZombieAssocMapNonEmpty bool
```

`hcSnapshotFresh` remains the zombie freshness input, but is set from the selected candidate scope rather than OR-ed across farms. Remove the now-unused generic `hcAssocMapNonEmpty` field and its loader assignment. Keep `hcAssocNamespaces`, `hcContextDigests`, `appendUniqueString`, and the headroom snapshot fields for `computeHeadroomAdvisory`.

Selection is by the service's **candidate** rule, not by whether the resolved map contains the primary:

1. For each management scope, a candidate exists when any snapshot is `Complete`, names `primaryClusterID`, and is observed within `advisory.ZombieSnapshotFreshHours` of `fl.now`.
2. Zero candidate scopes: leave all zombie association/digest fields empty and `hcSnapshotFresh=false`.
3. More than one candidate scope: fail closed — clear the same fields and return no zombie advisory. Do not choose by map iteration or input order.
4. Exactly one candidate scope: call `pgrec.ResolveHCAssociation(scope.snapshots)` once. Set `hcZombieAssocMapNonEmpty = len(assoc) > 0`, collect the sorted namespaces whose resolved HC equals the primary (possibly none), copy only this scope's digests, and set `hcSnapshotFresh=true`.
5. `computeZombieAdvisory` consumes `hcZombieContextDigests`, `hcZombieAssocNamespaces`, and `hcZombieAssocMapNonEmpty`. An empty resolved map is silence; a non-empty map with no primary namespace remains the service's unknown/medium path.

- [ ] **Step 1: Add the five failing tests**

Add to `cmd/robne/advisory_context_test.go`, reusing `writeZombieFixture`, `writeMgmtManifest`, `zombieDays14`, and `executeRecommend`:

```go
func runZombieFixture(t *testing.T, guestDir string, mgmtDirs ...string) recommendResult {
	t.Helper()
	result, err := executeRecommend(commonFlags{
		inputs:       append([]string{guestDir}, mgmtDirs...),
		noUserConfig: true,
		now:          "2026-10-30T00:00:00Z",
	})
	require.NoError(t, err)
	return result
}
```

1. `TestComputeZombieAdvisory_EmptyHostedClusterIDIsNotAssociation`
   - Fixture: `writeZombieFixture(t, zombieDays14(), "0.001", "0.5", "")`.
   - `writeMgmtManifest` gets two complete entries:
     ```json
     {"hcpNamespace":"","hostedClusterID":"bbbbbbbb-1111-1111-1111-111111111111","hcUID":"uid-hc-1","observedAt":"2026-10-29T12:00:00Z","complete":true},
     {"hcpNamespace":"clusters-hc9","hostedClusterID":"","hcUID":"uid-hc-1","observedAt":"2026-10-29T12:00:00Z","complete":true}
     ```
   - Assert `result.HCPAdvisories` is empty.
   - Pre-fix mechanism: the namespace-bearing empty-ID entry sets the old map-non-empty signal without a primary namespace, so the unknown/medium path fires. Post-fix the scope is a candidate via the namespace-less primary entry, but the resolver ignores the empty ID and returns an empty map, so the service's `len(hcMap)==0` guard is silent.

2. `TestComputeZombieAdvisory_ConflictedAssociationDropsNamespace`
   - Fixture: `writeZombieFixture(t, zombieDays14(), "0.001", "0", "")` — zero management request makes the pre-fix still-on leg known-and-false.
   - `writeMgmtManifest` gets three complete entries:
     ```json
     {"hcpNamespace":"clusters-hc9","hostedClusterID":"bbbbbbbb-1111-1111-1111-111111111111","hcUID":"uid-hc-1","observedAt":"2026-10-29T12:00:00Z","complete":true},
     {"hcpNamespace":"clusters-hc9","hostedClusterID":"dddddddd-9999-9999-9999-999999999999","hcUID":"uid-hc-2","observedAt":"2026-10-29T12:00:00Z","complete":true},
     {"hcpNamespace":"clusters-other","hostedClusterID":"dddddddd-9999-9999-9999-999999999999","hcUID":"uid-hc-2","observedAt":"2026-10-29T12:00:00Z","complete":true}
     ```
   - Assert exactly one advisory, verdict `review_unused_hosted_cluster`, confidence `medium`.
   - Pre-fix mechanism: the primary entry associates `clusters-hc9`; the zero-request digest makes still-on known-and-false, so the CLI is silent. Post-fix the conflict removes only `clusters-hc9`, the unrelated mapping keeps the resolved map non-empty, and the empty primary namespace list takes the service's unknown/medium path.

3. `TestComputeZombieAdvisory_IncarnationChangeDropsNamespace` (S16-02)
   - Fixture: `writeZombieFixture(t, zombieDays14(), "0.001", "0", "")`.
   - `writeMgmtManifest` gets:
     ```json
     {"hcpNamespace":"clusters-hc9","hostedClusterID":"bbbbbbbb-1111-1111-1111-111111111111","hcUID":"uid-hc-1","observedAt":"2026-10-29T12:00:00Z","complete":true},
     {"hcpNamespace":"clusters-hc9","hostedClusterID":"bbbbbbbb-1111-1111-1111-111111111111","hcUID":"uid-hc-2","observedAt":"2026-10-29T12:00:00Z","complete":true},
     {"hcpNamespace":"clusters-other","hostedClusterID":"dddddddd-9999-9999-9999-999999999999","hcUID":"uid-hc-3","observedAt":"2026-10-29T12:00:00Z","complete":true}
     ```
   - Assert one `medium` advisory.
   - Pre-fix mechanism: the CLI ignores the `(HostedClusterID, HcUID)` tuple rule, associates the namespace, and goes silent on the zero-request digest. Post-fix the UID change yields absence while the other namespace keeps the map non-empty.

4. `TestComputeZombieAdvisory_AssociationAndDigestsAreManagementScoped`
   - Start from `writeZombieFixture(t, zombieDays14(), "0.001", "0", "")` for the primary's farm A.
   - Farm A's manifest keeps `cluster_id = cccccccc-1111-1111-1111-111111111111` and `clusters-hc9 -> primary` with the zero-request management digest.
   - Add farm B in a second context directory with `cluster_id = cccccccc-2222-2222-2222-222222222222`, `clusters-hc9 -> dddddddd-9999-9999-9999-999999999999`, a high-request digest in that same namespace, and `clusters-other-b -> dddddddd-9999-9999-9999-999999999999`.
   - Assert `result.HCPAdvisories` is empty.
   - Pre-fix/global-resolver mechanism: the two `clusters-hc9` owners conflict, but farm B's other mapping keeps the map non-empty, producing a false `medium`. If an implementation scopes the resolver but pools digests, farm B's high request in the same namespace produces a false `high`. Only per-farm association **and** per-farm digests are silent.

5. `TestComputeZombieAdvisory_AmbiguousManagementScopeIsSilent`
   - Use the same primary fixture and two management directories with different `cluster_id` values. Both contain a complete, fresh `clusters-hc9 -> primary` entry (same UID is sufficient; the ambiguity is the farm, not the incarnation).
   - Assert `result.HCPAdvisories` is empty.
   - Pre-fix mechanism: a global resolver sees one unanimous namespace and emits from whichever pooled digests it accumulated. Post-fix two candidate scopes are ambiguous and fail closed rather than choosing by input/map order.

- [ ] **Step 2: Run the tests against pre-fix code and record failures**

Run: `go test ./cmd/robne -run 'TestComputeZombieAdvisory_(EmptyHostedClusterIDIsNotAssociation|ConflictedAssociationDropsNamespace|IncarnationChangeDropsNamespace|AssociationAndDigestsAreManagementScoped|AmbiguousManagementScopeIsSilent)$' -count=1`

Expected pre-fix: all five FAIL for the mechanisms above. Read each failure message; an incidental failure is not a mutation check.

- [ ] **Step 3: Implement scoped accumulation and selection**

In `cmd/robne/advisory_context.go`:
- Import `librobne/pgrec`.
- In the context loop, key a local `map[string]*zombieContextScope` by `strings.ToLower(loaded.Manifest.ClusterID)` when the manifest and ID are present. Append every snapshot entry to that scope before any primary filter, and append the payload's daily digests to the same scope.
- Keep the existing primary-only tier/latest-observation/freshness/UID logic for sleep/headroom, except remove the zombie `hcSnapshotFresh` assignment from the shared loop and the old `hcAssocMapNonEmpty` assignment. Keep the existing `hcAssocNamespaces` append for headroom.
- After the input loop, perform the candidate-scope selection exactly as specified in Interfaces. Use a helper for the fresh-primary predicate and a helper for map-value lookup; do not rely on map iteration order.
- Delete the generic `hcAssocMapNonEmpty` field. Do not delete `appendUniqueString`; headroom still uses it.

In `cmd/robne/recommend.go`, add the three `hcZombie*` fields and update the comments so the generic association/digest fields are clearly headroom inputs.

In `computeZombieAdvisory`, replace the three generic inputs with the zombie-specific fields. Leave `computeHeadroomAdvisory` unchanged.

- [ ] **Step 4: Run the new and existing zombie/headroom tests**

Run: `go test ./cmd/robne -run 'TestCompute(Zombie|Headroom)Advisory' -count=1`

Expected: PASS, including `TestComputeZombieAdvisory_EmptyAssociationFiresMedium`, `TestComputeZombieAdvisory_NoAssociationMapIsSilent`, `TestComputeZombieAdvisory_AssemblyFires`, and all headroom cases. These pin the distinction between an empty map, a non-empty map with no primary namespace, and an ambiguous management scope.

- [ ] **Step 5: Mutation-check and commit boundary**

Temporarily restore the old inline association logic and pooled digests, rerun Step 2, and confirm the same failures. Then test the two partial-fix variants named in test 4: global resolver with scoped digests, and scoped resolver with pooled digests. Both must fail. Restore the implementation. Do not commit until authorized.

**Cost:** one grouping map and one `SnapshotRow` per context entry; each entry is resolved exactly once, so total resolver work remains O(entries), plus the existing small primary-namespace sort. No additional I/O. Memory remains O(context entries), with per-scope map overhead.

---

## Task 3: API-tax rollup range and canonical ordering (ENGINE-03-S24, S24-02)

**Files:**
- Modify: `librobne/advisory/apitax.go`
- Modify: `librobne/advisory/apitax_test.go`

**Interfaces:**
- In `EvaluateAPITax`, compute `rangeStart := windowStart.Add(-2*time.Hour)` once. For each webhook's `sub` slice:
  1. Sort a copy-safe grouped slice by `Le` ascending, then `CollectedAt` ascending (stable).
  2. Skip rows where `r.WindowStart.Before(rangeStart) || r.WindowEnd.After(windowEnd)` — the exact `loadAPITaxSamples` predicate (`window_start >= from AND window_end <= to`).
  3. Feed both `samples` and `totals` only from surviving rows.
- `sub` is already a fresh slice built by the grouping loop, so sorting it does not mutate the caller's `rows`.

- [ ] **Step 1: Write the out-of-range regression test**

Add to `librobne/advisory/apitax_test.go`:

```go
func TestEvaluateAPITax_RollupsOutsideServerRangeDoNotSeedTotals(t *testing.T) {
	ws := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	we := ws.Add(time.Hour)

	rows := taxWindow(ws, 0.1, 0, 0) // p99 well below 2s
	// In-range totals: baseline (200,30), hot (300,30) -> 0% rejected.
	for i := range rows {
		if rows[i].Le != taxLEs[len(taxLEs)-1] {
			continue
		}
		rows[i].HasTotal, rows[i].HasRejected = true, true
		if rows[i].CollectedAt.Before(ws) {
			rows[i].TotalCount, rows[i].RejectedCount = 200, 30
		} else {
			rows[i].TotalCount, rows[i].RejectedCount = 300, 30
		}
	}

	// Lower-bound violation on totals: one day back, outside [ws-2h, we].
	oldTotals := csv.APITaxRow{
		WebhookName: "slow.mutating.example",
		WindowStart: ws.Add(-24 * time.Hour), WindowEnd: ws.Add(-23 * time.Hour),
		Le: taxLEs[len(taxLEs)-1], BucketCount: 1,
		TotalCount: 100, HasTotal: true, RejectedCount: 0, HasRejected: true,
		CollectedAt: ws.Add(-24 * time.Hour), Source: "kubernetes",
	}
	// Lower-bound violation on the histogram: its collection time is inside
	// the WindowP99 interval, so a totals-only filter would still fire on it.
	oldSample := csv.APITaxRow{
		WebhookName: "slow.mutating.example",
		WindowStart: ws.Add(-24 * time.Hour), WindowEnd: ws.Add(-23 * time.Hour),
		Le: 3.0, BucketCount: 100000,
		CollectedAt: ws.Add(55 * time.Minute), Source: "kubernetes",
	}
	// Upper-bound violation: WindowEnd is past we. Both its totals and its
	// high-LE sample would move the verdict if the row survived.
	tooLate := csv.APITaxRow{
		WebhookName: "slow.mutating.example",
		WindowStart: ws, WindowEnd: we.Add(time.Hour),
		Le: taxLEs[len(taxLEs)-1], BucketCount: 100000,
		TotalCount: 400, HasTotal: true, RejectedCount: 60, HasRejected: true,
		CollectedAt: ws.Add(55 * time.Minute), Source: "kubernetes",
	}
	rows = append([]csv.APITaxRow{oldTotals, oldSample, tooLate}, rows...)

	assert.Nil(t, EvaluateAPITax(rows, ws, we, 30*time.Minute),
		"server filters both rollup bounds before histogram and totals; in-range totals are (200,30)->(300,30) = 0%")
}
```

Pre-fix, the old totals seed `(100,0)` and the last in-range row closes `(300,30)`, so the accumulator reports `30/200 = 15%`; `oldSample` and `tooLate` also give the unfiltered histogram a high-LE mass and fire p99.

- [ ] **Step 2: Write the ordering regression test**

```go
func TestEvaluateAPITax_TotalsUseServerOrdering(t *testing.T) {
	ws := time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)
	we := ws.Add(time.Hour)

	rows := taxWindow(ws, 0.1, 0, 0) // p99 well below 2s
	// Totals live on one LE so only collected_at ordering decides the pair.
	// Baseline is (200,30), current is (300,30): canonical order gives 0%.
	current := -1
	for i := range rows {
		rows[i].HasTotal, rows[i].HasRejected = false, false
		if rows[i].Le != 0.5 {
			continue
		}
		rows[i].HasTotal, rows[i].HasRejected = true, true
		if rows[i].CollectedAt.Before(ws) {
			rows[i].TotalCount, rows[i].RejectedCount = 200, 30
		} else {
			rows[i].TotalCount, rows[i].RejectedCount = 300, 30
			current = i
		}
	}
	require.NotEqual(t, -1, current, "fixture must contain the current LE=0.5 row")
	// CSV order is deliberately inverted within the LE: current first.
	front := rows[current]
	copy(rows[1:current+1], rows[0:current])
	rows[0] = front

	assert.Nil(t, EvaluateAPITax(rows, ws, we, 30*time.Minute),
		"server order is le,collected_at: (200,30)->(300,30) = 0%; CSV order must not matter")
}
```

Pre-fix, the accumulator sees `(300,30)` then `(200,30)` → counter-reset semantics resolve the last pair `(200,30)` → 15% → the advisory fires. A stable sort by `Le` alone preserves the inverted input order and also fails; only the `CollectedAt` tie-break makes this test pass.

- [ ] **Step 3: Run both tests against pre-fix code and record failures**

Run: `go test -C librobne ./advisory -run 'TestEvaluateAPITax_(RollupsOutsideServerRangeDoNotSeedTotals|TotalsUseServerOrdering)$' -count=1`

Expected pre-fix: both FAIL with a non-nil advisory (15% rejected rate). The failure must be the rate/verdict, not a malformed fixture.

- [ ] **Step 4: Implement filter + ordering**

Edit `EvaluateAPITax` as specified. Keep `APITaxTotals` unchanged.

- [ ] **Step 5: Run the full advisory package tests**

Run: `go test -C librobne ./advisory -count=1`

Expected: PASS. Existing `taxWindow` rows already carry `WindowStart`/`WindowEnd` inside the server range, so the new filter is behavior-preserving for them.

- [ ] **Step 6: Mutation-check and commit boundary**

Temporarily remove only the lower-bound predicate (`WindowStart.Before(rangeStart)`) → the out-of-range test must fail on the old totals/sample. Restore it, remove only the upper-bound predicate (`WindowEnd.After(windowEnd)`) → the same test must fail on `tooLate`. Restore it, replace the full `(Le, CollectedAt)` sort with a stable `Le`-only sort → the ordering test must fail with 15%. Finally, keep totals filtering but feed unfiltered rows to `WindowP99` → the out-of-range test must still fail, proving the histogram input is filtered too. Restore the implementation. Do not commit until authorized.

**Cost:** adds one O(r log r) sort per webhook over the grouped rows and one O(r) predicate pass. Typical API-tax input is `buckets × snapshots` per webhook (e.g. 6 LEs × 24 hourly snapshots = 144 rows), so the sort is sub-microsecond-scale and allocation-neutral (in-place on the grouped slice). No server runtime change: `internal/engine/correlate` uses `APITaxTotals`/`WindowP99`, not `EvaluateAPITax`.

---

## Task 4: GPU-only runs load node card inventory (S15-01)

**Files:**
- Modify: `cmd/robne/recommend.go` (`loadPathADigests`, `loadFiles`)
- Modify: `cmd/robne/recommend_test.go`
- Modify: `cmd/robne/pg_integration_test.go`

**Interfaces:**
- `loadPathADigests`: change the node block gate to `if wantNode || wantGPU`; the empty-rows hard error stays gated on `wantNode && fl.pluginsExplicit`; the BH node-digest read stays gated on `wantNode && fl.bhEnabled`.
- `loadFiles`: leave the existing `maxEnd` fallback gate at lines 773–785 unchanged — it already reads `wantNode || wantGPU`. Change only the `DailyNodeDigests` assignment gate at lines 786–789 to `if wantNode || wantGPU { ... }`. Node *recommendations* remain gated by `pluginEnabled(out.plugins, "node")` in `attachFileOnlyRecs`, so GPU-only output does not gain node recs.

- [ ] **Step 1: Write the failing file-path test**

Add this fixture helper to `cmd/robne/recommend_test.go` (24 hourly rows; 23 use `GPU-aaa`, the last uses `GPU-bbb`, while the advertised allocatable count is 8, so a regression to slot count cannot pass):

```go
func gpuNodeInventoryCSV(ns, wl, cluster, nodeName string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,node,cluster_id,accelerator_model_name,gpu_uuid,node_allocatable_gpu_count,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		uuid := "GPU-aaa"
		if h == 23 {
			uuid = "GPU-bbb"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,%s,NVIDIA A100-SXM4-80GB,%s,8,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, nodeName, cluster, uuid)
	}
	return b.String()
}
```

Then add:

```go
func TestRecommend_GPUOnlyLoadsNodeCardInventory(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(gpuNodeInventoryCSV("app", "api", "cluster-a", "gpu-1")), 0o600))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	fl, err := loadFiles(commonFlags{
		inputs: []string{csvPath}, plugins: "gpu", noUserConfig: true,
		now: "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, fl.nodeDigests, "GPU-only file load must read node inventory")
	assert.Equal(t, 2, fl.gpuNodeCards["gpu-1"])

	result, err := computeRecommendations(commonFlags{
		inputs: []string{csvPath}, plugins: "gpu", noUserConfig: true,
		now: "2026-08-01T02:00:00Z", format: "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.NodeRecs, "loading inventory must not enable node output")
	assert.NotEmpty(t, result.GPURecs)
}
```

- [ ] **Step 2: Write the failing Path-A test**

Add to `cmd/robne/pg_integration_test.go`:

```go
func TestLoadPathADigests_GPUOnlyLoadsNodeInventory(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	cards := int64(2)
	require.NoError(t, pgdigest.WriteNodeDigests(ctx, pool, orgID, cluster, []node.DigestRow{{
		BucketDate: day, Node: "gpu-1", SampleCount: 24,
		NodeGPUCards: &cards, NodeGPUCardsPhysical: true,
	}}))

	fl := fileLoad{plugins: []string{"gpu"}, orgID: orgID, clusterID: cluster}
	require.NoError(t, loadPathADigests(ctx, pool, &fl, day, day))
	require.NotEmpty(t, fl.nodeDigests)
	assert.Equal(t, 2, fl.gpuNodeCards["gpu-1"])
}
```

- [ ] **Step 3: Run against pre-fix code and record failures**

Run:
```bash
go test ./cmd/robne -run TestRecommend_GPUOnlyLoadsNodeCardInventory -count=1
go test ./cmd/robne -run TestLoadPathADigests_GPUOnlyLoadsNodeInventory -count=1
```

Expected pre-fix: both FAIL — `fl.nodeDigests` is empty and `gpuNodeCards` has no `gpu-1` entry because both loaders gate node reads on `wantNode`.

- [ ] **Step 4: Implement both gates**

Apply the `wantNode || wantGPU` changes, preserving the `wantNode`-only empty-input error and BH node read.

- [ ] **Step 5: Run the task tests and neighboring GPU tests**

Run:
```bash
go test ./cmd/robne -run 'TestRecommend_GPUOnlyLoadsNodeCardInventory|TestRecommend_GPUPluginStdout|TestRecommend_BusinessHoursGPUWeekdaySiblings' -count=1
go test ./cmd/robne -run TestLoadPathADigests_GPUOnlyLoadsNodeInventory -count=1
```

Expected: PASS.

- [ ] **Step 6: Mutation-check and commit boundary**

Revert each gate independently and confirm the corresponding test fails. Restore. Do not commit until authorized.

**Cost:** file GPU-only runs add one in-memory `DailyNodeDigests` pass over rows already loaded (O(rows), no I/O). Path-A GPU-only runs add one `ReadNodeDigests` query per run (indexed by org/cluster/date, same query the node plugin already issues). No change when the node plugin is enabled.

---

## Task 5: File-path business-hours GPU digests keep workload kinds (S15-03)

**Files:**
- Modify: `cmd/robne/recommend.go` (`loadBusinessHoursDigests`)
- Modify: `cmd/robne/recommend_test.go`

**Interfaces:**
- In the `pluginEnabled(fl.plugins, "gpu")` block of `loadBusinessHoursDigests`, add:
  ```go
  fl.gpuBHKinds = ds.Kinds
  ```
  alongside the existing `fl.gpuBHGrouped`, `fl.gpuBHNodeMap`, and `fl.gpuBHNodeLastSeen` assignments.

- [ ] **Step 1: Strengthen the existing BH GPU test**

In `TestRecommend_BusinessHoursGPUWeekdaySiblings`, after `computeRecommendations` and before serialization, assert the internal `gpuRecRow` values (`gpuOut` deliberately does not expose `workload_type`):

```go
	require.NotEmpty(t, result.BHGPUDigestKinds)
	require.NotEmpty(t, result.BHGPURecs)
	for _, row := range result.BHGPURecs {
		assert.Equal(t, "deployment", row.WorkloadType,
			"file-path BH GPU rows must carry the kind from DailyGPUDigestsWeighted")
	}
```

Keep the existing serialized notification-code assertions unchanged.

- [ ] **Step 2: Run against pre-fix code and record the failure**

Run: `go test ./cmd/robne -run TestRecommend_BusinessHoursGPUWeekdaySiblings -count=1`

Expected pre-fix: FAIL — `WorkloadType` is empty because `fl.gpuBHKinds` is never populated on the file path (Path A already sets it at `recommend.go:427`).

- [ ] **Step 3: Implement the one-line fix**

- [ ] **Step 4: Run the test**

Expected: PASS.

- [ ] **Step 5: Mutation-check and commit boundary**

Remove the line, confirm the assertion fails on the empty kind, restore. Do not commit until authorized.

**Cost:** none — assigns an already-computed map.

---

## Task 6: Zombie source precedence is immutable in practice (S24-06)

**Files:**
- Modify: `librobne/advisory/zombie.go`
- Modify: `librobne/advisory/zombie_test.go`

**Interfaces:**

```go
var zombieAPISourcePrecedence = [...]string{"kubernetes", "metrics-server"}

// ZombieAPISourcePrecedence is a compatibility copy of the documented order.
// Mutating it cannot change PickZombieAPISource, which iterates the internal
// array.
var ZombieAPISourcePrecedence = append([]string(nil), zombieAPISourcePrecedence[:]...)
```

`PickZombieAPISource` iterates `zombieAPISourcePrecedence`.

- [ ] **Step 1: Write the failing mutation-resistance test**

```go
func TestPickZombieAPISource_ExportedPrecedenceMutationDoesNotAffectBehavior(t *testing.T) {
	orig := append([]string(nil), ZombieAPISourcePrecedence...)
	t.Cleanup(func() { ZombieAPISourcePrecedence = orig })

	ZombieAPISourcePrecedence[0] = "bogus"
	got, _, ok := PickZombieAPISource(map[string]map[string]float64{
		"kubernetes":      {"2026-12-01": 1},
		"metrics-server":  {"2026-12-01": 2},
	})
	require.True(t, ok)
	assert.Equal(t, "kubernetes", got, "the documented order is internal; the exported slice is a compatibility copy")
}
```

- [ ] **Step 2: Run against pre-fix code and record the failure**

Run: `go test -C librobne ./advisory -run TestPickZombieAPISource_ExportedPrecedenceMutationDoesNotAffectBehavior -count=1`

Expected pre-fix: FAIL — the mutated exported slice makes `bogus` first, then `metrics-server` wins.

- [ ] **Step 3: Implement the internal list + compatibility copy**

- [ ] **Step 4: Run the advisory tests**

Run: `go test -C librobne ./advisory -count=1`

Expected: PASS.

- [ ] **Step 5: Mutation-check and commit boundary**

Point `PickZombieAPISource` back at the exported slice, confirm the test fails, restore. Do not commit until authorized.

**Cost:** one two-element copy at init; iteration over an array instead of a slice. No per-call change.

---

## Task 7: Reserved notification codes 89–90 cannot go stale green (S24-04)

**Files:**
- Modify: `librobne/types/docs_contract_test.go`

**Interfaces:**

Test helpers and regexes:

```go
var (
	notificationCodeRE = regexp.MustCompile(`(?m)^\s*Notif[A-Za-z0-9_]+\s+int16\s*=\s*([0-9]+)\b`)
	// Scope to numeric MACHINESET_* rows. A generic "|**NN**|" parser would
	// also match the shipped NODE_FLEET_CONSOLIDATION row (76) and false-fail.
	machineSetReservationRE = regexp.MustCompile("(?m)^\\|\\s*\\*\\*([0-9]+)\\*\\*\\s*\\|\\s*`MACHINESET_[A-Z0-9_]+`")
)

// registeredNotificationCodes parses the int16 constants in notifications.go.
func registeredNotificationCodes(t *testing.T, path string) map[int]struct{} {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: test-controlled path
	if err != nil {
		t.Fatalf("read notification constants: %v", err)
	}
	out := map[int]struct{}{}
	for _, m := range notificationCodeRE.FindAllSubmatch(raw, -1) {
		n, err := strconv.Atoi(string(m[1]))
		if err != nil {
			t.Fatalf("parse notification code %q: %v", m[1], err)
		}
		out[n] = struct{}{}
	}
	return out
}

// machinesetReservedCodes extracts numeric MACHINESET_* reservation rows
// from the Tier 2a notification-candidate section only. The whole-document
// scope is unsafe: tier rows 1/3 and shipped code 76 are also numeric rows.
func machinesetReservedCodes(doc string) []int {
	const heading = "#### Notification candidates (Tier 2a)"
	start := strings.Index(doc, heading)
	if start < 0 {
		return nil
	}
	section := doc[start+len(heading):]
	if end := strings.Index(section, "\n#### "); end >= 0 {
		section = section[:end]
	}
	var out []int
	for _, m := range machineSetReservationRE.FindAllStringSubmatch(section, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// reservedCodeCollisions returns reserved codes that are now registered.
func reservedCodeCollisions(reserved []int, registered map[int]struct{}) []int {
	var out []int
	for _, n := range reserved {
		if _, taken := registered[n]; taken {
			out = append(out, n)
		}
	}
	return out
}
```

Extend `TestMachinesetPlanningDocDoesNotReclaimTakenCode` to:
- keep the existing 88 assertions and add `if NotifNodeConsolidationBlocked != 91 { t.Fatalf(...) }`;
- parse `notifications.go` with `registeredNotificationCodes(t, "notifications.go")` and positive-control the parser by requiring both 88 and 91 in the map;
- assert `reflect.DeepEqual(machinesetReservedCodes(doc), []int{89, 90})` — this fails if either reservation is deleted or a new numeric MachineSet reservation appears without review;
- fail if `reservedCodeCollisions(reserved, registered)` is non-empty, naming the colliding codes.

Add `TestReservedCodeGuardDetectsNewCollision`. The doc snippet is section-scoped (the heading is required; a bare table is intentionally not parsed):

```go
func TestReservedCodeGuardDetectsNewCollision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notifications.go")
	if err := os.WriteFile(path, []byte("package types\nconst (\n\tNotifFake int16 = 89\n)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const snippet = `#### Notification candidates (Tier 2a)
| **89** | ` + "`MACHINESET_SCALE_DOWN_RECOMMENDED`" + ` |
#### API surface (Tier 2a)
`

	registered := registeredNotificationCodes(t, path)
	reserved := machinesetReservedCodes(snippet)
	if !reflect.DeepEqual(reserved, []int{89}) {
		t.Fatalf("reserved = %v, want [89]", reserved)
	}
	if got := reservedCodeCollisions(reserved, registered); !reflect.DeepEqual(got, []int{89}) {
		t.Fatalf("collisions = %v, want [89]", got)
	}
}
```

Add imports `reflect`, `regexp`, `sort`, `strconv`.

- [ ] **Step 1: Implement the helpers and tests**

- [ ] **Step 2: Run the tests**

Run: `go test -C librobne ./types -run 'TestMachinesetPlanningDocDoesNotReclaimTakenCode|TestReservedCodeGuardDetectsNewCollision' -count=1`

Expected: PASS.

- [ ] **Step 3: Mutation-check**

Temporarily insert `NotifFake int16 = 89` **inside the existing `const (` block** in `librobne/types/notifications.go` (a bare declaration appended at EOF is invalid Go and would fail for the wrong reason). Run the first test and confirm it fails naming code 89. Revert. This is a test-only task, so the mutation check is the proof; there is no production fix to stash.

**Cost:** none at runtime — test-only file reads.

---

## Task 8: Correct the sample's term-window wording (S16-05)

**Files:**
- Modify: `cmd/robne/robne.yaml.sample`

- [ ] **Step 1: Replace lines 16–17**

Current:
```yaml
# Engine clock for decay / staleness only (spec §3). Flag --now overrides this.
# Term windows stay on the latest digest day (same as the processor).
```

Replacement (matches `docs-site/features/robne-cli.md:297-307` and the #1013 VM amendment):
```yaml
# Engine clock for decay / staleness and VM term windows (spec §3). Flag --now
# overrides this. Container/namespace term windows stay on each container's
# latest digest day (same as the processor); VM windows end on this clock (#1013).
```

- [ ] **Step 2: Verify the wording against the authoritative page**

Run:
```bash
sed -n '295,310p' docs-site/features/robne-cli.md
sed -n '14,22p' cmd/robne/robne.yaml.sample
```

Expected: the sample no longer claims `--now` cannot move VM windows, and the two texts agree.

**Cost:** none — comment-only change.

---

## Task 9: Full verification, vendor sync, and closure

- [ ] **Step 1: Format and run targeted suites**

```bash
gofmt -w cmd/robne/*.go librobne/advisory/*.go librobne/types/*.go
go test -C librobne ./advisory ./types ./pgrec -count=1
go test ./internal/notifications -count=1
go test ./cmd/robne/... -count=1
```

Expected: all PASS. The `cmd/robne` integration tests require Docker/testcontainers; if the environment lacks it, run them in the full-suite CI leg and record that explicitly.

- [ ] **Step 2: Run the repository gates**

```bash
make test-short
make lint
```

Expected: PASS. `make test-short` skips Docker/testcontainers; `make lint` covers both the root module and nested `librobne`.

- [ ] **Step 3: Synchronize vendor state**

```bash
go mod vendor
git status --short vendor/github.com/redhatinsights/ros-ocp-backend/librobne
```

Expected: vendor contains the `apitax.go` and `zombie.go` changes. Include this directory in the authorized commit. After committing, run `make vendor-librobne-check` and confirm `librobne-vendor-check OK`.

- [ ] **Step 4: Post the completion report and close only on green CI**

Post a #1167 comment with the completion-report tables (per `docs/agents/cross-repo-contracts.md` and the #735–#737 lesson):
1. each acceptance case, the command/output behind it, and any claim labeled "asserted, not verified" with its next verification step; include the mutation-check evidence for every new regression test;
2. the full cross-repo surface table — operator collection/RBAC/status, masu ingest forwarding, UI, cheat sheet + Bruno, IQE REST, chart E2E, and ecosystem auth/consumer/topology questions — with **Complete**, **No change — verified**, or **Follow-up** and evidence for each row. For this offline-CLI change, verify the no-change claims from the final diff (no routes, fields, error contracts, migrations, operator queries, ingest columns, or UI flows), not from the word "backend-only". A follow-up, if any, gets a tracked issue before closure. The report also names `V21-LEG5-SVC-B-07` and `V21-LEG5-SVC-B-08` as deferred to #65, not fixed.

Wait for CI green before closing.

- [ ] **Step 5: Record the IQE classification on #1159**

Add a #1167 row to the #1159 deferred-coverage table: the change touches only the offline `robne` CLI, so there is no gateway/RBAC/processor/UI surface requiring an IQE leg. State it as a classification, not a silent omission.

- [ ] **Step 6: Handoff**

Only after explicit instruction: commit all touched repos (root + vendor; no other repos are touched), push to the fork, wait for CI, then proceed to #1168 → #1184 → #1232. #456 remains parked.

**Cost:** verification and closure only — no runtime change beyond Tasks 1–8.

---

## Acceptance-Case → Test Map

| Acceptance case | Test(s) |
|---|---|
| `V21-LEG2-S24-01` prod silent, non-prod fires | `TestComputeSleepAdvisory_CallerGateStopsBeforeBuilder`, `TestComputeSleepAdvisory_ProdTierIsSilent`, existing `TestComputeSleepAdvisory_AssemblyFires` |
| `V21-LEG5-ENGINE-03-S24` old-rejection fixture silent | `TestEvaluateAPITax_RollupsOutsideServerRangeDoNotSeedTotals` |
| `V21-LEG3-S16-01` empty ID does not set map | `TestComputeZombieAdvisory_EmptyHostedClusterIDIsNotAssociation` |
| `V21-LEG5-SVC-A-03-S16` conflict dropped, medium fires | `TestComputeZombieAdvisory_ConflictedAssociationDropsNamespace` |
| `V21-LEG5-SVC-B-07` compare teardown | **Deferred to #65 — not verified in this change.** |
| `S16-02` incarnation consistency | `TestComputeZombieAdvisory_IncarnationChangeDropsNamespace` |
| `S24-02` ordering | `TestEvaluateAPITax_TotalsUseServerOrdering` |
| `S15-01` GPU-only inventory | `TestRecommend_GPUOnlyLoadsNodeCardInventory`, `TestLoadPathADigests_GPUOnlyLoadsNodeInventory` |
| `S15-03` BH GPU kinds | `TestRecommend_BusinessHoursGPUWeekdaySiblings` (strengthened) |
| `SVC-B-08` case-insensitive compare join | **Deferred to #65 — not verified in this change.** |
| `S24-06` immutable precedence | `TestPickZombieAPISource_ExportedPrecedenceMutationDoesNotAffectBehavior` |
| `S24-04` reserved codes | `TestMachinesetPlanningDocDoesNotReclaimTakenCode`, `TestReservedCodeGuardDetectsNewCollision` |
| `S16-05` sample wording | `sed` comparison against `docs-site/features/robne-cli.md` |

## Non-Goals

- No change to server gate logic, server SQL, API routes, response shapes, or error contracts.
- No node-card aggregation fix (`S15-02`/`S16-04`) — #1163.
- No CLI replica-target clamp (`S16-03`) — deliberate validation semantics.
- No `min_data_minutes` plumbing (`S24-03`) — the field does not exist in the CLI YAML.
- No change to the legacy-source assertion (`S24-05`) — it already pins the empty source exactly.
- No IQE plugin tests — offline-CLI-only surface; classification recorded on #1159.
- No `cmd/compare` repair — `V21-LEG5-SVC-B-07` and `V21-LEG5-SVC-B-08` are deferred to #65.
- No upstream PRs and no #944 rebase.

## Cost Summary

`Cost: no steady-state server impact.` `EvaluateAPITax` is CLI-only (the server uses `APITaxTotals` + `WindowP99` in `internal/engine/correlate`), and `PickZombieAPISource` keeps the same two-element order via an internal array. CLI costs: association stays O(entries) with one grouping map and per-scope resolver calls; API tax adds an O(r log r) per-webhook sort (r = buckets × snapshots, typically ~144) and an O(r) filter; GPU-only file runs add one in-memory node-digest pass, GPU-only Path-A runs add one indexed `ReadNodeDigests` query. No new allocations on the sleep path beyond a package-level function variable. Deferred compare work adds no runtime change in #1167.

## Self-Review

- **Spec coverage:** the four in-scope P2s map to Tasks 1–3; the two compare P2/P3 findings are explicitly deferred to #65. Every other P3 in the issue table has a fix task or an explicit disposition. Acceptance cases have named tests or a recorded deferral.
- **Placeholder scan:** no TBD/TODO; every code-bearing step shows the interface or assertion. Execution is inline under `superpowers:executing-plans`.
- **Type consistency:** `sleepCandidateWithCoverage` matches `SleepCandidateWithCoverage`'s full signature; `pgrec.SnapshotRow` fields match `librobne/pgrec/hcp_snapshot.go`; zombie scopes consume manifest `cluster_id` plus `types.KeyedDigest`; the reserved-code parser reads only the Tier 2a section. `readCSV`, `taxWindow`, `taxLEs`, `writeZombieFixture`, `zombieDays14`, `writeAdvisoryFixture`, and `weekdayGPUCSV` are existing helpers with the signatures used above.
- **Plan-time mutation evidence:** temporary probe copies of the revised API-tax tests failed pre-fix with `webhook_rejected_rate:0.15` (out-of-range: p99 `2.990`; ordering: p99 `0.099`); the GPU-only file probe failed on empty `fl.nodeDigests`; the BH GPU-kind probe failed on empty `BHGPUDigestKinds`. The reserved-code helper probe passed on the live doc/constants, its synthetic collision test returned `[89]`, and a temporary `NotifFake int16 = 89` inserted inside the real `const (` block made the guard fail with `collisions = [89]`; the file was restored. All probes were removed after recording the results. Zombie regression failures are recorded during Task 2 execution, before its implementation.
- **Known verification limits:** the end-to-end prod-tier sleep test passes pre-fix by design (builder guard); the mutation-bearing proof is the caller-gate seam. Path-A coverage requires Docker and is labeled accordingly if only `make test-short` runs locally. Compare behavior is not claimed; #65 owns it.