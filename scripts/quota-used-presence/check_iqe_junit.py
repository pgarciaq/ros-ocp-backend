#!/usr/bin/env python3
"""Fail-closed checker for frozen #1233 IQE collection and JUnit evidence.

The checker accepts one or more JUnit XML reports (Task 11 passes the namespace
and cluster module reports in manifest order), concatenates their testcases in
argument order, and requires the *exact* ordered 14-ID manifest with zero
skips, failures, errors, duplicates, or extra tests. Any missing, malformed,
truncated, or stale evidence exits non-zero.

Usage:
    python3 check_iqe_junit.py --expected iqe-expected-tests.txt \
        --collected collected.txt --junit JUNIT.xml [...]

Capture collection with pytest --collect-only -q --disable-warnings, passing
the cluster module before the namespace module. Either proof can be checked
independently.
"""

from __future__ import annotations

import argparse
import re
import sys
import xml.etree.ElementTree as ET
from pathlib import Path

EXPECTED_TEST_COUNT = 14
TEST_ID_PATTERN = re.compile(
    r"^iqe_ros_ocp\.tests\.rest\.[A-Za-z0-9_]+::test_[A-Za-z0-9_]+$"
)
PYTEST_PATH_ID = re.compile(
    r"(?:.*/)?iqe_ros_ocp/tests/rest/([A-Za-z0-9_]+)\.py::(test_[A-Za-z0-9_]+)"
)
COLLECTION_SUMMARY = re.compile(r"(\d+) tests? collected in \d+(?:\.\d+)?s")
INSTALLED_CLASSNAME_PREFIX = re.compile(r"^lib(?:64)?\.python\d+\.\d+\.site-packages\.")
DEFAULT_MANIFEST = Path(__file__).resolve().with_name("iqe-expected-tests.txt")


class ContractError(Exception):
    """Evidence does not satisfy the frozen contract."""


def load_manifest(path: Path) -> list[str]:
    if not path.is_file():
        raise ContractError(f"IQE expected-test manifest missing: {path}")
    lines = [line.strip() for line in path.read_text().splitlines() if line.strip()]
    if len(lines) != EXPECTED_TEST_COUNT:
        raise ContractError(
            f"IQE manifest {path} must contain exactly {EXPECTED_TEST_COUNT} "
            f"test IDs, found {len(lines)}"
        )
    invalid = [test_id for test_id in lines if not TEST_ID_PATTERN.match(test_id)]
    if invalid:
        raise ContractError(f"IQE manifest {path} has invalid test ID(s): {invalid}")
    duplicates = sorted({test_id for test_id in lines if lines.count(test_id) > 1})
    if duplicates:
        raise ContractError(f"IQE manifest {path} has duplicate test ID(s): {duplicates}")
    return lines


def _check_declared_count(suite: ET.Element, actual_count: int, path: Path) -> None:
    declared = suite.get("tests")
    if declared is None:
        return
    try:
        declared_count = int(declared)
    except ValueError as exc:
        raise ContractError(
            f"{path}: testsuite has non-integer declared tests={declared!r}"
        ) from exc
    if declared_count != actual_count:
        raise ContractError(
            f"{path}: testsuite declared tests={declared_count} but contains "
            f"{actual_count} testcase elements (truncated or stale report)"
        )


def load_collected(path: Path) -> list[str]:
    if not path.is_file():
        raise ContractError(f"IQE collection evidence missing: {path}")
    ids = []
    declared = None
    for raw in path.read_text().splitlines():
        line = raw.strip()
        if not line:
            continue
        summary = COLLECTION_SUMMARY.fullmatch(line)
        if summary:
            if declared is not None:
                raise ContractError(f"{path}: multiple pytest collection summaries")
            declared = int(summary[1])
            continue
        match = PYTEST_PATH_ID.fullmatch(line)
        if match:
            module, test = match.groups()
            line = f"iqe_ros_ocp.tests.rest.{module}::{test}"
        if not TEST_ID_PATTERN.fullmatch(line):
            raise ContractError(f"{path}: invalid collected IQE test ID or diagnostic: {raw!r}")
        ids.append(line)
    if declared is not None and declared != len(ids):
        raise ContractError(f"{path}: pytest declared {declared} tests but listed {len(ids)}")
    return ids


def _require_green_counts(element: ET.Element, path: Path) -> None:
    for key in ("errors", "failures", "skipped"):
        count = element.get(key)
        if count is not None and count != "0":
            raise ContractError(f"{path}: {element.tag} declared {key}={count}, expected zero")


