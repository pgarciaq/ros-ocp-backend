-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- refuse over indeterminate survivors — never delete silently. Per-type
-- term rows are legal under the key 000065-up introduced; dropping
-- recommendation_type below would collide them on (org_id, term_ord),
-- so the guard must fire BEFORE that happens.
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM org_recommendation_terms
        GROUP BY org_id, term_ord
        HAVING COUNT(*) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000065 blocked: % org/term identit(ies) have settings for multiple recommendation types; the (org_id, term_ord) key cannot be restored over them (dropping recommendation_type would collide them). Deduplicate deliberately (decide which recommendation type''s settings survive); then force the source version (migrate force 65 — a failed downgrade leaves the database dirty at 64, having executed nothing) and re-run', collisions;
    END IF;
END $$;

ALTER TABLE org_recommendation_terms DROP CONSTRAINT IF EXISTS org_recommendation_terms_pkey;

ALTER TABLE org_recommendation_terms
    DROP COLUMN IF EXISTS recommendation_type,
    DROP COLUMN IF EXISTS min_data_days;

ALTER TABLE org_recommendation_terms
    ADD PRIMARY KEY (org_id, term_ord);
