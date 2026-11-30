package advisory

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// TestSleepCandidate_HourGrainOffActivityVetoes is #835's single-workload
// repro at the offline evaluator: a workload idle outside business hours by
// the p95 leg (one busy hour per day is 4 of 64 fifteen-minute samples)
// must veto the day once the hour-grain statistic carries that hour.
func TestSleepCandidate_HourGrainOffActivityVetoes(t *testing.T) {
	now := time.Now()
	bh, off := bhFixture(now, 300, 0, 14)
	require.NotNil(t, SleepCandidate("hc-835", TierNonProd, SleepSums(bh, off), testSchedule(), DefaultSleepPolicy(), 2, nil, nil, now),
		"pre-statistic baseline: the p95 leg alone reads this workload quiet")

	// One off hour of the user workload at 2000m — invisible to p95.
	for i := range off {
		if off[i].Key.Namespace == "demo-app" && off[i].Key.Workload == "web" {
			off[i].Row.CPUUsageHourP75MaxMC = 2000
			break
		}
	}
	sums := SleepSums(bh, off)
	dayFound := false
	for _, rows := range sums {
		if d, ok := rows[DayKey{NS: "demo-app", WL: "web"}]; ok && d.OffHourP75Max == 2000 {
			dayFound = true
		}
	}
	require.True(t, dayFound, "SleepSums must carry the hour statistic onto the workload-day")
	assert.Nil(t, SleepCandidate("hc-835", TierNonProd, sums, testSchedule(), DefaultSleepPolicy(), 2, nil, nil, now),
		"a busy off hour must break the sleep signature even when p95 reads 0")
}

// TestSleepCandidate_RotationFleetVetoes is #835's rotation-fleet repro: 16
// containers each busy for a different off-window hour — every per-container
// p95 is 0 (4 samples of 64), yet the workload is busy all night. The
// hour-grain statistic sums across the workload's containers, so the day is
// active.
func TestSleepCandidate_RotationFleetVetoes(t *testing.T) {
	now := time.Now()
	end := now.UTC().Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -14)
	mk := func(day time.Time, ns, wl, cn string, usage int64) types.KeyedDigest {
		return types.KeyedDigest{
			Key: types.ContainerKey{Namespace: ns, Workload: wl, WorkloadType: "Deployment", ContainerName: cn},
			Row: types.DigestRow{BucketDate: day, CPUUsageP50MC: usage, CPUUsageP95MC: usage},
		}
	}
	var bh, off []types.KeyedDigest
	for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
		// The BH-active anchor: without it the day routes to idle-always
		// (the zombie rule) and the sleep gates never evaluate (#835 C1).
		bh = append(bh, mk(d, "demo-app", "web", "c0", 300))
		off = append(off, mk(d, "demo-app", "web", "c0", 0))
		bh = append(bh, mk(d, "kube-system", "coredns", "c0", 2000))
		off = append(off, mk(d, "kube-system", "coredns", "c0", 100))
		for i := 0; i < 16; i++ {
			wl := fmt.Sprintf("rotator-%02d", i)
			bh = append(bh, mk(d, "demo-app", wl, "c0", 300))
			off = append(off, mk(d, "demo-app", wl, "c0", 0))
		}
	}
	require.NotNil(t, SleepCandidate("hc-835-rot", TierNonProd, SleepSums(bh, off), testSchedule(), DefaultSleepPolicy(), 2, nil, nil, now),
		"pre-statistic baseline: every rotator's off p95 is 0, so the fleet reads quiet")

	for i := range off {
		if off[i].Key.Namespace == "demo-app" && off[i].Key.Workload != "web" {
			off[i].Row.CPUUsageHourP75MaxMC = 2000 // its own busy hour
		}
	}
	assert.Nil(t, SleepCandidate("hc-835-rot", TierNonProd, SleepSums(bh, off), testSchedule(), DefaultSleepPolicy(), 2, nil, nil, now),
		"a fleet busy in every off hour must veto, even though no single container's p95 sees it")
}

// TestSleepSumsAll_HourStatSums pins the workload-grain aggregation the veto
// reads: the day's value is the SUM over the workload's containers (a
// conservative upper bound for the veto direction, the #826 convention).
func TestSleepSumsAll_HourStatSums(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	off := []types.KeyedDigest{
		{
			Key: types.ContainerKey{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0"},
			Row: types.DigestRow{BucketDate: day, CPUUsageP95MC: 0, CPUUsageHourP75MaxMC: 2000},
		},
		{
			Key: types.ContainerKey{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c1"},
			Row: types.DigestRow{BucketDate: day, CPUUsageP95MC: 0, CPUUsageHourP75MaxMC: 1500},
		},
	}
	sums := SleepSums(nil, off)
	d := sums[day.Format("2006-01-02")][DayKey{NS: "demo-app", WL: "web"}]
	assert.Equal(t, int64(3500), d.OffHourP75Max,
		"the workload-day sums its containers' hour statistics (2000 + 1500)")
}
