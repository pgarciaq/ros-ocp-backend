# Public Documentation Contract (#1177) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the four public documentation contracts match the code without changing runtime API behavior, and leave the ClowdApp deployment cleanup explicitly tracked for the phase-18 transition.

**Architecture:** This is a docs-and-regression slice. Public pages are the source of truth for operator/client contracts; internal parallel pages are updated only where they contain the same fact and are not stubs. Handler, config, and CLI tests pin the already-correct runtime behavior so the prose cannot drift back unnoticed.

**Tech Stack:** Go 1.26, Echo handler tests with PostgreSQL test utilities, MkDocs/Python-Markdown tooling, Cobra/man generation, GitHub CLI.

**Spec:** https://github.com/pgarciaq/ros-ocp-backend/issues/1177 and the approved scope in this session. Deferred C deployment work: https://github.com/pgarciaq/ros-ocp-backend/issues/944#issuecomment-7931994836.

## Global Constraints

- Work on `pgarciaq-rosocp-superpowers-phase17`; starting HEAD is `c9c56d907f269e4a4ced71f727ad63b318c6b514`.
- Do not edit `clowdapp.yaml`, Clowder configuration, app-interface, or any deployment parameter in this slice.
- Do not change handler status codes, SQL, response shapes, RBAC, or runtime recommendation behavior.
- Do not commit or push without a separate explicit instruction.
- Public docs are authoritative; `docs/architecture/configurability.md` and `docs/known-issues.md` are stubs and must not receive mirrored prose.
- Class A public pages touched here get `> **Last verified:** 2026-12-22`.
- Cost: none at runtime; docs, tests, and CLI help text only.

## Review Focus

- A VM DELETE/generic DELETE that drops the `recommendation_type` predicate must fail through a surviving container sentinel, not merely through VM defaults.
- VM decay validation must reject `-1` and `8761` with 400 while accepting `0` and `8760`; the admin-lock 422 remains a different contract.
- A future direct `os.Getenv`/`LookupEnv` consumer of `DISABLE_NAMESPACE_RECOMMENDATION`, as well as a Viper binding/default, must fail the legacy-name guard.
- Cobra help must not remain stale while the Markdown page is fixed; generated man output must match Cobra.
- Editing the internal configurability or known-issues stubs would create a false second source of truth.

---

### Task 1: Pin the VM decay range and correct the 400 contract

**Files:**
- Modify: `internal/api/handlers_vm_settings_delete_test.go`
- Modify: `docs-site/architecture/decay-weights.md:3,163-165`
- Modify: `docs/architecture/decay-weights.md:190-192`

**Interfaces:**
- Consumes: `setupVMSettingsCRUDHandler(t, orgID)` and `PutVMTermSettings`.
- Produces: `TestPutVMTermSettings_DecayHalfLifeRange` with literal expected statuses.

- [ ] **Step 1: Add the VM range regression test.** Use a unique org per case and `PUT /api/cost-management/v1/recommendations/openshift/settings/vm/terms` with `short_term`, `window_days: 7`, and decay values `-1`, `0`, `8760`, `8761`. Assert 400, 200, 200, 400 respectively and include the response body in failures.
- [ ] **Step 2: Run the test against the current runtime.** Run: `go test ./internal/api -run TestPutVMTermSettings_DecayHalfLifeRange -count=1`. Expected: PASS, because the runtime is already correct and this is a regression pin for a documentation defect.
- [ ] **Step 3: Mutation-check the test.** Temporarily change the VM handler's upper-bound response to 422; rerun and require a failure naming the 8761 case and expected 400/got 422. Restore the handler immediately and rerun to PASS.
- [ ] **Step 4: Correct both documentation pages.** Replace only the range-validation `422 Unprocessable Entity` with `400 Bad Request`; leave the admin-lock 422 paragraphs unchanged. Set the public page's Last verified date to 2026-12-22.
- [ ] **Step 5: Verify the focused package.** Run: `go test ./internal/api -run 'TestPutVMTermSettings_DecayHalfLifeRange|TestPutTermSettings_ValidationErrors' -count=1`. Expected: PASS.

### Task 2: Prove both VM term DELETE routes share the same rows

**Files:**
- Modify: `internal/api/handlers_terms_integration_test.go`
- Modify: `docs-site/architecture/configurability.md:3,282,701`

