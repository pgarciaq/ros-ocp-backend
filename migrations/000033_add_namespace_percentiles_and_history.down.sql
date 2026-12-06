-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- fail loud, never delete silently. Native history rows (term IS NOT NULL)
-- cannot satisfy the legacy NOT NULL contract, and the old down file deleted
-- them (#1056).
DO $$
DECLARE native_rows BIGINT;
BEGIN
    SELECT COUNT(*) INTO native_rows FROM historical_namespace_recommendation_sets WHERE term IS NOT NULL;
    IF native_rows > 0 THEN
        RAISE EXCEPTION 'downgrade 000033 blocked: % native namespace history row(s) (term IS NOT NULL) would be deleted; the legacy NOT NULL contract cannot represent them. Deduplicate deliberately (export or delete the native rows yourself); then force the source version (migrate force 33 — a failed downgrade leaves the database dirty at 32, having executed nothing) and re-run', native_rows;
    END IF;
END $$;

-- Rollback migration 000033: remove namespace percentiles and native history columns.

-- Drop namespace percentile columns.
ALTER TABLE daily_namespace_digests
  DROP COLUMN IF EXISTS cpu_request_p60_mc,
  DROP COLUMN IF EXISTS cpu_request_p99_mc,
  DROP COLUMN IF EXISTS cpu_usage_p60_mc,
  DROP COLUMN IF EXISTS cpu_usage_p98_mc,
  DROP COLUMN IF EXISTS cpu_usage_p99_mc;

-- Drop native history index.
DROP INDEX IF EXISTS idx_hist_ns_recs_native_key;

-- Re-apply NOT NULL constraints (safe now that native rows are gone).
ALTER TABLE historical_namespace_recommendation_sets
  ALTER COLUMN recommendations SET NOT NULL;
ALTER TABLE historical_namespace_recommendation_sets
  ALTER COLUMN workload_id SET NOT NULL;
ALTER TABLE historical_namespace_recommendation_sets
  ALTER COLUMN monitoring_start_time SET NOT NULL;

-- Drop native history columns.
ALTER TABLE historical_namespace_recommendation_sets
  DROP COLUMN IF EXISTS cluster_uuid,
  DROP COLUMN IF EXISTS namespace_id,
  DROP COLUMN IF EXISTS term,
  DROP COLUMN IF EXISTS engine,
  DROP COLUMN IF EXISTS rec_cpu_request_millicores,
  DROP COLUMN IF EXISTS rec_cpu_limit_millicores,
  DROP COLUMN IF EXISTS rec_memory_request_kib,
  DROP COLUMN IF EXISTS rec_memory_limit_kib,
  DROP COLUMN IF EXISTS current_cpu_request_millicores,
  DROP COLUMN IF EXISTS current_cpu_limit_millicores,
  DROP COLUMN IF EXISTS current_memory_request_kib,
  DROP COLUMN IF EXISTS current_memory_limit_kib,
  DROP COLUMN IF EXISTS variation_cpu_request_pct,
  DROP COLUMN IF EXISTS variation_memory_request_pct,
  DROP COLUMN IF EXISTS notification_codes,
  DROP COLUMN IF EXISTS confidence_level;