def load_junit(path: Path) -> list[str]:
    if not path.is_file():
        raise ContractError(f"JUnit report missing: {path}")
    try:
        tree = ET.parse(path)
    except ET.ParseError as exc:
        raise ContractError(f"{path}: malformed JUnit XML: {exc}") from exc

    root = tree.getroot()
    if root.tag not in {"testsuites", "testsuite"}:
        raise ContractError(f"{path}: invalid JUnit root element {root.tag!r}")
    suites = [root] if root.tag == "testsuite" else root.findall("testsuite")
    if not suites:
        raise ContractError(f"{path}: JUnit XML contains no testsuite element")

    test_ids: list[str] = []
    seen: set[str] = set()
    for suite in suites:
        cases = suite.findall("testcase")
        _check_declared_count(suite, len(cases), path)
        for case in cases:
            classname = case.get("classname")
            name = case.get("name")
            if not classname:
                raise ContractError(f"{path}: testcase is missing classname: {name!r}")
            if not name:
                raise ContractError(f"{path}: testcase is missing name for {classname!r}")
            module = INSTALLED_CLASSNAME_PREFIX.sub("", classname)
            test_id = f"{module}::{name}"
            if not TEST_ID_PATTERN.fullmatch(test_id):
                raise ContractError(f"{path}: invalid IQE test ID in JUnit: {test_id!r}")
            if test_id in seen:
                raise ContractError(f"{path}: duplicate test ID in JUnit evidence: {test_id}")
            seen.add(test_id)

            for child in case:
                if child.tag == "skipped":
                    raise ContractError(
                        f"{path}: skipped test violates zero-skip contract: {test_id}"
                    )
                if child.tag == "failure":
                    raise ContractError(f"{path}: test failed: {test_id}")
                if child.tag == "error":
                    raise ContractError(f"{path}: test error: {test_id}")
            test_ids.append(test_id)
        _require_green_counts(suite, path)
    if root.tag == "testsuites":
        _check_declared_count(root, len(test_ids), path)
        _require_green_counts(root, path)
    return test_ids


def check_ids(expected: list[str], actual: list[str], evidence: str) -> None:
    expected_set = set(expected)
    actual_set = set(actual)
    if len(actual) != len(actual_set):
        raise ContractError(f"{evidence} has duplicate test IDs: " + ", ".join(
            sorted({test_id for test_id in actual if actual.count(test_id) > 1})
        ))
    missing = [test_id for test_id in expected if test_id not in actual_set]
    unexpected = [test_id for test_id in actual if test_id not in expected_set]
    if missing:
        raise ContractError(
            f"{evidence} is missing manifest test(s): " + ", ".join(missing)
        )
    if unexpected:
        raise ContractError(
            f"{evidence} has unexpected test(s) outside the frozen manifest: "
            + ", ".join(unexpected)
        )
    if actual != expected:
        raise ContractError(
            f"{evidence} test order does not match the frozen manifest order; "
            f"expected {expected}, got {actual}"
        )


def check(
    manifest_path: Path, junit_paths: list[Path], collected_path: Path | None = None,
) -> int:
    expected = load_manifest(manifest_path)
    if collected_path is not None:
        check_ids(expected, load_collected(collected_path), "IQE collection evidence")
    if junit_paths:
        actual = [test_id for path in junit_paths for test_id in load_junit(path)]
        check_ids(expected, actual, "JUnit evidence")
    if collected_path is not None:
        print(f"IQE collection contract OK: exact {len(expected)} IDs in frozen manifest order")
    if junit_paths:
        print(
            f"IQE JUnit contract OK: exact {len(expected)} tests passed in frozen manifest order, "
            "zero skips/failures/errors"
        )
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--expected", "--manifest",
        type=Path,
        default=DEFAULT_MANIFEST,
        help="frozen exact 14-ID manifest (default: sibling iqe-expected-tests.txt)",
    )
    parser.add_argument("--collected", type=Path, help="pytest collection output")
    parser.add_argument("--junit", type=Path, nargs="+", help="JUnit XML report(s)")
    parser.add_argument("legacy_junit", type=Path, nargs="*", help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if args.legacy_junit and args.junit:
        parser.error("use either --junit or positional JUnit reports")
    junit_paths = args.junit or args.legacy_junit
    if not (args.collected or junit_paths):
        parser.error("provide --collected, --junit, or both")
    try:
        return check(args.expected, junit_paths, args.collected)
    except (ContractError, OSError, UnicodeError) as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
