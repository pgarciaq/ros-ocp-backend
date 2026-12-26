#!/usr/bin/env python3
"""Fail-closed checker for the frozen #1233 IQE live-contract JUnit evidence.

The checker accepts one or more JUnit XML reports (Task 11 passes the namespace
and cluster module reports in manifest order), concatenates their testcases in
argument order, and requires the *exact* ordered 14-ID manifest with zero
skips, failures, errors, duplicates, or extra tests. Any missing, malformed,
truncated, or stale evidence exits non-zero.

Usage:
    python3 check_iqe_junit.py [--manifest iqe-expected-tests.txt] JUNIT.xml [...]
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


def _declared_test_count(suite: ET.Element, path: Path) -> None:
    declared = suite.get("tests")
    if declared is None:
        return
    try:
        declared_count = int(declared)
    except ValueError as exc:
        raise ContractError(
            f"{path}: testsuite has non-integer declared tests={declared!r}"
        ) from exc
    actual_count = len(suite.findall("testcase"))
    if declared_count != actual_count:
        raise ContractError(
            f"{path}: testsuite declared tests={declared_count} but contains "
            f"{actual_count} testcase elements (truncated or stale report)"
        )


def load_junit(path: Path) -> list[str]:
    if not path.is_file():
        raise ContractError(f"JUnit report missing: {path}")
    try:
        tree = ET.parse(path)
    except ET.ParseError as exc:
        raise ContractError(f"{path}: malformed JUnit XML: {exc}") from exc

    root = tree.getroot()
    suites = [root] if root.tag == "testsuite" else list(root.iter("testsuite"))
    if not suites:
        raise ContractError(f"{path}: JUnit XML contains no testsuite element")

    test_ids: list[str] = []
    seen: set[str] = set()
    for suite in suites:
        _declared_test_count(suite, path)
        for case in suite.findall("testcase"):
            classname = case.get("classname")
            name = case.get("name")
            if not classname:
                raise ContractError(f"{path}: testcase is missing classname: {name!r}")
            if not name:
                raise ContractError(f"{path}: testcase is missing name for {classname!r}")
            test_id = f"{classname}::{name}"
            if not TEST_ID_PATTERN.match(test_id):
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
    return test_ids


def check(manifest_path: Path, junit_paths: list[Path]) -> int:
    expected = load_manifest(manifest_path)
    actual: list[str] = []
    for junit_path in junit_paths:
        actual.extend(load_junit(junit_path))

    expected_set = set(expected)
    actual_set = set(actual)
    missing = [test_id for test_id in expected if test_id not in actual_set]
    unexpected = [test_id for test_id in actual if test_id not in expected_set]
    if missing:
        raise ContractError(
            "JUnit evidence is missing manifest test(s): " + ", ".join(missing)
        )
    if unexpected:
        raise ContractError(
            "JUnit evidence has unexpected test(s) outside the frozen manifest: "
            + ", ".join(unexpected)
        )
    if actual != expected:
        raise ContractError(
            "JUnit test order does not match the frozen manifest order; "
            f"expected {expected}, got {actual}"
        )

    print(
        f"IQE JUnit contract OK: exact {len(expected)}/{EXPECTED_TEST_COUNT} tests "
        "passed in frozen manifest order, zero skips/failures/errors"
    )
    return 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--manifest",
        type=Path,
        default=DEFAULT_MANIFEST,
        help="frozen exact 14-ID manifest (default: sibling iqe-expected-tests.txt)",
    )
    parser.add_argument("junit", type=Path, nargs="+", help="JUnit XML report(s)")
    args = parser.parse_args(argv)
    try:
        return check(args.manifest, args.junit)
    except ContractError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())