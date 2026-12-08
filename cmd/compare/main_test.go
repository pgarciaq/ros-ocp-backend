package main

import (
	"encoding/csv"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// #1082: the comparison joined native and Kruize rows on (namespace, workload,
// container, term, engine). Two objects with the same namespace and name but
// different kinds — legal in Kubernetes — collided, so one overwrote the other
// and every native row of either kind was diffed against the survivor. The
// fixture gives each kind distinct values, so a collision is visible as a
// mismatched pair rather than hidden by equal numbers.
func TestWriteComparisonJoinsWorkloadType(t *testing.T) {
	path := filepath.Join(t.TempDir(), "comparison.csv")

	native := []engine.ContainerRec{
		{Namespace: "team-a", Workload: "api", WorkloadType: "deployment", ContainerName: "app", Term: "short", Engine: "cost",
			RecCPURequestMC: 100, RecCPULimitMC: 200, RecMemRequestKiB: 300, RecMemLimitKiB: 400},
		{Namespace: "team-a", Workload: "api", WorkloadType: "statefulset", ContainerName: "app", Term: "short", Engine: "cost",
			RecCPURequestMC: 500, RecCPULimitMC: 600, RecMemRequestKiB: 700, RecMemLimitKiB: 800},
	}
	kruize := []kruizeRec{
		{Namespace: "team-a", Workload: "api", WorkloadType: "deployment", Container: "app", Term: "short", Engine: "cost",
			CPUReqMC: 110, CPULimMC: 210, MemReqKiB: 310, MemLimKiB: 410},
		{Namespace: "team-a", Workload: "api", WorkloadType: "statefulset", Container: "app", Term: "short", Engine: "cost",
			CPUReqMC: 510, CPULimMC: 610, MemReqKiB: 710, MemLimKiB: 810},
		// Kruize-only: no native counterpart for this kind.
		{Namespace: "team-a", Workload: "api", WorkloadType: "daemonset", Container: "app", Term: "short", Engine: "cost",
			CPUReqMC: 900, CPULimMC: 910, MemReqKiB: 920, MemLimKiB: 930},
	}

	_, err := writeComparison(path, native, kruize, nil, nil, "cluster-1")
	require.NoError(t, err)

	f, err := os.Open(path) //nolint:gosec // G304: test temp path
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	records, err := csv.NewReader(f).ReadAll()
	require.NoError(t, err)
	require.Len(t, records, 4, "two matched rows plus one Kruize-only row")

	header := records[0]
	col := map[string]int{}
	for i, name := range header {
		col[name] = i
	}
	require.Contains(t, col, "workload_type", "the CSV must name the kind it joined on")

	byKind := map[string][]string{}
	for _, r := range records[1:] {
		byKind[r[col["workload_type"]]] = r
	}
	require.Len(t, byKind, 3, "each kind is its own row")

	// The deployment row must carry the deployment Kruize values, not the
	// statefulset ones that used to survive the collision.
	assert.Equal(t, "110", byKind["deployment"][col["kruize_cpu_request_mc"]],
		"the deployment row was compared against the statefulset recommendation")
	assert.Equal(t, "100", byKind["deployment"][col["native_cpu_request_mc"]])
	assert.Equal(t, "510", byKind["statefulset"][col["kruize_cpu_request_mc"]])
	assert.Equal(t, "500", byKind["statefulset"][col["native_cpu_request_mc"]])

	// The unmatched Kruize kind appears once, with no native values.
	assert.Equal(t, "900", byKind["daemonset"][col["kruize_cpu_request_mc"]])
	assert.Equal(t, "0", byKind["daemonset"][col["native_cpu_request_mc"]])
	assert.Equal(t, "N/A", byKind["daemonset"][col["cpu_request_diff_pct"]])
}

// #1082: resources are cleaned from a registry, not defers, so a run that ends
// in fatal() (os.Exit skips defers) still removes its containers and network.
// With the testcontainers reaper disabled the leak made the next run fail at
// step 4 with "network kruize-compare-net already exists".
func TestFatalRunsCleanups(t *testing.T) {
	if os.Getenv("COMPARE_FATAL_CHILD") == "1" {
		deferCleanup(func() {
			// The marker path comes from the parent test's t.TempDir(), not from input.
			_ = os.WriteFile(os.Getenv("COMPARE_FATAL_MARKER"), []byte("cleaned"), 0o600) //nolint:gosec // G703: test-internal path
		})
		fatal("forced failure for the #1082 regression test")
		return
	}

	marker := filepath.Join(t.TempDir(), "marker")
	cmd := exec.Command(os.Args[0], "-test.run=^TestFatalRunsCleanups$") //nolint:gosec // G204: re-runs this test binary
	cmd.Env = append(os.Environ(), "COMPARE_FATAL_CHILD=1", "COMPARE_FATAL_MARKER="+marker)
	out, err := cmd.CombinedOutput()

	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "the child must exit through fatal():\n%s", out)
	assert.Equal(t, 1, exitErr.ExitCode())
	assert.Contains(t, string(out), "FATAL: forced failure")
	_, statErr := os.Stat(marker)
	assert.NoError(t, statErr, "fatal() must run the registered cleanups before exiting:\n%s", out)
}

