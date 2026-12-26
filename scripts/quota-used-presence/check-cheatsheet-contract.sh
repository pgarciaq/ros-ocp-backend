#!/usr/bin/env bash
# Slice 1 #1233 consumer-document guard: the AsciiDoc, rebuilt HTML/PDF, and
# quota Bruno requests must describe the same tolerant presence contract.
# Missing roots/artifacts are hard failures.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CHEATSHEET_DIR="${1:-$ROOT_DIR/../costmgmt-api-cheatsheet}"

python3 - "$CHEATSHEET_DIR" <<'PY'
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
if not root.is_dir():
    raise SystemExit(f"FAIL: cheatsheet checkout missing: {root}")


def require_file(path, label):
    if not path.is_file() or path.stat().st_size == 0:
        raise SystemExit(f"FAIL: {label} missing or empty: {path}")


adoc_path = root / "costmgmt-api-cheatsheet.adoc"
html_path = root / "costmgmt-api-cheatsheet.html"
pdf_path = root / "costmgmt-api-cheatsheet.pdf"
for path, label in (
    (adoc_path, "cheatsheet AsciiDoc"),
    (html_path, "rebuilt cheatsheet HTML"),
    (pdf_path, "rebuilt cheatsheet PDF"),
):
    require_file(path, label)

adoc = adoc_path.read_text()
required_terms = {
    "quota_used",
    "cpu_request_millicores",
    "cpu_limit_millicores",
    "memory_request_bytes",
    "memory_limit_bytes",
    "storage_request_bytes",
    "pods",
    "used_unknown",
    "object_count_used_unknown",
    "unknown",
    "observed zero",
    "current_used",
}
missing = sorted(term for term in required_terms if term not in adoc)
if missing:
    raise SystemExit(f"FAIL: cheatsheet AsciiDoc missing contract terms: {missing}")

html = html_path.read_text(errors="strict")
for term in (
    "quota_used",
    "used_unknown",
    "object_count_used_unknown",
    "current_used",
    "observed zero",
):
    if term not in html:
        raise SystemExit(f"FAIL: rebuilt HTML missing {term}")
if not pdf_path.read_bytes().startswith(b"%PDF"):
    raise SystemExit("FAIL: rebuilt PDF is not a PDF document")

contract_requests = {
    "Cluster quota recommendations detail.bru",
    "Cluster quota recommendations filters.bru",
    "Cluster quota recommendations order by.bru",
    "POST internal recalculate-savings quota.bru",
    "Quota recommendations detail.bru",
    "Quota recommendations filters and order_by.bru",
}
for name in sorted(contract_requests):
    path = root / "bruno/Optimizations" / name
    require_file(path, f"quota Bruno request {name}")
    text = path.read_text()
    if "unknown" not in text:
        raise SystemExit(f"FAIL: quota Bruno request lacks unknown semantics: {name}")
    if "filter[utilization]" in text:
        raise SystemExit(f"FAIL: {name} invents filter[utilization]")

for name in (
    "Cluster quota recommendations detail.bru",
    "Quota recommendations detail.bru",
):
    text = (root / "bruno/Optimizations" / name).read_text()
    for marker in ("current_used", "omitted", "observed zero"):
        if marker not in text:
            raise SystemExit(f"FAIL: {name} lacks {marker} presence semantics")

if "filter[utilization]" in adoc:
    raise SystemExit("FAIL: cheatsheet invents filter[utilization]; use order_by=utilization")

print(
    "cheatsheet contract OK: AsciiDoc, rebuilt HTML/PDF, and quota Bruno "
    "requests carry the Slice 1 presence contract"
)
PY