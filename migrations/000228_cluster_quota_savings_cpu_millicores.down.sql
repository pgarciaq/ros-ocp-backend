-- #1096 rollback: restore whole cores (truncating, as the predecessor writer
-- did) under the old name. NULLIF keeps the predecessor's representation of
-- "no saving recorded": it stored sub-core values as NULL, not 0.
UPDATE cluster_quota_recommendation_sets
SET savings_cpu_millicores_freed = NULLIF(savings_cpu_millicores_freed / 1000, 0)
WHERE savings_cpu_millicores_freed IS NOT NULL;

ALTER TABLE cluster_quota_recommendation_sets
    RENAME COLUMN savings_cpu_millicores_freed TO savings_cpu_cores_freed;
