package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// thisFile returns the absolute path of this test file, so the integration
// test can locate the repo root regardless of the test binary's cwd.
func thisFile(t *testing.T) string {
	t.Helper()
	_, f, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller failed")
	return f
}

// TestRunNativeEngineMIGBothWritersAgree is the end-to-end claim of #1130: a
// nise CSV carrying operator GPU columns produces MIG rows through both the
// server writer (PersistGPUMIGRecommendationSets, which re-queries the digests)
// and the CLI writer (in-memory librobne recs -> pgrec.WriteGPURecs), and the
// two sides pair on identity.
//
// Before the fix the GPU columns were dropped by transformNiseCSV, so both
// writers had no digests to read and the harness had no MIG row to compare at
// all. The workload_type assertions pin the #1129 shape: a writer that loses
// the kind still writes a row, but that row pairs with nothing.
func TestRunNativeEngineMIGBothWritersAgree(t *testing.T) {
	if testing.Short() {
		t.Skip("SKIP-NO-PG: integration test (requires testcontainers/Docker)")
	}

	// startNativePostgres resolves migrations relative to the process cwd.
	// Anchor the test at the repo root from this file's location rather than
	// assuming what `go test` chose.
	repoRoot := filepath.Join(filepath.Dir(thisFile(t)), "..", "..")
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(repoRoot))
	t.Cleanup(func() { _ = os.Chdir(wd) })

	ctx := context.Background()
	pool, teardown, err := startNativePostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(teardown)

	nativeCSV, hasGPU, err := transformNiseCSV("cmd/compare/testdata/gpu-mig-nise.csv")
	require.NoError(t, err)
	require.True(t, hasGPU, "fixture carries accelerator_* columns; transform must report them")

	run, err := runNativeEngine(ctx, pool, nativeCSV, "1234567", "a1a1a1a1-2222-4333-8444-555555555555")
	require.NoError(t, err)

	require.NotEmpty(t, run.ServerMIG, "server writer produced no MIG rows from GPU digests")
	require.NotEmpty(t, run.CLIMIG, "CLI writer produced no MIG rows from the same CSV")

	// The harness's core assertion: every server row pairs with a CLI row and
	// the compared fields agree.
	rows, mismatches := joinMIGRows("cluster-1", run.ServerMIG, run.CLIMIG)
	assert.Zero(t, mismatches, "server and CLI MIG writers diverged on the same input: %+v", rows)

	// Name the defect if the kind is lost rather than letting the zero above
	// read as a generic mismatch. mig-rec-idle is a deploymentconfig in the
	// fixture; an empty kind here is #1129 arriving through the MIG path.
	var idle *migRow
	for i := range run.ServerMIG {
		if run.ServerMIG[i].Container == "mig-rec-idle" && run.ServerMIG[i].Term == "short" {
			idle = &run.ServerMIG[i]
			break
		}
	}
	require.NotNil(t, idle, "expected a short-term MIG row for mig-rec-idle")
	assert.Equal(t, "deploymentconfig", idle.WorkloadType,
		"server MIG row lost workload_type; a dropped kind cannot pair with the CLI side")
	assert.Equal(t, "NVIDIA H100 80GB HBM3", idle.GPUModel)
	assert.Equal(t, "1g.10gb", idle.RecommendedProfile)
	assert.Equal(t, "full_gpu", idle.CurrentProfile)
	assert.Equal(t, "idle", idle.Classification)
}
