-- #1164: 000228 repriced the freed-CPU saving by multiplying a value its
-- predecessor writer had already truncated to whole cores. That writer stored
-- cpu_request_hard and cpu_request_recommended as exact millicores and divided
-- only the saving (librobne/pgrec/quota.go: 1500 mC wrote 1, and 900 mC wrote
-- 0, which the nullable helper turned into NULL). Multiplying those whole cores
-- by 1000 kept the truncation: a recommendation that freed 1500 mC stored 1000,
-- a 33% understatement, and up to 99.9% at the worst truncation.
--
-- The exact value was available all along. librobne/quota/cluster.go derives the
-- saving as CPURequestHardMC - Recommended.CPURequestMillicores, and only when
-- hard > 0, rec > 0 and rec < hard; the zero that a sub-millicore saving cannot
-- produce is what the nullable helper maps to NULL. Every row carrying a saving
-- therefore has both operands and rec < hard, and the delta reproduces it
-- exactly. This migration re-derives it:
--
--   * savings stored but truncated becomes hard - rec;
--   * savings lost to NULL because the truncation produced 0 — a real saving
--     under 1000 mC — becomes hard - rec as well.
--
-- The predicate is the writer's own invariant, so a row the current writer
-- produced already satisfies it and is not touched, and re-running this
-- migration updates nothing: it normalises to the invariant instead of
-- repairing a one-time row set. A row whose operands show no tighten (rec >=
-- hard, rec = 0, or either operand NULL) keeps exactly what it had, so this
-- cannot invent a saving.
--
-- Left alone, deliberately: a row with an unusable operand pair that still
-- stores a saving. No writer produces one — both operands are written in the
-- same statement as the saving — so the expected count is zero. The residual
-- census is:
--
--   SELECT count(*) FROM cluster_quota_recommendation_sets
--   WHERE savings_cpu_millicores_freed IS NOT NULL
--     AND (cpu_request_hard IS NULL
--          OR cpu_request_recommended IS NULL
--          OR cpu_request_recommended <= 0
--          OR cpu_request_hard <= cpu_request_recommended);
--
-- updated_at is not bumped: it records when the recommendation was produced,
-- and this is a representation repair, not a new recommendation.
UPDATE cluster_quota_recommendation_sets
SET savings_cpu_millicores_freed = cpu_request_hard - cpu_request_recommended
WHERE cpu_request_hard IS NOT NULL
  AND cpu_request_recommended IS NOT NULL
  AND cpu_request_recommended > 0
  AND cpu_request_hard > cpu_request_recommended
  AND savings_cpu_millicores_freed IS DISTINCT FROM cpu_request_hard - cpu_request_recommended;

-- Rollout note: none required. The column, its name and its unit are unchanged,
-- and this statement only rewrites stored values, so readers and writers on
-- either side of the rollout are unaffected.
