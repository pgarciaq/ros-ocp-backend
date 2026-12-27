-- #1233 (D3): expand quota used-presence state and install the
-- inactive-by-default transaction writer fence.
--
-- Expand/prepare only. Existing rows stay in the legacy generation:
-- used_semantics = 0, used_input_mask = 0, capacity_complete = FALSE. No used
-- value is backfilled. New-semantics writes require BOTH an active singleton
-- fence AND transaction-local attestation through pgfence.RequireActiveTx.
-- Activation is a separately gated operational step; this migration never
-- activates the fence.
--
-- The complete file is one transaction. The migration driver may split on
-- semicolons, so the explicit BEGIN/COMMIT is load-bearing. New CHECKs are
-- NOT VALID and are validated by the separate, versioned post-commit artifact
-- scripts/quota-used-presence/validate-schema-243.sql.
--
-- Cost: constant-default catalog changes on six tables plus staging; no table
-- rewrite or historical value scan; one singleton lookup and one tx-local
-- set_config per attested write transaction; one statement-guard invocation
-- per fenced statement and one indexed singleton read per guarded row trigger
-- invocation. No per-row client round trip. Short ACCESS EXCLUSIVE windows are
-- bounded by lock_timeout; the separate validation does the data scan later.

BEGIN;
SET LOCAL lock_timeout = '5s';
-- Backstop only; rehearsal records the measured total. A timeout rolls the
-- entire expand back and leaves version 242 untouched.
SET LOCAL statement_timeout = '5min';

-- Resolve the application schema from the permanent version-242 table before
-- any DDL, then pin this migration transaction to it with pg_temp explicitly
-- last. Runtime functions receive the captured schema as a function-level
-- setting; the fixed control relation is always schema-qualified.
DO $$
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

    IF app_schema IN ('pg_catalog', 'information_schema')
       OR app_schema LIKE 'pg\_toast%' ESCAPE '\' THEN
        RAISE EXCEPTION 'quota used writer fence: refusing system application schema %', app_schema;
    END IF;

    PERFORM pg_catalog.set_config(
        'search_path',
        pg_catalog.format('%I, pg_catalog, pg_temp', app_schema),
        TRUE
    );
END;
$$;

-- ---------------------------------------------------------------------------
-- 1. Row provenance markers. Existing rows stay marker 0 (legacy).
-- ---------------------------------------------------------------------------
ALTER TABLE daily_namespace_quota_digests
    ADD COLUMN used_semantics SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_semantics CHECK (used_semantics IN (0, 1)) NOT VALID;

ALTER TABLE daily_cluster_quota_digests
    ADD COLUMN used_semantics SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_semantics CHECK (used_semantics IN (0, 1)) NOT VALID;

ALTER TABLE quota_recommendation_sets
    ADD COLUMN used_semantics SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_semantics CHECK (used_semantics IN (0, 1)) NOT VALID;

ALTER TABLE cluster_quota_recommendation_sets
    ADD COLUMN used_semantics SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_semantics CHECK (used_semantics IN (0, 1)) NOT VALID;

ALTER TABLE quota_recommendation_history
    ADD COLUMN used_semantics SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_semantics CHECK (used_semantics IN (0, 1)) NOT VALID;

ALTER TABLE cluster_quota_recommendation_history
    ADD COLUMN used_semantics SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_semantics CHECK (used_semantics IN (0, 1)) NOT VALID;

-- ---------------------------------------------------------------------------
-- 2. Per-resource input masks (seven UsedInputMask bits). Existing rows stay
-- zero: this is deliberately not an applicability backfill. On the four
-- tables that also carry a marker, legacy rows cannot acquire mask state.
-- Staging has no marker, so its mask is independent.
-- ---------------------------------------------------------------------------
ALTER TABLE daily_namespace_quota_digests
    ADD COLUMN used_input_mask SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_input_mask_range
        CHECK (used_input_mask BETWEEN 0 AND 127) NOT VALID,
    ADD CONSTRAINT chk_used_semantics_mask
        CHECK (used_semantics = 1 OR used_input_mask = 0) NOT VALID;

