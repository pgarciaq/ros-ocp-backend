-- COST-7274: Normalize existing workload_type values to lowercase.
-- New ingestion already stores lowercase via strings.ToLower() in csvparser.go,
-- but pre-existing rows may contain PascalCase values (e.g. "DaemonSet").
--
-- #1077: this file rewrites seven of the largest tables inside golang-migrate's
-- single transaction. On a fresh install no row matches (the WHERE is a scan
-- that touches nothing); on an install whose rows predate lowercase ingestion
-- every row matches, so the transaction holds row locks and bloats the largest
-- tables for the whole rewrite with no way to commit in between. Both branches
-- are correct, but the second is operationally expensive and used to be silent.
--
-- The DO block warns before the writes when a participating table is large
-- enough for the rewrite to matter (>= 100000 estimated rows), naming the
-- out-of-band pre-step:
--   scripts/pre-normalize-workload-type.sh   (batched, committable)
--   docs/operations/large-table-migrations.md "Large-table data rewrites"
-- An operator who runs the pre-step first makes every UPDATE below touch zero
-- rows. The normalization is idempotent (LOWER(LOWER(x)) = LOWER(x)), so
-- running the pre-step and then the migration is safe in either order.
DO $$
DECLARE
    tbl        TEXT;
    estimated  BIGINT;
    large      TEXT[] := '{}';
    threshold  BIGINT := 100000;
BEGIN
    FOREACH tbl IN ARRAY ARRAY[
        'daily_container_digests',
        'container_usage_samples',
        'recommendation_sets',
        'gpu_container_digests',
        'org_container_keys',
        'recommendation_quality',
        'workloads'
    ] LOOP
        -- reltuples is the planner's estimate from the last ANALYZE/VACUUM:
        -- cheap to read and good enough for an advisory. -1 means "never
        -- analyzed"; a table that has never been analyzed on an install with
        -- real data is not something a migration can judge, and a just-created
        -- install has nothing to normalize, so unknown stays silent.
        SELECT GREATEST(reltuples, 0)::BIGINT INTO estimated
        FROM pg_class WHERE oid = to_regclass(tbl);
        IF estimated >= threshold THEN
            large := large || format('%s (~%s rows)', tbl, estimated);
        END IF;
    END LOOP;
    IF array_length(large, 1) > 0 THEN
        RAISE WARNING
            '000152 rewrites workload_type on large tables inside ONE migration transaction: %. '
            'If this install predates lowercase ingestion, pre-normalize in committed batches first: '
            'scripts/pre-normalize-workload-type.sh (docs/operations/large-table-migrations.md, '
            '"Large-table data rewrites"). The UPDATEs below then touch zero rows.',
            array_to_string(large, ', ');
    END IF;
END $$;

UPDATE daily_container_digests SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
UPDATE container_usage_samples SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
UPDATE recommendation_sets SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
UPDATE gpu_container_digests SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
UPDATE org_container_keys SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
UPDATE recommendation_quality SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
UPDATE workloads SET workload_type = LOWER(workload_type) WHERE workload_type != LOWER(workload_type);
