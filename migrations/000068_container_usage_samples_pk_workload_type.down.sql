-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. Same-name
-- workloads of different types are legal under the key 000068-up
-- introduced; restoring the narrow key would collide them, so the guard
-- fires BEFORE the constraint is rebuilt.
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM container_usage_samples
        GROUP BY org_id, cluster_uuid, namespace, workload, container_name, sample_time
        HAVING COUNT(*) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000068 blocked: % container sample identit(ies) have rows for multiple workload types; the 6-column key cannot be restored over them. Deduplicate deliberately (decide which workload type''s samples survive); then force the source version (migrate force 68 — a failed downgrade leaves the database dirty at 67, having executed nothing) and re-run', collisions;
    END IF;
END $$;

ALTER TABLE container_usage_samples
    DROP CONSTRAINT container_usage_samples_pkey,
    ADD PRIMARY KEY (org_id, cluster_uuid, namespace, workload, container_name, sample_time);
