---
title: The instructed pre-normalisation step is unbounded across partitions — a bare ctid batch updates and locks far more rows than ROS_NORMALIZE_BATCH_SIZE (P2)
issue: 1185
labels: bug, correctness, severity/P2, audit
---

## What happens

`scripts/pre-normalize-workload-type.sh` batches rows by `ctid`:

```sql
WITH batch AS (
  SELECT ctid FROM ${table}
  WHERE workload_type != lower(workload_type)
  LIMIT ${BATCH}
)
UPDATE ${table} t
SET workload_type = lower(t.workload_type)
FROM batch
WHERE t.ctid = batch.ctid
```

(`:59-71`.)

A tuple address is local to its **physical relation** and repeats in every monthly partition, and the parent `UPDATE` reaches all of them. So on a pre-lowercase installation with several populated digest partitions, one "batch" updates and locks far more rows than `ROS_NORMALIZE_BATCH_SIZE` — and the `workload_type` predicate is not re-applied to the update target, so already-normalised rows at the same addresses are rewritten too (`V21-LEG5-ENGINE-04-S37`, **P2**).

The script is the operator's instructed way to make `000152` cheap: `000152`'s own warning names it, and `docs/operations/large-table-migrations.md` describes it as bounded. Being unbounded defeats the only reason it exists — a large install following the runbook takes the lock profile the runbook promised to avoid.

## Why

Mechanism 10: **the runbook is executable and it executes wrong.** The bound is stated in the name of the knob and in the prose, and the SQL does not implement it.

P2 because the failure mode is a maintenance window that blocks writes far longer than planned, on exactly the installs that need the script (many partitions, many rows). It does not corrupt data — it rewrites to the same value — but it holds locks the operator was told were bounded.

This is one of four independent repairs split out of #1176 on 2026-12-09.

## Where

| Finding | Sev | Site | Mechanism |
|---|---|---|---|
| `V21-LEG5-ENGINE-04-S37` | **P2** | `scripts/pre-normalize-workload-type.sh:59-71` | `ctid` batch joined across partitions; no target predicate |

## Acceptance cases

- [ ] Two partitions, one uppercase row each at the same `ctid`, `BATCH=1`: the run updates exactly one row. (Today it updates both, and reports 2.)
- [ ] The `UPDATE` re-applies `workload_type != lower(workload_type)` to the target, so an already-normalised row at a matching address is not rewritten.
- [ ] The reported count matches the rows actually changed, so an operator can size the next batch from the output.
- [ ] The partition-qualified form still uses the index on `workload_type` if one exists — `EXPLAIN` it, because `tableoid`/partition-qualified targeting can defeat an index the parent scan used.

## How to prove closure

```bash
# two-partition fixture in a disposable database
psql -c "CREATE TABLE t (workload_type text) PARTITION BY RANGE (…) …"   # per the test fixture
psql -f scripts/pre-normalize-workload-type.sh   # or run it with ROS_NORMALIZE_BATCH_SIZE=1
```

The test belongs in `scripts/` beside `lint_migrations_test.go`'s siblings, but it needs a real PostgreSQL — a shell-level assertion on the generated SQL is not enough, because the defect is PostgreSQL's tuple-address semantics, not string matching. If a testcontainer is unacceptable for this file, add the fixture to `internal/engine`'s migration tests and share the script's SQL.

## Cost

`Cost: none at runtime`. The script runs once per install, offline.

The repair changes one scan into one per partition (qualify by `tableoid` or iterate partitions), so a large install may see more statements — bounded by batch size instead of by partitions × batch, which is the trade being made. Measure with the script's own `updated` counter and name the number in the commit.

## Provenance

- Review: `docs/audit/adversarial-review-v21-2026-12-09.md`, mechanism 10 (*the runbook is executable and it executes wrong*).
- Records: `docs/audit/v21/findings/leg5/engine.jsonl`.
- Predecessors to cite, not reopen: `#1077` (the large-table warning that names this script), `#1076`/`000152` (the rewrite the script precedes), `#1176` (the parent issue this was split from on 2026-12-09).
