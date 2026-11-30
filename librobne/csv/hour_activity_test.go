package csv

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// offAll keeps every sample — the off-window filter's shape for #835.
func offAll(time.Time) float64 { return 1 }

func hourStatLeg(t *testing.T, rows []Row) types.KeyedDigest {
	t.Helper()
	legs, _, err := DailyDigestsWeighted(rows, offAll)
	require.NoError(t, err)
	AttachHourP75Max(legs, rows, offAll)
	require.Len(t, legs, 1)
	return legs[0]
}

// TestAttachHourP75Max_FifteenMinuteCadence is #835's CSV-side proof: the
// per-container-day statistic is the maximum over the day's hours of the
// hour's p75, never a sample maximum.
//
//   - hour 20: two of four active (2000m) → the active hour;
//   - hour 21: one of four active → p75 of [0,0,0,2000] is 0, so an
//     "any sample at or above the floor" rule would wrongly count it;
//   - hour 22: one 5000m spike → not active, so a MAX-of-samples rule
//     (5000) fails here.
func TestAttachHourP75Max_FifteenMinuteCadence(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	const q = 15 * time.Minute
	row := func(ts time.Time, usage int64) Row {
		return Row{
			IntervalStart: ts, IntervalEnd: ts.Add(q),
			Namespace: "demo-app", WorkloadName: "web", WorkloadType: "Deployment", ContainerName: "c0",
			CPUUsageMC: usage,
		}
	}
	rows := []Row{
		row(day.Add(20*time.Hour), 2000),
		row(day.Add(20*time.Hour+q), 0),
		row(day.Add(20*time.Hour+2*q), 2000),
		row(day.Add(20*time.Hour+3*q), 0),
		row(day.Add(21*time.Hour), 2000),
		row(day.Add(21*time.Hour+q), 0),
		row(day.Add(21*time.Hour+2*q), 0),
		row(day.Add(21*time.Hour+3*q), 0),
		row(day.Add(22*time.Hour), 5000),
		row(day.Add(22*time.Hour+q), 0),
		row(day.Add(22*time.Hour+2*q), 0),
		row(day.Add(22*time.Hour+3*q), 0),
	}
	leg := hourStatLeg(t, rows)
	assert.Equal(t, int64(2000), leg.Row.CPUUsageHourP75MaxMC,
		"max over hours of the hour's p75: 2-of-4 active (2000), never the lone 5000m spike")
}

// TestAttachHourP75Max_HourlyCadence pins the offline command's hourly
// shape: one sample per hour means that hour's p75 is its only
// observation, so a single busy hour stays visible instead of reading
// permanently quiet.
func TestAttachHourP75Max_HourlyCadence(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	var rows []Row
	for h := 0; h < 16; h++ {
		usage := int64(0)
		if h == 5 {
			usage = 2000
		}
		ts := day.Add(time.Duration(h) * time.Hour)
		rows = append(rows, Row{
			IntervalStart: ts, IntervalEnd: ts.Add(time.Hour),
			Namespace: "demo-app", WorkloadName: "web", WorkloadType: "Deployment", ContainerName: "c0",
			CPUUsageMC: usage,
		})
	}
	leg := hourStatLeg(t, rows)
	assert.Equal(t, int64(0), leg.Row.CPUUsageP95MC, "one active hour of 16 hourly samples is under the p95 index")
	assert.Equal(t, int64(2000), leg.Row.CPUUsageHourP75MaxMC,
		"one sample per hour: that hour's p75 is its only observation")
}

// TestAttachHourP75Max_RespectsWindow: samples the window filter drops must
// not contribute to the statistic, and containers with no in-window samples
// have no leg to annotate.
func TestAttachHourP75Max_RespectsWindow(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	mk := func(ts time.Time, usage int64) Row {
		return Row{
			IntervalStart: ts, IntervalEnd: ts.Add(time.Hour),
			Namespace: "demo-app", WorkloadName: "web", WorkloadType: "Deployment", ContainerName: "c0",
			CPUUsageMC: usage,
		}
	}
	rows := []Row{
		mk(day.Add(9*time.Hour), 2000), // in-window — excluded by the filter
		mk(day.Add(20*time.Hour), 500),
	}
	legs, _, err := DailyDigestsWeighted(rows, func(t time.Time) float64 {
		if t.Hour() == 9 {
			return 0
		}
		return 1
	})
	require.NoError(t, err)
	AttachHourP75Max(legs, rows, func(t time.Time) float64 {
		if t.Hour() == 9 {
			return 0
		}
		return 1
	})
	require.Len(t, legs, 1)
	assert.Equal(t, int64(500), legs[0].Row.CPUUsageHourP75MaxMC,
		"the excluded in-window sample must not leak into the off-window statistic")
}
