---
title: The plugin teaching path outlived the IngestResult change — the scaffolder, the architecture page and the hook comments all still publish []MetricRow (P2)
issue: 1168
labels: bug, documentation, correctness, severity/P2, audit
---

## What happens

The hook interface changed to `IngestResult{Rows, Coverage}`. Every production plugin was updated. **Everything whose job is to teach the interface was not**, so the documented authoring path produces code that does not compile.

**1. The scaffolder emits the retired signature.** `make new-plugin NAME=x TRAITS=csv` prints `IngestCSV(...) ([]ingestion.MetricRow, error)` and `AfterIngest(..., rows []ingestion.MetricRow, ...)` (`cmd/newplugin/template.go:161,189`), then emits `_ plugin.CSVIngestor = (*X)(nil)` / `_ plugin.IngestHook = (*X)(nil)` into the generated package's plugin_test.go (`cmd/newplugin/template.go:307-325`). A method returning `[]MetricRow` cannot satisfy an interface requiring `(IngestResult, error)`, so **the scaffolded package does not compile** — `V21-LEG2-S38-04`, **P2**, verified by running the generator:

  ```
  vet: internal/plugins/probeplugin/plugin_test.go:16:32: cannot use (*ProbepluginPlugin)(nil)
  as plugin.CSVIngestor value: does not implement plugin.CSVIngestor (wrong type for method IngestCSV)
    have IngestCSV(...) ([]ingestion.MetricRow, error)
    want IngestCSV(...) (plugin.IngestResult, error)
  ```

  Note the probe: `go build` **passes**, because the assertion is in the test file. `go vet`/`go test` fail. A reviewer who checks only the build will report this closed.

**2. The architecture page publishes the same retired contract.** `docs-site/architecture/plugin-architecture.md:165,172` still lists `AfterIngest(..., rows []ingestion.MetricRow, ...)`, and `:35,48,215` state as confirmed that hooks "receive `[]MetricRow`". The sibling page `docs-site/architecture/plugin-traits.md:55-66` correctly describes `IngestResult{Rows, Coverage}` — **the repo states the same interface two contradictory ways** (`V21-LEG2-S23-05`, **P2**). An author who follows the architecture page gets no rows on the production container path, silently, because `internal/services/parallel_ingest.go:474` hands hooks `IngestResult{Coverage: ...}` only.

**3. The doc comment promises an invariant most ingestors violate.** `internal/plugin/plugin.go:81-92` says "Exactly one channel is populated by the production ingestors". Eight production plugins implement `IngestCSV`; **seven** return `plugin.IngestResult{}` with **neither** channel on success (`internal/plugins/cluster-quota/plugin.go:41`, `internal/plugins/hcp/plugin.go:88`, `internal/plugins/namespace/plugin.go:97`, `internal/plugins/pvc/plugin.go:83`, `internal/plugins/slo/plugin.go:61`, `internal/plugins/snapshot/plugin.go:73`, `internal/plugins/vm/plugin.go:88`), and only `ContainerPlugin` populates `Coverage` (`internal/plugins/container/plugin.go:76-78`). The remaining four registered plugins (`gpu`, `node`, `kruize`, `quota`) do not implement `IngestCSV` at all. A hook written to the documented guarantee treats a fully successful ingest as a bug (`V21-LEG2-S23-02`).

**4. A test models a dispatch shape production no longer has.** `internal/plugins/disabled_plugin_integration_test.go:95` keeps the `Rows==0 && Coverage==0` gate #1083 removed, and `:139` credits the disabled "GPU IngestHook" for absent digests — a hook that returns before any write on every production ingest (`V21-LEG2-S23-03`).

**5. The plugin reference credits hooks that can never write.** `docs-site/plugin-reference/gpu.md:26`, `docs-site/plugin-reference/node.md:24` and `docs-site/plugin-reference/index.md:97,101,103` name the gpu/node `AfterIngest` hooks as the digest writers; both return nil when `Rows` is empty, which is every production ingest. The streaming pipeline writes them (`V21-LEG2-S23-01`).

