#!/usr/bin/env bash
# Final #1233 source-contract guard.
#
# Validates the public artifacts that carry activated presence semantics:
#   * the strict QuotaUsed OpenAPI shape, unknown enums, required-null
#     history current_used, and explanation reason enums;
#   * UI types/history helpers preserve omitted/null/zero;
#   * IQE shared validators and frozen manifest keep the strict contract.
#
# Missing roots, files, or the frozen manifest are hard failures (never
# WARN + exit 0). Behavioral coverage lives in the Go, Jest, and IQE suites.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
UI_ROOT="${1:-$ROOT_DIR/../koku-ui}"
IQE_ROOT="${2:-$ROOT_DIR/../iqe-ros-ocp-plugin}"

python3 - "$ROOT_DIR" "$UI_ROOT" "$IQE_ROOT" <<'PY'
import ast
import importlib.util
import json
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
ui = pathlib.Path(sys.argv[2])
iqe = pathlib.Path(sys.argv[3])


def require_dir(path, label):
    if not path.is_dir():
        raise SystemExit(f"FAIL: {label} checkout missing: {path}")


def require_file(path, label):
    if not path.is_file() or path.stat().st_size == 0:
        raise SystemExit(f"FAIL: {label} missing or empty: {path}")


def load_helper(path, module_name):
    spec = importlib.util.spec_from_file_location(module_name, path)
    if spec is None or spec.loader is None:
        raise SystemExit(f"FAIL: cannot load {module_name} from {path}")
    module = importlib.util.module_from_spec(spec)
    try:
        spec.loader.exec_module(module)
    except Exception as exc:  # pragma: no cover - surfaced to the caller
        raise SystemExit(f"FAIL: importing {path} raised {exc!r}") from exc
    return module


require_dir(root, "ros-ocp-backend")
require_dir(ui, "koku-ui")
require_dir(iqe, "iqe-ros-ocp-plugin")

openapi_path = root / "openapi.json"
manifest_path = root / "scripts/quota-used-presence/iqe-expected-tests.txt"
junit_checker = root / "scripts/quota-used-presence/check_iqe_junit.py"
junit_checker_test = root / "scripts/quota-used-presence/check_iqe_junit_test.py"
cheatsheet_checker = root / "scripts/quota-used-presence/check-cheatsheet-contract.sh"
for path, label in (
    (openapi_path, "OpenAPI"),
    (manifest_path, "frozen IQE manifest"),
    (junit_checker, "IQE JUnit checker"),
    (junit_checker_test, "IQE JUnit checker self-tests"),
    (cheatsheet_checker, "cheatsheet contract checker"),
):
    require_file(path, label)

# --- Frozen 14-ID manifest -------------------------------------------------
expected_count = 14
manifest_ids = [line.strip() for line in manifest_path.read_text().splitlines() if line.strip()]
if len(manifest_ids) != expected_count:
    raise SystemExit(
        f"FAIL: frozen IQE manifest must contain exactly {expected_count} IDs, "
        f"found {len(manifest_ids)}"
    )
if len(set(manifest_ids)) != expected_count:
    raise SystemExit("FAIL: frozen IQE manifest contains duplicate IDs")
id_pattern = re.compile(r"^iqe_ros_ocp\.tests\.rest\.[A-Za-z0-9_]+::test_[A-Za-z0-9_]+$")
invalid = [test_id for test_id in manifest_ids if not id_pattern.match(test_id)]
if invalid:
    raise SystemExit(f"FAIL: frozen IQE manifest has invalid ID(s): {invalid}")
for module in ("test_quota_used_presence", "test_cluster_quota_used_presence"):
    count = sum(test_id.split("::")[0].endswith(module) for test_id in manifest_ids)
    if count != 7:
        raise SystemExit(
            f"FAIL: frozen IQE manifest must contain 7 tests for {module}, found {count}"
        )

# --- OpenAPI: strict activated presence contract ---------------------------
spec = json.loads(openapi_path.read_text())
schemas = spec.get("components", {}).get("schemas", {})
used_fields = {
    "cpu_request_millicores",
    "cpu_limit_millicores",
    "memory_request_bytes",
    "memory_limit_bytes",
    "storage_request_bytes",
    "pods",
}
quota_used = schemas.get("QuotaUsed")
if quota_used is None:
    raise SystemExit("FAIL: OpenAPI schema QuotaUsed missing")
