-- Reverse of 000238: drop the marker. Nothing else changes, because the column
-- is the only thing that was added and no reader can use a dropped column.
--
-- This loses information rather than restoring an earlier state: after the down
-- migration the digest again cannot distinguish a physical card count from a
-- slot count, so pre-000238 readers fall back to COALESCE(node_gpu_cards,
-- node_gpu_count) — the overstatement #1163 repaired. Downgrading past this
-- point is a downgrade of the behaviour, not just of the schema.
ALTER TABLE daily_node_digests
    DROP COLUMN IF EXISTS node_gpu_cards_physical;