ALTER TABLE daily_cluster_quota_digests
    ADD COLUMN used_input_mask SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_input_mask_range
        CHECK (used_input_mask BETWEEN 0 AND 127) NOT VALID,
    ADD CONSTRAINT chk_used_semantics_mask
        CHECK (used_semantics = 1 OR used_input_mask = 0) NOT VALID;

ALTER TABLE quota_recommendation_sets
    ADD COLUMN used_input_mask SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_input_mask_range
        CHECK (used_input_mask BETWEEN 0 AND 127) NOT VALID,
    ADD CONSTRAINT chk_used_semantics_mask
        CHECK (used_semantics = 1 OR used_input_mask = 0) NOT VALID;

ALTER TABLE cluster_quota_recommendation_sets
    ADD COLUMN used_input_mask SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_input_mask_range
        CHECK (used_input_mask BETWEEN 0 AND 127) NOT VALID,
    ADD CONSTRAINT chk_used_semantics_mask
        CHECK (used_semantics = 1 OR used_input_mask = 0) NOT VALID;

ALTER TABLE namespace_metric_samples_staging
    ADD COLUMN used_input_mask SMALLINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT chk_used_input_mask_range
        CHECK (used_input_mask BETWEEN 0 AND 127) NOT VALID;

-- ---------------------------------------------------------------------------
-- 3. Recommendation-set object-count state and derived capacity completeness.
-- Existing rows are NULL / false: they are not certified complete.
-- capacity_complete is cheap to re-derive, so down may discard it; object
-- counts are observations and down guards their non-NULL state.
--
-- Presence rows may claim capacity_complete only when every participating
-- public hard>0 resource has a non-NULL used observation. Marker-0 rows are
-- deliberately exempt: public reads derive legacy completeness from the
-- original hard/used values and do not trust this derived column.
-- ---------------------------------------------------------------------------
ALTER TABLE quota_recommendation_sets
    ADD COLUMN object_count_hard BIGINT,
    ADD COLUMN object_count_used BIGINT,
    ADD COLUMN capacity_complete BOOLEAN NOT NULL DEFAULT FALSE,
    ADD CONSTRAINT chk_capacity_complete_requires_presence CHECK (
        used_semantics = 0
        OR NOT capacity_complete
        OR (
            (COALESCE(cpu_request_hard_millicores, 0) <= 0
                OR cpu_request_used_millicores IS NOT NULL)
            AND (COALESCE(cpu_limit_hard_millicores, 0) <= 0
                OR cpu_limit_used_millicores IS NOT NULL)
            AND (COALESCE(memory_request_hard_bytes, 0) <= 0
                OR memory_request_used_bytes IS NOT NULL)
            AND (COALESCE(memory_limit_hard_bytes, 0) <= 0
                OR memory_limit_used_bytes IS NOT NULL)
            AND (COALESCE(storage_request_hard_bytes, 0) <= 0
                OR storage_request_used_bytes IS NOT NULL)
            AND (COALESCE(pods_hard, 0) <= 0 OR pods_used IS NOT NULL)
        )
    ) NOT VALID;

ALTER TABLE cluster_quota_recommendation_sets
    ADD COLUMN object_count_hard BIGINT,
    ADD COLUMN object_count_used BIGINT,
    ADD COLUMN capacity_complete BOOLEAN NOT NULL DEFAULT FALSE,
    ADD CONSTRAINT chk_capacity_complete_requires_presence CHECK (
        used_semantics = 0
        OR NOT capacity_complete
        OR (
            (COALESCE(cpu_request_hard, 0) <= 0 OR cpu_request_used IS NOT NULL)
            AND (COALESCE(memory_request_hard, 0) <= 0
                OR memory_request_used IS NOT NULL)
            AND (COALESCE(storage_request_hard, 0) <= 0
                OR storage_request_used IS NOT NULL)
            AND (COALESCE(pods_hard, 0) <= 0 OR pods_used IS NOT NULL)
        )
    ) NOT VALID;