properties = quota_used.get("properties", {})
if set(properties) != used_fields:
    raise SystemExit(f"FAIL: QuotaUsed property set drifted: {sorted(properties)}")
if quota_used.get("required"):
    raise SystemExit("FAIL: QuotaUsed members must be omittable when not applicable")
for field, prop in properties.items():
    if prop.get("nullable") is not True:
        raise SystemExit(f"FAIL: QuotaUsed.{field} must be nullable for unknown presence")

for name in (
    "QuotaRecommendation",
    "QuotaRecommendationDetail",
    "ClusterQuotaRecommendation",
    "ClusterQuotaRecommendationDetail",
):
    schema = schemas.get(name)
    if schema is None:
        raise SystemExit(f"FAIL: OpenAPI schema {name} missing")
    props = schema.get("properties", {})
    if "quota_used" not in props:
        raise SystemExit(f"FAIL: {name}.quota_used missing")
    if "quota_used" in schema.get("required", []):
        raise SystemExit(f"FAIL: {name}.quota_used must be omittable when not applicable")
    ref = props["quota_used"].get("$ref", "")
    if ref != "#/components/schemas/QuotaUsed":
        raise SystemExit(f"FAIL: {name}.quota_used must use QuotaUsed, found {ref!r}")
    for field in ("recommendation_type", "risk_level"):
        enum = props.get(field, {}).get("enum")
        if not isinstance(enum, list) or "unknown" not in enum:
            raise SystemExit(f"FAIL: {name}.{field} must be a closed enum containing unknown")

history = schemas.get("QuotaRecommendationHistoryEntry")
if history is None:
    raise SystemExit("FAIL: QuotaRecommendationHistoryEntry schema missing")
current_used = history.get("properties", {}).get("current_used")
if current_used is None:
    raise SystemExit("FAIL: history current_used property missing")
if current_used.get("nullable") is not True:
    raise SystemExit("FAIL: history current_used must be nullable")
if "current_used" not in history.get("required", []):
    raise SystemExit("FAIL: history current_used must always be emitted")
for field in ("recommendation_type", "risk_level"):
    enum = history.get("properties", {}).get(field, {}).get("enum")
    if not isinstance(enum, list) or "unknown" not in enum:
        raise SystemExit(f"FAIL: history {field} must be a closed enum containing unknown")

for name in ("QuotaExplanationAPI", "ClusterQuotaExplanationAPI"):
    reason = schemas.get(name, {}).get("properties", {}).get("recommendation_reason", {})
    enum = reason.get("enum")
    if not isinstance(enum, list):
        raise SystemExit(f"FAIL: {name}.recommendation_reason must be an enum")
    for token in ("used_unknown", "object_count_used_unknown"):
        if token not in enum:
            raise SystemExit(f"FAIL: {name}.recommendation_reason lacks {token}")

for path_name in (
    "/recommendations/openshift/quota",
    "/recommendations/openshift/cluster-quota",
):
    operation = spec.get("paths", {}).get(path_name, {}).get("get")
    if operation is None:
        raise SystemExit(f"FAIL: OpenAPI path {path_name} GET missing")
    params = {
        param.get("name"): param
        for param in operation.get("parameters", [])
        if isinstance(param, dict)
    }
    for param_name in ("filter[recommendation_type]", "filter[risk_level]"):
        param = params.get(param_name)
        if param is None:
            raise SystemExit(f"FAIL: {path_name} {param_name} parameter missing")
        enum = param.get("schema", {}).get("enum")
        if not isinstance(enum, list) or "unknown" not in enum:
            raise SystemExit(f"FAIL: {path_name} {param_name} must be a closed enum containing unknown")

# --- UI: tolerant optional/null types and no zero coercion -----------------
ui_types = ui / "apps/koku-ui-ros/src/api/ros/recommendations.ts"
ui_history_utils = ui / (
    "apps/koku-ui-ros/src/routes/optimizations/optimizationsBreakdown/"
    "quotaBreakdown/quotaHistoryUtils.ts"
)
ui_badges = ui / "apps/koku-ui-ros/src/routes/optimizations/optimizationsTable/quotaBadges.tsx"
for path, label in (
    (ui_types, "UI recommendation types"),
    (ui_history_utils, "UI quota history utils"),
    (ui_badges, "UI quota badges"),
):
    require_file(path, label)

