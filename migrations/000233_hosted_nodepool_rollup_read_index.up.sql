-- #1077: read index for the NodePool rollup evaluators.
--
-- 000209 created hosted_nodepool_rollups with only its primary key
-- (org_id, cluster_uuid, hc_cluster_id, ...). The zombie and sleep
-- evaluators query by (org_id, hc_cluster_id, window range)
-- (internal/engine/correlate/zombie_short.go, sleep.go), and with
-- cluster_uuid between org_id and hc_cluster_id in the PK they can use
-- org_id only: every row of the org inside the pruned partitions is
-- scanned, once per HC per evaluation cycle.
--
-- 000209 now creates this index as well, for fresh installs that create the
-- table there. This migration is what reaches installs that already ran
-- 000209 — editing an applied migration changes nothing for them — and is a
-- no-op on fresh installs because of IF NOT EXISTS.
--
-- The table holds per-HC hourly snapshots (small, retention-bounded), so the
-- blocking CREATE INDEX is within the migration-lint policy; it is not on the
-- large-table list.
CREATE INDEX IF NOT EXISTS idx_hosted_nodepool_rollups_org_hc_window
    ON hosted_nodepool_rollups (org_id, hc_cluster_id, window_start, window_end);