-- ---------------------------------------------------------------------------
-- 4. Nullable staging used columns. Version 242 has exactly these seven NOT
-- NULL used columns. Keep DEFAULT 0 so old writers retain their behavior while
-- explicit unknown becomes representable. Hard columns stay NOT NULL.
-- ---------------------------------------------------------------------------
ALTER TABLE namespace_metric_samples_staging
    ALTER COLUMN cpu_request_used_mc DROP NOT NULL,
    ALTER COLUMN cpu_limit_used_mc DROP NOT NULL,
    ALTER COLUMN memory_request_used_bytes DROP NOT NULL,
    ALTER COLUMN memory_limit_used_bytes DROP NOT NULL,
    ALTER COLUMN storage_request_used_bytes DROP NOT NULL,
    ALTER COLUMN pods_used DROP NOT NULL,
    ALTER COLUMN object_count_used DROP NOT NULL;

-- ---------------------------------------------------------------------------
-- 5. Fixed control schema and singleton inactive fence.
--
-- CREATE SCHEMA is deliberately not IF NOT EXISTS: a pre-existing object is
-- an installation collision and must fail rather than be adopted.
-- ---------------------------------------------------------------------------
CREATE SCHEMA ros_quota_control;

CREATE TABLE ros_quota_control.quota_used_installation (
    id                  BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    application_schema  NAME NOT NULL
);

INSERT INTO ros_quota_control.quota_used_installation (id, application_schema)
SELECT TRUE, n.nspname
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.oid = 'daily_namespace_quota_digests'::pg_catalog.regclass
  AND c.relkind IN ('r', 'p')
  AND c.relpersistence = 'p';

CREATE TABLE ros_quota_control.quota_used_writer_fence (
    id            BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    active        BOOLEAN NOT NULL DEFAULT FALSE,
    activated_at  TIMESTAMPTZ,
    activated_by  TEXT
);

INSERT INTO ros_quota_control.quota_used_writer_fence
    (id, active, activated_at, activated_by)
VALUES (TRUE, FALSE, NULL, NULL);

-- ---------------------------------------------------------------------------
-- 6. Attestation predicate and DML guards.
-- ---------------------------------------------------------------------------
CREATE FUNCTION quota_used_writer_attested() RETURNS BOOLEAN
LANGUAGE sql STABLE AS $$
    SELECT COALESCE(
        pg_catalog.current_setting('ros.quota_used_writer', TRUE) = 'v1',
        FALSE
    )
$$;

-- Statement guard: once active, every old/unattested statement on a fenced
-- table is rejected. A missing singleton fails closed (fence_active IS NULL).
CREATE FUNCTION quota_used_fence_statement_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    fence_active BOOLEAN;
BEGIN
    SELECT f.active INTO fence_active
    FROM ros_quota_control.quota_used_writer_fence f
    WHERE f.id = TRUE;

    IF fence_active IS NULL THEN
        RAISE EXCEPTION 'quota used writer fence: singleton control row is missing for %', TG_TABLE_NAME
            USING ERRCODE = 'insufficient_privilege';
    END IF;

    IF fence_active AND NOT quota_used_writer_attested() THEN
        RAISE EXCEPTION 'quota used writer fence: unattested write to %', TG_TABLE_NAME
            USING ERRCODE = 'insufficient_privilege';
    END IF;
    RETURN NULL;
END;
$$;

