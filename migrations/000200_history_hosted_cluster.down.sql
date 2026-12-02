-- #634 history hosted distinction rollback.
-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. A recreated
-- hosted cluster's same-day snapshot rows are legal under the key
-- 000200-up introduced; dropping hosted_cluster_id would collide them, so
-- the guard fires BEFORE the primary key is rebuilt.
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM recommendation_history
        GROUP BY org_id, cluster_uuid, namespace, workload, workload_type,
                 container_name, term, engine, recorded_at
        HAVING COUNT(*) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000200 blocked: % history snapshot identit(ies) have rows for multiple hosted clusters (same recorded_at); the 9-column key cannot be restored over them (dropping hosted_cluster_id would collide them). Deduplicate deliberately (decide which hosted cluster''s snapshot survives); then force the source version (migrate force 200 — a failed downgrade leaves the database dirty at 199, having executed nothing) and re-run', collisions;
    END IF;
END $$;

ALTER TABLE recommendation_history DROP CONSTRAINT IF EXISTS recommendation_history_pkey;
ALTER TABLE recommendation_history ADD PRIMARY KEY (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine, recorded_at);
ALTER TABLE recommendation_history DROP COLUMN IF EXISTS hosted_cluster_id;
