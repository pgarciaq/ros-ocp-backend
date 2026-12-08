-- Restore 000026's global 1..90 window_days CHECK.
--
-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. After
-- 000235-up a PVC tenant may legitimately store window_days up to 365; the
-- predecessor contract cannot hold those rows, and clamping or deleting them
-- would silently rewrite tenant configuration. The guard fires first and
-- names the count.
DO $$
DECLARE offenders BIGINT;
BEGIN
    SELECT COUNT(*) INTO offenders
    FROM org_recommendation_terms
    WHERE window_days > 90;
    IF offenders > 0 THEN
        RAISE EXCEPTION 'downgrade 000235 blocked: % term row(s) carry window_days > 90, which the restored CHECK (window_days BETWEEN 1 AND 90) cannot hold. They are tenant configuration, not migrated debris: decide deliberately whether to reset them (DELETE /recommendations/openshift/settings/terms?recommendation_type=pvc and re-set below 91); then force the source version (migrate force 235 — a failed downgrade leaves the database dirty at 234, having executed nothing) and re-run', offenders;
    END IF;
END $$;

ALTER TABLE org_recommendation_terms
    DROP CONSTRAINT IF EXISTS org_recommendation_terms_window_days_check;

ALTER TABLE org_recommendation_terms
    ADD CONSTRAINT org_recommendation_terms_window_days_check
    CHECK (window_days BETWEEN 1 AND 90);