-- Row guard: marker-1 state requires BOTH an active fence and transaction
-- attestation; marker 1 -> 0 is never allowed. A missing singleton also
-- denies marker-1 state (fail closed).
CREATE FUNCTION quota_used_fence_row_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    fence_active BOOLEAN;
BEGIN
    SELECT f.active INTO fence_active
    FROM ros_quota_control.quota_used_writer_fence f
    WHERE f.id = TRUE;

    IF TG_OP = 'INSERT' THEN
        IF NEW.used_semantics = 1
           AND (fence_active IS NOT TRUE OR NOT quota_used_writer_attested()) THEN
            RAISE EXCEPTION 'quota used writer fence: marker-1 insert on % requires active attested writer',
                TG_TABLE_NAME
                USING ERRCODE = 'insufficient_privilege';
        END IF;
        RETURN NEW;
    ELSIF TG_OP = 'UPDATE' THEN
        IF OLD.used_semantics = 1 AND NEW.used_semantics = 0 THEN
            RAISE EXCEPTION 'quota used writer fence: marker downgrade on % is forbidden', TG_TABLE_NAME
                USING ERRCODE = 'insufficient_privilege';
        END IF;
        IF (OLD.used_semantics = 1 OR NEW.used_semantics = 1)
           AND (fence_active IS NOT TRUE OR NOT quota_used_writer_attested()) THEN
            RAISE EXCEPTION 'quota used writer fence: marker-1 update on % requires active attested writer',
                TG_TABLE_NAME
                USING ERRCODE = 'insufficient_privilege';
        END IF;
        RETURN NEW;
    ELSIF TG_OP = 'DELETE' THEN
        IF OLD.used_semantics = 1
           AND (fence_active IS NOT TRUE OR NOT quota_used_writer_attested()) THEN
            RAISE EXCEPTION 'quota used writer fence: marker-1 delete on % requires active attested writer',
                TG_TABLE_NAME
                USING ERRCODE = 'insufficient_privilege';
        END IF;
        RETURN OLD;
    END IF;
    RETURN NULL;
END;
$$;

-- Statement triggers cover exactly the six canonical quota authorities.
-- Staging is run-scoped UNLOGGED scratch and remains writable by old writers.
CREATE TRIGGER qwf_stmt_ns_quota_digests
    AFTER INSERT OR UPDATE OR DELETE ON daily_namespace_quota_digests
    FOR EACH STATEMENT EXECUTE FUNCTION quota_used_fence_statement_guard();
CREATE TRIGGER qwf_stmt_cl_quota_digests
    AFTER INSERT OR UPDATE OR DELETE ON daily_cluster_quota_digests
    FOR EACH STATEMENT EXECUTE FUNCTION quota_used_fence_statement_guard();
CREATE TRIGGER qwf_stmt_ns_rec_sets
    AFTER INSERT OR UPDATE OR DELETE ON quota_recommendation_sets
    FOR EACH STATEMENT EXECUTE FUNCTION quota_used_fence_statement_guard();
CREATE TRIGGER qwf_stmt_cl_rec_sets
    AFTER INSERT OR UPDATE OR DELETE ON cluster_quota_recommendation_sets
    FOR EACH STATEMENT EXECUTE FUNCTION quota_used_fence_statement_guard();
CREATE TRIGGER qwf_stmt_ns_rec_history
    AFTER INSERT OR UPDATE OR DELETE ON quota_recommendation_history
    FOR EACH STATEMENT EXECUTE FUNCTION quota_used_fence_statement_guard();
CREATE TRIGGER qwf_stmt_cl_rec_history
    AFTER INSERT OR UPDATE OR DELETE ON cluster_quota_recommendation_history
    FOR EACH STATEMENT EXECUTE FUNCTION quota_used_fence_statement_guard();

-- Row triggers protect marker-1 provenance on the same six tables.
CREATE TRIGGER qwf_row_ns_quota_digests
    BEFORE INSERT OR UPDATE OR DELETE ON daily_namespace_quota_digests
    FOR EACH ROW EXECUTE FUNCTION quota_used_fence_row_guard();
CREATE TRIGGER qwf_row_cl_quota_digests
    BEFORE INSERT OR UPDATE OR DELETE ON daily_cluster_quota_digests
    FOR EACH ROW EXECUTE FUNCTION quota_used_fence_row_guard();
CREATE TRIGGER qwf_row_ns_rec_sets
    BEFORE INSERT OR UPDATE OR DELETE ON quota_recommendation_sets
    FOR EACH ROW EXECUTE FUNCTION quota_used_fence_row_guard();
CREATE TRIGGER qwf_row_cl_rec_sets
    BEFORE INSERT OR UPDATE OR DELETE ON cluster_quota_recommendation_sets
    FOR EACH ROW EXECUTE FUNCTION quota_used_fence_row_guard();
