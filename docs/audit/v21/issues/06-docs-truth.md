---
title: docs — ADR-0322 states two statuses, the ADR index table stops at 0359, and the upgrade runbook always prints MISMATCH
issue: 1165
labels: bug, documentation, severity/P2, audit
---

> **Correction (2026-12-09):** this issue was filed with a third item claiming
> `make docs-check-generated` fails at the reviewed pin. It does not — the gate
> passes, and the claim counted `README.md` as a numbered ADR. The item is
> withdrawn and replaced by the narrower table drift below; see the issue
> comment for the commands and the record `V21-LEG7-S30-02`.

## What happens

Two docs surfaces assert something the repository does not say, and one of them is an executable runbook step that reports a failure that is not happening.

**1. ADR-0322 says Accepted and Superseded in the same file.** The Status heading reads `Accepted — supersedes ADR-0104 and ADR-0262…`, and the paragraph immediately below it reads `Superseded (2026-08-11) — validation-first hard cutover replaced the dual-write window`. `docs/adr/README.md:329` also ends in `Accepted`, naming no successor (`V21-LEG2-S32-01`, **P2**). The index is the one field a reader or an agent scans, and it reports a never-shipped dual-write mode as the live Kruize/robne migration decision. ADR-0243 in the same diff shows the convention that was skipped: supersession stated in the Status heading, not appended under it.

**2. The upgrade runbook always reports MISMATCH.** Step 5 derives the head migration as `000235` — the six-digit filename prefix — and compares it with `schema_migrations.version`, which golang-migrate stores as an integer `235`. On a correctly migrated database the string comparison is false, and the operator is told the upgrade failed (`V21-LEG2-S31-01`, **P2**, reproduced). The comment above the command even states "golang-migrate stores it without zeros", and the command never strips them.

**3. The ADR index table is two entries behind.** The hand-maintained table on `docs-site/architecture/adrs.md` has 64 rows and stops at ADR-0359, while `docs/adr/0360-…` and `docs/adr/0361-…` exist (`V21-LEG2-S32-02`, **P3**, narrowed — the generated count and its gate are correct and were never broken).

## Why

All three are hand-written statements that drifted from the artifact they describe: a status field supplemented instead of replaced; a shell pipeline that captures the padded form of the value the next sentence says is unpadded; a table maintained by hand beside a count maintained by a generator.

The generated page itself is not the problem — `RenderADRCount` (`internal/docsgen/render.go:431-446`) counts numbered ADRs correctly and `make docs-check-generated` is green. The table below it has no generator, which is exactly why it drifted.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG2-S32-01` | P2 | `docs/adr/0322-temporary-dual-write-kruize-robne-saas-migration.md:5-16`, `docs/adr/README.md:329` | two statuses in one file; index not updated |
| `V21-LEG2-S31-01` | P2 | `docs-site/operations/upgrade-runbook.md:130-143` | zero-padded head compared to an integer version |
| `V21-LEG2-S32-02` | P3 | `docs-site/architecture/adrs.md` table (64 rows, last 0359) | hand table two entries behind the directory |

## Acceptance cases

- [ ] `V21-LEG2-S32-01` — ADR-0322's Status line names the superseding record (or states Superseded in the heading, per ADR-0243's convention), and the README row says the same thing.
- [ ] `V21-LEG2-S31-01` — the runbook's Step 5 prints `schema at head` against a database at head.
- [ ] `V21-LEG2-S32-02` — the table carries rows for 0360 and 0361.

## How to prove closure

```bash
make docs-lint docs-drift docs-check-generated   # all green before and after
```

For the runbook, run the snippet rather than reading it:

```bash
HEAD=$(ls migrations/*.up.sql | sed -E 's#.*/([0-9]+)_.*#\1#' | sort -n | tail -1)
APPLIED=235
[ "$APPLIED" = "$HEAD" ] && echo MATCH || echo "MISMATCH: $APPLIED vs $HEAD"
```

Today this prints `HEAD=[000235]` and `MISMATCH: database is at 235, this release's head is 000235`. After the fix it must print a match — normalise both sides through the same integer conversion (`$((10#$HEAD))` or `printf %d`).

For the table, `grep -c '0360-\|0361-' docs-site/architecture/adrs.md` must stop returning 0.

## Cost

`Cost: none at runtime` — documentation edits. The only executable artifact is a shell snippet in a runbook, unchanged in cost.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg2/S32.jsonl`, `leg2/S31.jsonl`; the withdrawn gate claim is superseded by `docs/audit/v21/findings/leg7/coordinator-refutation.jsonl` (`V21-LEG7-S30-02`)
- Clusters 8 and 10 of `docs/audit/v21/mechanisms.md` (the teaching path outlives what it teaches; the runbook is executable and it executes wrong).
- The ADR-0322 drift has no gate. The generated count does, and that gate is not broken — the two facts are why this issue is P2/P3 and not a build failure.
