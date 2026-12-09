---
title: 000228's quota backfill reprices CPU it already truncated — a 1500 mC saving is stored and re-priced as 1000 mC (P1)
issue: 1164
labels: bug, correctness, severity/P1, database, audit
---

## What happens

Migration `000228` converts the cluster-quota savings column from whole cores to millicores by **multiplying the old value by 1000**. The old value was already truncated by its writer: a recommendation that freed **1500 mC** was stored as `1` core, so the migration stores **1000 mC** (`V21-LEG5-API-A-03`, **P1**).

If a cost-model update reprices such a recommendation before the next recommendation cycle rewrites it, the customer is shown CPU savings priced at 1000 mC instead of 1500 — a 33% understatement in the example, and up to 99.9% at the worst truncation. The same table already persists `hard_cpu_millicores` and `recommended_cpu_millicores` separately, so the exact delta was available and was not used.

## Why

The writer predates the range and truncates cores; the range's migration inherited the truncation instead of recovering the exact value:

```sql
-- migrations/000228_cluster_quota_savings_cpu_millicores.up.sql:13-19
ALTER TABLE … RENAME COLUMN savings_cpu_cores_freed TO savings_cpu_millicores;
UPDATE … SET savings_cpu_millicores = savings_cpu_millicores * 1000;
```

`hard − recommended` is exact in millicores and already stored, so `savings = hard_cpu_millicores − recommended_cpu_millicores` reproduces the untruncated freed amount. The recalculation path then reads the migrated value as millicores (`internal/…/savings_recalculate.go:514`), prices it (`:350`) and overwrites `estimated_savings_cents` (`:671-676`) — so the truncated number becomes money, not just a display field.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-API-A-03` | **P1** | `migrations/000228_cluster_quota_savings_cpu_millicores.up.sql:13-19` | scales a truncated value instead of deriving the delta |
| `V21-LEG1-S22-02` | P3 | same file, `:1-19` | the rename's rolling-deploy 503 window is undocumented, unlike sibling `000229` |

## Acceptance cases

- [ ] `V21-LEG5-API-A-03` — a pre-upgrade row with `hard = 4000 mC`, `recommended = 2500 mC` migrates to `savings_cpu_millicores = 1500`, not `1000`.
- [ ] Rows with no usable millicore columns (if any exist) fall back to `cores × 1000` **and the fallback is counted and logged**, so the residual error is known rather than assumed zero.
- [ ] Already-migrated rows are repaired. A second forward migration recomputes `savings_cpu_millicores` from `hard − recommended` wherever those columns are present, because the first migration has already run on every upgraded database.
- [ ] `V21-LEG1-S22-02` — `000228` carries the same "Rollout note" ordering statement `000229` does (readers before writers, or the acceptable 503 window stated explicitly).

## How to prove closure

A migration test that seeds a pre-upgrade row (1500 mC freed, stored as `1`) into the pre-`000228` schema, runs the migration, and asserts `1500`. The assertion must be **1500**, not "1000 is a plausible value" — a fixture whose freed amount is exactly 1000 mC cannot distinguish the bug from the fix, which is why the last writer of this column was never caught.

Then the end-to-end check, in a database that has already migrated: `SELECT count(*) FROM cluster_quota_recommendations WHERE savings_cpu_millicores <> hard_cpu_millicores - recommended_cpu_millicores` returns 0 after the repair migration.

## Cost

`Cost:` one bounded `UPDATE` over the pre-upgrade row set at migration time, and one full scan of `cluster_quota_recommendations` in the repair migration (once per database, on a table with one row per cluster per term). No runtime path changes: the column's unit is unchanged, only its value.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md` (V21, campaign #1159)
- Records: `docs/audit/v21/findings/leg5/api-a.jsonl`, `leg1/S22.jsonl`
- **Introduced in-range by `f9cafc97`** (the migration); the truncating writer predates it.
- Cluster 6 of `docs/audit/v21/mechanisms.md` (the fix reproduces its input's flaw) and cluster 9 (the guard is on the wrong level — conversion instead of derivation).
