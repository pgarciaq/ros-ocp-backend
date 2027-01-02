#!/usr/bin/env bash
# check-docs-drift.sh — Lightweight Class A docs footgun checks (#418).
# Not a full docs linter. Fail closed on known high-churn lies.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

fail=0

err() {
  echo "docs-drift FAIL: $*" >&2
  fail=1
}
ok() {
  echo "docs-drift OK: $*"
}

# Fail closed on missing tools. In particular, this script must not silently
# skip a check because a scanner is absent (the old ripgrep dependency made a
# missing scanner look like "no match" in the negative checks).
for tool in grep go; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "docs-drift FAIL: required tool '$tool' not found" >&2
    exit 1
  fi
done

# --- ROS_TAGS_SOURCE: chart/deployed default is api; binary unset may be db ---
# Positive: configuration.md must state api as chart default near TAGS_SOURCE docs.
if ! grep -Fq -e 'ROS_TAGS_SOURCE' docs-site/configuration.md; then
  err "docs-site/configuration.md missing ROS_TAGS_SOURCE"
elif ! grep -Eq -e '`api` \(chart default\)' docs-site/configuration.md; then
  err "docs-site/configuration.md must document \`api\` (chart default) for tags source"
else
  ok "configuration.md states api (chart default) for tags"
fi

# Forbidden: claiming the *chart* default is db (binary unset / advanced is the db case).
# Do not match table rows that list both "api (chart default)" and a separate db column.
grep_status=0
grep -En \
  -e 'chart default:[[:space:]]*`db`' \
  -e 'chart default[^|]{0,15}`db`\)' \
  -e 'ROS_TAGS_SOURCE=db`? \(chart' \
  -e '\(chart default\) `db`' \
  -e 'chart / deployed default[^|]{0,20}`db`' \
  docs-site/configuration.md \
  docs-site/operations/configuration.md \
  docs-site/features/tag-filtering.md \
  docs-site/architecture/configurability.md || grep_status=$?
if [ "$grep_status" -eq 0 ]; then
  err "docs claim chart default ROS_TAGS_SOURCE=db (chart/deployed default is api; db is binary unset / advanced)"
elif [ "$grep_status" -eq 1 ]; then
  ok "no false 'chart default = db' claim for ROS_TAGS_SOURCE"
else
  err "could not scan for chart-default ROS_TAGS_SOURCE claims (grep exit $grep_status)"
fi

# Getting Started / Configuration freshness stamps (acceptance for #413/#418).
for f in docs-site/quickstart.md docs-site/configuration.md; do
  if grep -Eq '^> \*\*Last verified:\*\* [0-9]{4}-[0-9]{2}-[0-9]{2}' "$f"; then
    ok "$f has Last verified stamp"
  else
    err "$f missing '> **Last verified:** YYYY-MM-DD' near top"
  fi
done

# --- Plugin registration: blank imports belong in per-plugin import files ---
# internal/plugins/import_*.go blank imports are the source of truth; the
# example plugin is intentionally excluded from production. The Go helper
# parses every file and verifies its single blank import against the name
# derived from the filename (underscore → hyphen). Fail closed: no glob match,
# a literal unmatched glob, zero derived names, or a malformed/mismatched
# import must all be errors — an empty success here would silently stop
# checking the README table. The helper also prints the real filenames so the
# development-guide wording check can require a real file, not a text fragment
# such as `import_gpu.goaway`.
plugin_import_dir="internal/plugins"
plugin_import_prefix="github.com/redhatinsights/ros-ocp-backend/internal/plugins"
shopt -s nullglob
plugin_import_files=("$plugin_import_dir"/import_*.go)
shopt -u nullglob
if [ "${#plugin_import_files[@]}" -eq 0 ]; then
  err "no $plugin_import_dir/import_*.go files found — aggregator import files missing"
fi

plugin_names=()
plugin_import_basenames=()
if [ "${#plugin_import_files[@]}" -gt 0 ]; then
  inventory=""
  inventory_err="$(mktemp)"
  if inventory="$(go run ./scripts/plugin-imports \
    -dir "$plugin_import_dir" \
    -prefix "$plugin_import_prefix" \
    -- "${plugin_import_files[@]}" 2>"$inventory_err")"; then
    while IFS=$'\t' read -r filename name _import_path; do
      [ -n "$filename" ] || continue
      plugin_import_basenames+=("$filename")
      plugin_names+=("$name")
    done <<< "$inventory"
  else
    err "plugin import validation failed: $(cat "$inventory_err")"
  fi
  rm -f "$inventory_err"
fi
if [ "${#plugin_names[@]}" -eq 0 ]; then
  err "no production plugin names derived from $plugin_import_dir/import_*.go"
fi

# --- development.md must point at the import-file mechanism ---
# Require a whole real filename from the filesystem inventory, not a regex
# fragment: `import_gpu.goaway` must not satisfy the check.
adding_plugin_section() {
  awk '/### Adding a plugin/{p=1} p&&/^### / && !/### Adding a plugin/{exit} p' docs-site/development.md
}
if ! grep -Fq '### Adding a plugin' docs-site/development.md; then
  err "docs-site/development.md missing '### Adding a plugin' section"
