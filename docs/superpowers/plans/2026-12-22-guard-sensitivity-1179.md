# Guard Sensitivity for #1179 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the three remaining #1179 guards fail when the exact regression they name is reintroduced: indented/non-canonical query examples, scheme-relative runbook paths, and wrong GPU summary counts.

**Architecture:** Keep all changes test-side. For A, retain the strict canonical parser and add an independent indentation-tolerant fenced census plus divergence/anti-vacuity checks. For B, add a scheme-relative method/path matcher with explicit ownership classification and a separate six-route floor. For E, replace tautological non-negative assertions with exact fixture values and add a MIG-positive case.

**Tech Stack:** Go, `testing`, `testify/require` and `testify/assert`, existing Echo route census and PostgreSQL testcontainers helpers.

**Spec:** `https://github.com/pgarciaq/ros-ocp-backend/issues/1179` (A/B/E only) and `/tmp/opencode/readiness-1177-1182/final-readiness-report.md` sections 3–4 and cross-cutting acceptance requirements.

## Global Constraints

- Scope is #1179 A/B/E. C (`V21-LEG1-S04-03`) and D (`V21-LEG1-S04-04`) moved to #1193 and are out of scope.
- Do not modify production handlers, SQL, routes, OpenAPI, public docs, deployment files, or app-interface.
- A must retain a checked-in minimum of **11** canonical absolute API examples; valid additions may raise the count.
- B must check exactly the six ROS recommendation GETs as a minimum, with a separate anti-vacuity count; the three Koku paths and two internal-tag paths are explicitly classified as out of scope.
- E must assert exact fixture values: digest-only case `(MIG, Timeslicing, TotalGPUsAnalyzed, ClustersWithGPUData) = (0, 1, 1, 1)`; MIG-positive case `(1, 1, 2, 1)`.
- Every mutation must fail with a message naming its mechanism, not a setup or incidental count error.
- Cost: none at runtime — test files only.
- Do not commit, push, or close #1179 without separate explicit authorization. The ledger records the unchanged base for each task.

## Review Focus

- A fence scanner must not mistake inline prose such as `` `GET /api/...` `` outside a fence for a documented example.
- A list/backtick/admonition-wrapped or curl-form example must produce a named error rather than disappearing from both counts.
- B must not let the absolute-URL floor satisfy the relative-path floor; an unclassified relative path must fail rather than being silently ignored.
- B's known exclusions must be counted before exclusion so the five out-of-scope paths cannot mask a broken matcher.
- E's three containers on one node are deliberate fan-out bait: counting containers instead of distinct `(cluster, node, GPU model)` triples must fail.

---

## File Structure

- Modify: `internal/api/middleware/docs_query_examples_test.go` — A census, divergence check, floor, and synthetic tests.
- Modify: `internal/api/docs_routes_test.go` — B scheme-relative matcher, ownership classification, independent floor, and synthetic tests.
- Modify: `internal/api/handlers_gpu_summary_integration_test.go` — E exact assertions and MIG-positive test.
- Create: `docs/superpowers/plans/2026-12-22-guard-sensitivity-1179.md` — this plan.
- Scratch only: `.superpowers/sdd/2026-12-22-guard-sensitivity-1179/` — ledger, briefs, and mutation logs.

### Task 1: #1179 A — independent query-example census

**Files:**
- Modify: `internal/api/middleware/docs_query_examples_test.go`
- Test: same file

**Interfaces:**
- Consumes: existing `parseDocsRequests`, `docsRequestLine`, and the real `docs-site/plugin-reference/query-parameters.md`.
- Produces: `validateDocsQueryExamples(src, displayPath string, minExamples int) (int, error)` used only by this test file; `censusDocsAPIExamples` and its result types; `minCanonicalAPIExamples = 11`.

- [ ] **Step 1: Write the failing tests**

Add tests with these exact names and assertions:

```go
func TestDocsQueryExampleCensus_IndentedFenceDiverges(t *testing.T)
// src has one canonical request in a column-0 fence and one in a four-space-indented fence.
// checked, err := validateDocsQueryExamples(src, "synthetic.md", 1)
// require.Error(t, err)
// assert.Contains(t, err.Error(), "indented")

func TestDocsQueryExampleCensus_RejectsCurlForm(t *testing.T)
// src has a fenced `curl https://host/api/cost-management/v1/...` line.
// err must contain "curl" and "canonical".

