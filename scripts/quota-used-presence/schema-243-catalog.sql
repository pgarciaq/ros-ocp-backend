-- #1233: deterministic, normalized catalog snapshot for schema 243.
--
-- Invoke with tuples-only, unaligned output and stop on the first error:
--
--   psql -X -A -t -v ON_ERROR_STOP=1 -f schema-243-catalog.sql "$DATABASE_URL"
--
-- The first line is [expand], [validated], [mixed], or [invalid], derived from
-- the complete new-check set. Compare that section with the corresponding
-- section of schema-243-expected.txt for both a fresh 0->243 database and an
-- upgraded 242->243 database, after expand and after separate validation.

BEGIN;
SET TRANSACTION READ ONLY;

DO $catalog_schema$
DECLARE
    app_schema NAME;
BEGIN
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

    PERFORM pg_catalog.set_config(
        'search_path',
        pg_catalog.format('%I, pg_catalog, pg_temp', app_schema),
        TRUE
    );
END;
$catalog_schema$;

-- Phase/validation state. A missing or mixed constraint set cannot be made to
-- look like either expected artifact by choosing the right section.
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
    SELECT e.table_name, e.constraint_name, c.convalidated
    FROM expected e
    LEFT JOIN pg_catalog.pg_constraint c
      ON c.conname = e.constraint_name
     AND c.contype = 'c'
     AND c.conrelid = pg_catalog.to_regclass(e.table_name)
), state AS (
    SELECT
        count(*) AS expected_count,
        count(convalidated) AS found_count,
        count(*) FILTER (WHERE convalidated) AS validated_count
    FROM resolved
)
SELECT '[' || CASE
    WHEN found_count <> expected_count THEN 'invalid'
    WHEN validated_count = expected_count THEN 'validated'
    WHEN validated_count = 0 THEN 'expand'
    ELSE 'mixed'
END || ']' FROM state;

-- Every column, including defaults and nullability, for each relation whose
-- shape is owned by this change.
WITH target(schema_kind, schema_name, table_name) AS (
    VALUES
        ('APP', current_schema(), 'daily_namespace_quota_digests'),
        ('APP', current_schema(), 'daily_cluster_quota_digests'),
        ('APP', current_schema(), 'quota_recommendation_sets'),
        ('APP', current_schema(), 'cluster_quota_recommendation_sets'),
        ('APP', current_schema(), 'quota_recommendation_history'),
        ('APP', current_schema(), 'cluster_quota_recommendation_history'),
        ('APP', current_schema(), 'namespace_metric_samples_staging'),
        ('CONTROL', 'ros_quota_control', 'quota_used_installation'),
        ('CONTROL', 'ros_quota_control', 'quota_used_writer_fence')
)
SELECT pg_catalog.concat_ws('|',
    'column', t.schema_kind, t.table_name, a.attnum,
    a.attname, pg_catalog.format_type(a.atttypid, a.atttypmod),
    CASE WHEN a.attnotnull THEN 'NOT NULL' ELSE 'NULL' END,
    COALESCE(pg_catalog.pg_get_expr(d.adbin, d.adrelid), '')
)
FROM target t
JOIN pg_catalog.pg_namespace n ON n.nspname = t.schema_name
JOIN pg_catalog.pg_class c ON c.relnamespace = n.oid AND c.relname = t.table_name
JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
LEFT JOIN pg_catalog.pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attnum > 0 AND NOT a.attisdropped
ORDER BY t.schema_kind, t.table_name, a.attnum;

-- All CHECK constraints on the affected application tables, with validation
-- state and the canonical server-generated expression.
WITH target(table_name) AS (
    VALUES
        ('daily_namespace_quota_digests'),
        ('daily_cluster_quota_digests'),
        ('quota_recommendation_sets'),
        ('cluster_quota_recommendation_sets'),
        ('quota_recommendation_history'),
        ('cluster_quota_recommendation_history'),
        ('namespace_metric_samples_staging')
)
SELECT pg_catalog.concat_ws('|',
    'check', t.table_name, c.conname, c.convalidated,
    pg_catalog.pg_get_constraintdef(c.oid, FALSE)
)
FROM target t
JOIN pg_catalog.pg_class rel ON rel.relname = t.table_name
JOIN pg_catalog.pg_namespace n
  ON n.oid = rel.relnamespace AND n.nspname = current_schema()
JOIN pg_catalog.pg_constraint c ON c.conrelid = rel.oid
WHERE c.contype = 'c'
ORDER BY t.table_name, c.conname;

