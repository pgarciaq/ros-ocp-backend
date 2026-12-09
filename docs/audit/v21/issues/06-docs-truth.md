---
title: docs — ADR-0361 is indexed but not regenerated (docs-check-generated fails at the pin), ADR-0322 states two statuses, and the upgrade runbook always prints MISMATCH
issue: 1165
labels: bug, documentation, build, severity/P2, audit
---

## What happens

Three docs surfaces assert something the repository does not say. One of them breaks a gate.

**1. `make docs-check-generated` fails at the reviewed pin.** `docs/adr/README.md` gained a row for ADR-0361, but `docs-site/architecture/adrs.md` was not regenerated: the gated `adr-count` block still renders **352** while `docs/adr/` holds **353** numbered `.md` files at `4b9ef1f2` (`V21-LEG2-S32-02`). `scripts/check-generated-docs.sh` lists that page in `GATED_PAGES`, so this is a hard failure of the Documentation workflow, not a silent publish. The hand-maintained table on the same page stops at 0359, so the newest rows are absent from the published index as well.

**2. ADR-0322 says Accepted and Superseded in the same file.** The range appended a "Superseded (2026-08-11)" paragraph but left the Status line reading `Accepted — supersedes ADR-0104 and ADR-0262`, and left `docs/adr/README.md:329` reading `Accepted` with no superseding ADR named (`V21-LEG2-S32-01`). The index — the one idempotent field a reader or an agent scans — reports a never-shipped dual-write mode as the live Kruize/robne migration decision. ADR-0243 in the same diff shows the convention that was skipped: supersession stated in the Status heading.

**3. The upgrade runbook always reports MISMATCH.** Step 5 derives the head migration as `000235` (six-digit filename prefix) and compares it with `schema_migrations.version`, which golang-migrate stores as an integer `235`. The string comparison is always false on a correctly migrated database (`V21-LEG2-S31-01`, **reproduced**). The comment on the line above even states "golang-migrate stores it without zeros", and the command never strips them.

## Why

The generated-page failure is the one with a mechanical cause and a mechanical fix: a derived page whose source changed and whose generator was not run. `RenderADRCount` (`internal/docsgen/render.go:431-446`) counts `docs/adr/*.md` matching four digits and a hyphen; the committed marker block at `docs-site/architecture/adrs.md:11` still holds the old count.

The other two are hand-written statements that drifted from the artifact they describe: a status field that was supplemented instead of replaced, and a shell pipeline that captures the padded form of the value the next paragraph says is unpadded.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG2-S32-02` | P2 | `docs/adr/README.md:368`, `docs-site/architecture/adrs.md:11` | new ADR indexed, generated page not regenerated — gate red |
| `V21-LEG2-S32-01` | P2 | `docs/adr/0322-temporary-dual-write-kruize-robne-saas-migration.md:5-16`, `docs/adr/README.md:329` | two statuses in one file; index not updated |
| `V21-LEG2-S31-01` | P2 | `docs-site/operations/upgrade-runbook.md:130-143` | zero-padded head compared to integer version |

## Acceptance cases

- [ ] `V21-LEG2-S32-02` — `make docs-check-generated` exits 0; the rendered count equals the number of numbered ADRs; the table includes 0360 and 0361.
- [ ] `V21-LEG2-S32-01` — ADR-0322's Status line names the superseding ADR (or states Superseded in the heading, per ADR-0243's convention), and the README row says the same thing.
- [ ] `V21-LEG2-S31-01` — the runbook's Step 5 prints `MATCH` against a database at head.

## How to prove closure

```bash
make docs-generate && make docs-check-generated   # 2 and 3 must be green
make docs-lint docs-drift
```

For the runbook, run the snippet itself against a scratch value rather than reading it:

```bash
HEAD=$(ls migrations/*.up.sql | sed -E 's#.*/([0-9]+)_.*#\1#' | sort -n | tail -1)
APPLIED=235
[ "$APPLIED" = "$HEAD" ] && echo MATCH || echo "MISMATCH: $APPLIED vs $HEAD"
```

On the current text this prints `HEAD=[000235]` and MISMATCH; after the fix it must print MATCH. The fix is to normalise both sides through the same integer conversion (`$((10#$HEAD))` or `printf %d`).

## Cost

`Cost: none at runtime` — three documentation edits plus one regeneration. The only executable artifact is a shell snippet in a runbook, unchanged in cost.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg2/S32.jsonl`, `leg2/S31.jsonl`
- Clusters 8 and 10 of `docs/audit/v21/mechanisms.md` (the teaching path outlives what it teaches; the runbook is executable and it executes wrong).
- Note: the guard that exists for the generated page worked — this was caught by a gate, not by reading. The report's S32 read found it because `docs-check-generated` is run in CI; the ADR-0322 status drift has no such gate.
