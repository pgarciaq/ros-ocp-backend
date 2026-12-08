-- #1146: the window_days CHECK still capped every recommendation type at 90.
--
-- 000026 created org_recommendation_terms with a type-agnostic
-- CHECK (window_days BETWEEN 1 AND 90). 000065 added recommendation_type but
-- not a per-type bound, and no later migration relaxed the CHECK. The PVC
-- plugin has always declared MaxWindowDays() = 365, and
-- internal/api/handlers_terms.go validates 1..PluginMaxWindowDays(rt), so a
-- PVC term of 91-365 passed validation and then failed the INSERT — surfacing
-- as a 503 "database error" for input the API had just promised was valid.
--
-- A per-type bound is not expressible in the table's CHECK without a lookup
-- here; the handler already enforces the plugin's real bound and answers 400
-- naming it. This widens the constraint to the global plugin maximum (365) so
-- it stays a safety net instead of a second, narrower contract.
ALTER TABLE org_recommendation_terms
    DROP CONSTRAINT IF EXISTS org_recommendation_terms_window_days_check;

ALTER TABLE org_recommendation_terms
    ADD CONSTRAINT org_recommendation_terms_window_days_check
    CHECK (window_days BETWEEN 1 AND 365);
