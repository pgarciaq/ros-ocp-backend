# Large-table index migrations

PostgreSQL `CREATE INDEX CONCURRENTLY` cannot run inside a transaction. [golang-migrate](https://github.com/golang-migrate/migrate) wraps each `*.up.sql` file in a transaction, so **standard migration files must use plain `CREATE INDEX`** (blocking on large tables).

For production clusters with millions of rows, apply concurrent indexes **out of band** before or during upgrade.

## Workflow

1. **Document in migration** — Add the index DDL as a comment in the numbered migration file so operators know what the Job will create.
2. **Run K8s Job** — Apply `deploy/migrations/concurrent-index-job.yaml` (or a release-specific copy) against the target database **before** `./rosocp db migrate up` when the table is large.
3. **Run migrate** — The migration uses `CREATE INDEX IF NOT EXISTS`; if the Job already created the index, the migration is a no-op.
4. **CI lint** — `./scripts/lint-migrations.sh` fails when a new migration adds a non-`CONCURRENTLY` index on a configured large table.

## Large tables (default lint list)

Configure with `ROS_MIGRATION_LARGE_TABLES` (comma-separated). Defaults:

- `recommendation_sets`
- `namespace_recommendation_sets`
- `node_recommendations`
- `gpu_container_digests`
- `daily_container_digests`
- `recommendation_history`
- `org_container_keys`
- `snapshot_recommendation_sets`
- `snapshot_inventory`

## Example: concurrent index Job SQL

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ros_nr_org_cluster_node_term
    ON node_recommendations (org_id, cluster_uuid, node, term);
```

## Large-table data rewrites

`CREATE INDEX` is not the only statement that can hold a transaction open on a large table: a
`UPDATE ... WHERE <condition>` that rewrites many rows runs in the same golang-migrate transaction.
The repo hit this with [`migrations/000152_normalize_workload_type_lowercase.up.sql`](../../migrations/000152_normalize_workload_type_lowercase.up.sql)
(#1077): it lowercases `workload_type` on `daily_container_digests`, `container_usage_samples`,
`recommendation_sets`, `gpu_container_digests`, `org_container_keys`, `recommendation_quality` and
`workloads`. On a steady-state install no row matches and the migration is cheap; on an install whose
rows predate lowercase ingestion every row matches, and the whole rewrite holds row locks and bloats
the largest tables until the transaction commits.

The rewrite itself is still correct and idempotent (`LOWER(LOWER(x)) = LOWER(x)`). What is expensive
is doing it in one transaction, so the pre-step moves it out of band and in committed batches:

1. **Pre-normalize in batches** — run
   [`scripts/pre-normalize-workload-type.sh`](../../scripts/pre-normalize-workload-type.sh) against the
   target database before `./rosocp db migrate up`:

   ```bash
   PGHOST=... PGPORT=5432 PGDATABASE=... PGUSER=... PGPASSWORD=... \
     ./scripts/pre-normalize-workload-type.sh
   ```

   Each batch commits (`ROS_NORMALIZE_BATCH_SIZE`, default 10000 rows), so locks are short-lived and
   the script is re-runnable. It skips tables an install does not have.

2. **Watch stderr for the migration's warning** — `rosocp db migrate up` forwards PostgreSQL
   `WARNING`-and-above notices to stderr. `000152` raises a `WARNING` naming any participating table
   whose planner estimate is >= 100000 rows. Reaching the migration with that warning means the
   pre-step was skipped on a populated install; the upgrade still completes, but it is the expensive
   path, and the warning is the record of it. stdout remains the migration command's normal output.

3. **Run migrate** — the `UPDATE`s then touch zero rows and the upgrade is a fast no-op pass.

The same shape applies to any future migration that rewrites rather than indexes: batch the data
change out of band, keep the migration statement set-based and idempotent, and make the migration say
in its log when it is about to do the expensive thing.

## Upgrade runbook checklist

- [ ] Identify new indexes in the release migration comments
- [ ] For each index on a large table, render and apply the concurrent Job in maintenance window
- [ ] Verify `\d+ table_name` shows the new index
- [ ] Run `./rosocp db migrate up`
- [ ] Confirm migration logs show skip/no-op for pre-created indexes

See also [`migrations/README.md`](../../migrations/README.md) for historical per-migration notes (000045, 000061, 000079, 000080).
