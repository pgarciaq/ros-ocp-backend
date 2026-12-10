-- #1096: the column always held millicores, but was named after cores because
-- the writer divided before storing (pgrec/quota.go: 1500 mC wrote 1, and
-- 900 mC wrote 0, which nullableInt64 turned into NULL). Rename it to say what
-- it holds, then backfill the whole cores that are actually stored.
--
-- The rename is the safety property: a column called savings_cpu_cores_freed
-- holding millicores would be the next truncation bug, and stale code after
-- the rename fails loudly (column does not exist) instead of mispricing
-- silently.
ALTER TABLE cluster_quota_recommendation_sets
    RENAME COLUMN savings_cpu_cores_freed TO savings_cpu_millicores_freed;

-- At this point every non-NULL value came from an integer division by 1000, so
-- the stored number is whole cores and the reconstruction is exact. NULL stays
-- NULL: no freed CPU was recorded, and 0 is not a value the predecessor writer
-- could produce.
UPDATE cluster_quota_recommendation_sets
SET savings_cpu_millicores_freed = savings_cpu_millicores_freed * 1000
WHERE savings_cpu_millicores_freed IS NOT NULL;

-- Rollout note (#1164, V21-LEG1-S22-02): the rename is breaking in both
-- directions, because old code names the old column on both sides. A new
-- reader applied before the rename fails on "column does not exist"; an old
-- reader or writer running after it fails the same way — cluster-quota reads
-- answer 503 and cluster-quota recommendation writes error until the old pods
-- are gone. So apply this migration inside the rollout that ships the new
-- image, with the cluster-quota readers and writers stopped, or accept that
-- window. Existing rows keep their values either way: the failure is
-- code-version only, never data.
--
-- The value this migration computes is also known to be short: the predecessor
-- writer had already truncated the saving to whole cores before the ×1000, so
-- a 1500 mC saving is stored as 1000. 000237 re-derives it exactly from
-- cpu_request_hard - cpu_request_recommended on every database that ran this
-- migration; see its header for the identity and the residual census.