-- Guard and activation functions. prosrc is hashed to keep the snapshot
-- readable while still detecting a changed implementation.
SELECT pg_catalog.concat_ws('|',
    'function', p.proname,
    pg_catalog.pg_get_function_identity_arguments(p.oid),
    pg_catalog.pg_get_function_result(p.oid),
    l.lanname, p.provolatile, p.proisstrict, p.prosecdef,
    COALESCE(pg_catalog.array_to_string(p.proconfig, ','), ''),
    pg_catalog.md5(p.prosrc)
)
FROM pg_catalog.pg_proc p
JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
JOIN pg_catalog.pg_language l ON l.oid = p.prolang
WHERE n.nspname = current_schema()
  AND p.proname IN (
      'quota_used_writer_attested',
      'quota_used_fence_statement_guard',
      'quota_used_fence_row_guard',
      'quota_used_lock_target_schema',
      'activate_quota_used_writer_fence'
  )
ORDER BY p.proname;

-- Statement and row guards on exactly the six canonical tables.
SELECT pg_catalog.concat_ws('|',
    'trigger', rel.relname, tr.tgname, tr.tgenabled,
    pg_catalog.replace(
        pg_catalog.replace(
            pg_catalog.pg_get_triggerdef(tr.oid, FALSE),
            'ON ' || current_schema() || '.', 'ON APP.'
        ),
        current_schema() || '.', ''
    )
)
FROM pg_catalog.pg_trigger tr
JOIN pg_catalog.pg_class rel ON rel.oid = tr.tgrelid
JOIN pg_catalog.pg_namespace n ON n.oid = rel.relnamespace
WHERE n.nspname = current_schema()
  AND rel.relname IN (
      'daily_namespace_quota_digests',
      'daily_cluster_quota_digests',
      'quota_recommendation_sets',
      'cluster_quota_recommendation_sets',
      'quota_recommendation_history',
      'cluster_quota_recommendation_history'
  )
  AND NOT tr.tgisinternal
ORDER BY rel.relname, tr.tgname;

-- Explicit ACLs. Grantor/grantee are role names so the same private-DB owner
-- is compared across fresh and upgraded databases.
WITH acl_rows AS (
    SELECT 'schema_acl' AS kind, 'ros_quota_control' AS object_name,
           pg_catalog.pg_get_userbyid(x.grantor) AS grantor,
           CASE WHEN x.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(x.grantee) END AS grantee,
           x.privilege_type, x.is_grantable
    FROM pg_catalog.pg_namespace n
    CROSS JOIN LATERAL pg_catalog.aclexplode(n.nspacl) x
    WHERE n.nspname = 'ros_quota_control'

    UNION ALL
    SELECT 'table_acl', c.relname,
           pg_catalog.pg_get_userbyid(x.grantor),
           CASE WHEN x.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(x.grantee) END,
           x.privilege_type, x.is_grantable
    FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
    CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) x
    WHERE n.nspname = 'ros_quota_control'
      AND c.relname IN ('quota_used_installation', 'quota_used_writer_fence')

    UNION ALL
    SELECT 'function_acl', p.proname,
           pg_catalog.pg_get_userbyid(x.grantor),
           CASE WHEN x.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(x.grantee) END,
           x.privilege_type, x.is_grantable
    FROM pg_catalog.pg_proc p
    JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
    CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) x
    WHERE n.nspname = current_schema()
      AND p.proname IN (
          'quota_used_writer_attested',
          'quota_used_fence_statement_guard',
          'quota_used_fence_row_guard',
          'quota_used_lock_target_schema',
          'activate_quota_used_writer_fence'
      )
)
SELECT pg_catalog.concat_ws('|', kind, object_name, grantor, grantee,
                           privilege_type, is_grantable)
FROM acl_rows
ORDER BY kind, object_name, grantor, grantee, privilege_type;

-- Captured application schema and the singleton's inactive state.
SELECT pg_catalog.concat_ws('|', 'installation',
    CASE WHEN application_schema = current_schema() THEN 'APP' ELSE application_schema END
)
FROM ros_quota_control.quota_used_installation
WHERE id = TRUE;

SELECT pg_catalog.concat_ws('|', 'writer_fence', active,
    COALESCE(activated_at::text, ''), COALESCE(activated_by, ''))
FROM ros_quota_control.quota_used_writer_fence
WHERE id = TRUE;

-- Migration bookkeeping is part of a clean-243 catalog comparison.
SELECT pg_catalog.concat_ws('|', 'migration', version, dirty)
FROM schema_migrations;

COMMIT;