package gpu

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1076: data_days in the node time-slicing explanation was the group's
// CONTAINER count, not the number of observed days. A group with N containers
// over D days reported N.
func TestComputeNodeTimeslicingRec_DataDaysIsDaysNotContainers(t *testing.T) {
	input := NodeGPUGroup{
		NodeName: "node-days", ClusterUUID: "c1", GPUModel: "T4",
		DataDays: 5,
		Containers: []NodeGPUContainer{
			{Namespace: "ns", Workload: "wl", Container: "c1",
				Rec: &GPURec{Classification: GPUClassUnderutilized, SMActiveAvg: 0.12, FBUsageMaxMiB: 2000, Confidence: 0.8}},
			{Namespace: "ns", Workload: "wl", Container: "c2",
				Rec: &GPURec{Classification: GPUClassUnderutilized, SMActiveAvg: 0.08, FBUsageMaxMiB: 1500, Confidence: 0.8}},
			{Namespace: "ns", Workload: "wl", Container: "c3",
				Rec: &GPURec{Classification: GPUClassUnderutilized, SMActiveAvg: 0.18, FBUsageMaxMiB: 3000, Confidence: 0.8}},
		},
	}
	rec := ComputeNodeTimeslicingRec(input, nil, time.Now().UTC())
	require.NotNil(t, rec)
	assert.Equal(t, 5, rec.Expl.DataDays, "three containers over five days is data_days=5")
	assert.Equal(t, 3, rec.Expl.CandidateCount, "the container count lives in candidate_count")
}

// The group carries the weakest observation among its containers, so the
// explanation cannot overstate coverage.
func TestGroupGPURecsByNodeAndModel_DataDaysTakesWeakestContainer(t *testing.T) {
	keyLong := GPUContainerKey{Namespace: "ns", Workload: "wl", ContainerName: "long-lived"}
	keyFresh := GPUContainerKey{Namespace: "ns", Workload: "wl", ContainerName: "fresh"}
	recs := map[GPUContainerKey][]*GPURec{
		keyLong:  {{GPUModelName: "T4", Term: "medium", DataDays: 7, DataDaysKnown: true}},
		keyFresh: {{GPUModelName: "T4", Term: "medium", DataDays: 4, DataDaysKnown: true}},
	}
	nodeMap := map[GPUContainerKey]string{keyLong: "node-1", keyFresh: "node-1"}

	groups := GroupGPURecsByNodeAndModel(recs, nodeMap, map[string]time.Time{"node-1": time.Now()}, nil, "c1")
	require.Len(t, groups, 1)
	assert.Equal(t, 4, groups[0].DataDays, "the group is only as well-observed as its weakest container")
}

// A recommendation built through the normal path records the window's day
// count, which is what the group aggregates.
func TestRecommendGPUWithSettings_RecordsDataDays(t *testing.T) {
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	digests := make([]GPUDigestRow, 0, 6)
	for i := 0; i < 6; i++ {
		digests = append(digests, GPUDigestRow{
			IntervalStart:       base.AddDate(0, 0, i),
			GPUModelName:        "T4",
			SMActiveAvg:         1200, // basis points: 12%
			TensorPipeActiveAvg: 500,  // 5%
			DRAMActiveAvg:       500,  // 5%
			FBUsageMaxMiB:       2000,
		})
	}
	rec := RecommendGPUWithSettings(digests, defaultGPUThresholdSettings, DefaultGPUIdleConfig())
	require.NotNil(t, rec)
	assert.Equal(t, 6, rec.DataDays, "six observed days is data_days=6")
}
