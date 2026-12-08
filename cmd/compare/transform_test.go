package main

import (
	"encoding/csv"
	"os"
	"strings"
	"testing"
)

func TestTransformNiseCSV_WithOOMCount(t *testing.T) {
	header := "interval_start,interval_end,namespace,workload,workload_type,container_name," +
		"cpu_request_container_avg,cpu_limit_container_avg,cpu_usage_container_avg,cpu_throttle_container_avg," +
		"memory_request_container_avg,memory_limit_container_avg,memory_usage_container_avg," +
		"memory_rss_usage_container_avg,oom_count"
	row := "2026-03-01 00:00:00 +0000 UTC,2026-03-01 00:15:00 +0000 UTC," +
		"myns,mydeploy,deployment,main,0.1,0.15,0.08,0.001,134217728,134217728,104857600,100000000,3"

	f := writeTempCSV(t, header+"\n"+row+"\n")
	result, _, err := transformNiseCSV(f)
	if err != nil {
		t.Fatalf("transformNiseCSV: %v", err)
	}

	reader := csv.NewReader(strings.NewReader(string(result)))
	outHeader, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}

	// oom_count must be present in output header
	found := false
	for _, col := range outHeader {
		if col == "oom_count" {
			found = true
		}
	}
	if !found {
		t.Errorf("output header should contain oom_count, got: %v", outHeader)
	}

	// Read the data row and check oom_count value
	dataRow, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	oomIdx := -1
	for i, col := range outHeader {
		if col == "oom_count" {
			oomIdx = i
		}
	}
	if oomIdx < 0 || dataRow[oomIdx] != "3" {
		t.Errorf("oom_count should be '3', got '%s' (idx=%d)", dataRow[oomIdx], oomIdx)
	}
}

func TestTransformNiseCSV_WithoutOOMCount(t *testing.T) {
	header := "interval_start,interval_end,namespace,workload,workload_type,container_name," +
		"cpu_request_container_avg,cpu_limit_container_avg,cpu_usage_container_avg,cpu_throttle_container_avg," +
		"memory_request_container_avg,memory_limit_container_avg,memory_usage_container_avg," +
		"memory_rss_usage_container_avg"
	row := "2026-03-01 00:00:00 +0000 UTC,2026-03-01 00:15:00 +0000 UTC," +
		"myns,mydeploy,deployment,main,0.1,0.15,0.08,0.001,134217728,134217728,104857600,100000000"

	f := writeTempCSV(t, header+"\n"+row+"\n")
	result, _, err := transformNiseCSV(f)
	if err != nil {
		t.Fatalf("transformNiseCSV: %v", err)
	}

	reader := csv.NewReader(strings.NewReader(string(result)))
	outHeader, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}

	// oom_count should NOT be in output when absent from input
	for _, col := range outHeader {
		if col == "oom_count" {
			t.Error("output header should not contain oom_count when input lacks it")
		}
	}

	// Data should still parse successfully
	dataRow, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(dataRow) != len(outHeader) {
		t.Errorf("row length %d != header length %d", len(dataRow), len(outHeader))
	}
}

func TestTransformNiseCSV_MissingRequiredColumn(t *testing.T) {
	header := "interval_start,interval_end,namespace,workload,container_name"
	row := "2026-03-01 00:00:00 +0000 UTC,2026-03-01 00:15:00 +0000 UTC,ns,deploy,main"

	f := writeTempCSV(t, header+"\n"+row+"\n")
	_, _, err := transformNiseCSV(f)
	if err == nil {
		t.Fatal("expected error for missing required columns")
	}
	if !strings.Contains(err.Error(), "missing required column") {
		t.Errorf("expected 'missing required column' error, got: %v", err)
	}
}

