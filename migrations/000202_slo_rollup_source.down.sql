-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. The same
-- bucket histogram from more than one source (kubernetes, metrics-server)
-- is legal under the key 000202-up introduced; the source-less key cannot
-- hold it, so the guard fires BEFORE the primary key is rebuilt.
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM hosted_api_bucket_rollups
        GROUP BY org_id, cluster_uuid, hc_cluster_id, window_start, window_end,
                 verb_group, le
        HAVING COUNT(*) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000202 blocked: % rollup bucket(s) exist for more than one source; the source-less key cannot be restored over them (dropping source would collide them). Deduplicate deliberately (decide which source''s histogram survives); then force the source version (migrate force 202 — a failed downgrade leaves the database dirty at 201, having executed nothing) and re-run', collisions;
    END IF;
END $$;

ALTER TABLE hosted_api_bucket_rollups DROP CONSTRAINT IF EXISTS hosted_api_bucket_rollups_pkey;
ALTER TABLE hosted_api_bucket_rollups ADD PRIMARY KEY (org_id, cluster_uuid, hc_cluster_id, window_start, window_end, verb_group, le);
ALTER TABLE hosted_api_bucket_rollups DROP COLUMN IF EXISTS source;
