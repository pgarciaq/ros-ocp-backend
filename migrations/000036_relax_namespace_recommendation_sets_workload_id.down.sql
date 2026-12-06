-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- fail loud, never delete silently. Native namespace rows (term IS NOT NULL)
-- have NULL legacy columns, and the old down file deleted them (#1056).
DO $$
DECLARE native_rows BIGINT;
BEGIN
    SELECT COUNT(*) INTO native_rows FROM namespace_recommendation_sets WHERE term IS NOT NULL;
    IF native_rows > 0 THEN
        RAISE EXCEPTION 'downgrade 000036 blocked: % native namespace recommendation row(s) (term IS NOT NULL) would be deleted; the legacy NOT NULL contract cannot represent them. Deduplicate deliberately (export or delete the native rows yourself); then force the source version (migrate force 36 — a failed downgrade leaves the database dirty at 35, having executed nothing) and re-run', native_rows;
    END IF;
END $$;

ALTER TABLE namespace_recommendation_sets
  ALTER COLUMN workload_id SET NOT NULL;

ALTER TABLE namespace_recommendation_sets
  ALTER COLUMN recommendations SET NOT NULL;