func TestDocsQueryExampleCensus_RejectsListAndBacktickForms(t *testing.T)
// src has fenced `- GET /api/...` and `` `GET /api/...` `` lines.
// err must contain "non-canonical" and the synthetic line number.

func TestDocsQueryExampleCensus_InlineProseIsNotAFencedExample(t *testing.T)
// src has one inline `GET /api/...` outside a fence and one canonical fenced request.
// census := censusDocsAPIExamples(src)
// require.Len(t, census.requests, 1)

func TestDocsQueryExampleCensus_FloorIsEleven(t *testing.T)
// src has two canonical fenced absolute API requests.
// _, err := validateDocsQueryExamples(src, "synthetic.md", minCanonicalAPIExamples)
// require.Error; err must contain "11" and "anti-vacuity".

func TestDocsQueryExampleCensus_ValidAdditionRaisesCount(t *testing.T)
// src has twelve canonical fenced absolute API requests.
// checked, err := validateDocsQueryExamples(src, "synthetic.md", minCanonicalAPIExamples)
// require.NoError; assert.Equal(12, checked).
```

- [ ] **Step 2: Run the tests and verify RED**

Run:

```bash
go test ./internal/api/middleware -run 'TestDocsQueryExampleCensus' -count=1
```

Expected: compile failure because the census/validator interfaces do not exist yet. Add only declarations if needed to turn this into behavioral failures, then rerun and confirm each test fails for its named missing mechanism.

- [ ] **Step 3: Implement the independent census and validator**

Implement in `docs_query_examples_test.go`:

```go
const minCanonicalAPIExamples = 11

type docsCensusRequest struct {
	line      int
	method    string
	path      string
	canonical bool
}

type docsExampleCensus struct {
	requests    []docsCensusRequest
	unsupported []string
}

func censusDocsAPIExamples(src string) docsExampleCensus
func validateDocsQueryExamples(src, displayPath string, minExamples int) (int, error)
```

Implementation requirements:

- Keep `docsFencedBlock` and `parseDocsRequests` strict; do not broaden the canonical parser.
- Scan fences independently, accepting leading whitespace plus list (`-`, `*`, `+`) and blockquote (`>`) container prefixes. Track fence character and length so a closing fence is recognized correctly.
- Within a fence, trim whitespace and container/backtick wrappers for census purposes. Only paths beginning `/api/` count toward the API census.
- Mark a request canonical only when the unwrapped trimmed line is exactly `METHOD /path`. List/backtick wrappers and trailing tokens make it non-canonical but still counted.
- Detect `curl` lines that mention `/api/` and return a named unsupported-form error telling the author to use canonical form or extend the parser intentionally.
- Ignore inline prose outside fenced blocks.
- Require the strict parser's absolute-API count and the census count to agree; every census entry must be canonical. Include line numbers and the word `indented` in divergence messages so an indented-fence mutation names the mechanism.
- Enforce `minExamples` as an anti-vacuity floor after parser/census agreement.
- Preserve the existing query-vocabulary validation and violation messages for canonical requests.

- [ ] **Step 4: Run focused tests and verify GREEN**

Run:

```bash
go test ./internal/api/middleware -run 'TestDocsQuery(FilterExamplesPassGate|ExampleCensus)' -count=1 -v
```

Expected: PASS, including the real 11-example page and all synthetic cases.

- [ ] **Step 5: Mutation-check A and retain logs**

Against the real page, one mutation at a time, restore after each run:

1. Delete nine canonical absolute API examples -> FAIL containing `anti-vacuity` and `11`.
2. Move one canonical example into a four-space-indented admonition fence -> FAIL containing `indented` and its line.
3. Replace one canonical example with a fenced curl form -> FAIL containing `curl` and `canonical`.
4. Add one valid canonical absolute API example -> PASS with checked count 12.

Save logs as `.superpowers/sdd/2026-12-22-guard-sensitivity-1179/task-1-mutation-*.log`.

### Task 2: #1179 B — scheme-relative runbook path ownership and resolution

**Files:**
- Modify: `internal/api/docs_routes_test.go`
- Test: same file

**Interfaces:**
- Consumes: `routeCensus(t)`, `routeShape`, `documentedAPIShape`, and the existing absolute-URL guard.
- Produces: `docsRelativeRequest`, `documentedRelativeRequests(file, src string) []docsRelativeRequest`, `classifyDocsRelativeRequest(method, path string) docsRelativeOwnership`, and `TestDocsOperationsRelativePathsResolveToRegisteredRoutes`.

- [ ] **Step 1: Write the failing tests**

Add:

```go
func TestDocsOperationsRelativePathsResolveToRegisteredRoutes(t *testing.T)
// Reads every docs-site/operations/*.md.
// Fails unless recognized schemeless method/backtick paths >= 11,
// owned ROS recommendation GETs >= 6,
// excluded Koku GETs == 3, excluded internal-tag paths == 2,
// and every owned path resolves to a registered GET shape.

