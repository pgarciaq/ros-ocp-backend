package gpu

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1163 / V21-LEG1-S25-01, permanent regression: the newest digest row can be
// hollow — an ingestion gap leaves gpu_model_name (and the accelerator profile)
// empty — and taking that row outright erased the model, which erased the MIG
// recommendation with it. An empty field is missing information about the same
// hardware, not a different device.
func TestRecommendGPU_EmptyLatestModelKeepsModel(t *testing.T) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	mkRow := func(day time.Time, model, profile string) GPUDigestRow {
		return GPUDigestRow{
			IntervalStart:       day,
			GPUModelName:        model,
			GPUProfileName:      profile,
			TensorPipeActiveAvg: FloatToBasisPoints(0.05),
			DRAMActiveAvg:       FloatToBasisPoints(0.1),
			SMActiveAvg:         FloatToBasisPoints(0.01),
			SMActiveMax:         FloatToBasisPoints(0.02),
			FBUsageMaxMiB:       2048,
		}
	}

	digests := []GPUDigestRow{
		mkRow(base, "NVIDIA H100 80GB HBM3", "3g.40gb"),
		mkRow(base.AddDate(0, 0, 1), "NVIDIA H100 80GB HBM3", "3g.40gb"),
		// Latest day: the join missed the accelerator fields.
		mkRow(base.AddDate(0, 0, 2), "", ""),
	}

	rec := RecommendGPU(digests)
	require.NotNil(t, rec)
	assert.Equal(t, "NVIDIA H100 80GB HBM3", rec.GPUModelName,
		"a hollow latest row must not erase the model the earlier rows carried")
	assert.Equal(t, "3g.40gb", rec.CurrentGPUProfile,
		"the current profile comes from the newest row that has one")
	assert.NotEmpty(t, rec.RecommendedGPUProfile,
		"with the model preserved, the MIG recommendation survives the hollow day")
}

// The same rule must not read a *different* model from history: when the newest
// row does name a model, that model wins even if an older row names another.
func TestRecommendGPU_NewestNamedModelWins(t *testing.T) {
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	mkRow := func(day time.Time, model string) GPUDigestRow {
		return GPUDigestRow{
			IntervalStart:       day,
			GPUModelName:        model,
			TensorPipeActiveAvg: FloatToBasisPoints(0.05),
			DRAMActiveAvg:       FloatToBasisPoints(0.1),
			SMActiveAvg:         FloatToBasisPoints(0.01),
			SMActiveMax:         FloatToBasisPoints(0.02),
			FBUsageMaxMiB:       1024,
		}
	}

	rec := RecommendGPU([]GPUDigestRow{
		mkRow(base, "Tesla V100-SXM2-32GB"),
		mkRow(base.AddDate(0, 0, 1), "NVIDIA H100 80GB HBM3"),
		mkRow(base.AddDate(0, 0, 2), ""),
	})
	require.NotNil(t, rec)
	assert.Equal(t, "NVIDIA H100 80GB HBM3", rec.GPUModelName,
		"the newest row that names a model is the hardware now; an older model is history")
	assert.True(t, rec.MixedGPUModels, "the reschedule is still flagged")
}
