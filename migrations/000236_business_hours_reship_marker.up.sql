-- #1161: the reship-pending marker is a system row that lived in the customer's
-- namespace with no durable way to tell it from a real override once the pending
-- flag cleared. MarkReshipPending INSERTed it for every cluster an org-level
-- change reshipped; ClearReshipPending only nulled reship_pending_since, so the
-- stub survived and LoadSchedules read it as a deliberate disabled override:
-- business-hours digests stopped for every cluster without its own row.
--
-- reship_marker stores "this row was created by the reship machinery" on the
-- row itself. It is never a customer value: UpsertSchedule clears it on write,
-- ClearReshipPending deletes the rows that carry it, and every reader of
-- cluster-scope rows ignores it. Nothing infers the distinction from shape or
-- from the pending flag any more (#1068 showed shape alone cannot work, and a
-- real override is also marked pending during its reship).
ALTER TABLE business_hours_schedules
    ADD COLUMN reship_marker BOOLEAN NOT NULL DEFAULT false;

COMMENT ON COLUMN business_hours_schedules.reship_marker IS
    'System marker: true on the placeholder row MarkReshipPending inserts for a cluster with no override; never a customer row (#1161)';

-- Backfill 1/2: markers still in flight at upgrade time.
--
-- The marker INSERT sets updated_at and reship_pending_since from the same
-- statement's NOW(), so the two are identical. A real override re-armed by
-- MarkReshipPending keeps the updated_at of the PUT that wrote it, which is
-- strictly earlier. This is a sound discriminator, not a heuristic.
UPDATE business_hours_schedules
SET reship_marker = true
WHERE namespace = ''
  AND cluster_uuid <> '00000000-0000-0000-0000-000000000000'::uuid
  AND NOT enabled
  AND reship_pending_since IS NOT NULL
  AND updated_at = reship_pending_since
  AND timezone = 'UTC'
  AND days = ARRAY['monday']::text[]
  AND start_time = '00:00'::time
  AND end_time = '23:59'::time
  AND off_hours_weight = 0;

-- Backfill 2/2: markers whose reship already completed.
--
-- The pending timestamp that distinguished these from a real override is gone,
-- so they are intrinsically ambiguous. They are MARKED, not deleted: the P1
-- stops immediately (every reader ignores marked rows) and a deliberately
-- saved override of this exact shape is recoverable by re-saving it, because
-- UpsertSchedule clears the bit. Deleting tenant rows to repair a system row
-- would be the wrong direction. On the reference deployment 19 of 19 rows
-- matching this shape were machine-generated (eighteen written within two
-- seconds of the org row they followed).
UPDATE business_hours_schedules
SET reship_marker = true
WHERE namespace = ''
  AND cluster_uuid <> '00000000-0000-0000-0000-000000000000'::uuid
  AND NOT enabled
  AND reship_pending_since IS NULL
  AND timezone = 'UTC'
  AND days = ARRAY['monday']::text[]
  AND start_time = '00:00'::time
  AND end_time = '23:59'::time
  AND off_hours_weight = 0;