**Interfaces:**
- Consumes: `setupTermsApp(t)`, `api.GetVMTermSettings`, `api.PutVMTermSettings`, `api.DeleteVMTermSettings`, `ros_middleware.Identity`, `makeIdentityHeader(testutil.TestOrgID)`.
- Produces: `TestDeleteTermSettings_VMRowsAreSharedWithDedicatedRoute` and `TestDeleteVMTermSettings_VMRowsAreSharedWithGenericRoute`.

- [ ] **Step 1: Add a combined route harness local to the test file.** Keep the existing `setupTermsApp` behavior and register the three dedicated VM term routes on the same Echo instance with the identity middleware.
- [ ] **Step 2: Write the generic-to-dedicated test.** Clean VM and container rows before and after the test. Seed container `short=5` through the generic route and VM `short_term=14` through the dedicated route; read both back to prove the non-default fixtures exist. DELETE `recommendation_type=vm` through the generic route. Assert 204, dedicated VM GET serves the literal default `short_term=7`, and generic container GET still serves `short=5`.
- [ ] **Step 3: Write the dedicated-to-generic test.** Clean VM and container rows before and after the test. Seed VM `short_term=9` through the generic route and container `short=5` through the generic route; read the VM value through the dedicated route to prove the fixture exists. DELETE through `/settings/vm/terms`. Assert 204, generic VM GET serves the literal default `short_term=7`, and container remains `short=5`.
- [ ] **Step 4: Run both tests against current runtime.** Run: `go test ./internal/api -run 'TestDelete(Term|VMTerm)Settings_VMRowsAreShared' -count=1`. Expected: PASS; these are regression pins for correct shared-storage behavior.
- [ ] **Step 5: Mutation-check type scoping.** Temporarily remove `AND recommendation_type = $2` from the generic DELETE, then run the first test. Expected: FAIL because container `short=5` was also deleted. Restore and rerun to PASS. Repeat the equivalent VM DELETE mutation for the second test.
- [ ] **Step 6: Correct the public page.** At the DELETE table, say the dedicated VM route clears the same `org_recommendation_terms` rows with `recommendation_type='vm'` as the generic route. At the VM section, say it is a dedicated route/vocabulary over the same rows, not separate storage. Set Last verified to 2026-12-22.

### Task 3: Pin the ignored legacy namespace flag and correct known issues

**Files:**
- Modify: `internal/config/docs_env_test.go`
- Modify: `docs-site/known-issues.md:3,20`

**Interfaces:**
- Consumes: `boundEnvNamesForDocs(t)`, `directEnvReads(t)`.
- Produces: `TestLegacyNamespaceRecommendationEnvHasNoConsumer`.

- [ ] **Step 1: Add the regression test.** Assert `DISABLE_NAMESPACE_RECOMMENDATION` is absent from both `boundEnvNamesForDocs(t)` and `directEnvReads(t)`. The failure text must say that making it functional requires revisiting the public docs and the phase-18 deployment cleanup.
- [ ] **Step 2: Run the test.** Run: `go test ./internal/config -run TestLegacyNamespaceRecommendationEnvHasNoConsumer -count=1`. Expected: PASS on the current code.
- [ ] **Step 3: Mutation-check both consumer paths.** Temporarily register the name with `setDefault`, run and require failure, then restore. Temporarily add a literal `os.Getenv("DISABLE_NAMESPACE_RECOMMENDATION")` in a production file, run and require failure, then remove it and rerun to PASS.
- [ ] **Step 4: Correct the public page.** Replace “documented but never implemented” with durable wording: the legacy parameter is no longer read and setting it has no effect; use `ROS_ENABLED_PLUGINS` / `ROS_DISABLED_PLUGINS`. Do not claim the manifest entry has already been removed. Set Last verified to 2026-12-22.

### Task 4: Complete the envelope-11 prose and Cobra contract

**Files:**
- Modify: `cmd/robne/docs_contract_test.go`
- Modify: `cmd/robne/version_test.go`
- Modify: `cmd/robne/recommend.go:38-41`
- Modify: `docs-site/features/robne-cli.md:3,34,592,602`
- Generate: `docs/man/markdown/robne_recommend.md`
- Generate: `docs/man/man1/robne-recommend.1`

**Interfaces:**
- Consumes: `recommendJSONVersionWithBusinessHours`, `recommendJSONVersionWithBusinessHoursPlugins`, `recommendJSONVersionWithHCPCapacity`, `recommendJSONVersionWithHCPAdvisories`, `newRootCmd()`.
- Produces: prose anchors for 10/11/12/13 and a Cobra-help assertion for the 11 rung.

