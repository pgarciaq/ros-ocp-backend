-- Reverse of 000229. A row whose threshold is NULL resolved to the compiled
-- default, so store that default back before the columns become NOT NULL again.
-- The values are the ones 000049 created (and 000128 added); a down migration
-- cannot see a later change to the Go defaults, so they are restated here.
UPDATE snapshot_settings SET orphan_age_days = 7 WHERE orphan_age_days IS NULL;
UPDATE snapshot_settings SET never_restored_days = 30 WHERE never_restored_days IS NULL;
UPDATE snapshot_settings SET stale_days = 90 WHERE stale_days IS NULL;
UPDATE snapshot_settings SET redundant_threshold = 3 WHERE redundant_threshold IS NULL;
UPDATE snapshot_settings SET inventory_fresh_hours = 6 WHERE inventory_fresh_hours IS NULL;

ALTER TABLE snapshot_settings
    ALTER COLUMN orphan_age_days SET DEFAULT 7,
    ALTER COLUMN never_restored_days SET DEFAULT 30,
    ALTER COLUMN stale_days SET DEFAULT 90,
    ALTER COLUMN redundant_threshold SET DEFAULT 3,
    ALTER COLUMN inventory_fresh_hours SET DEFAULT 6;

ALTER TABLE snapshot_settings
    ALTER COLUMN orphan_age_days SET NOT NULL,
    ALTER COLUMN never_restored_days SET NOT NULL,
    ALTER COLUMN stale_days SET NOT NULL,
    ALTER COLUMN redundant_threshold SET NOT NULL,
    ALTER COLUMN inventory_fresh_hours SET NOT NULL;
