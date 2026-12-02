-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. Cost and
-- performance quality rows for one container at one measured_at are legal
-- under the key 000129-up introduced; the narrowed key cannot hold them,
-- so the guard fires BEFORE the primary key is rebuilt.
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM recommendation_quality
        GROUP BY org_id, cluster_uuid, namespace, workload, workload_type,
                 container_name, measured_at
        HAVING COUNT(*) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000129 blocked: % container/measured_at identit(ies) have quality rows from more than one engine; the engine-less key cannot be restored over them (dropping engine would collide them). Deduplicate deliberately (decide which engine''s quality row survives); then force the source version (migrate force 129 — a failed downgrade leaves the database dirty at 128, having executed nothing) and re-run', collisions;
    END IF;
END $$;

ALTER TABLE recommendation_quality DROP CONSTRAINT IF EXISTS recommendation_quality_pkey;

ALTER TABLE recommendation_quality
    ADD PRIMARY KEY (org_id, cluster_uuid, namespace, workload, workload_type, container_name, measured_at);

ALTER TABLE recommendation_quality DROP COLUMN IF EXISTS engine;
