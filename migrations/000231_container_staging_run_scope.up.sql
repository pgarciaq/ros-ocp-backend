-- #1006 (V20-LEG1-S20-02): staging ownership is per RUN, not per manifest.
--
-- The batch stages raw container samples keyed by manifest_id and cleared the
-- manifest's rows at construction. Two runs for one manifest — a duplicate
-- message on another Kafka partition, a retry landing on a second processor
-- replica, or two replicas — therefore deleted each other's staged samples,
-- and the manifest-scoped finalize read both runs' rows (a silent double
-- count when the counts happened to line up).
--
-- run_id scopes every staging statement to the batch instance that wrote the
-- rows; the finalize counts and reads only its own run, so overlapping runs
-- each produce a complete distribution and the last complete writer wins
-- (the documented replacement contract). created_at bounds crash residue:
-- a run deletes its own rows on every exit path, so only a killed process
-- leaves rows behind, and those are swept after the retention window.
ALTER TABLE container_metric_samples_staging
    ADD COLUMN IF NOT EXISTS run_id UUID NOT NULL DEFAULT gen_random_uuid(),
    ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

DROP INDEX IF EXISTS idx_container_samples_staging_manifest;
CREATE INDEX IF NOT EXISTS idx_container_samples_staging_manifest_run
    ON container_metric_samples_staging (manifest_id, run_id);
CREATE INDEX IF NOT EXISTS idx_container_samples_staging_created
    ON container_metric_samples_staging (created_at);
