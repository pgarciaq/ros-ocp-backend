package vm

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestVMClassifySeriesNetwork_ThroughputSustained(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkSustainedDays = 3
	cfg.NetworkThroughputThresholdBPS = 50_000_000

	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	digests := make([]Digest, 5)
	for i := range digests {
		digests[i] = Digest{
			BucketDate:          base.AddDate(0, 0, i),
			NetThroughputP95BPS: 60_000_000,
			NetPPSP95:           1000,
			NetDropRatioMaxBP:   0,
		}
	}
	assert.True(t, vmClassifySeriesNetwork(digests, cfg))
}

func TestVMClassifySeriesNetwork_PPSAndDropsSustained(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkSustainedDays = 3
	cfg.NetworkPPSThreshold = 100_000
	cfg.NetworkDropRatioBP = 10

	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	digests := make([]Digest, 4)
	for i := range digests {
		digests[i] = Digest{
			BucketDate:          base.AddDate(0, 0, i),
			NetThroughputP95BPS: 1_000_000,
			NetPPSP95:           150_000,
			NetDropRatioMaxBP:   15,
		}
	}
	assert.True(t, vmClassifySeriesNetwork(digests, cfg))
}

func TestVMClassifySeriesNetwork_Disabled(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.EnableNetworkSeries = false
	digests := []Digest{{NetThroughputP95BPS: 100_000_000}}
	assert.False(t, vmClassifySeriesNetwork(digests, cfg))
}

// A zero drop threshold is a real tenant/env value: any observed drop with
// enough packets marks the day. The old <=0 fallback silently restored 10 BP,
// so a 1 BP drop day was missed even though the tenant had asked for maximum
// sensitivity.
func TestVMClassifySeriesNetwork_ZeroDropRatioMeansAnyObservedDrop(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkSustainedDays = 1
	cfg.NetworkThroughputThresholdBPS = 1_000_000_000
	cfg.NetworkPPSThreshold = 1_000
	cfg.NetworkDropRatioBP = 0

	digests := []Digest{{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_500,
		NetDropRatioMaxBP:   1,
	}}
	assert.True(t, vmClassifySeriesNetwork(digests, cfg))
}

// Zero must stay sensitive, not become an always-true predicate: a no-drop
// digest cannot satisfy the drop branch.
func TestVMClassifySeriesNetwork_ZeroDropRatioStillRequiresADrop(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkSustainedDays = 1
	cfg.NetworkThroughputThresholdBPS = 1_000_000_000
	cfg.NetworkPPSThreshold = 1_000
	cfg.NetworkDropRatioBP = 0

	digests := []Digest{{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_500,
		NetDropRatioMaxBP:   0,
	}}
	assert.False(t, vmClassifySeriesNetwork(digests, cfg))
}

// Direct librobne callers can bypass server validation. A negative threshold
// keeps the pre-#1235 fallback (10 BP); only an exact zero means "any observed
// drop", so an invalid negative cannot turn the drop branch into always-true.
func TestVMClassifySeriesNetwork_NegativeDropRatioKeepsLegacyFallback(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkSustainedDays = 1
	cfg.NetworkThroughputThresholdBPS = 1_000_000_000
	cfg.NetworkPPSThreshold = 1_000
	cfg.NetworkDropRatioBP = -1

	noDrops := []Digest{{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_500,
		NetDropRatioMaxBP:   0,
	}}
	assert.False(t, vmClassifySeriesNetwork(noDrops, cfg))

	belowFallback := []Digest{{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_500,
		NetDropRatioMaxBP:   5,
	}}
	assert.False(t, vmClassifySeriesNetwork(belowFallback, cfg))
}

func TestVMClassifySeries_NetworkOptimizedWhenBalanced(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkSustainedDays = 1
	cfg.NetworkThroughputThresholdBPS = 1

	digests := []Digest{{
		NetThroughputP95BPS: 62_500_000,
	}}
	assert.Equal(t, vmSeriesNetworkOptimized, vmClassifySeries(digests, 4, 16, false, cfg))
}

func TestVMCPUMemRatioBalanced(t *testing.T) {
	assert.True(t, vmCPUMemRatioBalanced(4, 16))
	assert.False(t, vmCPUMemRatioBalanced(8, 2))
}
