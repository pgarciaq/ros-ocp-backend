-- #1093: a partial settings PUT writes only the columns in the request, but the
-- absent thresholds took the table DEFAULT, freezing the compiled value into the
-- tenant row at write time. Those orgs never see a later default change, and the
-- row looks like a full explicit configuration.
--
-- A threshold the tenant never sent is now NULL ("unset"). The resolver
-- (internal/engine/snapshot/snapshot_settings.go) coalesces NULL to the compiled
-- default, so a default change reaches these orgs. The cost rate keeps its own
-- sentinel (#1001) and is not touched here.
ALTER TABLE snapshot_settings
    ALTER COLUMN orphan_age_days DROP NOT NULL,
    ALTER COLUMN never_restored_days DROP NOT NULL,
    ALTER COLUMN stale_days DROP NOT NULL,
    ALTER COLUMN redundant_threshold DROP NOT NULL,
    ALTER COLUMN inventory_fresh_hours DROP NOT NULL;

-- The column defaults would recreate the freeze for any future writer that omits
-- a column; the resolver is the single source of the compiled value now. (The
-- cost rate default was already superseded by the unset sentinel in #1001.)
ALTER TABLE snapshot_settings
    ALTER COLUMN orphan_age_days DROP DEFAULT,
    ALTER COLUMN never_restored_days DROP DEFAULT,
    ALTER COLUMN stale_days DROP DEFAULT,
    ALTER COLUMN redundant_threshold DROP DEFAULT,
    ALTER COLUMN inventory_fresh_hours DROP DEFAULT;

-- Rollout note: a reader from before this change scans these columns into ints
-- and errors on NULL. Apply this migration, roll the processor (reader) to the
-- new image, then roll the API (writer). Existing rows keep their values, so an
-- old reader is only at risk once a new writer stores NULL for an untouched
-- threshold.
