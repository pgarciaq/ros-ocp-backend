package pgschema

import (
	"strings"
	"testing"
)

func TestUsedKnownExprLegacyAndPresenceV1(t *testing.T) {
	got := UsedKnownExpr("d.cpu_request_used", "d.used_semantics")
	for _, want := range []string{
		"d.used_semantics = 1", "d.cpu_request_used IS NOT NULL",
		"d.used_semantics = 0", "d.cpu_request_used > 0",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("UsedKnownExpr missing %q in %s", want, got)
		}
	}
}

func TestMergeUsedExprTruthTable(t *testing.T) {
	got := MergeUsedExpr(
		"daily_namespace_quota_digests.cpu_request_used", "EXCLUDED.cpu_request_used",
		"daily_namespace_quota_digests.used_semantics", "EXCLUDED.used_semantics",
	)
	for _, want := range []string{
		"CASE WHEN", "GREATEST(", "ELSE NULL END",
		"daily_namespace_quota_digests.used_semantics = 1",
		"EXCLUDED.used_semantics = 0",
		"daily_namespace_quota_digests.cpu_request_used > 0",
		"EXCLUDED.cpu_request_used IS NOT NULL",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("MergeUsedExpr missing %q in %s", want, got)
		}
	}
}

func TestMergeUsedInputMaskExpr(t *testing.T) {
	got := MergeUsedInputMaskExpr("daily_namespace_quota_digests.used_input_mask", "EXCLUDED.used_input_mask")
	if !strings.Contains(got, "|") {
		t.Fatalf("mask merge must use bitwise OR: %s", got)
	}
	if strings.Contains(strings.ToUpper(got), "COALESCE") {
		t.Fatalf("mask merge must preserve unknown mask bits without COALESCE: %s", got)
	}
}

func TestMergeUsedInputMaskWithLegacyPositiveExpr(t *testing.T) {
	got := MergeUsedInputMaskWithLegacyPositiveExpr(
		"old_m", "new_m", "old_s", "new_s",
		[]UsedResourceBit{
			{ValueExpr: "old_cpu", Bit: 1},
			{ValueExpr: "old_memory", Bit: 4},
		},
	)
	for _, want := range []string{
		"old_s = 0", "new_s = 1",
		"old_cpu > 0", "THEN 1", "old_memory > 0", "THEN 4",
		"CAST(", "AS SMALLINT",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("legacy-positive mask merge missing %q in %s", want, got)
		}
	}
	if strings.Contains(strings.ToUpper(got), "COALESCE") {
		t.Fatalf("legacy-positive mask merge must not COALESCE values: %s", got)
	}
}

func TestMergeUsedExprHasNoZeroCoalesce(t *testing.T) {
	exprs := []string{
		UsedKnownExpr("v", "s"),
		MergeUsedExpr("old_v", "new_v", "old_s", "new_s"),
		MergeUsedSemanticsExpr("old_s", "new_s"),
		MergeUsedInputMaskExpr("old_m", "new_m"),
		MergeUsedInputMaskWithLegacyPositiveExpr("old_m", "new_m", "old_s", "new_s",
			[]UsedResourceBit{{ValueExpr: "old_v", Bit: 1}}),
	}
	for _, expr := range exprs {
		if strings.Contains(strings.ToUpper(expr), "COALESCE") {
			t.Fatalf("presence merge must not COALESCE unknown to zero: %s", expr)
		}
	}
}
