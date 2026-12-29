#!/usr/bin/env bash
# Compare the validated schema to the release reference without changing data.
set -euo pipefail

if [[ $# != 2 || ( $1 != preflight && $1 != postflight ) || -z $2 ]]; then
    printf 'Usage: %s {preflight|postflight} APP_SCHEMA (libpq connection environment)\n' "$0" >&2
    exit 2
fi
phase=$1
schema=$2
dir=$(cd -- "$(dirname -- "$0")" && pwd)
export PGOPTIONS="${PGOPTIONS:+$PGOPTIONS }-c default_transaction_read_only=on -c statement_timeout=60000"
psql_args=(-X -qAt -w -v ON_ERROR_STOP=1)

checks=$(psql "${psql_args[@]}" -v schema="$schema" -v phase="$phase" <<'SQL'
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT json_build_object(
    'database', current_database(), 'session_user', session_user, 'current_user', current_user,
    'server_address', inet_server_addr(), 'server_port', inet_server_port(),
    'application_schema', current_schema());
SELECT current_user = session_user
       AND current_schema() = :'schema'
       AND n.nspowner = (SELECT oid FROM pg_roles WHERE rolname = current_user)
FROM ros_quota_control.quota_used_installation AS i
JOIN pg_namespace AS n ON n.nspname = 'ros_quota_control'
WHERE i.id AND i.application_schema = :'schema';
SELECT CASE :'phase' WHEN 'preflight' THEN
           NOT active AND activated_at IS NULL AND activated_by IS NULL
       ELSE active AND activated_at IS NOT NULL AND activated_by = session_user END
FROM ros_quota_control.quota_used_writer_fence WHERE id;
COMMIT;
SQL
)
mapfile -t lines <<< "$checks"
printf '%s\n' "${lines[0]}"
if [[ ${#lines[@]} != 3 || ${lines[1]} != t || ${lines[2]} != t ]]; then
    printf '%s: unexpected installer identity, application schema, or fence state\n' "$phase" >&2
    exit 1
fi

owner=$(jq -er '.current_user | select(length > 0 and (test("[|\\r\\n]") | not))' <<< "${lines[0]}")
actual=$(psql "${psql_args[@]}" -f "$dir/schema-243-catalog.sql")
# Fence state was checked independently above. Replace the stock rehearsal
# principal in ACL columns only; verify all other entries, including PUBLIC.
diff -u \
    <(awk -F '|' -v owner="$owner" '
        /^\[validated\]$/ { validated=1 }
        validated && $1 != "writer_fence" {
            if ($1 ~ /_acl$/) {
                if ($3 == "postgres") $3=owner
                if ($4 == "postgres") $4=owner
            }
            print
        }' OFS='|' "$dir/schema-243-expected.txt" | LC_ALL=C sort) \
    <(awk -F '|' '$1 != "writer_fence"' <<< "$actual" | LC_ALL=C sort)

if [[ $phase == postflight ]]; then
    residuals=$(psql "${psql_args[@]}" -v schema="$schema" <<'SQL'
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT
    (SELECT count(*) FROM :"schema".quota_recommendation_sets WHERE used_semantics = 0),
    (SELECT count(*) FROM :"schema".cluster_quota_recommendation_sets WHERE used_semantics = 0);
COMMIT;
SQL
)
    printf 'Current marker-0 rows (namespace|cluster): %s\n' "$residuals"
    test "$residuals" = '0|0'
fi
printf 'Quota schema 243 %s OK: expected validated catalog and fence state\n' "$phase"
