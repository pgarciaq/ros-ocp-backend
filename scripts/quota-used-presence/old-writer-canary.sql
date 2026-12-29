-- Run as the legacy runtime principal in the approved cutover session.
-- A proven existing row is required at each grain. No mutations are committed.
BEGIN ISOLATION LEVEL REPEATABLE READ;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '10s';
SELECT pg_catalog.set_config('search_path', pg_catalog.format('%I, pg_catalog, pg_temp', :'app_schema'), TRUE),
       pg_catalog.set_config('ros.canary_org_id', :'org_id', TRUE),
       pg_catalog.set_config('ros.canary_cluster_uuid', :'cluster_uuid', TRUE)
\gset

DO $canary$
DECLARE
    org TEXT := pg_catalog.current_setting('ros.canary_org_id');
    cluster UUID := pg_catalog.current_setting('ros.canary_cluster_uuid')::UUID;
    target RECORD;
    row_before JSONB;
    row_after JSONB;
    match_key TEXT;
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM ros_quota_control.quota_used_writer_fence WHERE id AND active
    ) THEN
        RAISE EXCEPTION 'old-writer canary requires an active fence';
    END IF;
    IF pg_catalog.current_setting('ros.quota_used_writer', TRUE) = 'v1' THEN
        RAISE EXCEPTION 'old-writer canary requires an unattested runtime connection';
    END IF;

    FOR target IN
        SELECT * FROM (VALUES
            ('quota_recommendation_sets', 'namespace, quota_name',
             'namespace = $3->>''namespace'' AND quota_name = $3->>''quota_name'''),
            ('cluster_quota_recommendation_sets', 'cluster_quota_name',
             'cluster_quota_name = $3->>''cluster_quota_name''')
        ) AS grains(table_name, key_order, key_predicate)
    LOOP
        EXECUTE pg_catalog.format(
            'SELECT to_jsonb(r) FROM %I r WHERE org_id = $1 AND cluster_uuid = $2 ORDER BY %s LIMIT 1',
            target.table_name, target.key_order
        ) INTO row_before USING org, cluster;
        IF row_before IS NULL THEN
            RAISE EXCEPTION 'old-writer canary requires an existing row in %', target.table_name;
        END IF;
        match_key := 'org_id = $1 AND cluster_uuid = $2 AND ' || target.key_predicate;

        BEGIN
            EXECUTE pg_catalog.format(
                'UPDATE %I SET updated_at = clock_timestamp() WHERE %s', target.table_name, match_key
            ) USING org, cluster, row_before;
            RAISE EXCEPTION 'old-writer canary: write unexpectedly succeeded on %', target.table_name;
        EXCEPTION WHEN SQLSTATE '42501' THEN
            IF SQLERRM NOT LIKE 'quota used writer fence:%' THEN
                RAISE;
            END IF;
        END;
        EXECUTE pg_catalog.format(
            'SELECT to_jsonb(r) FROM %I r WHERE %s', target.table_name, match_key
        ) INTO STRICT row_after USING org, cluster, row_before;
        IF row_after IS DISTINCT FROM row_before THEN
            RAISE EXCEPTION 'old-writer canary: row changed in %', target.table_name;
        END IF;
        RAISE NOTICE 'old-writer canary: % rejected with SQLSTATE 42501; matched row unchanged',
            target.table_name;
    END LOOP;
END;
$canary$;

ROLLBACK;
