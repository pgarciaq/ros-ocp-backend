-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- fail loud, never delete silently. The 3-column key cannot represent
-- short- and long-term rows, and which term a node keeps is a product
-- decision no migration may make (#1056).
DO $$
DECLARE removed_rows BIGINT;
BEGIN
    SELECT COUNT(*) INTO removed_rows FROM node_recommendations WHERE term <> 'medium';
    IF removed_rows > 0 THEN
        RAISE EXCEPTION 'downgrade 000058 blocked: % node recommendation row(s) are short- or long-term; the 3-column key cannot represent them and the old down file deleted them. Deduplicate deliberately (decide which term each node keeps, or export the rows first); then force the source version (migrate force 58 — a failed downgrade leaves the database dirty at 57, having executed nothing) and re-run', removed_rows;
    END IF;
END $$;

ALTER TABLE node_recommendations DROP CONSTRAINT IF EXISTS node_recommendations_pkey;
ALTER TABLE node_recommendations DROP COLUMN IF EXISTS term;
ALTER TABLE node_recommendations ADD PRIMARY KEY (org_id, cluster_uuid, node);
