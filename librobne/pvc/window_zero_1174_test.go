package pvc

// #1174 / V21-LEG1-S25-04: a zero observation window is a configuration gap,
// not an observation of healthy usage.
//
// windowDigests computed cutoff = latest - (windowDays - 1). With windowDays 0
// that is latest + 1 day, so no digest was inside the window and
// ComputePVCRecommendation took its len(digests)==0 early return: a PVC whose
// max usage is 90% of capacity was reported healthy with data_days 0. The
// replica target got exactly this treatment under #1076 (an out-of-range
// setting falls back to the documented default instead of silently changing
// the answer); the PVC window did not.
//
// Config validation rejects a zero window at the product entry point, so this
// is the embedding/library boundary — the same boundary the replica target
// fallback exists for.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// pvcSaturatedSeries returns one digest per day for today-days+1..today with a
// steady 90% of capacity in use — near-full under DefaultThresholdSettings
// (near_full_threshold 0.85) and never orphaned.
func pvcSaturatedSeries(days int) []PVCDigestRow {
	const capacity = int64(100) << 30
	const used = int64(90) << 30
	rows := make([]PVCDigestRow, 0, days)
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < days; i++ {
		rows = append(rows, PVCDigestRow{
			BucketDate:    base.AddDate(0, 0, i),
			Namespace:     "production",
			PVC:           "data-pvc",
			PV:            "pv-001",
			StorageClass:  "gp3",
			CapacityBytes: capacity,
			UsageBytesMin: used,
			UsageBytesMax: used,
			UsageBytesAvg: used,
			SampleCount:   24,
		})
	}
	return rows
}

func recommendOnePVC(t *testing.T, term types.TermConfig, days int) PVCRec {
	t.Helper()
	cfg := EngineConfig{
		OrgID:           "org123",
		ClusterUUID:     "cluster-uuid",
		Terms:           []types.TermConfig{term},
		Settings:        DefaultThresholdSettings(),
		NotifThresholds: testNotifThresholds,
	}
	grouped := map[PVCKey][]PVCDigestRow{
		{Namespace: "production", PVC: "data-pvc"}: pvcSaturatedSeries(days),
	}
	recs, err := RecommendPVCs(context.Background(), grouped, cfg)
	require.NoError(t, err)
	require.Len(t, recs, 1)
	return recs[0]
}

func TestRecommendPVCs_ZeroWindowFallsBackToTheTermDefault(t *testing.T) {
	// 20 days observed, so a 7-day short window is fully populated while a
	// zero window is empty: the two answers cannot coincide by accident.
	rec := recommendOnePVC(t, types.TermConfig{Name: "short", WindowDays: 0, MinDataDays: 3}, 20)

	assert.Equal(t, 7, rec.DataDays,
		"a zero window must fall back to the documented short-term window (7 days, pvc.DefaultTerms), not window nothing")
	assert.Equal(t, PVCRecTypeNearFull, rec.RecommendationType,
		"90%% of capacity is near-full; the empty-window early return reported healthy")
	assert.Equal(t, "short", rec.Term)
}

func TestRecommendPVCs_ZeroWindowUnknownTermUsesShortestDefault(t *testing.T) {
	rec := recommendOnePVC(t, types.TermConfig{Name: "custom", WindowDays: 0, MinDataDays: 1}, 20)

	assert.Equal(t, DefaultTerms()[0].WindowDays, rec.DataDays,
		"an unnamed term has no default of its own; the shortest documented window bounds the observation rather than emptying it")
	assert.Equal(t, PVCRecTypeNearFull, rec.RecommendationType)
}

func TestRecommendPVCs_PositiveWindowIsUnchanged(t *testing.T) {
	rec := recommendOnePVC(t, types.TermConfig{Name: "short", WindowDays: 3, MinDataDays: 2}, 20)

	assert.Equal(t, 3, rec.DataDays, "a configured window is used as configured")
	assert.Equal(t, PVCRecTypeNearFull, rec.RecommendationType)
}
