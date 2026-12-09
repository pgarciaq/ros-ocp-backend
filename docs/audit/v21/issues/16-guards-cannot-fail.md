---
title: Split into four issues — the docs/API, engine, docsgen and migration/CI guard sweeps (P3)
issue: 1175
labels: bug, correctness, severity/P3, audit
---

## Split

Per the owner's instruction on 2026-12-09, this issue was **split into four** so the four toolchains can be repaired, reviewed and merged independently.

| Replacement | Records | Scope |
|---|---|---|
| **#1179** | 5 | `internal/api` — docs query examples, runbook paths, query-spelling golden, term-family map, GPU summary counts |
| **#1180** | 7 | `internal/engine` — SQL-identifier union, silent-delete shapes, dead-alias selector, zero-compat goal, one-file PVC scan, adoption flag; plus the latent `ResourceNode` arm |
| **#1181** | 6 | `internal/docsgen` — unregistered markers, idempotency, page map, feature-page tables, overlay `area`; plus the `CONTRIBUTING.md` block list |
| **#1182** | 4 | migration lint, `docs-drift` triggers, `000152`'s warning channel, the `migrations/README` narrowing index |

All 22 records moved. Each is claimed exactly once, under the same id, by one of the four replacements — nothing was dropped, merged or re-worded in the move, and the acceptance cases travelled with their record.

This body was narrowed under the split exception in `AGENTS.md`. The full body **as filed** is preserved unchanged at commit `f506e1c1`:

```bash
git -C ~/dev/koku/ros-ocp-backend show f506e1c1:docs/audit/v21/issues/16-guards-cannot-fail.md
```

The split comment on this issue records the reason; the four replacements carry the work.
