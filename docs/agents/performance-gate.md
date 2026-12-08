# Performance gate — the cost line every design carries

Performance and memory footprint are design constraints in the native engine,
not a later audit. Read this before proposing a design or writing code on any
surface below. Prior art, newest first: `docs/performance/ros-ocp-backend-audit-*.md`;
current budgets and knobs: `docs-site/operations/performance-engineering-guide.md`;
review history and the Do-Not-Regress list: `docs-site/operations/performance-reviews.md`.

## The line every proposal carries

    Cost: <metric> <before> → <after>, measured by <command>

or, when the surface has no steady-state cost:

    Cost: none at runtime — <why: test-only | docs-only | build-time>

A proposal without one of those two lines is not ready to review. "Should be
fine" is not a cost line.

## What number matters, per surface

| Surface | The number | How to get it |
|---|---|---|
| `librobne/**`, `internal/engine/**` (recommendation math) | ns/op and allocs/op on the changed path | `go test -C librobne -run '^$' -bench . -benchmem ./...`, `go test ./internal/engine/ -run '^$' -bench . -benchmem` |
| `internal/ingestion/**`, `internal/processor/**` | allocations per row, peak RSS per 1000 containers | `-benchmem`; `docs/performance/profiles/`; the flush thresholds in the guide |
| persist / write paths (`internal/model`, MIG persist) | statements per batch, transaction scope, rows per statement | code read plus `EXPLAIN (ANALYZE, BUFFERS)` on the test DB |
| API reads (`internal/api/**`) | bytes per response, query count (N+1), plan for any new aggregate | `curl -w '%{size_download}'`; `internal/api/json_bench_test.go`; `EXPLAIN (ANALYZE, BUFFERS)` |
| migrations / indexes | write amplification, index count on hot tables | `EXPLAIN (ANALYZE, BUFFERS)` on the write |
| koku-ui | requests per interaction, rows fetched, payload bytes | DevTools count per interaction, not just "the screen is right" |
| tests, tooling, docs, CI | none — say so explicitly | — |

Scale tiers for anything that aggregates: 4K, 10K, 50K workloads
(`.cursor/skills/scale-benchmark/SKILL.md`). Budgets that decide acceptance:
gateway 30 s, heavy-API statement timeout 45 s default / 28 s on SaaS,
`ROS_CSV_MAX_BODY_BYTES` 500 MiB.

## Rules

- **Measure before proposing** an aggregate shape, a new endpoint, or a change
  to a per-row loop. The wrong aggregate shape is invisible until 50K.
- **A measured regression is stated and approved**, not slipped in as "fine" —
  including when it buys correctness. Quantify it, per the AGENTS.md rule.
- **The simplest implementation is not the default.** If the obvious code
  allocates per row, scans once per entity, or fetches a whole period to
  compute a total, say why the alternative was rejected.
- **Never wire a source scan or a per-request computation into startup or a
  hot path** to enforce a contract that belongs in a test.
- **Completion reports carry the number**, verified with the command, or
  labeled "not measured — <next step>". Same bar as a mutation check.

## Deferred on purpose

The full `performance-audit` skill pass runs after the current issue queue.
This gate is not that audit; it keeps the queue from making the audit worse.
