#!/usr/bin/env bash
# pre-normalize-workload-type.sh — committed, batched pre-step for migration
# 000152 (#1077).
#
# 000152 lowercases workload_type on seven of the largest tables. On an install
# whose rows predate lowercase ingestion every row matches, so golang-migrate's
# single transaction holds row locks and bloats the tables for the whole
# rewrite. Run this script first: it normalizes in committed batches, so no
# single transaction holds locks for long. The migration then touches zero rows.
#
# The rewrite is idempotent (LOWER(LOWER(x)) = LOWER(x)), so re-running this
# script, or running it after the migration, is harmless.
#
# Usage:
#   PGHOST=... PGPORT=... PGDATABASE=... PGUSER=... PGPASSWORD=... \
#     ./scripts/pre-normalize-workload-type.sh
#
# Optional:
#   ROS_NORMALIZE_BATCH_SIZE  rows per committed batch (default 10000)
#   PSQL                      psql binary to use (default: psql)
#
# Non-goal: this changes no schema; it only normalizes data. The migration
# remains authoritative.
set -euo pipefail

BATCH="${ROS_NORMALIZE_BATCH_SIZE:-10000}"
PSQL="${PSQL:-psql}"

if ! [[ "$BATCH" =~ ^[0-9]+$ ]] || [[ "$BATCH" -lt 1 ]]; then
  echo "ERROR: ROS_NORMALIZE_BATCH_SIZE must be a positive integer (got '$BATCH')" >&2
  exit 2
fi

TABLES=(
  daily_container_digests
  container_usage_samples
  recommendation_sets
  gpu_container_digests
  org_container_keys
  recommendation_quality
  workloads
)

echo "Pre-normalizing workload_type in committed batches of $BATCH row(s)."
echo "Target: ${PGDATABASE:-<default>} on ${PGHOST:-<default>}:${PGPORT:-<default>}"

total=0
for table in "${TABLES[@]}"; do
  # A missing table is not fatal: installs differ in which generations ran.
  # to_regclass() distinguishes "absent" from "present and empty".
  present="$("$PSQL" -X -A -t -v ON_ERROR_STOP=1 \
    -c "SELECT to_regclass('${table}') IS NOT NULL")"
  if [[ "$present" != "t" ]]; then
    echo "  ${table}: absent — skipped"
    continue
  fi

  table_total=0
  while :; do
    # ctid targeting keeps each UPDATE bounded to one batch; the next iteration
    # sees the already-normalized rows filtered out by the WHERE.
    result="$("$PSQL" -X -A -t -v ON_ERROR_STOP=1 -c "
      WITH batch AS (
        SELECT ctid FROM ${table}
        WHERE workload_type != lower(workload_type)
        LIMIT ${BATCH}
      )
      UPDATE ${table} t
      SET workload_type = lower(t.workload_type)
      FROM batch
      WHERE t.ctid = batch.ctid")"
    updated="${result##* }"
    if ! [[ "$updated" =~ ^[0-9]+$ ]]; then
      echo "ERROR: ${table}: unexpected UPDATE result '$result'" >&2
      exit 1
    fi
    if [[ "$updated" -eq 0 ]]; then
      break
    fi
    table_total=$((table_total + updated))
    echo "  ${table}: +${updated} (${table_total} this run)"
  done
  echo "  ${table}: done (${table_total} row(s))"
  total=$((total + table_total))
done

echo "Normalized ${total} row(s). Run './rosocp db migrate up' — migration 000152 is now a zero-row pass."
