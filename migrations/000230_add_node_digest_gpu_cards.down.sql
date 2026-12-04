-- Reverse of 000230: the physical card count column leaves the node digest.
ALTER TABLE daily_node_digests DROP COLUMN IF EXISTS node_gpu_cards;
