# Plugin IngestResult Teaching-Path Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make every plugin-authoring artifact teach the current `IngestResult{Rows, Coverage}` contract so a scaffolded CSV plugin compiles and the GPU/node digest-write ownership is stated correctly.

**Architecture:** Treat `internal/plugin/plugin.go` as the canonical interface and join the scaffolder and docs to it with golden tests. Production ingest and dispatch stay unchanged; the only test-code correction replaces a stale hand-rolled dispatcher with `plugin.DispatchCSV`.

**Tech Stack:** Go 1.x (`go/parser`, `go/ast`, `go/format`), Markdown docs under `docs-site/`, generated changelog via `make docs-generate`.

**Spec:** `docs/audit/v21/issues/09-plugin-teaching.md` (tracking issue #1168).

## Global Constraints

- Work only on `pgarciaq-rosocp-superpowers-phase17`; push only to the `pgarciaq/ros-ocp-backend` fork, never upstream; do not perform the #944 rebase.
- No production ingest, API, RBAC, processor, operator, or UI behavior changes. `Cost: none at runtime` — generator template, doc comments, tests, and docs pages.
- TDD: each new regression test must fail before its fix for the stated mechanism. Record the pre-fix failure and a mutation check; a test that passes on the old tree is not evidence.
- Edit public facts in `docs-site/`; `docs/architecture/plugin-architecture.md` is a pointer stub and stays untouched. Refresh `Last verified` on every edited Class A page to `2026-12-19`.
- `CHANGELOG.md` is the source; regenerate `docs-site/changelog.md` with `make docs-generate`. Run `make docs-check-generated` before delivery.
- No commit or push without explicit instruction for this change. The repository approval gate overrides skill-directed commits.
- IQE is not applicable: no gateway route/response, RBAC grant, processor data outcome, or UI flow changes.

## Review Focus

1. **The interface assertion lives in the generated test file** — `go build` is not proof; the acceptance probe must run `go vet` in a throwaway worktree.
2. **Commented-out traits teach too** — the default scaffold's commented CSV/IngestHook blocks must not retain `[]ingestion.MetricRow` or a now-unused `ingestion` import instruction.
3. **Zero `IngestResult` is valid** — seven of eight production CSV ingestors return the zero value after persisting their data; the docs must not call that failure.
4. **Row-retaining hooks remain valid** — docs must say the GPU/node hooks are no-ops on the streaming container path, not that they can never write.
5. **A prose-only fix drifts again** — the canonical `AfterIngest` signature and the streaming-writer ownership need tests that fail on the old pages.

---

### Task 1: Scaffolder emits the real `IngestResult` contract

**Files:**
- Modify: `cmd/newplugin/template.go:42-44,146-199`
- Create: `cmd/newplugin/ingest_contract_test.go`

**Interfaces:**
- Consumes: `internal/plugin/plugin.go` interface methods `CSVIngestor.IngestCSV` and `IngestHook.AfterIngest`; `generatePluginGo(Options) string`; `parseTraits(string) (map[string]bool, error)`.
- Produces: generated `IngestCSV(...) (plugin.IngestResult, error)` and `AfterIngest(..., result plugin.IngestResult, ...) error`; no generated `internal/ingestion` import.

- [ ] **Step 1: Write the failing golden test**

Create `cmd/newplugin/ingest_contract_test.go` in package `main` with `TestGeneratedIngestSignaturesMatchPluginInterfaces`. Parse `../../internal/plugin/plugin.go` with `go/parser` and format the `FuncType` of `CSVIngestor.IngestCSV` and `IngestHook.AfterIngest` with `go/format`. Generate a scaffold with `traits, err := parseTraits("csv,ingest-hook")` and `Options{Name: "probeplugin", Phase: 1, PhaseStr: "produce", Priority: 50, Traits: traits, Module: defaultModule}`. Parse `generatePluginGo(o)` and format the two method `FuncType`s.

The comparison is semantic about the package qualifier: normalize the generated signatures with `strings.ReplaceAll(sig, "plugin.IngestResult", "IngestResult")` and assert they equal the interface signatures. This joins the generated methods to the canonical interface instead of merely checking for a word. Also assert the generated source does not contain `internal/ingestion`.

Add `TestDefaultScaffoldHasNoRetiredMetricRowSignatures`, which generates the default scaffold (`parseTraits("")`) and asserts `generatePluginGo(o)` contains neither `[]ingestion.MetricRow` nor `AfterIngest(ctx context.Context, pool *pgxpool.Pool, rows` — the commented teaching blocks are part of the contract.

- [ ] **Step 2: Run the tests and verify the mechanism fails**

Run: `go test ./cmd/newplugin -run 'TestGeneratedIngest|TestDefaultScaffoldHasNoRetired' -count=1`

Expected: FAIL because the generated `IngestCSV` returns `[]ingestion.MetricRow`, `AfterIngest` takes `rows []ingestion.MetricRow`, and the generated source imports `internal/ingestion`.

- [ ] **Step 3: Implement the template fix**

In `cmd/newplugin/template.go`:

- Change the CSV body to `IngestCSV(...) (plugin.IngestResult, error)` and return `plugin.IngestResult{}, nil`.
- Change the hook body to `AfterIngest(..., result plugin.IngestResult, ...) error` and `_ = result`.
- Remove `Options.needsIngestion` and its import-emission block; the generated package already imports `internal/plugin`, and no generated body needs `internal/ingestion`.
- Update the commented headers: CSV needs `context, io, pgxpool`; IngestHook needs `context, pgxpool`; both use the already-present `plugin` import.

- [ ] **Step 4: Run the tests and verify they pass**

Run: `go test ./cmd/newplugin -count=1`

Expected: PASS. Also run `gofmt -w cmd/newplugin/template.go cmd/newplugin/ingest_contract_test.go` if formatting changed.

- [ ] **Step 5: Mutation-check the new tests**

Temporarily restore the old `[]ingestion.MetricRow` signatures and `needsIngestion` block. Confirm the golden test fails on the signature mismatch and the default-scaffold test fails on the retired signature. Revert the mutation; do not leave it in the tree.

### Task 2: Architecture and plugin-reference pages state the current ownership

**Files:**
- Modify: `docs-site/architecture/plugin-architecture.md`
- Modify: `docs-site/plugin-reference/gpu.md`
- Modify: `docs-site/plugin-reference/node.md`
- Modify: `docs-site/plugin-reference/index.md`
- Modify: `internal/docsgen/docsgen_test.go` (or a new `internal/docsgen/ingest_docs_test.go` in package `docsgen`)

**Interfaces:**
- Consumes: the canonical `IngestHook.AfterIngest` signature from `internal/plugin/plugin.go`; the existing `repoRoot` constant in `internal/docsgen/docsgen_test.go`.
- Produces: `TestIngestHookSignatureDocsMatchCanonical` and `TestPluginReferencePagesMatchStreamingDigestOwnership`.

- [ ] **Step 1: Write the failing docs guards**

`TestIngestHookSignatureDocsMatchCanonical`:

- Parse `internal/plugin/plugin.go` and derive the exact `AfterIngest` declaration suffix from the `IngestHook` interface (`AfterIngest` + the formatted `FuncType` without the leading `func`).
- Walk every `.md` file under `docs-site/`. For each line containing `AfterIngest(`, normalize `plugin.IngestResult` to `IngestResult` and require the canonical suffix. Fail with the page and line number on a mismatch.
- Require at least one match, including `docs-site/architecture/plugin-architecture.md`; a scan that finds nothing is a broken guard, not a pass.

`TestPluginReferencePagesMatchStreamingDigestOwnership`:

- Read `docs-site/plugin-reference/gpu.md`, `node.md`, and `index.md`.
- Require each page to contain `streaming pipeline` and `Rows`.
- Reject the retired claims: GPU `upserts \`gpu_container_digests\`` in the trait row, node `hook derives node digests`, and GPU `CSVs (hook)` in the dependency table. Phrase these as explicit assertions with page names so a future writer cannot silently restore hook-owned streaming writes.

- [ ] **Step 2: Run the guards and verify the mechanism fails**

Run: `go test ./internal/docsgen -run 'TestIngestHookSignatureDocsMatchCanonical|TestPluginReferencePagesMatchStreamingDigestOwnership' -count=1`

Expected: FAIL on `plugin-architecture.md:172` (retired signature) and on the three plugin-reference pages (missing streaming-pipeline ownership).

- [ ] **Step 3: Update the architecture page**

Refresh `Last verified` to `2026-12-19`. Make every statement agree with the current code:

- Line 35: hooks receive the ingestor's `IngestResult` (rows when retained, otherwise per-file coverage), not a bare `[]MetricRow`.
- Lines 48-50: `ParseAndDigestCSV` returns `[]IngestCoverage`; the streaming pipeline writes GPU/node digests, while the hooks are no-ops when `Rows` is empty.
- Lines 161-173: show `IngestCSV(...) (IngestResult, error)` and `AfterIngest(..., result IngestResult, ...) error`.
- Replace the old "confirmed Option B `[]MetricRow`" section with the `IngestResult{Rows, Coverage}` contract: zero result is valid, `Rows` is optional, `Coverage` is bounded by digest groups, and row-consuming hooks return early on empty `Rows`.
- Update the remaining stale references at lines 273, 587, 602, and 631 so no page claims `[]MetricRow` is the hook envelope.

- [ ] **Step 4: Update the plugin reference pages**

Refresh `Last verified` to `2026-12-19` on each page.

- `gpu.md`: the `IngestHook` row says it runs only when an ingestor retains rows and is a no-op on the production streaming path; the streaming pipeline writes `gpu_container_digests`.
- `node.md`: make the same distinction for `daily_node_digests`; update the numbered "After container ingest" step to name the streaming pipeline as writer.
- `index.md`: the dependency table names the streaming pipeline for node/GPU digest writes, and the HCP observer reads `Coverage` (not only rows) through the hook.

- [ ] **Step 5: Run the guards and docs gates**

Run: `go test ./internal/docsgen -count=1 && make docs-lint docs-drift`

Expected: PASS, with docs-lint and docs-drift clean.

- [ ] **Step 6: Mutation-check the guards**

Restore the old `AfterIngest(..., rows []ingestion.MetricRow, ...)` line and confirm the signature guard names `plugin-architecture.md`. Restore one old GPU/node ownership line at a time and confirm the ownership guard names that page. Revert the mutations.

### Task 3: The `IngestResult` comment states the real invariant

**Files:**
- Modify: `internal/plugin/plugin.go:80-93`

**Interfaces:**
- Consumes: observed production behavior: seven CSV ingestors return `IngestResult{}` on success; `container` returns `Coverage`; row-retaining implementations may return `Rows`.
- Produces: accurate Go doc for authors; no code change.

- [ ] **Step 1: Replace the false "exactly one channel" claim**

Document that `Rows` and `Coverage` are optional, that the zero value is valid and common after an ingestor persists its own data, and that an empty result is not a failure signal. Keep the explanation that `Coverage` is digest-group-bounded and safe for hooks.

- [ ] **Step 2: Verify the source facts**

Run:

```bash
grep -R "return plugin.IngestResult{}, nil" internal/plugins/{cluster-quota,hcp,namespace,pvc,slo,snapshot,vm}/plugin.go
grep -n "IngestResult{Coverage: coverage}" internal/plugins/container/plugin.go
```

Expected: seven zero-value success returns and the container coverage return, matching the new comment.

### Task 4: The disabled-GPU integration test uses production dispatch

**Files:**
- Modify: `internal/plugins/disabled_plugin_integration_test.go:73-109,112-140`

**Interfaces:**
- Consumes: `plugin.DispatchCSV(ctx, pool, r, orgID, clusterUUID, csvType) (handled bool, result IngestResult, hookErrs []HookError, err error)`.
- Produces: no hand-rolled row/coverage gate; direct assertion that the streaming path reports coverage and the pipeline gate owns the GPU write.

- [ ] **Step 1: Replace the stale helper and call `DispatchCSV`**

Delete `dispatchContainerIngestAndHooks`. In `TestDisabledGPUPlugin_NoGPUDigestRows`, call:

```go	handled, result, hookErrs, err := plugin.DispatchCSV(ctx, pool, r, orgID, clusterUUID, "container")
	require.NoError(t, err)
	require.True(t, handled)
	assert.Empty(t, hookErrs)
	assert.Empty(t, result.Rows)
	assert.NotEmpty(t, result.Coverage)
```

Then keep the database assertions. Change the final message to attribute the zero GPU rows to `plugin.EnabledFor("gpu")` gating the pipeline write, not to the disabled hook.

This is a test-shape correction, not a new production regression test; the existing dispatch tests own the removed row-gate behavior. The acceptance check is that this file no longer contains `len(result.Rows) == 0 && len(result.Coverage) == 0`.

- [ ] **Step 2: Run the integration test**

Run: `go test ./internal/plugins -run TestDisabledGPUPlugin_NoGPUDigestRows -count=1`

Expected: PASS with the testcontainers PostgreSQL backend. In a short-only environment, record that the test was skipped and run the non-short command before delivery.

### Task 5: Changelog and derived page

**Files:**
- Modify: `CHANGELOG.md` (Unreleased → Fixed)
- Regenerate: `docs-site/changelog.md`

**Interfaces:**
- Consumes: the completed teaching-path fixes.
- Produces: one user-visible Fixed entry referencing #1168.

- [ ] **Step 1: Add the entry**

Summarize: the scaffolder now emits `plugin.IngestResult` and compiles under `go vet`; the architecture/plugin reference distinguishes `Rows` from bounded `Coverage` and names the streaming pipeline as GPU/node digest writer; golden guards tie the published signature and ownership text to the implementation.

- [ ] **Step 2: Regenerate and verify**

Run: `make docs-generate && make docs-check-generated`

Expected: only `docs-site/changelog.md` changes among derived pages, and the generated-page check passes.

### Task 6: Full verification, IQE classification, and delivery

**Files:**
- Modify: `.superpowers/sdd/2026-12-19-plugin-ingest-result-teaching-1168/progress.md` (ignored execution ledger, if using the SDD helper)
- Post: #1168 completion report; #1159 IQE classification row

**Interfaces:**
- Consumes: all prior tasks and their mutation evidence.
- Produces: verified completion report, explicit commit/push request, CI evidence, close-on-green.

- [ ] **Step 1: Prove the scaffolder in a throwaway worktree**

While the fix is uncommitted, carry the working-tree diff into a throwaway worktree (after a commit, the plain `HEAD` worktree is equivalent):

```bash
git diff --binary HEAD > /tmp/opencode/1168-working.patch
git worktree add /tmp/opencode/scaffold-probe HEAD
git -C /tmp/opencode/scaffold-probe apply /tmp/opencode/1168-working.patch
cd /tmp/opencode/scaffold-probe
make new-plugin NAME=probeplugin TRAITS=csv
go vet ./internal/plugins/probeplugin/
grep -c 'IngestResult' internal/plugins/probeplugin/plugin.go
```

Expected: `go vet` exits 0 and the grep count is non-zero. Remove the worktree afterward. `go build` is not a substitute.

- [ ] **Step 2: Run the complete local gates**

```bash
go test ./cmd/newplugin ./internal/plugin/... ./internal/plugins/... ./internal/docsgen -count=1
make docs-lint docs-drift docs-sync-check docs-pdf-nav-check docs-check-generated
make test-short
make lint
git diff --check
```

Expected: all pass. `make test-short` skips the testcontainers integration test; Step 1's vet and the package test in Task 4 are required in addition.

- [ ] **Step 3: Classify IQE and cross-repo surfaces**

Post a #1159 row: **no IQE leg — classified**, because #1168 is developer scaffolding, Go comments, tests, and docs with no gateway/RBAC/processor/UI surface. Record no-change evidence for `koku`, `koku-ui`, `koku-metrics-operator`, `costmgmt-api-cheatsheet`, and `cost-onprem-chart`; no API/cheatsheet/Bruno work.

- [ ] **Step 4: Request explicit commit/push authorization**

Present the file list, tests, mutation evidence, `Cost: none at runtime`, and the IQE classification. Wait for the user's explicit go-ahead.

- [ ] **Step 5: Commit, push, watch CI, and close**

After authorization, commit in logical groups (scaffolder+guard; docs+guards; integration test; changelog) and push to the fork. Watch all branch workflows. Post the completion report with verified-vs-asserted claims and close #1168 only on green CI.

## Completion-report tasks to resolve explicitly

| Task | Expected disposition |
|---|---|
| UI placement / state transitions / build-deploy | Dismissed — no UI |
| New unit tests | Done — scaffolder signature golden and docs guards |
| E2E / IQE | Dismissed — no gateway/RBAC/processor/UI surface; #1159 row records the classification |
| OpenAPI / cheat sheet / Bruno | Dismissed — no API contract change |
| Internal docs | Dismissed — `docs/architecture/plugin-architecture.md` is a pointer stub |
| Public website | Done — architecture and plugin-reference pages |
| ADR / ADR index | Dismissed — no architectural decision; restores the existing `IngestResult` contract |
| CHANGELOG | Done — source plus regenerated page |
| Performance audit | Dismissed — not requested; no runtime change |
| Cross-repo dependencies | Dismissed with evidence — no shared runtime surface changed |