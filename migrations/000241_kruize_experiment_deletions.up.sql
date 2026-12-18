-- #1183 (V21-LEG5-SVC-A-02-S20): a destroyed cluster's Kruize experiments could
-- be orphaned.
--
-- `cleanupClusterAnalytics` deletes in batches and each batch commits on its own.
-- The experiment names come from the `workloads` rows, which the LAST cleanup
-- step deletes — so the names are resolved into memory first (#1008) and the
-- deletes run after the cleanup returns. That ordering is right; its durability
-- was not. A failure partway through the `workloads` step, or the process dying
-- between the cleanup and the delete loop, left the names only in a slice that
-- died with the attempt. The Sources consumer does not commit its offset, so the
-- destroy event IS replayed — but on replay the workloads rows are gone and the
-- names cannot be resolved again, which is exactly how the experiments stayed in
-- Kruize forever.
--
-- This table makes the resolved names survive the attempt. Rows are written
-- before the cleanup runs and deleted only after the experiment deletes have
-- run, so a replay finishes what the previous attempt started. They are also the
-- inspection record for "what was still owed" if a cluster's cleanup is stuck.
--
-- cluster_uuid is TEXT for the same reason as pending_manifest_recommendations:
-- this is bookkeeping on a cleanup path that must not fail on a malformed id.
CREATE TABLE IF NOT EXISTS kruize_experiment_deletions (
    id              BIGSERIAL PRIMARY KEY,
    org_id          TEXT NOT NULL,
    cluster_uuid    TEXT NOT NULL,
    experiment_name TEXT NOT NULL,
    staged_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- The same list is staged again on every replay; the unique index makes that a
-- no-op instead of a growing duplicate set.
CREATE UNIQUE INDEX IF NOT EXISTS kruize_experiment_deletions_scope_idx
    ON kruize_experiment_deletions (org_id, cluster_uuid, experiment_name);

COMMENT ON TABLE kruize_experiment_deletions IS
    'Kruize experiment names resolved from a destroyed cluster''s workloads rows, staged before the analytics cleanup deletes those rows (#1183); cleared once the experiment deletes have run';