func TestDocsRelativeRequestClassification(t *testing.T)
// Table covering the six ROS paths, three Koku paths, and two internal-tag paths.
// Each returns the expected ownership and a non-empty named reason for exclusions.

func TestDocsRelativeRequest_StatusFailsAgainstParameterizedShape(t *testing.T)
// shapes has only "/api/cost-management/v1/recommendations/openshift/{}".
// GET .../openshift/status is owned and produces a violation containing "no GET route".

func TestDocsRelativeRequest_InlineProseIsNotMatched(t *testing.T)
// "Use GET /api/cost-management/v1/recommendations/openshift here" without backticks.
// documentedRelativeRequests returns zero.
```

- [ ] **Step 2: Run the tests and verify RED**

Run:

```bash
go test ./internal/api -run 'TestDocs(OperationsRelativePathsResolveToRegisteredRoutes|RelativeRequest)' -count=1
```

Expected: compile failure for the new interfaces. Add declarations only if needed, then confirm behavioral failures for an unimplemented matcher/classifier.

- [ ] **Step 3: Implement the matcher, classifier, and independent guard**

Implement:

```go
type docsRelativeOwnership int

const (
	docsRelativeUnclassified docsRelativeOwnership = iota
	docsRelativeROSRecommendation
	docsRelativeKoku
	docsRelativeInternalTags
)

type docsRelativeRequest struct {
	file   string
	line   int
	method string
	path   string
}
```

Requirements:

- Match only backtick-delimited `METHOD /api/...` forms. Do not match bare inline prose or absolute URLs.
- Classify the six ROS recommendation GETs as owned; classify these exact non-ROS paths with named reasons:
  - Koku: `GET /api/cost-management/v1/effective_rates/`, `GET /api/cost-management/v1/user_currency/`, `GET /api/cost-management/v1/exchange_rate/` (query strings allowed).
  - Internal tags: `POST /api/cost-management/v1/internal/tags/sync`, `GET /api/cost-management/v1/internal/tags/status` (query strings allowed).
- Any newly appearing relative path that is not classifiable must fail with `unclassified`, never be silently skipped.
- Count all recognized relative requests before exclusions. Require at least 11 recognized, at least 6 owned, exactly 3 Koku, and exactly 2 internal-tag exclusions.
- Check each owned path through `documentedAPIShape` and the registered GET shapes. Keep this guard and its counters separate from the absolute URL guard.
- Failure text for an unresolved owned path must say `no GET route` and explain that a literal segment is being captured as a path parameter.

- [ ] **Step 4: Run focused tests and verify GREEN**

Run:

```bash
go test ./internal/api -run 'TestDocs(OperationsURLsResolveToRegisteredRoutes|OperationsRelativePathsResolveToRegisteredRoutes|RelativeRequest)' -count=1 -v
```

Expected: PASS; relative guard logs six owned paths checked, absolute guard retains its own count.

- [ ] **Step 5: Mutation-check B and retain logs**

Against the real runbooks, one mutation at a time, restore after each run:

1. Change fleet-summary row to `GET /api/cost-management/v1/recommendations/openshift/status` -> FAIL naming `status`, `no GET route`, and the scale-test file.
2. Change the relative matcher to require `http://` or `https://` -> FAIL with zero/short relative census before exclusions.
3. Remove one Koku exclusion classification -> FAIL with the named `unclassified` path.
4. Add a syntactically valid relative ROS GET -> PASS with owned count 7 (not a hard-coded exact six).

Save logs as `.superpowers/sdd/2026-12-22-guard-sensitivity-1179/task-2-mutation-*.log`.

### Task 3: #1179 E — exact GPU summary fixture counts

**Files:**
- Modify: `internal/api/handlers_gpu_summary_integration_test.go`
- Test: same file

