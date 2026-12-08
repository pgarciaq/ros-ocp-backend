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

# --- ROS_TAGS_SOURCE: chart/deployed default is api; binary unset may be db ---
# Positive: configuration.md must state api as chart default near TAGS_SOURCE docs.
if ! rg -q 'ROS_TAGS_SOURCE' docs-site/configuration.md; then
  err "docs-site/configuration.md missing ROS_TAGS_SOURCE"
elif ! rg -q '`api` \(chart default\)' docs-site/configuration.md; then
  err "docs-site/configuration.md must document \`api\` (chart default) for tags source"
else
  ok "configuration.md states api (chart default) for tags"
fi

# Forbidden: claiming the *chart* default is db (binary unset / advanced is the db case).
# Do not match table rows that list both "api (chart default)" and a separate db column.
if rg -n \
  -e 'chart default:\s*`db`' \
  -e 'chart default[^|\n]{0,15}`db`\)' \
  -e 'ROS_TAGS_SOURCE=db`? \(chart' \
  -e '\(chart default\) `db`' \
  -e 'chart / deployed default[^|\n]{0,20}`db`' \
  docs-site/configuration.md \
  docs-site/operations/configuration.md \
  docs-site/features/tag-filtering.md \
  docs-site/architecture/configurability.md 2>/dev/null; then
  err "docs claim chart default ROS_TAGS_SOURCE=db (chart/deployed default is api; db is binary unset / advanced)"
else
  ok "no false 'chart default = db' claim for ROS_TAGS_SOURCE"
fi

# Getting Started / Configuration freshness stamps (acceptance for #413/#418).
for f in docs-site/quickstart.md docs-site/configuration.md; do
  if rg -q '^> \*\*Last verified:\*\* [0-9]{4}-[0-9]{2}-[0-9]{2}' "$f"; then
    ok "$f has Last verified stamp"
  else
    err "$f missing '> **Last verified:** YYYY-MM-DD' near top"
  fi
done

# --- Plugin registration: blank import belongs in plugins.go, not registry.go ---
if ! rg -q '### Adding a plugin' docs-site/development.md; then
  err "docs-site/development.md missing '### Adding a plugin' section"
elif ! awk '/### Adding a plugin/{p=1} p&&/^### / && !/### Adding a plugin/{exit} p' docs-site/development.md \
  | rg -q 'plugins\.go'; then
  err "development.md 'Adding a plugin' must mention plugins.go (blank import)"
elif awk '/### Adding a plugin/{p=1} p&&/^### / && !/### Adding a plugin/{exit} p' docs-site/development.md \
  | rg -q 'Do \*\*not\*\* edit.*registry\.go|not edit.*registry\.go'; then
  ok "development.md Adding a plugin mentions plugins.go and warns off registry.go"
else
  # plugins.go present is the hard requirement; registry warning is soft-ok if phrasing drifts
  if awk '/### Adding a plugin/{p=1} p&&/^### / && !/### Adding a plugin/{exit} p' docs-site/development.md \
    | rg -q 'registry\.go'; then
    ok "development.md Adding a plugin mentions plugins.go (and registry.go)"
  else
    ok "development.md Adding a plugin mentions plugins.go"
  fi
fi

# --- README plugin table covers every production plugin in plugins.go (#529) ---
# plugins.go blank imports are the source of truth; the example plugin is
# intentionally excluded from production. Endpoint tables are prose and stay
# manually maintained — do not try to lint them here.
while IFS= read -r p; do
  [ "$p" = "example" ] && continue
  if rg -q "^\| \`$p\` \|" README.md; then
    ok "README plugin table covers $p"
  else
    err "README plugin table missing plugin $p (see internal/plugins/plugins.go)"
  fi
done < <(sed -n 's|.*internal/plugins/\([a-z-]*\)".*|\1|p' internal/plugins/plugins.go | sort -u)

# Convention documented for contributors
if ! rg -q 'Last-verified convention' CONTRIBUTING.md; then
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
    if rg -q -N '^\*\*Status:' "$plan"; then
      plans_statused=$((plans_statused + 1))
    fi
    # Tolerates `**Status:** Planned`, `**Status: Planned`, a bold value, and a
    # trailing qualifier ("Planned (blocked on X)", "Draft for review").
    if ! rg -q -i -N '^\*\*Status:(\*\*)?[[:space:]]*\*{0,2}(planned|draft|plan only)' "$plan"; then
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
    done < <(rg -o -N 'migrations/[0-9]{6}_[A-Za-z0-9_]+\.(up|down)\.sql' "$plan" | sort -u)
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
