package vm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEvaluateNetworkQoS_SRIOV_Drops(t *testing.T) {
	cfg := DefaultVMRecConfig()
	digest := Digest{
		NetThroughputP95BPS: 1_000_000_000,
		NetPPSP95:           10_000,
		NetDropRatioMaxBP:   200, // 2%
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	require.Len(t, notifs, 1)
	assert.Equal(t, NotifVMNetworkQoSSRIOV, notifs[0].Code)
}

func TestEvaluateNetworkQoS_SRIOV_HighThroughputNoDrops(t *testing.T) {
	cfg := DefaultVMRecConfig()
	digest := Digest{
		NetThroughputP95BPS: 6_000_000_000,
		NetPPSP95:           50_000,
		NetDropRatioMaxBP:   0,
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	require.Len(t, notifs, 1)
	assert.Equal(t, NotifVMNetworkQoSSRIOV, notifs[0].Code)
}

// Zero is the most sensitive drop threshold: one basis point of observed
// drops can raise the SR-IOV hint. The old <=0 fallback replaced it with 1%,
// so this digest (0.01% drops, below the throughput branch) produced nothing.
func TestEvaluateNetworkQoS_SRIOV_ZeroDropThresholdMeansAnyObservedDrop(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkQoSSRIOVDropThreshold = 0
	digest := Digest{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_000,
		NetDropRatioMaxBP:   1,
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	require.Len(t, notifs, 1)
	assert.Equal(t, NotifVMNetworkQoSSRIOV, notifs[0].Code)
}

// Removing the fallback must not turn >= 0 into an always-on notification:
// a network-bound VM with no drops and ordinary throughput gets no SR-IOV
// hint from the drop branch.
func TestEvaluateNetworkQoS_SRIOV_ZeroDropThresholdStillRequiresADrop(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkQoSSRIOVDropThreshold = 0
	digest := Digest{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_000,
		NetDropRatioMaxBP:   0,
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	assert.Empty(t, notifs)
}

// Direct librobne callers can bypass server validation. A negative SR-IOV
// threshold keeps the pre-#1235 fallback (0.01) rather than becoming maximum
// sensitivity; an exact zero remains the valid "any observed drop" setting.
func TestEvaluateNetworkQoS_SRIOV_NegativeDropThresholdKeepsLegacyFallback(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkQoSSRIOVDropThreshold = -0.5
	cfg.NetworkQoSSRIOVThroughputBPS = 1_000_000_000

	belowFallback := Digest{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_000,
		NetDropRatioMaxBP:   50, // 0.5%, below the legacy 1% fallback
	}
	assert.Empty(t, EvaluateNetworkQoS(belowFallback, true, cfg))

	aboveFallback := Digest{
		NetThroughputP95BPS: 1_000_000,
		NetPPSP95:           1_000,
		NetDropRatioMaxBP:   200, // 2%
	}
	notifs := EvaluateNetworkQoS(aboveFallback, true, cfg)
	require.Len(t, notifs, 1)
	assert.Equal(t, NotifVMNetworkQoSSRIOV, notifs[0].Code)
}

func TestEvaluateNetworkQoS_DPDK_SmallPackets(t *testing.T) {
	cfg := DefaultVMRecConfig()
	digest := Digest{
		NetThroughputP95BPS: 800_000 * 128,
		NetPPSP95:           800_000,
		NetDropRatioMaxBP:   0,
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	require.NotEmpty(t, notifs)
	assert.True(t, vmNotifsContainCode(notifs, NotifVMNetworkQoSDPDK))
}

func TestEvaluateNetworkQoS_DPDK_LargePacketsNoHint(t *testing.T) {
	cfg := DefaultVMRecConfig()
	digest := Digest{
		NetThroughputP95BPS: 800_000 * 1500,
		NetPPSP95:           800_000,
		NetDropRatioMaxBP:   0,
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	for _, n := range notifs {
		assert.NotEqual(t, NotifVMNetworkQoSDPDK, n.Code)
	}
}

func TestEvaluateNetworkQoS_NotNetworkBound_NoNotifications(t *testing.T) {
	cfg := DefaultVMRecConfig()
	digest := Digest{
		NetThroughputP95BPS: 6_000_000_000,
		NetPPSP95:           800_000,
		NetDropRatioMaxBP:   500,
	}
	notifs := EvaluateNetworkQoS(digest, false, cfg)
	assert.Empty(t, notifs)
}

func TestEvaluateNetworkQoS_Disabled(t *testing.T) {
	cfg := DefaultVMRecConfig()
	cfg.NetworkQoSEnabled = false
	digest := Digest{
		NetThroughputP95BPS: 6_000_000_000,
		NetDropRatioMaxBP:   500,
	}
	notifs := EvaluateNetworkQoS(digest, true, cfg)
	assert.Empty(t, notifs)
}

func vmNotifsContainCode(notifs []VMNotification, code int16) bool {
	for _, n := range notifs {
		if n.Code == code {
			return true
		}
	}
	return false
}
