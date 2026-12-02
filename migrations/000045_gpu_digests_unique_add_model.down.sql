-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. Rows for
-- the same container/interval under different GPU models are legal under
-- the key 000045-up introduced; restoring the 5-column index would
-- collide them, so the guard fires BEFORE the index is rebuilt.
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM gpu_container_digests
        GROUP BY cluster_uuid, namespace, workload, container_name, interval_start
        HAVING COUNT(*) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000045 blocked: % container/interval identit(ies) have rows for multiple GPU models; the 5-column natural key cannot be restored over them. Deduplicate deliberately (decide which GPU model''s row survives); then force the source version (migrate force 45 — a failed downgrade leaves the database dirty at 44, having executed nothing) and re-run', collisions;
    END IF;
END $$;

DROP INDEX IF EXISTS gpu_container_digests_natural_key;

CREATE UNIQUE INDEX gpu_container_digests_natural_key
    ON gpu_container_digests (cluster_uuid, namespace, workload, container_name, interval_start);
