-- #1233: reverse the expand/prepare migration only when no post-242 state
-- would be lost. Every guard runs after its protected tables are locked and
-- before any destructive DDL; the whole file is one transaction.
--
-- capacity_complete is intentionally NOT guarded: it is derived state. Re-up
-- recreates it as FALSE for legacy rows and reconciliation re-certifies it.
-- Object counts are observations and remain guarded.

BEGIN;
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

-- Resolve the application schema from the migration-time installation record,
-- never from the caller's search_path, and acquire the strongest locks before
-- any guard query. The order is deterministic and includes staging; control
-- tables are locked only after the application tables.
DO $$
DECLARE
    app_schema NAME;
    target     RECORD;
    v_found    BOOLEAN;
BEGIN
    SELECT i.application_schema INTO STRICT app_schema
    FROM ros_quota_control.quota_used_installation i
    WHERE i.id = TRUE;

    PERFORM pg_catalog.set_config(
        'search_path',
        pg_catalog.format('%I, pg_catalog, pg_temp', app_schema),
        TRUE
    );

    FOR target IN
        SELECT v.table_name
        FROM (VALUES
            ('cluster_quota_recommendation_history'),
            ('cluster_quota_recommendation_sets'),
            ('daily_cluster_quota_digests'),
            ('daily_namespace_quota_digests'),
            ('namespace_metric_samples_staging'),
            ('quota_recommendation_history'),
            ('quota_recommendation_sets')
        ) AS v(table_name)
        ORDER BY v.table_name
    LOOP
        EXECUTE pg_catalog.format(
            'LOCK TABLE %I.%I IN ACCESS EXCLUSIVE MODE',
            app_schema, target.table_name
        );
    END LOOP;

    LOCK TABLE ros_quota_control.quota_used_installation IN ACCESS EXCLUSIVE MODE;
    LOCK TABLE ros_quota_control.quota_used_writer_fence IN ACCESS EXCLUSIVE MODE;

    -- Fence state guard. A missing singleton is an integrity failure, not an
    -- invitation to perform destructive DDL.
    IF NOT EXISTS (
        SELECT 1 FROM ros_quota_control.quota_used_writer_fence WHERE id = TRUE
    ) THEN
        RAISE EXCEPTION 'downgrade 000243 blocked: quota used writer fence singleton is missing';
    END IF;
    IF EXISTS (
        SELECT 1 FROM ros_quota_control.quota_used_writer_fence
        WHERE id = TRUE AND active
    ) THEN
        RAISE EXCEPTION 'downgrade 000243 blocked: quota used writer fence is active';
    END IF;

    -- Mask guard runs before the marker guard. If the mask guard were missing,
    -- checking markers first would mask that defect for the four tables that
    -- carry both marker and mask.
    FOR target IN
        SELECT v.table_name
        FROM (VALUES
            ('cluster_quota_recommendation_sets'),
            ('daily_cluster_quota_digests'),
            ('daily_namespace_quota_digests'),
            ('namespace_metric_samples_staging'),
            ('quota_recommendation_sets')
        ) AS v(table_name)
        ORDER BY v.table_name
    LOOP
        EXECUTE pg_catalog.format(
            'SELECT EXISTS (SELECT 1 FROM %I.%I WHERE used_input_mask <> 0)',
            app_schema, target.table_name
        ) INTO v_found;
        IF v_found THEN
            RAISE EXCEPTION 'downgrade 000243 blocked: used_input_mask is non-zero';
        END IF;
    END LOOP;

    -- Provenance marker guard.
    FOR target IN
        SELECT v.table_name
        FROM (VALUES
            ('cluster_quota_recommendation_history'),
            ('cluster_quota_recommendation_sets'),
            ('daily_cluster_quota_digests'),
            ('daily_namespace_quota_digests'),
            ('quota_recommendation_history'),
            ('quota_recommendation_sets')
        ) AS v(table_name)
        ORDER BY v.table_name
    LOOP
        EXECUTE pg_catalog.format(
            'SELECT EXISTS (SELECT 1 FROM %I.%I WHERE used_semantics = 1)',
            app_schema, target.table_name
        ) INTO v_found;
        IF v_found THEN
            RAISE EXCEPTION 'downgrade 000243 blocked: used_semantics marker 1 rows exist';
        END IF;
    END LOOP;

    -- Object-count observation guard, independent per table and column.
    FOR target IN
        SELECT * FROM (VALUES
            ('cluster_quota_recommendation_sets', 'object_count_hard'),
            ('cluster_quota_recommendation_sets', 'object_count_used'),
            ('quota_recommendation_sets', 'object_count_hard'),
            ('quota_recommendation_sets', 'object_count_used')
        ) AS v(table_name, column_name)
    LOOP
        EXECUTE pg_catalog.format(
            'SELECT EXISTS (SELECT 1 FROM %I.%I WHERE %I IS NOT NULL)',
            app_schema, target.table_name, target.column_name
        ) INTO v_found;
        IF v_found THEN
            RAISE EXCEPTION 'downgrade 000243 blocked: new object_count state in %.%',
                target.table_name, target.column_name;
        END IF;
    END LOOP;

    -- Nullability guard for exactly the version-242 NOT NULL used columns.
    FOR target IN
        SELECT * FROM (VALUES
            ('namespace_metric_samples_staging', 'cpu_limit_used_mc'),
            ('namespace_metric_samples_staging', 'cpu_request_used_mc'),
            ('namespace_metric_samples_staging', 'memory_limit_used_bytes'),
            ('namespace_metric_samples_staging', 'memory_request_used_bytes'),
            ('namespace_metric_samples_staging', 'object_count_used'),
            ('namespace_metric_samples_staging', 'pods_used'),
            ('namespace_metric_samples_staging', 'storage_request_used_bytes')
        ) AS v(table_name, column_name)
    LOOP
        EXECUTE pg_catalog.format(
            'SELECT EXISTS (SELECT 1 FROM %I.%I WHERE %I IS NULL)',
            app_schema, target.table_name, target.column_name
        ) INTO v_found;
        IF v_found THEN
            RAISE EXCEPTION 'downgrade 000243 blocked: NULL in newly nullable used column %.%',
                target.table_name, target.column_name;
        END IF;
    END LOOP;
