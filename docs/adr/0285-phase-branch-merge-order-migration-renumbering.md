# ADR-0285: Phase branch merge order and migration renumbering

## Status

Accepted

## Phase

4–6

## Context

Multiple developers work on different phases concurrently. Migrations have sequential numbers enforced by golang-migrate. Merging phases out of order causes migration number collisions and broken deploy ordering.

COST-5691 tracks the migration dependency graph across phases.

## Decision

Sequential phase merges (phase0 → main, then phase1 → main, etc.). Migration renumbering at merge time: phase branch uses temporary high numbers; PR to main renumbers to next available. Tooling: `scripts/renumber-migrations.sh`.

## Alternatives Considered

### Timestamp-based migrations

golang-migrate does not support well.

### Big-bang merge of all phases

Conflict hell and untestable intermediate states.

### Independent migration sequences per phase

Breaks golang-migrate ordering guarantees.

## Consequences

- Merge order is strict (no out-of-order phase merges).
- Renumbering creates commit churn but ensures clean sequential history on main.
- Feature branches must rebase after upstream phase merges.

## Related Decisions

- [ADR-0063](0063-centralized-migrations-with-plugin-headers.md): Centralized migrations.
- [ADR-0236](0236-large-table-index-strategy-concurrently-pre-step.md): Large-table index strategy.
- [ADR-0137](0137-migration-lint-concurrently-template.md): Migration lint.

## References

- [migrations/README.md](../../migrations/README.md) — numbering and merge-order rules ([ADR-0063](0063-centralized-migrations-with-plugin-headers.md))
- [migrations/](../../migrations/)

## Amendment (2026-12-08, #1060)

The Decision names "Tooling: `scripts/renumber-migrations.sh`", and that script
does not exist — it never has (`git ls-files | grep -i renumber` returns this ADR
and nothing else). An accepted decision that describes a recurring procedure must
say how the procedure is actually done, so this records it.

**Renumbering at merge time is manual.** The steps, which are the ones the merge
itself has always used:

1. Take the next free number on the target branch:
   `ls migrations/*.up.sql | tail -1` and add one, keeping six digits.
2. Rename the pair together — the `.up.sql` and `.down.sql` must stay on the same
   number or golang-migrate refuses the directory.
3. Update every reference to the old number: the ADR or plan that introduced it,
   `CHANGELOG.md`, and any comment in the SQL that names its own file.
4. Re-run `make lint` and the migration tests
   (`internal/engine/migration_*_test.go`), which catch ordering and duplicate
   numbers.

**Why no script.** Renumbering happens a few times per phase cycle, on branches
whose migration count is small; a script would need to rewrite cross-references in
Markdown and SQL to be worth invoking, and getting that wrong is worse than the
manual edit. If merge-time renumbering becomes routine again, a script plus a
fixture-tree test is the right shape — that is a new decision, not a
reinterpretation of this one.
