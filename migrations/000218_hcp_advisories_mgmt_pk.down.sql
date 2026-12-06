-- Downgrade policy (migrations/README.md, "Narrowing down-migrations"):
-- fail loud, never delete silently. The 3-column key cannot represent two
-- farms' advisories for the same (org, hc, window), and a later expires_at
-- is not "the better advisory" — the rows describe different management
-- clusters (#1056).
DO $$
DECLARE collisions BIGINT;
BEGIN
    SELECT COUNT(*) INTO collisions FROM (
        SELECT 1 FROM hcp_correlation_advisories
        GROUP BY org_id, hc_cluster_id, window_start
        HAVING COUNT(DISTINCT management_cluster_uuid) > 1
    ) d;
    IF collisions > 0 THEN
        RAISE EXCEPTION 'downgrade 000218 blocked: % (org, hc, window) group(s) hold advisories from multiple management clusters; the 3-column key cannot represent them and the old down file deleted all but one. Deduplicate deliberately (decide which farm keeps the advisory); then force the source version (migrate force 218 — a failed downgrade leaves the database dirty at 217, having executed nothing) and re-run', collisions;
    END IF;
END $$;

ALTER TABLE hcp_correlation_advisories
    DROP CONSTRAINT hcp_correlation_advisories_pkey;
ALTER TABLE hcp_correlation_advisories
    ADD PRIMARY KEY (org_id, hc_cluster_id, window_start);
