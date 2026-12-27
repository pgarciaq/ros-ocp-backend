-- #1233: separate validation unit for the 000243 expand.
--
-- Run only after 000243 has committed, in its own transaction:
--
--   psql -X -v ON_ERROR_STOP=1 -f validate-schema-243.sql "$DATABASE_URL"
--
-- This file never activates the writer fence and never changes migration
-- bookkeeping. It validates exactly the CHECK constraints installed NOT VALID
-- by 000243. PostgreSQL CHECK validation takes SHARE UPDATE EXCLUSIVE, which
-- remains compatible with the old writer's concurrent ROW EXCLUSIVE DML.
--
-- Any failed precondition raises before the first VALIDATE CONSTRAINT. A
-- failed validation leaves the expand installed, the fence inactive, and the
-- new-row checks enforced; it does not roll the expand back.

BEGIN;
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '5min';

DO $validation_precondition$
DECLARE
    app_schema       NAME;
    expected_checks  INTEGER := 17;
    found_checks     INTEGER;
    validated_checks INTEGER;
    migration_version INTEGER;
    migration_dirty   BOOLEAN;
    fence_active      BOOLEAN;
    fence_activated_at TIMESTAMPTZ;
    fence_activated_by TEXT;
BEGIN
    -- Use the same application-schema resolution as the expand, then pin the
    -- transaction. pg_temp is explicitly last so a caller temp relation cannot
    -- redirect validation or the migration-version precondition.
    SELECT n.nspname INTO STRICT app_schema
    FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    WHERE c.relname = 'daily_namespace_quota_digests'
      AND c.relkind IN ('r', 'p')
      AND c.relpersistence = 'p'
      AND n.nspname = ANY (pg_catalog.current_schemas(TRUE))
    ORDER BY pg_catalog.array_position(
        pg_catalog.current_schemas(TRUE), n.nspname
    )
    LIMIT 1;

    IF app_schema IN ('pg_catalog', 'information_schema')
       OR app_schema LIKE 'pg\_toast%' ESCAPE '\' THEN
        RAISE EXCEPTION 'schema 243 validation: refusing system application schema %', app_schema;
    END IF;

    PERFORM pg_catalog.set_config(
        'search_path',
        pg_catalog.format('%I, pg_catalog, pg_temp', app_schema),
        TRUE
    );

    -- golang-migrate records the target version as dirty before running a
    -- migration. A successful 000243 therefore leaves exactly one clean row.
    IF pg_catalog.to_regclass('schema_migrations') IS NULL THEN
        RAISE EXCEPTION 'schema 243 validation: schema_migrations is missing';
    END IF;
    SELECT version, dirty INTO migration_version, migration_dirty
    FROM schema_migrations;
    IF migration_version IS DISTINCT FROM 243 OR migration_dirty IS DISTINCT FROM FALSE THEN
        RAISE EXCEPTION 'schema 243 validation: expected clean migration 243, got version %, dirty %',
            migration_version, migration_dirty;
    END IF;

    -- The fixed control relation cannot be redirected by search_path or TEMP.
    IF pg_catalog.to_regclass('ros_quota_control.quota_used_writer_fence') IS NULL
       OR pg_catalog.to_regclass('ros_quota_control.quota_used_installation') IS NULL THEN
        RAISE EXCEPTION 'schema 243 validation: fixed control objects are missing';
    END IF;
    SELECT active, activated_at, activated_by
    INTO fence_active, fence_activated_at, fence_activated_by
    FROM ros_quota_control.quota_used_writer_fence
    WHERE id = TRUE;
    IF NOT FOUND
       OR fence_active IS DISTINCT FROM FALSE
       OR fence_activated_at IS NOT NULL
       OR fence_activated_by IS NOT NULL THEN
        RAISE EXCEPTION 'schema 243 validation: writer fence is not in its pristine inactive state';
    END IF;

    -- Fail if the expand is incomplete. Already-validated constraints are
    -- allowed so a repeated validation remains an idempotent verification.
    WITH expected(table_name, constraint_name) AS (
        VALUES
            ('daily_namespace_quota_digests', 'chk_used_semantics'),
            ('daily_namespace_quota_digests', 'chk_used_input_mask_range'),
            ('daily_namespace_quota_digests', 'chk_used_semantics_mask'),
            ('daily_cluster_quota_digests', 'chk_used_semantics'),
            ('daily_cluster_quota_digests', 'chk_used_input_mask_range'),
            ('daily_cluster_quota_digests', 'chk_used_semantics_mask'),
            ('quota_recommendation_sets', 'chk_used_semantics'),
            ('quota_recommendation_sets', 'chk_used_input_mask_range'),
            ('quota_recommendation_sets', 'chk_used_semantics_mask'),
            ('quota_recommendation_sets', 'chk_capacity_complete_requires_presence'),
            ('cluster_quota_recommendation_sets', 'chk_used_semantics'),
            ('cluster_quota_recommendation_sets', 'chk_used_input_mask_range'),
            ('cluster_quota_recommendation_sets', 'chk_used_semantics_mask'),
            ('cluster_quota_recommendation_sets', 'chk_capacity_complete_requires_presence'),
            ('quota_recommendation_history', 'chk_used_semantics'),
            ('cluster_quota_recommendation_history', 'chk_used_semantics'),
            ('namespace_metric_samples_staging', 'chk_used_input_mask_range')
    ), resolved AS (
        SELECT c.convalidated
        FROM expected e
        JOIN pg_catalog.pg_constraint c ON c.conname = e.constraint_name
        JOIN pg_catalog.pg_class t ON t.oid = c.conrelid
        JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
        WHERE n.nspname = app_schema
          AND t.relname = e.table_name
          AND c.contype = 'c'
    )
    SELECT count(*), count(*) FILTER (WHERE convalidated)
    INTO found_checks, validated_checks
    FROM resolved;

    IF found_checks <> expected_checks THEN
        RAISE EXCEPTION 'schema 243 validation: expected % new checks, found %',
            expected_checks, found_checks;
    END IF;

    -- Ordinary old-writer DML changes marker-0/mask-0 rows only, so it may
    -- proceed concurrently. These checks are always enforced for new rows.
    IF validated_checks < 0 OR validated_checks > expected_checks THEN
        RAISE EXCEPTION 'schema 243 validation: impossible validation state %', validated_checks;
    END IF;
