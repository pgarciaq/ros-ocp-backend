DROP INDEX IF EXISTS idx_container_samples_staging_created;
DROP INDEX IF EXISTS idx_container_samples_staging_manifest_run;
CREATE INDEX IF NOT EXISTS idx_container_samples_staging_manifest
    ON container_metric_samples_staging (manifest_id);
ALTER TABLE container_metric_samples_staging
    DROP COLUMN IF EXISTS created_at,
    DROP COLUMN IF EXISTS run_id;
