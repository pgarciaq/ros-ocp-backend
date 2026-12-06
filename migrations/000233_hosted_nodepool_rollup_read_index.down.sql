-- #1077: the read index is an additive performance structure; the predecessor
-- contract (000209's table without it) remains valid, so the downgrade simply
-- drops it.
DROP INDEX IF EXISTS idx_hosted_nodepool_rollups_org_hc_window;
