package ingestion

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
)

func sleepCSVRowAt(b *strings.Builder, ts time.Time, dur time.Duration, cpu string) {
	b.WriteString(csvRow(
		ts.Format("2006-01-02 15:04:05 +0000 UTC"),
		ts.Add(dur).Format("2006-01-02 15:04:05 +0000 UTC"),
		"demo-app", "pod-1", "web", "main",
		cpu, cpu, cpu, "134217728", "134217728", "104857600", "100000000"))
	b.WriteString("\n")
}

// TestSleepEvidence_HourP75_FifteenMinuteCadence is #835's raw-producer proof
// at the production cadence: four samples per hour, and an hour counts as
// active only when most of it is (p75 of four = its second-largest value).
//
// The fixture separates three mechanisms that a cruder implementation would
// conflate:
//   - hour 20 is 2-of-4 active (2000m) → an active hour;
//   - hour 21 is 1-of-3 active (2000m) → NOT an active hour (p75 of three
//     is the middle value, 0) — a "any sample at or above the floor" rule
//     would wrongly count it;
//   - hour 22 is one 5000m sample among three zeros → NOT active, so the
//     stored statistic stays 2000 and a MAX-of-samples rule (5000) fails.
//
// The nine quiet hours are what makes the existing p95 leg read 0: three
// active samples out of 48 is far under 5%, which is exactly the #835 miss.
func TestSleepEvidence_HourP75_FifteenMinuteCadence(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	enableBusinessHoursForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-sl-hourp75-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_container_digests WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM hcp_sleep_evidence WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})
	seedEvidenceTestSchedule(t, ctx, pool, orgID)

	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	const q = 15 * time.Minute
	var b strings.Builder
	b.WriteString(csvHeader + "\n")

	// Sixteen fully quiet off-window hours set the p95 denominator: four
	// active samples out of 64 sit under the 95th index, which is exactly
	// the #835 miss.
	quietHours := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 17, 18, 19, 23}
	for _, h := range quietHours {
		for i := 0; i < 4; i++ {
			sleepCSVRowAt(&b, day.Add(time.Duration(h)*time.Hour+time.Duration(i)*q), q, "0")
		}
	}
	// Hour 20 — two of four active: the active hour under test.
	sleepCSVRowAt(&b, day.Add(20*time.Hour), q, "2")
	sleepCSVRowAt(&b, day.Add(20*time.Hour+q), q, "0")
	sleepCSVRowAt(&b, day.Add(20*time.Hour+2*q), q, "2")
	sleepCSVRowAt(&b, day.Add(20*time.Hour+3*q), q, "0")
	// Hour 21 — one of four active: p75 of [0,0,0,2000] is 0, so a rule
	// that counts "any sample at or above the floor" would wrongly fire.
	sleepCSVRowAt(&b, day.Add(21*time.Hour), q, "0")
	sleepCSVRowAt(&b, day.Add(21*time.Hour+q), q, "2")
	sleepCSVRowAt(&b, day.Add(21*time.Hour+2*q), q, "0")
	sleepCSVRowAt(&b, day.Add(21*time.Hour+3*q), q, "0")
	// Hour 22 — a single spike: max-of-samples would read 5000.
	sleepCSVRowAt(&b, day.Add(22*time.Hour), q, "5")
	for i := 1; i < 4; i++ {
		sleepCSVRowAt(&b, day.Add(22*time.Hour+time.Duration(i)*q), q, "0")
	}

	_, err := ParseAndDigestCSV(ctx, pool, strings.NewReader(b.String()), orgID, cluster)
	require.NoError(t, err)

	var p95, hourP75 *int64
	err = pool.QueryRow(ctx,
		`SELECT off_cpu_p95_mc, off_hour_p75_max_mc FROM hcp_sleep_evidence
		 WHERE org_id = $1`, orgID).Scan(&p95, &hourP75)
	require.NoError(t, err)
	require.NotNil(t, p95)
	assert.Equal(t, int64(0), *p95,
		"the #826 p95 leg misses this workload (4 active samples of 64) — that is the bug #835 fixes")
	require.NotNil(t, hourP75, "the hour statistic must be measured whenever the off leg is")
	assert.Equal(t, int64(2000), *hourP75,
		"max over off-window hours of the hour's p75: hour 20 is active (2 of 4), hour 21 (1 of 4) and hour 22 (a lone 5000m spike) are not")
}

// TestSleepEvidence_HourP75_HourlyCadence pins the CLI's hourly shape (#835
// D1): with one sample per hour the hour's p75 is that observation, so a
// single active hour is visible instead of being diluted to p95 = 0 over the
// window. Without this, the recorded rule reads "two samples per hour" as
// "never active" for every hourly CSV the offline command accepts.
func TestSleepEvidence_HourP75_HourlyCadence(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	enableBusinessHoursForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-sl-hourp75h-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_container_digests WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM hcp_sleep_evidence WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})
	seedEvidenceTestSchedule(t, ctx, pool, orgID)

	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	var b strings.Builder
	b.WriteString(csvHeader + "\n")
	for h := 0; h < 16; h++ {
		cpu := "0"
		if h == 5 { // one active off-window hour
			cpu = "2"
		}
		sleepCSVRowAt(&b, day.Add(time.Duration(h)*time.Hour), time.Hour, cpu)
	}

	_, err := ParseAndDigestCSV(ctx, pool, strings.NewReader(b.String()), orgID, cluster)
	require.NoError(t, err)

	var p95, hourP75 *int64
	err = pool.QueryRow(ctx,
		`SELECT off_cpu_p95_mc, off_hour_p75_max_mc FROM hcp_sleep_evidence
		 WHERE org_id = $1`, orgID).Scan(&p95, &hourP75)
	require.NoError(t, err)
	require.NotNil(t, p95)
	assert.Equal(t, int64(0), *p95, "one active hour of 16 hourly samples sits below the p95 index — the issue's own table row, where p95 = 0")
	require.NotNil(t, hourP75)
	assert.Equal(t, int64(2000), *hourP75,
		"one sample per hour means that hour's p75 is its only observation")
}

