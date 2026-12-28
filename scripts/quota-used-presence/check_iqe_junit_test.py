"""Self-tests for the fail-closed #1233 IQE JUnit manifest checker.

Run: python3 -m unittest discover -s scripts/quota-used-presence \
         -p 'check_iqe_junit_test.py' -v

Each negative control names the stale/incomplete evidence it must reject. The
checker is invoked through its CLI, so these tests exercise the same exit
codes and stderr that CI will see.
"""

from __future__ import annotations

import subprocess
import sys
import tempfile
import textwrap
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().with_name("check_iqe_junit.py")
REAL_MANIFEST = Path(__file__).resolve().with_name("iqe-expected-tests.txt")

SAMPLE_IDS = [
    f"iqe_ros_ocp.tests.rest.test_quota_used_presence::test_quota_contract_{index:02d}"
    for index in range(14)
]

EXPECTED_REAL_IDS = [
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_and_quota_used_presence_parity",
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_used_column_missing_empty_and_zero_round_trip",
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_used_detail_reprojection_and_csv_presence",
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_used_history_preserves_null_zero",
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_used_mixed_resource_applicability_and_risk",
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_used_ordering_filters_grouping_and_cursor_null_tail",
    "iqe_ros_ocp.tests.rest.test_cluster_quota_used_presence::"
    "test_cluster_quota_used_reupload_merge_preserves_unknown",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_and_cluster_quota_used_presence_parity",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_used_column_missing_empty_and_zero_round_trip",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_used_detail_reprojection_and_csv_presence",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_used_history_and_trend_preserve_null_zero",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_used_mixed_resource_applicability_and_risk",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_used_ordering_filters_grouping_and_cursor_null_tail",
    "iqe_ros_ocp.tests.rest.test_quota_used_presence::"
    "test_quota_used_reupload_merge_preserves_unknown",
]


def _testcase(test_id: str, body: str = "") -> str:
    module, name = test_id.split("::", 1)
    return f'    <testcase classname="{module}" name="{name}">{body}</testcase>\n'


def _junit(test_ids, *, body_by_index=None, declared_tests=None) -> str:
    body_by_index = body_by_index or {}
    count = len(test_ids) if declared_tests is None else declared_tests
    cases = "".join(
        _testcase(test_id, body_by_index.get(index, "")) for index, test_id in enumerate(test_ids)
    )
    return (
        '<?xml version="1.0" encoding="utf-8"?>\n'
        f'<testsuite name="pytest" tests="{count}" failures="0" errors="0" skipped="0">\n'
        f"{cases}"
        "</testsuite>\n"
    )


class CheckIqeJunitTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = Path(self._tmp.name)
        self.manifest = self.tmp / "iqe-expected-tests.txt"
        self.manifest.write_text("\n".join(SAMPLE_IDS) + "\n")
        self.junit = self.tmp / "junit.xml"
        self.junit.write_text(_junit(SAMPLE_IDS))

    def tearDown(self):
        self._tmp.cleanup()

    def run_checker(self, *args, manifest=None):
        manifest_path = self.manifest if manifest is None else manifest
        return subprocess.run(
            [
                sys.executable,
                str(SCRIPT),
                "--manifest",
                str(manifest_path),
                *map(str, args),
            ],
            text=True,
            capture_output=True,
            check=False,
        )

    def assert_fails(self, result, *needles):
        combined = result.stdout + result.stderr
        if result.returncode == 0:
            raise AssertionError(
                "checker unexpectedly accepted invalid evidence; "
                f"stdout={result.stdout!r} stderr={result.stderr!r}"
            )
        missing = [needle for needle in needles if needle not in combined]
        if missing:
            raise AssertionError(
                "checker failed for the wrong mechanism; "
                f"stdout={result.stdout!r} stderr={result.stderr!r}"
            )

    def test_exact_manifest_order_passes(self):
        result = self.run_checker(self.junit)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("14", result.stdout)
        self.assertIn("exact", result.stdout.lower())

    def test_two_module_reports_concatenate_in_argument_order(self):
        first = self.tmp / "cluster.xml"
        second = self.tmp / "namespace.xml"
        first.write_text(_junit(SAMPLE_IDS[:7]))
        second.write_text(_junit(SAMPLE_IDS[7:]))
        result = self.run_checker(first, second)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_collected_pytest_path_ids_and_junit_both_match(self):
        collected = self.tmp / "collected.txt"
        collected.write_text(
            "\n".join(
                module.replace(".", "/") + ".py::" + name
                for module, name in (test_id.split("::") for test_id in SAMPLE_IDS)
            ) + "\n\n14 tests collected in 0.24s\n"
        )
        result = self.run_checker("--collected", collected, "--junit", self.junit)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("collection", result.stdout)

    def test_collected_parametrization_cannot_hide_behind_good_junit(self):
        collected = self.tmp / "collected.txt"
        collected.write_text("\n".join([*SAMPLE_IDS[:-1], SAMPLE_IDS[-1] + "[zero]"]))
        result = self.run_checker("--collected", collected, "--junit", self.junit)
        self.assert_fails(result, "invalid collected", "[zero]")

    def test_duplicate_collected_id_fails_closed(self):
        collected = self.tmp / "collected.txt"
        collected.write_text("\n".join([*SAMPLE_IDS, SAMPLE_IDS[0]]))
        self.assert_fails(self.run_checker("--collected", collected), "duplicate", SAMPLE_IDS[0])

    def test_unexpected_collection_diagnostic_fails_closed(self):
        collected = self.tmp / "collected.txt"
        collected.write_text("\n".join([*SAMPLE_IDS, "ERROR collecting another module"]))
        self.assert_fails(self.run_checker("--collected", collected), "invalid collected")

    def test_suite_declared_failure_cannot_hide_without_child_element(self):
        self.junit.write_text(_junit(SAMPLE_IDS).replace('failures="0"', 'failures="1"'))
        self.assert_fails(self.run_checker("--junit", self.junit), "declared failures=1")

    def test_outer_suite_cannot_report_errors_above_green_cases(self):
        suite = _junit(SAMPLE_IDS).split("\n", 1)[1]
        self.junit.write_text(f'<testsuites errors="1">{suite}</testsuites>')
        self.assert_fails(self.run_checker("--junit", self.junit), "declared errors=1")

    def test_installed_junit_classnames_match_collected_ids(self):
        self.junit.write_text(_junit(SAMPLE_IDS).replace(
            'classname="iqe_ros_ocp.', 'classname="lib64.python3.12.site-packages.iqe_ros_ocp.'
        ))
        result = self.run_checker("--junit", self.junit)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_collection_summary_must_match_listed_ids(self):
        collected = self.tmp / "collected.txt"
        collected.write_text("\n".join([*SAMPLE_IDS, "15 tests collected in 0.24s"]))
        self.assert_fails(self.run_checker("--collected", collected), "declared 15", "14")

    def test_outer_suite_declared_test_count_must_match(self):
        suite = _junit(SAMPLE_IDS).split("\n", 1)[1]
        self.junit.write_text(f'<testsuites tests="15">{suite}</testsuites>')
        self.assert_fails(self.run_checker("--junit", self.junit), "declared tests=15", "14")

    def test_missing_junit_fails_closed(self):
        result = self.run_checker(self.tmp / "absent.xml")
        self.assert_fails(result, "absent.xml", "missing")

    def test_missing_manifest_fails_closed(self):
        result = self.run_checker(self.junit, manifest=self.tmp / "absent-manifest.txt")
        self.assert_fails(result, "manifest", "missing")

    def test_malformed_xml_fails_closed(self):
        self.junit.write_text("<testsuite><testcase>")
        result = self.run_checker(self.junit)
        self.assert_fails(result, "XML")

    def test_missing_test_fails_closed(self):
        self.junit.write_text(_junit(SAMPLE_IDS[:-1]))
        result = self.run_checker(self.junit)
        self.assert_fails(result, SAMPLE_IDS[-1], "missing")

    def test_extra_test_fails_closed(self):
        extra = "iqe_ros_ocp.tests.rest.test_quota_used_presence::test_extra_case"
        self.junit.write_text(_junit([*SAMPLE_IDS, extra]))
        result = self.run_checker(self.junit)
        self.assert_fails(result, extra, "unexpected")

    def test_reordered_tests_fail_closed(self):
        reordered = list(SAMPLE_IDS)
        reordered[3], reordered[4] = reordered[4], reordered[3]
        self.junit.write_text(_junit(reordered))
        result = self.run_checker(self.junit)
        self.assert_fails(result, "order")

    def test_duplicate_test_id_fails_closed(self):
        duplicated = [*SAMPLE_IDS[:13], SAMPLE_IDS[5]]
        self.junit.write_text(_junit(duplicated))
        result = self.run_checker(self.junit)
        self.assert_fails(result, "duplicate")

    def test_skipped_test_fails_zero_skip_contract(self):
        self.junit.write_text(_junit(SAMPLE_IDS, body_by_index={5: "<skipped/>"}))
        result = self.run_checker(self.junit)
        self.assert_fails(result, "skipped", SAMPLE_IDS[5])

    def test_failure_element_fails_closed(self):
        self.junit.write_text(_junit(SAMPLE_IDS, body_by_index={2: '<failure message="boom"/>'}))
        result = self.run_checker(self.junit)
        self.assert_fails(result, "failed", SAMPLE_IDS[2])

    def test_error_element_fails_closed(self):
        self.junit.write_text(_junit(SAMPLE_IDS, body_by_index={9: '<error message="boom"/>'}))
        result = self.run_checker(self.junit)
        self.assert_fails(result, "error", SAMPLE_IDS[9])

    def test_missing_classname_fails_closed(self):
        xml = _junit(SAMPLE_IDS).replace(' classname="iqe_ros_ocp.tests.rest.test_quota_used_presence"', "", 1)
        self.junit.write_text(xml)
        result = self.run_checker(self.junit)
        self.assert_fails(result, "classname")

    def test_declared_test_count_mismatch_fails_closed(self):
        self.junit.write_text(_junit(SAMPLE_IDS, declared_tests=13))
        result = self.run_checker(self.junit)
        self.assert_fails(result, "declared", "13")

    def test_manifest_with_wrong_count_fails_closed(self):
        self.manifest.write_text("\n".join(SAMPLE_IDS[:-1]) + "\n")
        result = self.run_checker(self.junit)
        self.assert_fails(result, "14", "manifest")

    def test_manifest_with_duplicate_fails_closed(self):
        self.manifest.write_text("\n".join([*SAMPLE_IDS[:-1], SAMPLE_IDS[-2]]) + "\n")
        result = self.run_checker(self.junit)
        self.assert_fails(result, "duplicate")

    def test_manifest_with_invalid_id_fails_closed(self):
        self.manifest.write_text("\n".join([*SAMPLE_IDS[:-1], "not a test id"]) + "\n")
        result = self.run_checker(self.junit)
        self.assert_fails(result, "invalid")

    def test_real_manifest_is_the_exact_frozen_14(self):
        self.assertEqual(
            REAL_MANIFEST.read_text().splitlines(),
            EXPECTED_REAL_IDS,
            "the versioned manifest must match consolidated amendment section 11 exactly",
        )


if __name__ == "__main__":
    unittest.main()
