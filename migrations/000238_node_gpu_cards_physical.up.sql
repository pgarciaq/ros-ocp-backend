-- #1163: daily_node_digests stores two different things in two GPU columns and
-- never says which one is a card count.
--
--   node_gpu_cards  distinct gpu_uuid observed on the node-day — physical cards
--                   when the payload carried UUIDs (#1094);
--   node_gpu_count  the operator's advertised allocatable count, which on a
--                   time-sliced node is cards × replicas, and on a MIG node is
--                   the slice count.
--
-- Readers could not tell a physical count from either of the other two, so they
-- took COALESCE(node_gpu_cards, node_gpu_count) and bounded node-level GPU
-- savings by it. On exactly the nodes that bound exists for, that number is a
-- slot count, so the bound was removed by the fallback that was meant to supply
-- it (Q4 of #1163). The same ambiguity left a MIG node's slice UUIDs counting
-- as cards, raising the bound.
--
-- node_gpu_cards_physical says "this row's node_gpu_cards is a physical card
-- count". It is set by the writer that counted distinct gpu_uuid and is never
-- inferred from the number: an allocatable count of 8 and a card count of 8 are
-- indistinguishable in the data (#1161 made the same point about business
-- hours, where a shape-inferred marker was wrong).
--
-- NO BACKFILL, and none is possible. The UUID set is discarded when the day is
-- aggregated, so a pre-upgrade row cannot be classified after the fact. Those
-- rows keep false, and every reader treats false as "unknown" — which the
-- GPU inventory resolves to a one-card bound. That understates a multi-card
-- node until its next digest arrives; it never overstates it, which is the
-- direction this repair has to fail in.
ALTER TABLE daily_node_digests
    ADD COLUMN node_gpu_cards_physical BOOLEAN NOT NULL DEFAULT false;

COMMENT ON COLUMN daily_node_digests.node_gpu_cards_physical IS
    'true when node_gpu_cards is a physical GPU-card count (distinct gpu_uuid on the node-day); false means the count is unverified or absent and readers must treat the inventory as unknown (#1163)';
