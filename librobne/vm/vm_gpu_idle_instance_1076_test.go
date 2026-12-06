package vm

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1076: an all-idle GPU is told to be removed, yet the resize recommendation
// still named a GPU instance from the catalog — "remove the GPU" and "resize to
// a GPU instance" in the same object. RequireGPUInstance must follow the GPU
// verdict, not the mere presence of a GPU.
func TestRecommendVM_IdleGPUDoesNotRecommendGPUInstance(t *testing.T) {
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	digests := vmDigestDays(base, 3, func(d *Digest) {
		d.HasGPU = true
		d.GPUCount = 1
		d.GPUModel = "NVIDIA A100-SXM4-80GB"
		// Every GPU is idle: SM and tensor below the idle floor.
		d.GPUSMActiveAvgBP = 100
		d.GPUTensorAvgBP = 50
		d.GPUUtilAvgBP = 200
		d.CPURequestMC = 2000
		d.CPUUsageP95MC = 500
		d.MemRequestKiB = 4 * 1024 * 1024
		d.MemUsageP95KiB = 2 * 1024 * 1024
	})

	rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost, nil, nil, nil, nil, vmAsOf(digests))
	require.NoError(t, err)
	require.NotNil(t, rec)
	require.Equal(t, "idle", rec.GPUClassification, "fixture must produce the idle GPU verdict")
	require.Equal(t, vmGPUActionRemoveGPU, rec.RecommendedGPUAction)

	require.NotNil(t, rec.RecommendedInstanceType, "the resize still names an instance")
	if rec.RecommendedSeries != nil {
		assert.NotEqual(t, vmSeriesGPU, *rec.RecommendedSeries,
			"an idle-GPU VM must not be resized to the GPU series")
	}
	match := LookupInstanceTypeByName(*rec.RecommendedInstanceType, nil)
	require.NotNil(t, match, "the recommended name must be a catalog entry")
	assert.Zero(t, match.GPUs, "remove_gpu plus a GPU instance is the contradiction this fixes")
}

// The counterpart: an active GPU still requires a GPU instance. The fix must
// not turn the idle suppression into a blanket one.
func TestRecommendVM_ActiveGPUStillRequiresGPUInstance(t *testing.T) {
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	digests := vmDigestDays(base, 3, func(d *Digest) {
		d.HasGPU = true
		d.GPUCount = 1
		d.GPUModel = "NVIDIA A100-SXM4-80GB"
		// Well utilized but still under the memory/compute saturation legs.
		d.GPUSMActiveAvgBP = 5000
		d.GPUTensorAvgBP = 4000
		d.GPUUtilAvgBP = 6000
		d.CPURequestMC = 2000
		d.CPUUsageP95MC = 500
		d.MemRequestKiB = 4 * 1024 * 1024
		d.MemUsageP95KiB = 2 * 1024 * 1024
	})

	rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost, nil, nil, nil, nil, vmAsOf(digests))
	require.NoError(t, err)
	require.NotNil(t, rec)
	require.Equal(t, "well_utilized", rec.GPUClassification)
	require.NotNil(t, rec.RecommendedInstanceType)
	match := LookupInstanceTypeByName(*rec.RecommendedInstanceType, nil)
	require.NotNil(t, match)
	assert.Equal(t, int32(1), match.GPUs, "an active GPU still needs a GPU instance")
}