func TestTransformNiseCSV_ColumnPassthrough(t *testing.T) {
	header := "interval_start,interval_end,namespace,workload,workload_type,container_name," +
		"cpu_request_container_avg,cpu_limit_container_avg,cpu_usage_container_avg,cpu_throttle_container_avg," +
		"memory_request_container_avg,memory_limit_container_avg,memory_usage_container_avg," +
		"memory_rss_usage_container_avg,oom_count"
	row := "2026-03-01 00:00:00 +0000 UTC,2026-03-01 00:15:00 +0000 UTC," +
		"myns,mydeploy,deployment,main,0.1,0.15,0.08,0.001,134217728,134217728,104857600,100000000,5"

	f := writeTempCSV(t, header+"\n"+row+"\n")
	result, _, err := transformNiseCSV(f)
	if err != nil {
		t.Fatalf("transformNiseCSV: %v", err)
	}

	reader := csv.NewReader(strings.NewReader(string(result)))
	outHeader, _ := reader.Read()

	// Columns should use operator names (no renaming to abbreviated forms)
	for _, col := range outHeader {
		if col == "cpu_request" || col == "mem_request" || col == "workload_name" {
			t.Errorf("found old abbreviated column name %q; expected operator column names", col)
		}
	}

	// Verify the expected operator column names are present
	expectedCols := []string{
		"interval_start", "namespace", "workload", "container_name",
		"cpu_request_container_avg", "memory_request_container_avg",
	}
	headerSet := map[string]bool{}
	for _, col := range outHeader {
		headerSet[col] = true
	}
	for _, want := range expectedCols {
		if !headerSet[want] {
			t.Errorf("missing expected operator column %q in output", want)
		}
	}
}

func TestTransformNiseCSV_GPUColumnsPassThrough(t *testing.T) {
	header := "interval_start,interval_end,namespace,workload,workload_type,container_name,pod," +
		"cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg," +
		"node,accelerator_model_name,accelerator_profile_name,gpu_uuid," +
		"accelerator_frame_buffer_usage_min,accelerator_frame_buffer_usage_max,accelerator_frame_buffer_usage_avg," +
		"tensor_pipe_active_min,tensor_pipe_active_max,tensor_pipe_active_avg," +
		"dram_active_min,dram_active_max,dram_active_avg,sm_active_min,sm_active_max,sm_active_avg"
	row := "2026-10-13 00:00:00 +0000 UTC,2026-10-13 00:15:00 +0000 UTC," +
		"ns,wl,deploymentconfig,ctr,pod-1,0.1,0.08,134217728,104857600," +
		"gpu-node,NVIDIA H100 80GB HBM3,,GPU-abc,400,672.4,500,0.004,0.006,0.0046,0.018,0.02,0.0184,0.009,0.01,0.0092"

	f := writeTempCSV(t, header+"\n"+row+"\n")
	result, hasGPU, err := transformNiseCSV(f)
	if err != nil {
		t.Fatalf("transformNiseCSV: %v", err)
	}
	if !hasGPU {
		t.Fatal("source CSV carried GPU columns but transform reported none")
	}

	reader := csv.NewReader(strings.NewReader(string(result)))
	outHeader, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	dataRow, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	col := map[string]int{}
	for i, name := range outHeader {
		col[name] = i
	}
	// Without these the GPU stream has nothing to accumulate and MIG rows can
	// never exist (#1130).
	for _, want := range []string{"accelerator_model_name", "accelerator_frame_buffer_usage_max", "sm_active_avg", "dram_active_avg", "tensor_pipe_active_avg", "gpu_uuid", "node"} {
		idx, ok := col[want]
		if !ok {
			t.Fatalf("GPU column %q dropped by transform; header=%v", want, outHeader)
		}
		if dataRow[idx] == "" {
			t.Errorf("GPU column %q carried an empty value after transform", want)
		}
	}
	if got := dataRow[col["accelerator_model_name"]]; got != "NVIDIA H100 80GB HBM3" {
		t.Errorf("accelerator_model_name = %q, want the operator value", got)
	}
}

func TestTransformNiseCSV_NoGPUColumnsReportsAbsent(t *testing.T) {
	header := "interval_start,interval_end,namespace,workload,workload_type,container_name," +
		"cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg"
	row := "2026-03-01 00:00:00 +0000 UTC,2026-03-01 00:15:00 +0000 UTC,ns,wl,deployment,ctr,0.1,0.08,134217728,104857600"

	_, hasGPU, err := transformNiseCSV(writeTempCSV(t, header+"\n"+row+"\n"))
	if err != nil {
		t.Fatalf("transformNiseCSV: %v", err)
	}
	if hasGPU {
		t.Fatal("a CSV with no accelerator_* columns must report hasGPU=false so 'no MIG rows' is not read as a bug")
	}
}

func writeTempCSV(t *testing.T, content string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "nise-test-*.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return f.Name()
}
