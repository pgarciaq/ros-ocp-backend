# ADR-0063: Centralize migrations in one numbered directory with plugin headers

## Status

Accepted

## Context

Per-plugin migration trees would break golang-migrate's sequential ordering.

## Decision

Single `migrations/` directory; files annotated with `-- plugin: <name>` comments.

## Alternatives Considered

### Per-plugin migration directories
golang-migrate requires global sequential numbering; split directories create ordering conflicts when two plugins ship migrations in the same release.

### Runtime DDL from plugins
Risky in production—no review gate, no rollback scripts, and race conditions during rolling deploys.

### Shared migration file without plugin ownership markers
Blame and rollback scope unclear when a migration touches multiple plugin tables; on-call cannot identify owning team quickly.

## Consequences

Simple migration tooling. Clear ownership via comments. No per-plugin rollback isolation.

## References

- [migrations/README.md](migrations/README.md)

## Amendment (2026-12-08, #1060)

The Decision's "files annotated with `-- plugin: <name>` comments" reads as a
requirement, and it is not one. At head **7 of 233** `.up.sql` files carry the
header, all of them from `000201` onward (the practice starts with
`000201_slo_rollup_store.up.sql`, #644, 2026-09-30), and nothing enforces it: the
migration linter, `make lint`, and the migration tests never look for the
comment. `migrations/README.md` does not mention it either.

What the decision actually established is the shape, not an obligation: one
numbered directory, and a comment naming the plugin when a migration belongs to
one, plus `-- plugin: none (<why>)` for store-only changes. That annotation is
worth keeping where it is used — it is the only ownership signal a reviewer gets
from the file itself — but it is not a precondition for adding a migration, and
the 226 files without it are not defects. Backfilling them would rewrite history
for a comment golang-migrate ignores.

If the header ever becomes load-bearing (per-plugin rollback, ownership routing
in CI), that needs a decision and a lint to go with it; until then the honest
statement is "encouraged and often absent".
