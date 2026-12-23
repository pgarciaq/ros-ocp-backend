package csv

import (
	"fmt"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDigestRestartCountSum pins container restart accumulation in the daily
// digest: RestartCount values must SUM across samples (crash-loop quality gate).
func TestDigestRestartCountSum(t *testing.T) {
	bucket := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	rows := []Row{
		{IntervalStart: bucket.Add(time.Hour), RestartCount: 2, OOMCount: 100},
		{IntervalStart: bucket.Add(2 * time.Hour), RestartCount: 3, OOMCount: 200},
		{IntervalStart: bucket.Add(3 * time.Hour), RestartCount: 7, OOMCount: 300},
	}
	d := computeDay(bucket, rows)
	// SUM is 12: a MAX confusion would yield 7, a COUNT confusion 3.
	assert.Equal(t, int64(12), d.RestartCountSum)
	// OOM must keep its own lane: a restart/oom cross-wire would yield 600 here.
	assert.Equal(t, int64(600), d.OOMCountSum)
}

// TestNamespaceOOMCountsByDay_PositiveWeightOOMOnly pins the CLI Path B
// namespace OOM contract: a container/day is retained when any sample has
// positive schedule weight, but only positive-weight samples contribute OOM.
// This matches server BH ingestion, which drops weight<=0 rows before digest
// construction. Nil weight retains the all-hours, all-sample behavior.
func TestNamespaceOOMCountsByDay_PositiveWeightOOMOnly(t *testing.T) {
	day1 := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	at := func(day time.Time, hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }

	rows := []Row{
		// Retained container/day: the zero-weight sample's OOM must be excluded.
		{IntervalStart: at(day1, 9), IntervalEnd: at(day1, 10), Namespace: "app", WorkloadName: "api", WorkloadType: "deployment", ContainerName: "app", OOMCount: 1},
		{IntervalStart: at(day1, 20), IntervalEnd: at(day1, 21), Namespace: "app", WorkloadName: "api", WorkloadType: "deployment", ContainerName: "app", OOMCount: 2},
		// Same namespace/day but a different container with no positive weight:
		// the whole container/day (including its OOM) must be omitted.
		{IntervalStart: at(day1, 20), IntervalEnd: at(day1, 21), Namespace: "app", WorkloadName: "worker", WorkloadType: "deployment", ContainerName: "worker", OOMCount: 10},
		// Another namespace with a retained container/day.
		{IntervalStart: at(day1, 12), IntervalEnd: at(day1, 13), Namespace: "other", WorkloadName: "api", WorkloadType: "deployment", ContainerName: "app", OOMCount: 5},
		// A day with no positive weight at all must be omitted, not zero-filled.
		{IntervalStart: at(day2, 12), IntervalEnd: at(day2, 13), Namespace: "app", WorkloadName: "api", WorkloadType: "deployment", ContainerName: "app", OOMCount: 100},
	}
	weightFn := func(t time.Time) float64 {
		if t.Day() == day1.Day() && (t.Hour() == 9 || t.Hour() == 12) {
			return 1
		}
		return 0
	}

	appKey := namespace.NamespaceKey{Namespace: "app"}
	otherKey := namespace.NamespaceKey{Namespace: "other"}
	got := NamespaceOOMCountsByDay(rows, weightFn)

	// Only the positive-weight OOM contributes: app/api has 1, not 1+2 from
	// its zero-weight sample and not 1+2+10 from the all-zero worker/day.
	assert.Equal(t, int64(1), got[appKey][day1],
		"zero-weight OOM on a retained container/day must not contribute")
	assert.Equal(t, int64(5), got[otherKey][day1])
	_, hasDroppedDay := got[appKey][day2]
	assert.False(t, hasDroppedDay, "all-zero-weight container/day must be omitted")

	// DailyDigestsWeighted is the CLI-persisted BH container digest source.
	// Assert its stored OOM directly so it cannot act as a shared-bug oracle.
	digests, _, err := DailyDigestsWeighted(rows, weightFn)
	require.NoError(t, err)
	digestOOM := make(map[string]int64, len(digests))
	for _, kd := range digests {
		digestOOM[kd.Key.Namespace+"/"+kd.Key.Workload] = kd.Row.OOMCountSum
	}
	assert.Equal(t, map[string]int64{"app/api": 1, "other/api": 5}, digestOOM,
		"persisted BH container digests must exclude zero-weight OOM")

	// Nil weight keeps every container/day and every sample, matching
	// DailyDigests all-hours behavior.
	all := NamespaceOOMCountsByDay(rows, nil)
	assert.Equal(t, int64(13), all[appKey][day1])
	assert.Equal(t, int64(5), all[otherKey][day1])
	assert.Equal(t, int64(100), all[appKey][day2])
}

// TestNamespaceOOMCountsByDay_PositiveOffHoursWeightContributesOOM proves the
// rule is positive-weight based, not business-window-only: a fractional
// off-hours weight still contributes its OOM evidence in both CLI consumers.
func TestNamespaceOOMCountsByDay_PositiveOffHoursWeightContributesOOM(t *testing.T) {
	day := time.Date(2026, 1, 6, 0, 0, 0, 0, time.UTC)
	at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
	rows := []Row{
		{IntervalStart: at(9), IntervalEnd: at(10), Namespace: "app", WorkloadName: "api", WorkloadType: "deployment", ContainerName: "app", OOMCount: 3},
		{IntervalStart: at(20), IntervalEnd: at(21), Namespace: "app", WorkloadName: "api", WorkloadType: "deployment", ContainerName: "app", OOMCount: 5},
	}
	weightFn := func(t time.Time) float64 {
		switch t.Hour() {
		case 9:
			return 1
		case 20:
			return 0.2
		default:
			return 0
		}
	}

	key := namespace.NamespaceKey{Namespace: "app"}
	got := NamespaceOOMCountsByDay(rows, weightFn)
	assert.Equal(t, int64(8), got[key][day],
		"positive fractional off-hours weight must contribute OOM")

	digests, _, err := DailyDigestsWeighted(rows, weightFn)
	require.NoError(t, err)
	require.Len(t, digests, 1)
	assert.Equal(t, int64(8), digests[0].Row.OOMCountSum,
		"positive fractional off-hours weight must reach the persisted digest")
}

type csvOOMBenchmarkShape struct {
	name          string
	containers    int
	days          int
	samplesPerDay int
}

// csvOOMBenchmarkRows builds realistic 15-minute container samples. String
// identities are shared per container so the fixture's memory is dominated by
// rows rather than duplicated names.
func csvOOMBenchmarkRows(containers, days, samplesPerDay int) []Row {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]Row, 0, containers*days*samplesPerDay)
	for i := 0; i < containers; i++ {
		ns := fmt.Sprintf("ns-%05d", i/40)
		workload := fmt.Sprintf("wl-%06d", i)
		container := fmt.Sprintf("c-%06d", i)
		for d := 0; d < days; d++ {
			day := start.AddDate(0, 0, d)
			for s := 0; s < samplesPerDay; s++ {
				ts := day.Add(time.Duration(s) * 15 * time.Minute)
				oom := int64(0)
				if (i+d+s)%97 == 0 {
					oom = 1
				}
				rows = append(rows, Row{
					IntervalStart: ts,
					IntervalEnd:   ts.Add(15 * time.Minute),
					Namespace:     ns,
					WorkloadName:  workload,
					WorkloadType:  "deployment",
					ContainerName: container,
					OOMCount:      oom,
				})
			}
		}
	}
	return rows
}