text = ui_types.read_text()
match = re.search(r"export interface QuotaUsed\s*\{(.*?)\n\}", text, re.S)
if not match:
    raise SystemExit("FAIL: UI QuotaUsed interface missing")
body = match.group(1)
for field in used_fields:
    if not re.search(rf"\b{field}\?\s*:\s*number\s*\|\s*null\s*;", body):
        raise SystemExit(f"FAIL: UI QuotaUsed.{field} must be optional number|null")
if not re.search(r"current_used\??\s*:\s*number\s*\|\s*null\s*;", text):
    raise SystemExit("FAIL: UI history current_used must be number|null (optional in Slice 1)")
for type_name in ("QuotaRecommendationType", "QuotaRiskLevel"):
    type_match = re.search(rf"export type {type_name}\s*=\s*([^;]+);", text)
    if not type_match or "'unknown'" not in type_match.group(1):
        raise SystemExit(f"FAIL: UI {type_name} must include the unknown token")

history_text = ui_history_utils.read_text()
if not re.search(r"value\s*==\s*null", history_text) or "return null" not in history_text:
    raise SystemExit("FAIL: UI toChartValue must preserve null/unknown history values")
for path in (ui_history_utils, ui_badges):
    if re.search(r"current_used\s*\?\?\s*0", path.read_text()):
        raise SystemExit(f"FAIL: {path.name} coerces unknown history to zero")
if "unknown: 'grey'" not in ui_badges.read_text():
    raise SystemExit("FAIL: UI quota badges must render unknown recommendation/risk tokens")

# --- IQE: preserve tolerant shared validators and freeze the strict pair ---
ns_iqe = iqe / "iqe_ros_ocp/tests/rest/test_quota_recommendations.py"
cl_iqe = iqe / "iqe_ros_ocp/tests/rest/test_cluster_quota_recommendations.py"
strict_dir = iqe / "iqe_ros_ocp/tests/rest"
strict_modules = (
    strict_dir / "test_cluster_quota_used_presence.py",
    strict_dir / "test_quota_used_presence.py",
)
helper_path = iqe / "iqe_ros_ocp/tests/rest/quota_used_presence.py"
fixture_helper = iqe / "iqe_ros_ocp/fixtures/quota_used_presence.py"
contract_test = iqe / "tests/test_quota_used_presence_contract.py"
fixture_test = iqe / "tests/test_quota_used_presence_fixture.py"
for path, label in (
    (ns_iqe, "namespace IQE module"),
    (cl_iqe, "cluster IQE module"),
    (strict_modules[0], "strict cluster IQE module"),
    (strict_modules[1], "strict namespace IQE module"),
    (strict_dir / "quota_used_presence_checks.py", "strict IQE assertions"),
    (iqe / "iqe_ros_ocp/fixtures/quota_used_presence_live.py", "strict IQE source fixtures"),
    (iqe / "iqe_ros_ocp/data/nise_data/ocp_report_quota_used_presence.yml", "Nise fixture"),
    (helper_path, "shared IQE presence validators"),
    (fixture_helper, "IQE fixture mechanics"),
    (contract_test, "offline IQE contract tests"),
    (fixture_test, "offline IQE fixture tests"),
):
    require_file(path, label)

if (strict_dir / "test_quota_used_presence_live.py").exists():
    raise SystemExit("FAIL: obsolete one-module IQE suite is still collectable")

source_ids = []
for path in strict_modules:
    tree = ast.parse(path.read_text(), filename=str(path))
    for node in tree.body:
        if isinstance(node, ast.FunctionDef) and node.name.startswith("test_"):
            if node.decorator_list:
                raise SystemExit(f"FAIL: {path.name}::{node.name} must be a plain test")
            source_ids.append(f"iqe_ros_ocp.tests.rest.{path.stem}::{node.name}")
    for node in ast.walk(tree):
        if isinstance(node, ast.Attribute) and node.attr in {"skip", "skipif", "xfail", "parametrize"}:
            raise SystemExit(f"FAIL: {path.name} contains forbidden IQE marker/call {node.attr}")