CREATE TRIGGER qwf_row_ns_rec_history
    BEFORE INSERT OR UPDATE OR DELETE ON quota_recommendation_history
    FOR EACH ROW EXECUTE FUNCTION quota_used_fence_row_guard();
CREATE TRIGGER qwf_row_cl_rec_history
    BEFORE INSERT OR UPDATE OR DELETE ON cluster_quota_recommendation_history
    FOR EACH ROW EXECUTE FUNCTION quota_used_fence_row_guard();

-- ---------------------------------------------------------------------------
-- 7. Coordinated activation. Exactly six tables, alphabetical physical order.
-- There is intentionally no deactivation function.
-- ---------------------------------------------------------------------------
CREATE FUNCTION activate_quota_used_writer_fence() RETURNS BOOLEAN
LANGUAGE plpgsql AS $$
DECLARE
    fence_active BOOLEAN;
    target       RECORD;
BEGIN
    PERFORM pg_catalog.set_config('lock_timeout', '5s', TRUE);
    -- Total in-database backstop in addition to the per-lock timeout. The
    -- isolated caller also carries its own bounded context deadline.
    PERFORM pg_catalog.set_config('statement_timeout', '30s', TRUE);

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
            'LOCK TABLE %I.%I IN SHARE ROW EXCLUSIVE MODE',
            current_schema(), target.table_name
        );
    END LOOP;

    SELECT f.active INTO fence_active
    FROM ros_quota_control.quota_used_writer_fence f
    WHERE f.id = TRUE
    FOR UPDATE;

    IF NOT FOUND OR fence_active IS NULL THEN
        RAISE EXCEPTION 'quota used writer fence: singleton control row is missing';
    END IF;

    IF fence_active THEN
        RETURN FALSE;
    END IF;

    UPDATE ros_quota_control.quota_used_writer_fence
    SET active = TRUE,
        activated_at = pg_catalog.now(),
        activated_by = session_user
    WHERE id = TRUE;

    RETURN TRUE;
END;
$$;

-- Pin every runtime function to the captured application schema, with
-- pg_temp explicitly last. The fixed control relation is additionally
-- schema-qualified in every body.
DO $$
DECLARE
    app_schema NAME;
BEGIN
    SELECT i.application_schema INTO STRICT app_schema
    FROM ros_quota_control.quota_used_installation i
    WHERE i.id = TRUE;

    EXECUTE pg_catalog.format(
        'ALTER FUNCTION %I.quota_used_writer_attested() SET search_path = %I, pg_catalog, pg_temp',
        app_schema, app_schema);
    EXECUTE pg_catalog.format(
        'ALTER FUNCTION %I.quota_used_fence_statement_guard() SET search_path = %I, pg_catalog, pg_temp',
        app_schema, app_schema);
    EXECUTE pg_catalog.format(
        'ALTER FUNCTION %I.quota_used_fence_row_guard() SET search_path = %I, pg_catalog, pg_temp',
        app_schema, app_schema);
    EXECUTE pg_catalog.format(
        'ALTER FUNCTION %I.activate_quota_used_writer_fence() SET search_path = %I, pg_catalog, pg_temp',
        app_schema, app_schema);
END;
$$;

-- Activation dynamically locks the captured schema, not current_schema(), so a
-- caller search_path cannot redirect lock acquisition. Replace the function's
-- body-level current_schema() use with the installation-bound schema by
-- storing it in a small immutable helper below; current_schema() is used only
-- to locate the function at runtime and is therefore not trusted here.
CREATE FUNCTION quota_used_lock_target_schema() RETURNS NAME
LANGUAGE sql STABLE AS $$
    SELECT i.application_schema
    FROM ros_quota_control.quota_used_installation i
    WHERE i.id = TRUE
$$;

-- The activation function is recreated after the lock-target helper so its
-- body uses the installation record captured at migration time rather than
-- the caller's current_schema().
CREATE OR REPLACE FUNCTION activate_quota_used_writer_fence() RETURNS BOOLEAN
LANGUAGE plpgsql AS $$
DECLARE
    fence_active BOOLEAN;
    target_schema NAME;
    target       RECORD;
