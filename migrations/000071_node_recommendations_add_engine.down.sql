SELECT pg_advisory_xact_lock(7358001);

-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- fail loud, never delete silently. The 4-column key cannot represent more
-- than one engine per (org, cluster, node, term), and the old down file
-- deleted every performance-engine row (#1056).
DO $$
DECLARE perf_rows BIGINT;
BEGIN
    SELECT COUNT(*) INTO perf_rows FROM node_recommendations WHERE engine <> 'cost';
    IF perf_rows > 0 THEN
        RAISE EXCEPTION 'downgrade 000071 blocked: % node recommendation row(s) carry an engine other than ''cost'' (e.g. performance); the 4-column key cannot represent them and the old down file deleted them. Deduplicate deliberately (decide which engine each node keeps, or export the rows first); then force the source version (migrate force 71 — a failed downgrade leaves the database dirty at 70, having executed nothing) and re-run', perf_rows;
    END IF;
END $$;

ALTER TABLE node_recommendations DROP CONSTRAINT IF EXISTS node_recommendations_pkey;
ALTER TABLE node_recommendations DROP COLUMN IF EXISTS engine;
ALTER TABLE node_recommendations ADD PRIMARY KEY (org_id, cluster_uuid, node, term);
