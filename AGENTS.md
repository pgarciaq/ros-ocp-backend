# AGENTS.md — ros-ocp-backend

Go API + processor for OpenShift rightsizing recommendations (ROS).
This is **not** koku, **not** koku-ui-ros, and **not** koku-metrics-operator.

`CLAUDE.md` is `@AGENTS.md` — do not maintain a second body.

If a Cursor stub and this file disagree, the **stricter** rule wins.
OpenCode and Codex do **not** auto-load `.cursor/rules` — follow [Read when](#read-when).

`docs/agents/` is internal agent guidance. It is not a docs-site pair.

## Must follow

**Auth.** ROS API tests use `x-rh-identity` (base64 JSON), not Keycloak Bearer tokens.

```bash
IDENTITY=$(echo -n '{"identity":{"account_number":"10001","org_id":"1234567","type":"User","user":{"username":"admin","email":"admin@example.com","is_org_admin":true}},"entitlements":{"cost_management":{"is_entitled":true}}}' | base64 -w0)
curl -H "x-rh-identity: $IDENTITY" http://localhost:8080/api/...
```

Do not debug `unauthorized_client` or hunt client secrets for API calls.

**Source of truth — open the file; do not copy catalogs into this hub.**

| Need | Read |
|------|------|
| Which production plugins exist / are in a binary | `internal/plugins/import_*.go` blank imports (one per plugin) + `KnownPlugins` in `internal/plugin/catalog.go`; `rosocp plugins` reports a built binary's `compiled_in` / `unavailable` sets; example plugin is excluded on purpose |
| HTTP routes | `internal/api` server wiring |
| Plugin design | `docs-site/architecture/plugin-architecture.md` |
| List/pagination helpers | `internal/api` listoptions |
| Business hours product contract | `docs-site/features/business-hours.md` and `docs/adr/` (ADR-0036). One line: dual **digests**, all-hours **persisted recs**, Peak hours is GET-time **detail** nest. Do not restate the matrix here. |
| Public docs contracts | `docs-site/` (not `README.md`, not registry error strings) |

**Incremental-only plugin sets (#1239).** Build sets and env sets only ever **gain** plugins. Rollback and disaster-recovery restore require a **compatible build AND env set** — either can shrink effective membership (an older/smaller image or a narrower allowlist). Decremental support (orphan adoption) is [#1260](https://github.com/pgarciaq/ros-ocp-backend/issues/1260), deferred, not part of #1239. Build interface: `make build PLUGINS=...` / `PLUGIN_TAGS=` and the Dockerfile `PLUGIN_TAGS` arg; a per-plugin tag without the `ros_plugins_minimal` base builds the whole catalog. The Makefile docs targets reject a tag-bearing `GOFLAGS` because `cmd/docsgen` would otherwise render a partial matrix.

**GitHub issues.** Never overwrite the issue body. Put lock/implementation notes in comments. Do not file grab-bag issues. The one exception: on explicit owner instruction, a body may be narrowed when its content moves to a linked issue (e.g. a split) — record the move in the body and a comment so history stays traceable.
**Completion reports (lesson from the #735–#737 audit, 2026-11-01).** When closing an implemented issue, the properly-implement-feature completion-report table posts **with** the close — a bare commit-reference close is not the report, and the per-issue cadence does not waive it. In the table, distinguish **verified from asserted**: any claim without a command's output, a file read, or a live observation behind it is labeled "asserted, not verified" with the next verification step named. The audit found both failure modes live: three closes without tables, and one CI claim ("runs on merge requests") that survived review until the owner questioned it — verification turned out to be a two-minute clone of the CI include's source.
**IQE coverage.** An implemented issue whose change touches IQE-testable surface (gateway-served API responses, RBAC scoping, processor data outcomes, UI flows) either lands IQE tests in the owning plugin repo in the same change, or records the deferred gap on the tracking issue. The question is coverage, not whether existing IQE suites still pass; in-repo tests mock the RBAC integration and the gateway — only IQE exercises them live (#911 is the drift this rule prevents). Runbook: [docs/testing/iqe-local-without-nexus.md](docs/testing/iqe-local-without-nexus.md).
**Issue framing.** File questions, not scopes: when an issue's content depends on an investigation living elsewhere (spike, child-0, recon), file the investigation with close criteria — not a work issue presupposing the outcome. A tracker whose unknowns dissolve must close with honor (#589: serving-layer "work" evaporated when child-0 found no code branch needed), not linger as scope.

**Git.** Push to the fork (`github.com/pgarciaq/ros-ocp-backend`) whatever the remote is named — `origin` here is upstream and read-only. Never commit secrets.

**Fork strategy (2026-10-12, owner-stated).** The `pgarciaq/ros-ocp-backend`
fork will replace upstream soon; Engineering colleagues review fork changes
since inception (Mar 2026). Same for the iqe-ros-ocp-plugin fork. Do not open
upstream PRs for ros-ocp-backend or iqe-ros-ocp-plugin without explicit
instruction. Downstream PRs still go to: koku (tag sync, effective rates,
reship, engine-enhancing optionals), koku-ui (recommendation display), nise
(optional, keep the fake-data tool working), iqe-cost-management-plugin,
costmgmt-api-cheatsheet. Operator future: koku-metrics-operator soft-splits
into costmanagement-metrics-operator (koku queries) and
resourceoptimization-operator / robne-operator (ROS queries) generated from
one repo via build parameter — our restart/pressure queries belong to the
robne side. cost-onprem-chart is deprecated upstream, replaced by
koku-service-operator (`~/dev/koku/koku-service-operator`): port chart fixes
there, do not invest further in the chart.

**Approval gate.** Propose the diff or plan first and wait for review. Do not commit or push without explicit instruction for that change — approval of an approach ("OK", "looks good") is not approval to ship it. Skill-directed commits (e.g. properly-implement-feature step 3.5) also wait for a go-ahead.
**Scope.** An instruction without a repo qualifier (`commit and push`) covers every repository holding your changes — confirm scope explicitly rather than assuming ros-ocp-backend-only.
**Units in API responses.** Serve the stored integer unit — CPU in millicores, memory and storage in bytes, counts and durations in their stored integer — and let the consumer convert for display. A display-unit field (`*_cores`, `*_gib`) is allowed only *beside* the exact stored-unit field it derives from (`total_restore_size_bytes` + `total_restore_size_gib`), never instead of it. `internal/api/served_units_test.go` fails on a new `*_cores` field without an allowlist entry carrying its justification; #1224 is the case that produced the rule (a `millicores / 1000` served as `cpu_cores_freed` turned a 999 mC saving into zero).

**Images.** Unique tags (`feature-$(date -u +%Y%m%d%H%M)`). `imagePullPolicy: IfNotPresent` will keep a stale image if you reuse a tag. Check build-host and node arch (`uname -m`, `oc get nodes … architecture`) before `--platform`. SNO does not imply aarch64.

**CGO.** Processor/`rosocp` builds with `CGO_ENABLED=1` (`confluent-kafka-go`). `make robne` is the blessed `CGO_ENABLED=0` binary.

**On-prem vs SaaS.** `oc` / unique tags / sshuttle / `docs/agents/sno-cluster-operations.md` are **on-prem** (SNO, `cost-onprem-*`). SaaS is Clowder/ephemeral — do not apply the sno runbook there. API, engine, plugins, and docs-site rules apply to both.

**Docs trees.** `docs-site/` = public facts; `docs/` = internal. Do not clobber one with the other. Class A pages need `> **Last verified:** YYYY-MM-DD`. Run `make docs-lint docs-drift`. Two site pages are **derived**: `docs-site/contributing.md` from `CONTRIBUTING.md` and `docs-site/changelog.md` from `CHANGELOG.md` — edit the root source, run `make docs-generate`, and commit the regenerated page. PDF books are **generated nav**, not a second copy: `scripts/docs_pdf_nav.py` derives one book per top-level `mkdocs.yml` section, and `make docs-pdf-nav-check` fails when a nav page is missing or a section has no pinned slug — mkdocs only warns, which is how pages quietly dropped out of the books (#383). Books publish as assets of the rolling `docs-pdf` release (`.github/workflows/docs-pdf.yml`); never commit a PDF. `make docs-check-generated` is the only gate that catches a stale derived page (it is not part of `docs-lint`/`docs-drift`); skip it and the miss surfaces in the `Documentation` workflow instead (#872).

**Cluster (on-prem).** If `oc login` / `oc whoami` fails, stop and ask the user for VPN/sshuttle — do not retry around it. Never `kubectl logs --follow`, `oc logs -f`, or `tail -f` unless the user asked. Rebuild, unique-tag, push, and wait for rollout **before** cluster E2E. Local Go check is `make test-short`; `make test` is the full testcontainers suite. Chart pytest (`run-pytest.sh`) is not in this repository.

**Metrics, not log timestamps.** Processor: `rosocp_pipeline_phase_duration_seconds`, `rosocp_recommendation_duration_seconds`, `rosocp_db_query_duration_seconds` on the metrics port.

## Verify before acting

* **Second source.** Cross-check every source-of-truth claim against one independent location.
* **Caller check.** No dead/buggy-helper claim without a usage grep.
* **Recon before design lock.** Before locking a design in an issue comment, read the exact regions to be changed (bodies, not signatures), nearby comments for locked decisions, and whatever pins the output shape (goldens, seed/contract tests) — premise conflicts live there. Required only when the change touches contracts, outputs, or persistence; pure-internal refactors don't need the ceremony.
* **Convention survey.** Before touching shared config (workflows, lint, Makefile), read how sibling files do it — e.g. most workflows trigger on `main` + `pgarciaq-rosocp-superpowers-*`; the main-only exceptions are CodeQL, govulncheck, openapi-changelog-check, and adr-reminder — a phase-branch PR skips those gates.
* **Mechanics over memory.** Verify tool/build behavior with a command (`go.mod ≠ linked`; `ListAPIOptions` is the pagination choke point).
* **Severity bar.** P2 needs demonstrated user impact; `security` needs confidentiality/integrity impact, not auth-path proximity.
* **Mutation-check regression tests.** A new test must fail pre-fix (stash the fix and run it) **for the right reason**: read the failure message — it must name the bug mechanism, not an incidental property. Vary fixtures so incidental properties can't green it — same-value collisions over distinct values, fan-out-sensitive `SUM`s over `MAX`/`DISTINCT`-masked columns, lexicographic-order independence. Full procedure: [docs/agents/adversarial-fixtures.md](docs/agents/adversarial-fixtures.md).
* **Pre-commit review on risky patches.** Tenant isolation, auth/RBAC, migrations: before merge, a reviewer answers "how could these tests pass while the bug lives?" Post-merge commentary is the fallback, not the process.
* **Scope to the demonstrated case.** Solve the specified problem; park generalizations as deferred items with their own justification. No global caps, rewrites, or drive-by refactors without a demonstrated need.
* **Flag spec conflicts before implementing.** If the issue's letter fights repo conventions or cost (trigger blast radius, breaking error codes), surface the trade-off and get a decision — don't silently ship the expensive reading. API error-semantics changes additionally need UI/IQE coordination and contract-test coverage.
* **Design for all sites, verify the callee.** When N sites share a need, the mechanism must cover all N — never descope half the problem to fit the first design. For every swallowed error, check the called function's failure semantics empirically (partial results? phantom values?). Walk the downstream fan-out before finalizing (vendor copies, CLI behavior, CI checks, existing tests on old behavior). Specify acceptance as files + cases + explicit non-goals.
* **Show your work on judgment calls.** State confidence and what evidence would change it (severity calls, implement-vs-accept-risk, scope cuts). Steel-man the strongest objection to your own proposal before presenting it — if a reviewer could refute it with one grep, find that grep first.
* **Accuracy/speed/space trade-offs need a green light.** Never trade accuracy for speed or disk usage on your own — no preset thresholds exist. When such a trade is available, quantify it ("we can make X Y% faster at Z% less accuracy"), propose it, and wait for explicit approval of the design. Correctness-breaking changes are flagged separately no matter how small the error bar.
* **Every design carries a cost line.** Name what the change does to CPU, allocations, response bytes or peak memory *before* writing code — `Cost: <metric> before → after, measured by <command>`, or `Cost: none at runtime` with the reason. A measured regression is quantified and needs a green light even when it buys correctness. Prior art and the per-surface detail: [docs/agents/performance-gate.md](docs/agents/performance-gate.md).
* **Lock scope early, mechanism late.** Problem, scope boundaries, acceptance, and constraints lock in discussion. Mechanism details (helper-vs-inline, exact edge-input semantics, label sets, test placement) are hypotheses until implementation touches code — the implementation comment must confirm or correct each one with rationale. Reproduce exact failure signatures (not log similarity) before locking a P2-bug root cause.
* **Read the matcher, not the layer you touched.** Renaming or re-pointing
  anything another service matches on (source names, cluster IDs, labels,
  CSV column keys): locate the consuming service's comparison code and read
  it *before* the change — verifying your own layer's params is not
  verification. The KMO source-rename stall (#692) shipped because the
  defaulting logic (`SourceName` defaults to ClusterID) sat two files away
  from everything I read. After the change, check the consumer's status/
  error surface within one cycle — a mismatch announces itself there before
  data loss compounds.

## Convergence budget (anti-rabbit-hole)

Applies to planning, research, review, and documentation work. The goal is a
decision-ready artifact, not an exhaustive one.

- **One draft, one review.** Produce one complete draft and at most one
  self-review. Further audit or review passes require explicit user approval.
- **Size budget.** The default plan budget is 150–250 lines. A plan spanning
  multiple subsystems or repositories may use up to ~500 lines when that
  larger budget is stated before drafting. Over ~500 lines: stop and ask
  whether to split the plan or move detail into execution. Never transcribe
  full function bodies, SQL bodies, or command-by-command runbooks into a
  plan.
- **Findings are not scope.** Classify review and subagent findings as
  blocker, decision-needed, execution-detail, or optional. Only blocker and
  decision-needed findings may change the current artifact. Park the rest in
  a named deferred file and report it.
- **Scope-expansion stop.** Stop and ask before adding a subsystem,
  repository, migration, deployment step, or generated artifact that was not
  in the approved outline.
- **Checkpoint.** After roughly 25 substantive tool calls, or when the
  artifact doubles in size, stop and report progress, remaining value, and
  the smallest shippable result. Do not run multi-hour autonomous polish
  loops.
- **Done means** enough to decide or implement. Remaining mechanism detail
  is execution work, not a reason to keep expanding the artifact.

## Commands

Versions: see `go.mod` and the Dockerfile. Do not pin copies here.

```bash
make test-short   # unit tests only (skips Docker/testcontainers)
make test         # full suite including Postgres integration (~30m; RACE=1 for race detector)
                   # needs container headroom: the testutil guard fails fast if the
                   # kernel keyring budget is exhausted (leaked testcontainers
                   # containers under rootless podman — see #902)
make test-reclaim # remove leaked testcontainers containers — run before make test;
                   # the guard also fast-fails on the podman lock pool (#1259)
make lint
make build        # rosocp, CGO_ENABLED=1
make robne        # CGO_ENABLED=0 CLI
make docs-lint docs-drift docs-sync-check
make docs-check-generated   # after editing CHANGELOG.md / CONTRIBUTING.md (derived site pages)
make docs-pdf-nav-check     # book nav coverage: every mkdocs.yml nav page reaches a PDF book
```

## Layout

```
cmd/                 # robne CLI
internal/api/        # HTTP handlers
internal/engine/     # recommendation math
internal/ingestion/  # CSV + digest upserts
internal/plugins/    # production plugin packages
internal/services/   # processor orchestration
librobne/            # CGO-free recommendation library
migrations/          # SQL migrations
docs-site/           # public MkDocs
docs/                # internal docs (includes docs/agents/)
```

## Read when

When the task matches, **read the file before acting**.

| When you… | Read |
|-----------|------|
| Recon a shared parameter, response shape, or error class across surfaces | [docs/agents/api-contract-recon.md](docs/agents/api-contract-recon.md) |
| Change an API surface (route, query key, response shape, error contract) | `~/dev/koku/costmgmt-api-cheatsheet` — the `.adoc` prose/examples **and** the `bruno/` requests are part of the change, not follow-up; rebuild HTML/PDF with `make` |
| Ingest / `INSERT … ON CONFLICT` | [docs/agents/db-upsert-safety.md](docs/agents/db-upsert-safety.md) |
| Writing regression tests | [docs/agents/adversarial-fixtures.md](docs/agents/adversarial-fixtures.md) |
| Design or review anything on the engine, ingest, persist or API-read path | [docs/agents/performance-gate.md](docs/agents/performance-gate.md) — the cost line, the number each surface answers to, the 4K/10K/50K tiers |
| Implementing features/fixes (completion report) | [docs/agents/cross-repo-contracts.md](docs/agents/cross-repo-contracts.md) |
| Edit `docs/` or `docs-site/` | [docs/agents/docs-site-sync.md](docs/agents/docs-site-sync.md) |
| On-prem lab cluster (`oc` / SNO / image deploy / pprof) | [docs/agents/sno-cluster-operations.md](docs/agents/sno-cluster-operations.md) |
| HCP lab ops (HyperShift deploy, lab DNS, MCO drains, operator images) | [docs/agents/hcp-lab-operations.md](docs/agents/hcp-lab-operations.md) |
| List SQL / indexes | [.cursor/skills/query-performance-review/SKILL.md](.cursor/skills/query-performance-review/SKILL.md) |
| Cluster-scale benchmarks | [.cursor/skills/scale-benchmark/SKILL.md](.cursor/skills/scale-benchmark/SKILL.md) |
| Server vs robne CLI parity validation | [.cursor/skills/server-robne-parity/SKILL.md](.cursor/skills/server-robne-parity/SKILL.md) |
| Cut, verify, or inspect a robne release | [.opencode/skills/cut-robne-cli-release/SKILL.md](.opencode/skills/cut-robne-cli-release/SKILL.md) — `make robne-release-preflight` prints the verdict (`cut` / `skip` / `stop`); `make robne-release-verify TAG=…` proves the tag published |
| Humans / DCO / Last verified / phase bump | [CONTRIBUTING.md](CONTRIBUTING.md) |
| Cluster E2E pytest (until the chart harness is replaced) | [docs-site/testing/validating-native-engine.md](docs-site/testing/validating-native-engine.md) |
| Local IQE test setup without Nexus | [docs/testing/iqe-local-without-nexus.md](docs/testing/iqe-local-without-nexus.md) |
| BH product contract | [docs-site/features/business-hours.md](docs-site/features/business-hours.md) |
| Design rationale | [docs/adr/](docs/adr/) |
| Cross-repo / consumer / SaaS-vs-on-prem questions (who calls this API? what does RBAC grant? which topology?) | `~/dev/koku/AGENTS.md` (ecosystem hub — read before analyzing auth, API consumers, or deployment-sensitive behavior) |