## Why

A signature change needs a "who teaches this?" sweep, exactly like a route rename needs a cheatsheet sweep. None of these artifacts is compiled or executed against the new interface: the scaffolder is run by hand, the test compiles because the *test's helper* kept the old gate, and the docs are prose. The one guard that exists (`internal/plugins/plugin_docs_test.go`) pins `docs-site/operations/configuration.md` only.

## Where

| Finding | Sev | Site | What still teaches the retired shape |
|---|---|---|---|
| `V21-LEG2-S38-04` | P2 | `cmd/newplugin/template.go:161,189,307-325` | scaffolder emits `[]MetricRow` and asserts the interface it then fails |
| `V21-LEG2-S23-05` | P2 | `docs-site/architecture/plugin-architecture.md:165,172,215` | publishes `AfterIngest(..., []MetricRow, ...)` as confirmed |
| `V21-LEG2-S23-02` | P3 | `internal/plugin/plugin.go:81-92` | "exactly one channel" is false for 7 of 12 ingestors |
| `V21-LEG2-S23-03` | P3 | `internal/plugins/disabled_plugin_integration_test.go:89-139` | keeps the retired row gate and credits a hook that cannot run |
| `V21-LEG2-S23-01` | P3 | `docs-site/plugin-reference/gpu.md:26`, `docs-site/plugin-reference/node.md:24`, `docs-site/plugin-reference/index.md:97-103` | credits hooks with digest writes the pipeline performs |

## Acceptance cases

- [ ] `V21-LEG2-S38-04` — a scaffold with `TRAITS=csv` passes `go vet`. Prove it by running the generator, not by reading it. It writes into the repo tree, so run it in a throwaway worktree:

  ```bash
  git worktree add /tmp/opencode/scaffold-probe HEAD
  cd /tmp/opencode/scaffold-probe
  make new-plugin NAME=probeplugin TRAITS=csv
  go vet ./internal/plugins/probeplugin/                            # must pass
  grep -c 'IngestResult' internal/plugins/probeplugin/plugin.go     # must be non-zero
  ```

  Use `go vet` or `go test`, **not `go build`**: the interface assertion is emitted into the generated package's test file, so `go build` passes today — and would pass after a regression too. The name must match `[a-z][a-z0-9-]*` (`probe_plugin` is rejected).
- [ ] `V21-LEG2-S23-05` — no page in `docs-site/` shows `AfterIngest` with `[]MetricRow`; the architecture page and `docs-site/architecture/plugin-traits.md` agree.
- [ ] `V21-LEG2-S23-02` — the doc comment describes what the twelve registered ingestors actually return (an empty `IngestResult` is normal).
- [ ] `V21-LEG2-S23-03` — the test dispatches the way `DispatchCSV`/`parallel_ingest` do, and its comment attributes the absent GPU digests to the pipeline gate, not to the hook.
- [ ] `V21-LEG2-S23-01` — the plugin reference names the streaming pipeline as the writer, or states the hook is a no-op.

## How to prove closure

```bash
go test ./internal/plugin/... ./internal/plugins/... -count=1
make docs-lint docs-drift
make test-short
```

The guard that would have caught items 1, 2 and 5 does not exist: `internal/plugins/plugin_docs_test.go` pins one page. Adding a docsgen or golden check that joins the `IngestHook` signature in `internal/plugin/plugin.go` to every page that prints an `AfterIngest` signature is the structural fix — it closes this class, not just this instance.

## Cost

`Cost: none at runtime` — generator template, doc comments and docs pages. The generated plugin's behaviour is unchanged; it simply compiles.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 8.
- Records: `docs/audit/v21/findings/leg2/S38.jsonl`, `docs/audit/v21/findings/leg2/S23.jsonl`.
- Predecessors: #1083 (removed the row gate from production), #1005 (batch path parity). Neither swept the teaching path.
