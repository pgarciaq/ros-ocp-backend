package notifications

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildCatalog_AllCodesSorted(t *testing.T) {
	resp := BuildCatalog("")
	require.Equal(t, len(Definitions), resp.Meta.Count)
	for i := 1; i < len(resp.Data); i++ {
		assert.Less(t, resp.Data[i-1].Code, resp.Data[i].Code)
	}
	for _, entry := range resp.Data {
		assert.NotEmpty(t, entry.Name)
		assert.Equal(t, CodeNames[entry.Code], entry.Name)
	}
}

func TestBuildCatalog_PluginFilterContainer_IncludesStale(t *testing.T) {
	resp := BuildCatalog("container")
	codes := make([]int16, len(resp.Data))
	for i, e := range resp.Data {
		codes[i] = e.Code
	}
	assert.Contains(t, codes, int16(2))
}

func TestBuildCatalog_PluginFilterVM_IncludesOfficeWindow(t *testing.T) {
	resp := BuildCatalog("vm")
	codes := make([]int16, len(resp.Data))
	for i, e := range resp.Data {
		codes[i] = e.Code
	}
	assert.Contains(t, codes, int16(82), "vm plugin catalog missing code 82")
	assert.NotContains(t, codes, int16(79), "code 79 is node BH, not VM")
	assert.NotContains(t, codes, int16(80), "code 80 is GPU container BH, not VM")
	assert.NotContains(t, codes, int16(81), "code 81 is GPU timeslicing BH, not VM")
	assert.NotContains(t, codes, int16(78), "code 78 is not in Definitions")
}

func TestBuildCatalog_PluginFilterGPU_IncludesOfficeWindow(t *testing.T) {
	resp := BuildCatalog("gpu")
	codes := make([]int16, len(resp.Data))
	for i, e := range resp.Data {
		codes[i] = e.Code
	}
	for _, want := range []int16{10, 26, 27, 28, 36, 80, 81} {
		assert.Contains(t, codes, want, "gpu plugin catalog missing code %d", want)
	}
	assert.NotContains(t, codes, int16(79), "code 79 is node BH, not GPU")
	assert.NotContains(t, codes, int16(78), "code 78 is not in Definitions")
}

func TestBuildCatalog_PluginFilterNode_EmittedAndReserved(t *testing.T) {
	resp := BuildCatalog("node")
	codes := make([]int16, len(resp.Data))
	for i, e := range resp.Data {
		codes[i] = e.Code
	}
	for _, want := range []int16{11, 12, 13, 15, 25, 74, 76, 77, 79, 84, 85, 87, 88, 91} {
		assert.Contains(t, codes, want, "node plugin catalog missing code %d", want)
	}
	assert.NotContains(t, codes, int16(36), "code 36 is emitted by gpu/timeslicing (filter[plugin]=gpu), not CPU/memory node utilization")
	assert.Contains(t, codes, int16(75), "reserved AUTOSCALER_MIN_REPLICAS code 75 should appear under node filter")
}
