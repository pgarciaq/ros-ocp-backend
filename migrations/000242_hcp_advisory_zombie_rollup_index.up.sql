-- #1170 (S09-03): read index for the zombie rule's rollup read.
--
-- 000201 created hosted_api_bucket_rollups with the primary key
-- (org_id, cluster_uuid, hc_cluster_id, window_start, window_end, verb_group, le).
-- zombieDailyTotals filters (org_id, cluster_uuid, hc_cluster_id, le,
-- collected_at). The primary key can serve the first three plus the `le`
-- equality, but collected_at is not in the key at all: every candidate row
-- needs a heap visit, and the equality on a trailing key column is applied
-- tuple by tuple inside the HC's whole prefix.
--
-- The key order below is the predicate's: the three equalities, then the
-- equality on le, then the collected_at range. `le` MUST precede collected_at —
-- with collected_at fourth the planner kept choosing the primary key (its le
-- equality is more selective than a 26h range over every boundary), which the
-- #1170 plan test caught before this shipped.
--
-- INCLUDE carries the remaining projected columns (source, verb_group,
-- bucket_count), so the scan is index-only: no heap visit at all.
--
-- The parent is partitioned on window_start, so the index is declared on the
-- parent and propagates to every partition (existing and future). window_start
-- is not in the predicate, so this does NOT prune partitions; retention
-- (ROS_HISTORY_RETENTION_DAYS, swept by internal/engine/retention.go) bounds
-- the live set the planner has to consider. The table is not on
-- scripts/lint-migrations.sh's large-table list, so a blocking CREATE INDEX is
-- within policy (000233 is the precedent for the same class on
-- hosted_nodepool_rollups).
CREATE INDEX IF NOT EXISTS idx_hosted_api_bucket_rollups_org_cluster_hc_collected
    ON hosted_api_bucket_rollups (org_id, cluster_uuid, hc_cluster_id, le, collected_at)
    INCLUDE (source, verb_group, bucket_count);
