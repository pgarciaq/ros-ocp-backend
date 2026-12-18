package gpu

// #1174 / V21-LEG1-S25-03: "not measured" and "measured zero" are different
// facts about coverage.
//
// GroupGPURecsByNodeAndModel took the minimum of DataDays but skipped every
// zero, because a recommendation built without the field also carries zero.
// That protected hand-built inputs and, at the same time, let a group of
// [observed 0, observed 7] report 7 — the strongest container's coverage
// standing in for the weakest, which is the opposite of what #1076 asked the
// field to mean. DataDaysKnown separates the two cases: only measured values
// participate in the minimum, and a group with no measured value reports
// unknown rather than inheriting a number.

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func groupDataDays(t *testing.T, recs ...*GPURec) NodeGPUGroup {
	t.Helper()
	byKey := make(map[GPUContainerKey][]*GPURec, len(recs))
	nodeMap := make(map[GPUContainerKey]string, len(recs))
	for i, rec := range recs {
		key := GPUContainerKey{Namespace: "ns", Workload: "wl", ContainerName: "c" + string(rune('a'+i))}
		byKey[key] = []*GPURec{rec}
		nodeMap[key] = "node-1"
	}
	groups := GroupGPURecsByNodeAndModel(byKey, nodeMap, map[string]time.Time{"node-1": time.Now()}, nil, "c1")
	require.Len(t, groups, 1, "all fixtures land on one node and model")
	return groups[0]
}

func TestGroupGPURecs_ObservedZeroIsTheWeakestCoverage(t *testing.T) {
	group := groupDataDays(t,
		&GPURec{GPUModelName: "T4", Term: "medium", DataDays: 0, DataDaysKnown: true},
		&GPURec{GPUModelName: "T4", Term: "medium", DataDays: 7, DataDaysKnown: true},
	)

	assert.True(t, group.DataDaysKnown, "a measured value reached the group")
	assert.Equal(t, 0, group.DataDays,
		"a container observed for zero days is the weakest coverage; skipping it reports the strongest container (7) instead")
}

func TestGroupGPURecs_UnsetCoverageNeverRaisesTheGroup(t *testing.T) {
	group := groupDataDays(t,
		&GPURec{GPUModelName: "T4", Term: "medium"}, // not carried: DataDaysKnown false
		&GPURec{GPUModelName: "T4", Term: "medium", DataDays: 7, DataDaysKnown: true},
	)

	assert.True(t, group.DataDaysKnown)
	assert.Equal(t, 7, group.DataDays,
		"an unset field carries no evidence, so it cannot zero the group (#1076's original concern)")
}

func TestGroupGPURecs_NoMeasuredCoverageReportsUnknown(t *testing.T) {
	group := groupDataDays(t,
		&GPURec{GPUModelName: "T4", Term: "medium"},
		&GPURec{GPUModelName: "T4", Term: "medium"},
	)

	assert.False(t, group.DataDaysKnown,
		"a group with no measured container must report unknown coverage, not a number")
	assert.Zero(t, group.DataDays)
}

// The production producer records coverage, so the distinction is not a
// test-only affordance.
func TestRecommendGPUWithSettings_MarksCoverageMeasured(t *testing.T) {
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	digests := []GPUDigestRow{
		{IntervalStart: base, GPUModelName: "T4", SMActiveAvg: 1200, FBUsageMaxMiB: 2000},
		{IntervalStart: base.AddDate(0, 0, 1), GPUModelName: "T4", SMActiveAvg: 1200, FBUsageMaxMiB: 2000},
	}
	rec := RecommendGPUWithSettings(digests, defaultGPUThresholdSettings, DefaultGPUIdleConfig())
	require.NotNil(t, rec)
	assert.True(t, rec.DataDaysKnown, "a recommendation built from digests measured its coverage")
	assert.Equal(t, 2, rec.DataDays)
}
