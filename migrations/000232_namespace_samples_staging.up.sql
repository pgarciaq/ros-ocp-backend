-- #1005 (V20-LEG1-S17-01): per-manifest staging for NAMESPACE metric samples,
-- mirroring container_metric_samples_staging (#758).
--
-- Namespace digests were computed per FILE and written with a full-replacement
-- upsert, so when the operator split a namespace CSV at the packaging
-- threshold the stored digest kept only the last part's samples (percentiles,
-- sample_count and the quota snapshot reflected part N alone). The batch
-- stages raw samples here past its in-memory threshold; the manifest finalize
-- computes each namespace-day digest from the union of all parts.
--
-- Run-scoped from birth (#1006): run_id owns the rows, so overlapping runs for
-- one manifest neither delete nor read each other's samples. UNLOGGED scratch:
-- crashes truncate it, and a killed run's residue is swept by age.
CREATE UNLOGGED TABLE IF NOT EXISTS namespace_metric_samples_staging (
    run_id UUID NOT NULL,
    manifest_id TEXT NOT NULL,
    org_id TEXT NOT NULL,
    cluster_uuid UUID NOT NULL,
    namespace TEXT NOT NULL,
    bucket_date DATE NOT NULL,
    schedule_type TEXT NOT NULL,
    interval_start TIMESTAMPTZ NOT NULL,
    cpu_request_mc BIGINT NOT NULL DEFAULT 0,
    cpu_usage_mc BIGINT NOT NULL DEFAULT 0,
    mem_request_kib BIGINT NOT NULL DEFAULT 0,
    mem_usage_kib BIGINT NOT NULL DEFAULT 0,
    -- The digest's quota-snapshot columns are computed from the key's samples
    -- (MAX per day), so they must survive staging as well as feeding the
    -- separate daily_namespace_quota_digests table.
    quota_name TEXT NOT NULL DEFAULT '',
    cpu_request_hard_mc BIGINT NOT NULL DEFAULT 0,
    cpu_limit_hard_mc BIGINT NOT NULL DEFAULT 0,
    memory_request_hard_bytes BIGINT NOT NULL DEFAULT 0,
    memory_limit_hard_bytes BIGINT NOT NULL DEFAULT 0,
    cpu_request_used_mc BIGINT NOT NULL DEFAULT 0,
    cpu_limit_used_mc BIGINT NOT NULL DEFAULT 0,
    memory_request_used_bytes BIGINT NOT NULL DEFAULT 0,
    memory_limit_used_bytes BIGINT NOT NULL DEFAULT 0,
    storage_request_hard_bytes BIGINT NOT NULL DEFAULT 0,
    storage_request_used_bytes BIGINT NOT NULL DEFAULT 0,
    pods_hard BIGINT NOT NULL DEFAULT 0,
    pods_used BIGINT NOT NULL DEFAULT 0,
    object_count_hard BIGINT NOT NULL DEFAULT 0,
    object_count_used BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_namespace_samples_staging_manifest_run
    ON namespace_metric_samples_staging (manifest_id, run_id);
CREATE INDEX IF NOT EXISTS idx_namespace_samples_staging_created
    ON namespace_metric_samples_staging (created_at);