if source_ids != manifest_ids:
    raise SystemExit(f"FAIL: strict IQE modules do not define the frozen ordered IDs: {source_ids}")

helper_text = helper_path.read_text()
for marker in (
    "def validate_quota_used(",
    "def validate_quota_used_strict(",
    "def validate_quota_history_entry(",
    "def validate_quota_explanation(",
    "def validate_quota_derived_consistency(",
    "def assert_nulls_last(",
    "def assert_unknown_order_tolerates_legacy_zero(",
    "used_unknown",
    "object_count_used_unknown",
):
    if marker not in helper_text:
        raise SystemExit(f"FAIL: shared IQE validator lacks {marker}")
for token in ("tighten", "raise", "optimal", "none", "unknown"):
    if f'"{token}"' not in helper_text:
        raise SystemExit(f"FAIL: shared IQE validator lacks enum token {token}")
for line in helper_text.splitlines():
    if line.startswith("VALID_QUOTA_RECOMMENDATION_TYPES") or line.startswith(
        "VALID_QUOTA_RISK_LEVELS"
    ):
        if "oversized" in line:
            raise SystemExit("FAIL: oversized must not be a native quota enum token")

# Execute the dependency-free validators against legacy and new wire forms.
presence = load_helper(helper_path, "quota_used_presence_contract_check")
try:
    presence.validate_quota_used({})
    presence.validate_quota_used({"pods": None})
    presence.validate_quota_used({"pods": 0})
    legacy_history = {
        "recorded_at": "2026-12-24T00:00:00Z",
        "resource": "cpu_request",
        "recommendation_type": "none",
        "risk_level": "none",
    }
    presence.validate_quota_history_entry(legacy_history)
    presence.validate_quota_history_entry({**legacy_history, "current_used": None})
    presence.validate_quota_history_entry({**legacy_history, "current_used": 0})
    assert presence.max_utilization({}) is None
    assert presence.max_savings_value({}) is None
    assert presence.quota_risk_rank("unknown") is None
    assert presence.quota_risk_rank("none") == 0
    assert presence.assert_unknown_order_tolerates_legacy_zero([1.0, 0.0, None], reverse=True)
    assert presence.assert_nulls_last([1.0, 0.0, None], reverse=True) is None
except AssertionError as exc:
    raise SystemExit(f"FAIL: shared IQE validators reject Slice 1 wire forms: {exc}") from exc

for path in (ns_iqe, cl_iqe):
    module_text = path.read_text()
    for marker in (
        "quota_used_presence import",
        "assert_unknown_order_tolerates_legacy_zero",
        "validate_quota_history_entry",
        "validate_quota_used",
        "quota_risk_rank",
    ):
        if marker not in module_text:
            raise SystemExit(f"FAIL: {path.name} does not use tolerant helper marker {marker}")
    if "default=0" in module_text:
        raise SystemExit(f"FAIL: {path.name} still coerces unknown utilization to zero")

contract_text = contract_test.read_text()
if len(re.findall(r"^def test_", contract_text, re.M)) != 14:
    raise SystemExit("FAIL: offline IQE contract suite must define exactly 14 tests")
for marker in ("used_unknown", "object_count_used_unknown", "current_used", "legacy"):
    if marker not in contract_text:
        raise SystemExit(f"FAIL: offline IQE contract suite lacks {marker} coverage")

# --- No invented query parameter -------------------------------------------
for base in (root / "docs-site", root / "docs", iqe, pathlib.Path(sys.argv[2]).parent / "costmgmt-api-cheatsheet"):
    if not base.exists():
        continue
    for path in base.rglob("*"):
        if path.suffix.lower() not in {".md", ".adoc", ".bru", ".py", ".sh", ".ts", ".tsx", ".json"}:
            continue
        try:
            content = path.read_text(errors="ignore")
        except OSError:
            continue
        if "filter[utilization]" in content:
            raise SystemExit(f"FAIL: {path} invents filter[utilization]; use order_by=utilization")

print(
    "source contract OK: strict QuotaUsed OpenAPI, unknown enums/reasons, "
    "UI, IQE validators, frozen 14-ID manifest, and checker artifacts are present"
)
PY
