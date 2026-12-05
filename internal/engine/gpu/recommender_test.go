package gpu

import (
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGPUThresholdsFromConfig(t *testing.T) {
	cfg := &config.Config{
		GPUIdleThreshold:                0.05,
		GPUUnderutilizedSMThreshold:     0.99,
		GPUUnderutilizedTensorThreshold: 0.20,
		GPUMemBoundDRAMThreshold:        0.70,
		GPUMemBoundTensorThreshold:      0.18,
		GPUFBHeadroomFactor:             1.30,
	}
	th := GPUThresholdsFromConfig(cfg)
	assert.InDelta(t, 0.05, th.IdleThreshold, 1e-9)
	assert.InDelta(t, 0.99, th.UnderutilizedSM, 1e-9)
	assert.InDelta(t, 0.20, th.UnderutilizedTensor, 1e-9)
	assert.InDelta(t, 0.70, th.MemBoundDRAM, 1e-9)
	assert.InDelta(t, 0.18, th.MemBoundTensor, 1e-9)
	assert.InDelta(t, 1.30, th.FBHeadroomFactor, 1e-9)
}

func TestGPUThresholdsFromConfig_Nil(t *testing.T) {
	th := GPUThresholdsFromConfig(nil)
	defaults := DefaultGPUThresholds()
	assert.Equal(t, defaults, th)
}

func TestRecommendGPU_NoGPUData(t *testing.T) {
	assert.Nil(t, RecommendGPU(nil))
}

// TestRecommendGPUWithSettings_UsesNewestModel pins #1015 on the server's
// API path: query.go orders interval_start ASC and calls this wrapper, and
// the returned rec's GPUModelName feeds the served gpu_model_name. V100 (no
// MIG) -> H100 (MIG) keeps the two choices distinguishable.
func TestRecommendGPUWithSettings_UsesNewestModel(t *testing.T) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	digests := []GPUDigestRow{
		{IntervalStart: base, GPUModelName: "Tesla V100-SXM2-32GB", FBUsageMaxMiB: 2048},
		{IntervalStart: base.AddDate(0, 0, 2), GPUModelName: "NVIDIA H100 80GB HBM3", GPUProfileName: "3g.40gb", FBUsageMaxMiB: 2048},
	}
	rec := RecommendGPUWithSettings(digests, DefaultGPUThresholdSettings())
	require.NotNil(t, rec)
	assert.Equal(t, "NVIDIA H100 80GB HBM3", rec.GPUModelName, "served model must come from the newest row")
	assert.Equal(t, "3g.40gb", rec.CurrentGPUProfile, "profile must come from the same row as the model")
	assert.True(t, rec.MixedGPUModels)
}
