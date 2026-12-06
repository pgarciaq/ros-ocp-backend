-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- fail loud, never delete silently. The predecessor key cannot hold both
-- schedule streams, and the old down file deleted the business-hours rows
-- (#1056).
DO $$
DECLARE bh_rows BIGINT;
BEGIN
    SELECT
        (SELECT COUNT(*) FROM namespace_recommendation_sets WHERE schedule_type = 'business_hours') +
        (SELECT COUNT(*) FROM historical_namespace_recommendation_sets WHERE schedule_type = 'business_hours')
    INTO bh_rows;
    IF bh_rows > 0 THEN
        RAISE EXCEPTION 'downgrade 000110 blocked: % business-hours namespace recommendation row(s) exist (namespace_recommendation_sets and/or historical_namespace_recommendation_sets); the predecessor key cannot represent them and the old down file deleted them. Deduplicate deliberately (export or delete the business-hours rows yourself); then force the source version (migrate force 110 — a failed downgrade leaves the database dirty at 109, having executed nothing) and re-run', bh_rows;
    END IF;
END $$;

DROP INDEX IF EXISTS idx_hist_ns_recs_native_key;
CREATE UNIQUE INDEX idx_hist_ns_recs_native_key
  ON historical_namespace_recommendation_sets (org_id, cluster_uuid, namespace_name, term, engine, created_at)
  WHERE term IS NOT NULL;

DROP INDEX IF EXISTS idx_ns_recs_native_key;
CREATE UNIQUE INDEX idx_ns_recs_native_key
  ON namespace_recommendation_sets (org_id, cluster_uuid, namespace_name, term, engine)
  WHERE term IS NOT NULL;

ALTER TABLE historical_namespace_recommendation_sets DROP COLUMN IF EXISTS schedule_type;
ALTER TABLE namespace_recommendation_sets DROP COLUMN IF EXISTS schedule_type;