**Interfaces:**
- Consumes: `seedGPUNodesForTimeslicing`, `seedPersistedMIGRows`, `seedGPUSummaryOrgAndClusters`, `setupGPUSummaryEcho`, `makeIdentityHeader`, and `testutil`.
- Produces: `TestGetGPUSummary_OK_JSONStructureAndExactCounts` and `TestGetGPUSummary_MIGPositiveExactCounts`.

- [ ] **Step 1: Rewrite the tautological assertions and add the MIG-positive test**

Rename `TestGetGPUSummary_OK_JSONStructureAndNonNegativeCounts` to `TestGetGPUSummary_OK_JSONStructureAndExactCounts`. Replace the four `>= 0` assertions with exact values and one-sentence comments:

```go
// The T4 digest fixture has no MIG recommendation; a hard-coded zero is ruled out by the MIG-positive sibling.
assert.Equal(t, 0, resp.MIG.Count)
// Three containers share one (cluster, node, NVIDIA T4) triple; container fan-out must not make this 3.
assert.Equal(t, 1, resp.Timeslicing.Count)
// The inventory is one distinct GPU device triple, not three container rows.
assert.Equal(t, 1, resp.TotalGPUsAnalyzed)
// All rows belong to the one seeded cluster.
assert.Equal(t, 1, resp.ClustersWithGPUData)
```

Add `TestGetGPUSummary_MIGPositiveExactCounts`:

- Set up the default org/cluster through `seedGPUSummaryOrgAndClusters(t, pool, testutil.TestOrgID, 1, testutil.TestClusterUUID)`.
- Seed one digest node with `seedGPUNodesForTimeslicing(t, pool, testutil.RecentStart(), "gpu-t4-worker-summary")`.
- Seed one persisted MIG row with `seedPersistedMIGRows(t, pool, testutil.TestOrgID, []string{"gpu-mig-node-a"}, []string{"short"})`.
- GET the summary and assert `(MIG.Count, Timeslicing.Count, TotalGPUsAnalyzed, ClustersWithGPUData) == (1, 1, 2, 1)`.
- Comment that the two device triples are the T4 digest node and the A100 persisted-MIG node; a zeroed or digest-only MIG path fails.

- [ ] **Step 2: Run the tests and verify behavior**

Run:

```bash
go test ./internal/api -run 'TestGetGPUSummary_(OK_JSONStructureAndExactCounts|MIGPositiveExactCounts)$' -count=1 -v
```

Expected: PASS with observed exact values. Before trusting the new assertions, temporarily force `MIG.Count` and `Timeslicing.Count` to zero in `GetGPUSummary`; both tests must fail on the exact-count assertions. Restore and rerun to GREEN.

- [ ] **Step 3: Mutation-check E for fan-out and retain logs**

Temporarily change `tsCount` to `3` in `GetGPUSummary` (simulating container-row fan-out) and run the exact-count test. Expected failure: `expected: 1, actual: 3` for `Timeslicing.Count`. Restore and rerun to GREEN.

Save logs as `.superpowers/sdd/2026-12-22-guard-sensitivity-1179/task-3-mutation-*.log`.

### Task 4: Repository verification and delivery report

**Files:**
- Modify: none beyond Tasks 1–3.
- Scratch: `.superpowers/sdd/2026-12-22-guard-sensitivity-1179/`

- [ ] **Step 1: Run the required package and repository gates**

```bash
go test ./internal/api/... -count=1
make test-short
make lint
```

Expected: PASS with zero failures and zero lint issues. Save logs in the plan workspace.

- [ ] **Step 2: Confirm scope and mutation evidence**

```bash
git status --short
git diff --check
git diff --stat
```

Expected: only the three test files and the untracked plan. No production, docs-site, OpenAPI, deployment, or app-interface changes. Every mutation log has the named failure text.

- [ ] **Step 3: Fresh whole-diff review and completion report**

Dispatch one read-only reviewer against the approved plan and the working-tree diff. Fix Critical/Important findings with RED→GREEN tests; ledger Minor findings. Write `/tmp/opencode/1179-completion-report.md` with verified-versus-asserted labels, exact gate outputs, mutation evidence, and explicit non-claims for CI/IQE/cluster/deployment. Post the report on #1179 without editing the issue body. Do not commit, push, or close without separate authorization.