// BenchmarkNamespaceOOMCountsByDay measures the CLI-only path that derives
// namespace OOM evidence from raw container CSV rows, independently of the
// PostgreSQL aggregate used by the server.
func BenchmarkNamespaceOOMCountsByDay(b *testing.B) {
	shapes := []csvOOMBenchmarkShape{
		{name: "4K_containers_1d_96_samples", containers: 4000, days: 1, samplesPerDay: 96},
		{name: "10K_containers_1d_96_samples", containers: 10000, days: 1, samplesPerDay: 96},
		{name: "50K_containers_1d_96_samples", containers: 50000, days: 1, samplesPerDay: 96},
		{name: "4K_containers_15d_max_term_96_samples", containers: 4000, days: 15, samplesPerDay: 96},
	}
	businessHoursWeight := func(t time.Time) float64 {
		if t.Weekday() != time.Saturday && t.Weekday() != time.Sunday && t.Hour() >= 9 && t.Hour() < 17 {
			return 1
		}
		return 0
	}
	for _, shape := range shapes {
		b.Run(shape.name+"/all_hours", func(b *testing.B) {
			rows := csvOOMBenchmarkRows(shape.containers, shape.days, shape.samplesPerDay)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if got := len(NamespaceOOMCountsByDay(rows, nil)); got == 0 {
					b.Fatal("expected namespace OOM counts")
				}
			}
		})
		b.Run(shape.name+"/business_hours", func(b *testing.B) {
			rows := csvOOMBenchmarkRows(shape.containers, shape.days, shape.samplesPerDay)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if got := len(NamespaceOOMCountsByDay(rows, businessHoursWeight)); got == 0 {
					b.Fatal("expected namespace OOM counts")
				}
			}
		})
	}
}
