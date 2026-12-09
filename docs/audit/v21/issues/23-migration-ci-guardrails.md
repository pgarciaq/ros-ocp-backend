---
title: Four migration and CI guardrails miss the change they exist for — a schema qualifier with a space, migration-only PRs that skip the drift gate, a RAISE WARNING with no channel, and a narrowing index that omits 000235 (P3)
issue: 1182
labels: bug, correctness, severity/P3, audit
---

## What happens

Two lint/workflow guards and two pieces of operator-facing migration guidance. The first is a live escape in a shell pattern; the rest are gaps between what the runbooks promise and what the tooling does.

**A. The large-table index lint requires the schema dot to be adjacent.**

`scripts/lint-migrations.sh:50` builds `pattern="ON[[:space:]]+(ONLY[[:space:]]+)?(\"?[A-Z_][A-Z0-9_]*\"?\.)?\"?${table^^}\"?([^A-Z0-9_]|$)"`. There is no space class around the dot, so `CREATE INDEX … ON public . "node_recommendations"` exits 0 while removing the spaces exits 1 (`V21-LEG5-MISC-01-S37`, P3, executed). PostgreSQL accepts the spaced form; the lint does not. `#1033` fixed the dead quoted branch in this same pattern — the whitespace hole beside it survived that fix.

**B. `docs-drift` and `docs` do not run on migration-only changes.**

`.github/workflows/docs-drift.yml:5-23` lists push and pull-request paths that do not include `migrations/`, and `docs.yml:4-21` excludes them too. A migration that takes a number reserved by a Draft document therefore never runs the gate that reports the collision (`V21-LEG5-MISC-02-S37`, P3). The drift check reads `migrations/`; nothing triggers it when only `migrations/` changes.

**C. `000152`'s `RAISE WARNING` reaches only the server log.**

`migrations/000152_normalize_workload_type_lowercase.up.sql:47-54` raises a warning when large tables must be pre-normalised. golang-migrate's postgres driver installs no notice handler, and `lib/pq` discards `NoticeResponse` without one (`conn.go:1125-1126`), while `cmd/db.go:75-83` prints only `m.Up()`'s error. The runbook's "watch for the migration's warning" step watches a channel that cannot show it — the very silence the `DO` block was added to break (`V21-LEG1-S22-01`, P3, `#1077`).

**D. The narrowing index omits `000235`, and the coverage pointer names one test file.**

`migrations/README.md:319-330` enumerates the narrowing down-migrations by shape and does not list `000235_widen_term_window_days`, whose **down** re-narrows the `window_days` CHECK to 90 and is therefore in scope for the `#846` policy. The section's coverage pointer names only `internal/engine/migration_down_populated_test.go`; `000235` is covered in `internal/engine/migration_term_window_days_1146_test.go` and `internal/api/handlers_terms_integration_test.go` (`V21-LEG1-S22-03`, P3).

## Why

Review mechanism 2 and 10: **the guard, or the instruction, is not the outcome.** `A` is a pattern that matches less than the SQL grammar; `B` is a trigger list that excludes the directory the check reads; `C` is an operator instruction that depends on a channel the driver does not provide; `D` is an index that is one migration behind its own section.

P3 throughout: no migration currently in the tree is unsafe because of these. The cost is that the next large-table index written with spaces, or the next migration number collision, ships with a green CI — and `C` is worse than green, because an operator is told to watch something and sees silence either way.

This is the migration/CI fourth of the guard sweep; #1175 was split on 2026-12-09.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-MISC-01-S37` | P3 | `scripts/lint-migrations.sh:38-55` | schema dot must be adjacent |
| `V21-LEG5-MISC-02-S37` | P3 | `.github/workflows/docs-drift.yml:5-23`, `docs.yml:4-21` | migration-only change skips the drift gate |
| `V21-LEG1-S22-01` | P3 | `migrations/000152_normalize_workload_type_lowercase.up.sql:47-54` | `RAISE WARNING` has no channel in `rosocp db migrate up` |
| `V21-LEG1-S22-03` | P3 | `migrations/README.md:319-330` | index omits `000235`; coverage pointer names one file |

## Acceptance cases

- [ ] `V21-LEG5-MISC-01-S37` — the spaced form exits non-zero. Add a case for each accepted spelling (`public."t"`, `"public"."t"`, spaces around the dot) rather than one sample.
- [ ] `V21-LEG5-MISC-02-S37` — a PR that touches only `migrations/` runs the drift check, and a reserved-number collision fails it.
- [ ] `V21-LEG1-S22-01` — the warning reaches the operator's terminal. Three acceptable repairs: install a notice handler in `cmd/db.go`, have the migration write a row the command reads, or change the runbook to `psql` + log. Any one; the current pair is not a channel.
- [ ] `V21-LEG1-S22-03` — `000235` is listed under the narrowing shapes, and the coverage pointer names every test file that covers a listed migration.

## How to prove closure

```bash
./scripts/lint-migrations.sh migrations/000152_normalize_workload_type_lowercase.up.sql
# plus a fixture with a spaced qualifier, which must fail
go test ./internal/engine/ -run 'Narrowing|Migration' -count=1
go test ./internal/api/ -run 'Terms' -count=1
make docs-drift docs-lint
```

`S22-01` needs an end-to-end check, not a unit test: run `rosocp db migrate up` against a database with a pre-lowercase large table and confirm the warning text appears in the command's own output. That observation is the acceptance.

## Cost

`Cost: none at runtime`. `A` widens a shell pattern; `B` adds a path to two workflow triggers (one extra CI run per migration-only PR); `C` is one notice handler or a runbook paragraph; `D` is a Markdown row.

`B` is the only one with a CI cost: `docs-drift` on `migrations/**` adds a job to every migration PR. It is a short job, but name it in the commit — workflow-trigger changes are exactly what surprises a reviewer later.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 2 (*a guard that cannot fail*) and mechanism 10 (*the runbook is executable and it executes wrong*).
- Records: `docs/audit/v21/findings/leg1/S22.jsonl`; `leg5/misc.jsonl`.
- Predecessors to cite, not reopen: `#1033` (the quoted branch that was dead in the same pattern), `#1077` (the large-table warning this makes reachable), `#846` (the narrowing-down policy `S22-03` indexes), `#1146` (the term-window CHECK `000235` widens).
- Split from: **#1175** (2026-12-09); siblings are the `internal/api` docs guards, the engine guards and the docsgen guards.