END;
$validation_precondition$;

-- One ALTER per table minimizes repeated lock acquisition while retaining the
-- bounded per-lock wait. No other relation is validated or rewritten.
ALTER TABLE daily_namespace_quota_digests
    VALIDATE CONSTRAINT chk_used_semantics,
    VALIDATE CONSTRAINT chk_used_input_mask_range,
    VALIDATE CONSTRAINT chk_used_semantics_mask;

ALTER TABLE daily_cluster_quota_digests
    VALIDATE CONSTRAINT chk_used_semantics,
    VALIDATE CONSTRAINT chk_used_input_mask_range,
    VALIDATE CONSTRAINT chk_used_semantics_mask;

ALTER TABLE quota_recommendation_sets
    VALIDATE CONSTRAINT chk_used_semantics,
    VALIDATE CONSTRAINT chk_used_input_mask_range,
    VALIDATE CONSTRAINT chk_used_semantics_mask,
    VALIDATE CONSTRAINT chk_capacity_complete_requires_presence;

ALTER TABLE cluster_quota_recommendation_sets
    VALIDATE CONSTRAINT chk_used_semantics,
    VALIDATE CONSTRAINT chk_used_input_mask_range,
    VALIDATE CONSTRAINT chk_used_semantics_mask,
    VALIDATE CONSTRAINT chk_capacity_complete_requires_presence;

ALTER TABLE quota_recommendation_history
    VALIDATE CONSTRAINT chk_used_semantics;

ALTER TABLE cluster_quota_recommendation_history
    VALIDATE CONSTRAINT chk_used_semantics;

ALTER TABLE namespace_metric_samples_staging
    VALIDATE CONSTRAINT chk_used_input_mask_range;

COMMIT;