- [ ] **Step 1: Extend the failing tests first.** In `TestRobneCLIDocEnvelopeVersionMatchesCode`, require the literal anchor `"11 when node, gpu, or vm is also on"`, derived from `recommendJSONVersionWithBusinessHoursPlugins`. In `TestRecommendHelp_MentionsPerRunVersion`, require the same literal anchor in Cobra help. Run: `go test ./cmd/robne -run 'TestRobneCLIDocEnvelopeVersionMatchesCode|TestRecommendHelp_MentionsPerRunVersion' -count=1`. Expected: FAIL naming the missing 11 text.
- [ ] **Step 2: Correct the three page summaries and Cobra help.** Use the literal phrase `11 when node, gpu, or vm is also on`; state 10 for base business hours, 12 for HCP, and 13 for HCP advisories. Keep the existing detailed ladder intact. Set Last verified to 2026-12-22.
- [ ] **Step 3: Run the focused tests.** Same command as Step 1. Expected: PASS.
- [ ] **Step 4: Mutation-check the prose guard.** Remove the 11 phrase from the page and require the docs test to fail by name; restore. Remove it from Cobra help and require the help test to fail; restore.
- [ ] **Step 5: Regenerate and verify man output.** Run `make man`, then `make man-check`. Expected: generated markdown and roff contain the updated 10/11 help and the check exits 0.

### Task 5: Changelog and generated public pages

**Files:**
- Modify: `CHANGELOG.md`
- Generate: `docs-site/changelog.md`

**Interfaces:**
- Consumes: the completed A/B/C/D facts and #1177/#944 links.
- Produces: one concise Fixed entry and the regenerated derived changelog.

- [ ] **Step 1: Add one Fixed entry.** Summarize the four corrected contracts, the regression coverage, the absence of runtime API changes, and the deferred ClowdApp cleanup link. Include the cost line: docs/tests/CLI help only, no production runtime path.
- [ ] **Step 2: Regenerate derived pages.** Run `make docs-generate`. Expected: `docs-site/changelog.md` reflects the root changelog; no unrelated source page is overwritten.
- [ ] **Step 3: Verify generated output twice.** Run `make docs-check-generated` twice. Expected: both runs exit 0 and the second run is byte-identical.

### Task 6: Full verification, mutation evidence, and completion report

**Files:**
- Create: `.superpowers/sdd/2026-12-22-public-docs-contract-1177/progress.md`
- Create: `/tmp/opencode/1177-completion-report.md`

**Interfaces:**
- Consumes: all prior task outputs and mutation observations.
- Produces: durable evidence for the #1177 completion comment and the chat handoff.

- [ ] **Step 1: Run focused DB-backed tests.** Run: `go test ./internal/config/... ./internal/api/... . -count=1`. Expected: PASS.
- [ ] **Step 2: Run CLI tests.** Run: `go test ./cmd/robne -count=1`. Expected: PASS.
- [ ] **Step 3: Run repository gates.** Run: `make test-short`, `make lint`, `make docs-lint docs-drift docs-sync-check`, `make docs-check-generated`, and `make man-check`. Expected: all exit 0. Record any pre-existing failure by name rather than omitting it.
- [ ] **Step 4: Review the complete diff.** Confirm no runtime handler/SQL change, no `clowdapp.yaml` or app-interface change, no stub-page mirroring, and no unrelated file churn. Confirm `git status --short` contains only intended files.
- [ ] **Step 5: Write the completion report.** Include the required task table, exact commands/results, mutation evidence, and verified-versus-asserted labels. Mark IQE/E2E/UI/OpenAPI/cheat-sheet/Bruno/ADR/performance-audit tasks dismissed with reasons. Mark C deployment cleanup Deferred to the #944 comment.
- [ ] **Step 6: Post the report on #1177.** Use `gh issue comment --body-file`; never edit the issue body. Do not close #1177, commit, or push without separate explicit instruction.

---

## Self-Review

- **Spec coverage:** A/B/C/D each have a task; C's original deployment removal is explicitly deferred rather than silently dropped.
- **Step scan:** Every test has a named break, literal expected values, a command, and a mutation check. No production runtime fix is invented.
- **Type consistency:** Test names and consumed helpers match the current source. `setupVMSettingsCRUDHandler` is in package `api`; the generic/dedicated shared-route tests use package `api_test` helpers.
- **Review focus:** All five listed risks have an owning test or diff check.
- **Proportion:** The plan specifies decisions and verification without transcribing routine documentation prose.