// #1130: MIG rows from the server and CLI writers must pair on identity. The
// regression that matters is the #1129 shape: one writer drops workload_type,
// the row matches nothing, and the harness used to have no MIG side at all to
// notice. Each side is asserted separately so a dropped kind names itself.
func TestWriteComparisonMatchesMIGRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "comparison.csv")
	shared := migRow{
		Namespace: "ns", Workload: "wl", WorkloadType: "deploymentconfig", Container: "ctr", Term: "short",
		GPUModel: "NVIDIA H100 80GB HBM3", RecommendedProfile: "1g.10gb", CurrentProfile: "full_gpu",
		Classification: "idle", Confidence: 0.6,
	}

	mismatches, err := writeComparison(path, nil, nil, []migRow{shared}, []migRow{shared}, "cluster-1")
	require.NoError(t, err)
	assert.Zero(t, mismatches, "identical server and CLI rows must match")

	rows := readCSV(t, path)
	require.Len(t, rows, 1)
	assert.Equal(t, "gpu_mig", rows[0]["row_kind"])
	assert.Equal(t, "match", rows[0]["mig_match"])
	assert.Equal(t, "1g.10gb", rows[0]["server_recommended_profile"])
	assert.Equal(t, "1g.10gb", rows[0]["cli_recommended_profile"])
	assert.Equal(t, "idle", rows[0]["cli_classification"])
	assert.Equal(t, "deploymentconfig", rows[0]["cli_workload_type"])
	assert.Empty(t, rows[0]["native_cpu_request_mc"], "container sizing must stay blank on a MIG row")
}

func TestWriteComparisonDroppedWorkloadTypeIsMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "comparison.csv")
	base := migRow{
		Namespace: "ns", Workload: "wl", Container: "ctr", Term: "short",
		GPUModel: "NVIDIA H100 80GB HBM3", RecommendedProfile: "1g.10gb", CurrentProfile: "full_gpu",
		Classification: "idle", Confidence: 0.6,
	}
	server := base
	server.WorkloadType = "" // #1129: the kind did not reach the write
	cli := base
	cli.WorkloadType = "deploymentconfig"

	mismatches, err := writeComparison(path, nil, nil, []migRow{server}, []migRow{cli}, "cluster-1")
	require.NoError(t, err)
	assert.Equal(t, 2, mismatches,
		"a dropped kind must not pair: the server side and the CLI side are each unmatched")

	rows := readCSV(t, path)
	require.Len(t, rows, 2)
	var statuses []string
	for _, r := range rows {
		statuses = append(statuses, r["mig_match"])
		assert.NotEqual(t, "match", r["mig_match"], "a dropped workload_type must never read as a match")
	}
	assert.ElementsMatch(t, []string{"server_only", "cli_only"}, statuses)
}

// TestWriteComparisonProfileMismatch pins that a paired row with divergent
// recommendation content is reported, not just a missing row.
func TestWriteComparisonProfileMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "comparison.csv")
	server := migRow{Namespace: "ns", Workload: "wl", WorkloadType: "deployment", Container: "ctr", Term: "short",
		GPUModel: "NVIDIA H100 80GB HBM3", RecommendedProfile: "1g.10gb", CurrentProfile: "full_gpu",
		Classification: "idle", Confidence: 0.6}
	cli := server
	cli.RecommendedProfile = "2g.20gb"

	mismatches, err := writeComparison(path, nil, nil, []migRow{server}, []migRow{cli}, "cluster-1")
	require.NoError(t, err)
	assert.Equal(t, 1, mismatches)

	rows := readCSV(t, path)
	require.Len(t, rows, 1)
	assert.Equal(t, "profile_mismatch", rows[0]["mig_match"])
	assert.Equal(t, "1g.10gb", rows[0]["server_recommended_profile"])
	assert.Equal(t, "2g.20gb", rows[0]["cli_recommended_profile"])
}

func readCSV(t *testing.T, path string) []map[string]string {
	t.Helper()
	f, err := os.Open(path) //nolint:gosec // G304: test temp path
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	records, err := csv.NewReader(f).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, records)
	header := records[0]
	out := make([]map[string]string, 0, len(records)-1)
	for _, rec := range records[1:] {
		row := make(map[string]string, len(header))
		for i, name := range header {
			row[name] = rec[i]
		}
		out = append(out, row)
	}
	return out
}

func TestRunCleanupsReverseOrderAndOnce(t *testing.T) {
	var order []string
	deferCleanup(func() { order = append(order, "network") })
	deferCleanup(func() { order = append(order, "kruize") })

	runCleanups()
	assert.Equal(t, []string{"kruize", "network"}, order, "cleanups run in reverse creation order")
	assert.Empty(t, cleanups, "the registry is emptied")

	runCleanups()
	assert.Equal(t, []string{"kruize", "network"}, order, "a second call is a no-op")
}
