-- #1161 rollback: reship_marker records which rows the reship machinery created.
-- Dropping it restores the pre-fix read path, which infers the same distinction
-- from row shape plus reship_pending_since. No customer data is destroyed: the
-- marker rows existed before this migration (the column is the record, not the
-- row), so the reverted code sees exactly the rows it used to see.
ALTER TABLE business_hours_schedules DROP COLUMN IF EXISTS reship_marker;
