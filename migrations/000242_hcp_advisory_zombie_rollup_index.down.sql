-- #1170: the read index is an additive performance structure; the predecessor
-- contract (000201's table without it) remains valid, so the downgrade simply
-- drops it.
DROP INDEX IF EXISTS idx_hosted_api_bucket_rollups_org_cluster_hc_collected;