else
  section="$(adding_plugin_section)"
  mechanism=0
  for base in "${plugin_import_basenames[@]}"; do
    if grep -Fqw -- "$base" <<<"$section"; then
      mechanism=1
      break
    fi
  done
  if [ "$mechanism" -eq 0 ]; then
    err "development.md 'Adding a plugin' must mention a real per-plugin import file by its full filename (one of: ${plugin_import_basenames[*]:-none})"
  elif grep -Eq 'Do \*\*not\*\* edit.*registry\.go|not edit.*registry\.go' <<<"$section"; then
    ok "development.md Adding a plugin mentions the import-file mechanism and warns off registry.go"
  elif grep -Eq 'registry\.go' <<<"$section"; then
    ok "development.md Adding a plugin mentions the import-file mechanism (and registry.go)"
  else
    ok "development.md Adding a plugin mentions the import-file mechanism"
  fi
fi

# --- README plugin table covers every production plugin import file (#529) ---
for p in "${plugin_names[@]}"; do
  [ "$p" = "example" ] && continue
  if grep -Eq "^\| \`$p\` \|" README.md; then
    ok "README plugin table covers $p"
  else
    err "README plugin table missing plugin $p (see $plugin_import_dir/import_*.go)"
  fi
done

# Convention documented for contributors
if ! grep -Fq 'Last-verified convention' CONTRIBUTING.md; then
  err "CONTRIBUTING.md missing 'Last-verified convention' section"
else
  ok "CONTRIBUTING.md documents Last-verified convention"
fi

# --- plans: an unimplemented plan must not prescribe a taken migration (#1060) ---
# `**Status:** Planned` (or Draft) plus a concrete `migrations/000NNN_*.sql` reads
# as "safe to implement" to the next worker, who then either duplicates the schema
# change or trips on the number. All three failure modes happened in the V20 audit:
# recommendation-explanations said Planned and named 000145 while the file shipped
# as 000146; gpu-time-slicing-persistence said Planned while 000145 was applied;
# and 2026-10-28-native-recommendation-worker.md prescribed 000216/000217 for a
# never-implemented job table while those numbers hold hcp_snapshot_tier and
# container_samples_staging. So an unshipped plan gets two checks per citation:
#   * the cited FILE must not exist — if it does, the work shipped and the status
#     is the lie; and
#   * the cited NUMBER must be free — if it is not, the next worker collides with
#     a different migration and finds out from golang-migrate at startup.
# A plan written before its migration exists uses a 000NNN placeholder, which the
# number regex skips on purpose. Non-goal: rewriting plan bodies, so a plan with no
# Status line at all is out of scope here.
plan_files=(docs/plans/*.md docs/superpowers/plans/*.md)
if [ ! -e "${plan_files[0]}" ]; then
  err "docs/plans is empty — the plan-status check cannot run"
else
  plans_unshipped=0
  plans_statused=0
  plan_violations=0
  for plan in "${plan_files[@]}"; do
    [ -e "$plan" ] || continue
    if grep -Eq '^\*\*Status:' "$plan"; then
      plans_statused=$((plans_statused + 1))
    fi
    # Tolerates `**Status:** Planned`, `**Status: Planned`, a bold value, and a
    # trailing qualifier ("Planned (blocked on X)", "Draft for review").
    if ! grep -Eiq '^\*\*Status:(\*\*)?[[:space:]]*\*{0,2}(planned|draft|plan only)' "$plan"; then
      continue
    fi
    plans_unshipped=$((plans_unshipped + 1))
    while IFS= read -r ref; do
      [ -n "$ref" ] || continue
      if [ -e "$ref" ]; then
        err "$plan is unshipped but names $ref, which exists — mark it Shipped (<migration>) or use a 000NNN placeholder"
        plan_violations=$((plan_violations + 1))
        continue
      fi
      num=$(basename "$ref" | cut -c1-6)
      taken=$(ls "migrations/${num}_"* 2>/dev/null | head -1 || true)
      if [ -n "$taken" ]; then
        err "$plan prescribes $ref, but migration number $num is taken by $taken — take the next free number before implementing"
        plan_violations=$((plan_violations + 1))
      fi
    done < <(grep -Eo 'migrations/[0-9]{6}_[A-Za-z0-9_]+\.(up|down)\.sql' "$plan" | sort -u)
  done
  # Vacuity guard: if the Status spelling changes, the loop above silently sees
  # nothing. Plans do carry status lines today, so requiring one keeps the check
  # honest without demanding one on every page.
  if [ "$plans_statused" -eq 0 ]; then
    err "no plan page carries a **Status: line — the plan-status check has gone blind"
  elif [ "$plan_violations" -eq 0 ]; then
    # Only when nothing failed: an "OK" beside a FAIL reads as a contradiction.
    ok "plans: $plans_unshipped unshipped plan(s) prescribe no taken migration ($plans_statused with a status line)"
  fi
fi

if [ "$fail" -ne 0 ]; then
  echo "docs-drift: one or more checks failed" >&2
  exit 1
fi
echo "docs-drift: all checks passed"