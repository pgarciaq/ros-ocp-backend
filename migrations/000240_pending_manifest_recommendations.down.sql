-- Reverse of 000240: drop the durable deferred-run obligation.
--
-- After this, a restart between a failed deferred attempt and its retry again
-- loses the run until another upload for the same date arrives — the behaviour
-- #1183 repaired. Downgrading past this point is a downgrade of the guarantee,
-- not just of the schema, so drain in-flight work first: rows in this table are
-- obligations the older binary has no way to honour.
DROP TABLE IF EXISTS pending_manifest_recommendations;