// TestSleepEvidence_HourP75_NullWhenOffLegUnmeasured keeps the #761/#826
// shape: a container with no off-window samples has no off legs at all, and
// the new column must follow them rather than reporting an inactive day.
func TestSleepEvidence_HourP75_NullWhenOffLegUnmeasured(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	enableBusinessHoursForTest(t)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-sl-hourp75n-" + t.Name()
	cluster := testutil.TestClusterUUID
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM daily_container_digests WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM hcp_sleep_evidence WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})
	seedEvidenceTestSchedule(t, ctx, pool, orgID)

	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	var b strings.Builder
	b.WriteString(csvHeader + "\n")
	for h := 9; h < 17; h++ { // in-window only
		sleepCSVRowAt(&b, day.Add(time.Duration(h)*time.Hour), time.Hour, "2")
	}

	_, err := ParseAndDigestCSV(ctx, pool, strings.NewReader(b.String()), orgID, cluster)
	require.NoError(t, err)

	var offP50, hourP75 *int64
	err = pool.QueryRow(ctx,
		`SELECT off_cpu_p50_mc, off_hour_p75_max_mc FROM hcp_sleep_evidence
		 WHERE org_id = $1`, orgID).Scan(&offP50, &hourP75)
	require.NoError(t, err)
	assert.Nil(t, offP50)
	assert.Nil(t, hourP75, "no off-window samples — the off legs (and their hour statistic) stay NULL")
}

// TestHourP75Statistic_ServerCSVParity pins the close criterion that the
// server writer and the offline CSV path produce the SAME statistic for the
// same samples (#835): the value stored at ingestion and the value the
// robne CSV mode evaluates must not drift apart. Distinct per-hour values so
// a bucket-boundary or percentile-method difference cannot pass by
// coincidence.
func TestHourP75Statistic_ServerCSVParity(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	const q = 15 * time.Minute
	var samples []metricSample
	var rows []csv.Row
	for h := 0; h < 24; h++ {
		if h == 21 {
			continue // seeded separately below with an irregular five-sample hour
		}
		for i := 0; i < 4; i++ {
			// Hours 3 and 19 are majority-active; hour 12 is a lone spike.
			var usage int64
			switch {
			case h == 3:
				usage = int64(500 + i*100)
			case h == 19 && i < 3:
				usage = int64(700 + i*50)
			case h == 12 && i == 1:
				usage = 9000
			default:
				usage = int64(h) // distinct quiet baseline per hour
			}
			ts := day.Add(time.Duration(h)*time.Hour + time.Duration(i)*q)
			samples = append(samples, metricSample{IntervalStart: ts, CPUUsageMC: usage})
			rows = append(rows, csv.Row{
				IntervalStart: ts, IntervalEnd: ts.Add(q),
				Namespace: "demo-app", WorkloadName: "web", WorkloadType: "Deployment", ContainerName: "c0",
				CPUUsageMC: usage,
			})
		}
	}
	// Hour 21 carries five irregular samples: the nearest-lower-rank index
	// at 0.75 is the fourth value, at 0.70 the third — the probe that makes
	// a percentile-method drift visible (four samples don't distinguish
	// them).
	for i, usage := range []int64{21, 100, 200, 4000, 5000} {
		ts := day.Add(21*time.Hour + time.Duration(i*10)*time.Minute)
		samples = append(samples, metricSample{IntervalStart: ts, CPUUsageMC: usage})
		rows = append(rows, csv.Row{
			IntervalStart: ts, IntervalEnd: ts.Add(10 * time.Minute),
			Namespace: "demo-app", WorkloadName: "web", WorkloadType: "Deployment", ContainerName: "c0",
			CPUUsageMC: usage,
		})
	}
	want := maxHourP75MC(samples)
	legs, _, err := csv.DailyDigestsWeighted(rows, func(time.Time) float64 { return 1 })
	require.NoError(t, err)
	csv.AttachHourP75Max(legs, rows, func(time.Time) float64 { return 1 })
	require.Len(t, legs, 1)
	assert.Equal(t, want, legs[0].Row.CPUUsageHourP75MaxMC,
		"server ingestion and the robne CSV path must store the same hour-grain statistic")
	assert.Equal(t, int64(4000), want,
		"hour 21's five-sample p75 = 4000 (nearest-lower-rank, fourth of five); hour 19's four-sample p75 is 750; the lone 9000m spike in hour 12 stays 12")
}