END;
$$;

-- Remove triggers first, then their functions. Names are resolved through the
-- transaction-local trusted application path established above.
DROP TRIGGER IF EXISTS qwf_stmt_ns_quota_digests ON daily_namespace_quota_digests;
DROP TRIGGER IF EXISTS qwf_row_ns_quota_digests ON daily_namespace_quota_digests;
DROP TRIGGER IF EXISTS qwf_stmt_cl_quota_digests ON daily_cluster_quota_digests;
DROP TRIGGER IF EXISTS qwf_row_cl_quota_digests ON daily_cluster_quota_digests;
DROP TRIGGER IF EXISTS qwf_stmt_ns_rec_sets ON quota_recommendation_sets;
DROP TRIGGER IF EXISTS qwf_row_ns_rec_sets ON quota_recommendation_sets;
DROP TRIGGER IF EXISTS qwf_stmt_cl_rec_sets ON cluster_quota_recommendation_sets;
DROP TRIGGER IF EXISTS qwf_row_cl_rec_sets ON cluster_quota_recommendation_sets;
DROP TRIGGER IF EXISTS qwf_stmt_ns_rec_history ON quota_recommendation_history;
DROP TRIGGER IF EXISTS qwf_row_ns_rec_history ON quota_recommendation_history;
DROP TRIGGER IF EXISTS qwf_stmt_cl_rec_history ON cluster_quota_recommendation_history;
DROP TRIGGER IF EXISTS qwf_row_cl_rec_history ON cluster_quota_recommendation_history;

DROP FUNCTION IF EXISTS activate_quota_used_writer_fence();
DROP FUNCTION IF EXISTS quota_used_lock_target_schema();
DROP FUNCTION IF EXISTS quota_used_fence_row_guard();
DROP FUNCTION IF EXISTS quota_used_fence_statement_guard();
DROP FUNCTION IF EXISTS quota_used_writer_attested();

DROP TABLE IF EXISTS ros_quota_control.quota_used_writer_fence;
DROP TABLE IF EXISTS ros_quota_control.quota_used_installation;
DROP SCHEMA IF EXISTS ros_quota_control;

-- Restore the exact version-242 NOT NULL set after the guard proved it safe.
ALTER TABLE namespace_metric_samples_staging
    ALTER COLUMN cpu_request_used_mc SET NOT NULL,
    ALTER COLUMN cpu_limit_used_mc SET NOT NULL,
    ALTER COLUMN memory_request_used_bytes SET NOT NULL,
    ALTER COLUMN memory_limit_used_bytes SET NOT NULL,
    ALTER COLUMN storage_request_used_bytes SET NOT NULL,
    ALTER COLUMN pods_used SET NOT NULL,
    ALTER COLUMN object_count_used SET NOT NULL;

ALTER TABLE quota_recommendation_sets
    DROP COLUMN IF EXISTS capacity_complete,
    DROP COLUMN IF EXISTS object_count_used,
    DROP COLUMN IF EXISTS object_count_hard;

ALTER TABLE cluster_quota_recommendation_sets
    DROP COLUMN IF EXISTS capacity_complete,
    DROP COLUMN IF EXISTS object_count_used,
    DROP COLUMN IF EXISTS object_count_hard;

ALTER TABLE namespace_metric_samples_staging
    DROP COLUMN IF EXISTS used_input_mask;

ALTER TABLE daily_namespace_quota_digests
    DROP COLUMN IF EXISTS used_input_mask,
    DROP COLUMN IF EXISTS used_semantics;

ALTER TABLE daily_cluster_quota_digests
    DROP COLUMN IF EXISTS used_input_mask,
    DROP COLUMN IF EXISTS used_semantics;

ALTER TABLE quota_recommendation_sets
    DROP COLUMN IF EXISTS used_input_mask,
    DROP COLUMN IF EXISTS used_semantics;

ALTER TABLE cluster_quota_recommendation_sets
    DROP COLUMN IF EXISTS used_input_mask,
    DROP COLUMN IF EXISTS used_semantics;

ALTER TABLE quota_recommendation_history
    DROP COLUMN IF EXISTS used_semantics;

ALTER TABLE cluster_quota_recommendation_history
    DROP COLUMN IF EXISTS used_semantics;

COMMIT;