BEGIN
    PERFORM pg_catalog.set_config('lock_timeout', '5s', TRUE);
    PERFORM pg_catalog.set_config('statement_timeout', '30s', TRUE);

    SELECT quota_used_lock_target_schema() INTO target_schema;
    IF target_schema IS NULL THEN
        RAISE EXCEPTION 'quota used writer fence: installation metadata is missing';
    END IF;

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
            'LOCK TABLE %I.%I IN SHARE ROW EXCLUSIVE MODE',
            target_schema, target.table_name
        );
    END LOOP;

    SELECT f.active INTO fence_active
    FROM ros_quota_control.quota_used_writer_fence f
    WHERE f.id = TRUE
    FOR UPDATE;

    IF NOT FOUND OR fence_active IS NULL THEN
        RAISE EXCEPTION 'quota used writer fence: singleton control row is missing';
    END IF;

    IF fence_active THEN
        RETURN FALSE;
    END IF;

    UPDATE ros_quota_control.quota_used_writer_fence
    SET active = TRUE,
        activated_at = pg_catalog.now(),
        activated_by = session_user
    WHERE id = TRUE;

    RETURN TRUE;
END;
$$;

DO $$
DECLARE
    app_schema NAME;
BEGIN
    SELECT i.application_schema INTO STRICT app_schema
    FROM ros_quota_control.quota_used_installation i
    WHERE i.id = TRUE;

    EXECUTE pg_catalog.format(
        'ALTER FUNCTION %I.quota_used_lock_target_schema() SET search_path = %I, pg_catalog, pg_temp',
        app_schema, app_schema);
    EXECUTE pg_catalog.format(
        'ALTER FUNCTION %I.activate_quota_used_writer_fence() SET search_path = %I, pg_catalog, pg_temp',
        app_schema, app_schema);
END;
$$;

-- ---------------------------------------------------------------------------
-- 8. Explicit non-owner ACLs. These protect against accidental non-owner
-- writes; they are not a boundary against a runtime role that owns the DB.
-- Installation metadata is owner-only against PUBLIC.
-- ---------------------------------------------------------------------------
REVOKE ALL ON SCHEMA ros_quota_control FROM PUBLIC;
GRANT USAGE ON SCHEMA ros_quota_control TO PUBLIC;

REVOKE ALL ON TABLE
    ros_quota_control.quota_used_writer_fence,
    ros_quota_control.quota_used_installation
FROM PUBLIC;
GRANT SELECT ON TABLE ros_quota_control.quota_used_writer_fence TO PUBLIC;

-- Trigger/guard helpers must remain executable by ordinary writers. The
-- lock-target helper exposes installation metadata and stays owner-only.
REVOKE ALL ON FUNCTION quota_used_lock_target_schema() FROM PUBLIC;
REVOKE ALL ON FUNCTION activate_quota_used_writer_fence() FROM PUBLIC;
REVOKE ALL ON FUNCTION quota_used_writer_attested() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION quota_used_writer_attested() TO PUBLIC;
REVOKE ALL ON FUNCTION quota_used_fence_statement_guard() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION quota_used_fence_statement_guard() TO PUBLIC;
REVOKE ALL ON FUNCTION quota_used_fence_row_guard() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION quota_used_fence_row_guard() TO PUBLIC;

COMMENT ON SCHEMA ros_quota_control IS
    '#1233 fixed control schema: caller search_path/TEMP cannot redirect fence state or the recorded application schema.';
COMMENT ON TABLE ros_quota_control.quota_used_installation IS
    '#1233 migration-time application schema capture used by runtime function settings and the down migration.';
COMMENT ON TABLE ros_quota_control.quota_used_writer_fence IS
    '#1233 inactive-by-default write fence. Activation is an operational cutover step; there is no application-callable deactivation.';
COMMENT ON FUNCTION activate_quota_used_writer_fence() IS
    '#1233 coordinated activation; locks exactly six quota tables alphabetically. Returns true only for the transition winner.';

COMMIT;