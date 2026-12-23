package namespace

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
	"github.com/stretchr/testify/assert"
)

func TestMergeOOMCounts(t *testing.T) {
	day1 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	day2 := day1.AddDate(0, 0, 1)
	day3 := day1.AddDate(0, 0, 2)
	day4 := day1.AddDate(0, 0, 3)

	keyA := NamespaceKey{Namespace: "team-a"}
	keyB := NamespaceKey{Namespace: "team-b"}
	missingKey := NamespaceKey{Namespace: "not-in-grouped"}

	grouped := map[NamespaceKey][]types.DigestRow{
		keyA: {
			{BucketDate: day1, OOMCountSum: 99},
			{BucketDate: day2, OOMCountSum: 4},
			{BucketDate: day3, OOMCountSum: 8},
		},
		keyB: {
			{BucketDate: day1},
		},
	}
	counts := map[NamespaceKey]map[time.Time]int64{
		keyA: {
			day1: 3,
			day3: 0, // present zero must replace the non-zero existing value
			day4: 7, // no namespace digest row for this day: must not be appended
		},
		keyB: {
			day1: 5,
			day2: 5, // no matching row in keyB's digest slice
		},
		missingKey: {
			day1: 11,
		},
	}

	MergeOOMCounts(grouped, counts)

	assert.Equal(t, int64(3), grouped[keyA][0].OOMCountSum,
		"a matching daily count replaces the row's prior OOM value")
	assert.Equal(t, int64(4), grouped[keyA][1].OOMCountSum,
		"a digest day absent from the count map preserves its pre-existing OOM value")
	assert.Equal(t, int64(0), grouped[keyA][2].OOMCountSum,
		"a present zero count replaces a non-zero OOM value")
	assert.Equal(t, int64(5), grouped[keyB][0].OOMCountSum,
		"a positive matching count is merged for keyB")
	assert.Len(t, grouped[keyA], 3, "merge must not append digest rows")
	assert.Len(t, grouped[keyB], 1, "counts for a day with no digest row must not create evidence")
	assert.Len(t, grouped, 2, "merge must not add namespaces")
}

func TestMergeOOMCounts_EmptyInputs(t *testing.T) {
	day := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	// Nil maps and nil row slices are valid no-evidence inputs.
	MergeOOMCounts(nil, nil)
	grouped := map[NamespaceKey][]types.DigestRow{
		{Namespace: "team-a"}: nil,
		{Namespace: "team-b"}: {{BucketDate: day}},
	}
	MergeOOMCounts(grouped, nil)
	assert.Equal(t, int64(0), grouped[NamespaceKey{Namespace: "team-b"}][0].OOMCountSum)
}

type oomBenchmarkShape struct {
	name       string
	namespaces int
	days       int
}

// oomMergeBenchmarkData models a namespace page at the repository's scale
// tiers. The aggregate query emits one row per namespace/day (including zero
// OOM days), so every fixture day has a count entry; initial row values differ
// from the counts to ensure the benchmark performs the same replacements as a
// live merge.
func oomMergeBenchmarkData(namespaces, days int) (map[NamespaceKey][]types.DigestRow, map[NamespaceKey]map[time.Time]int64) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	grouped := make(map[NamespaceKey][]types.DigestRow, namespaces)
	counts := make(map[NamespaceKey]map[time.Time]int64, namespaces)
	for i := 0; i < namespaces; i++ {
		key := NamespaceKey{Namespace: fmt.Sprintf("ns-%05d", i)}
		rows := make([]types.DigestRow, days)
		daily := make(map[time.Time]int64, days)
		for d := 0; d < days; d++ {
			day := start.AddDate(0, 0, d)
			rows[d] = types.DigestRow{
				BucketDate:  day,
				OOMCountSum: int64((i + d) % 4),
			}
			// Most namespace/days have no OOM kill; every thirteenth has one.
			if (i*31+d)%13 == 0 {
				daily[day] = 1
			} else {
				daily[day] = 0
			}
		}
		grouped[key] = rows
		counts[key] = daily
	}
	return grouped, counts
}

func BenchmarkMergeOOMCounts(b *testing.B) {
	shapes := []oomBenchmarkShape{
		{name: "4K_100ns_15d", namespaces: 100, days: 15},
		{name: "10K_250ns_15d", namespaces: 250, days: 15},
		{name: "50K_1250ns_15d", namespaces: 1250, days: 15},
		{name: "50K_1250ns_90d_max_lookback", namespaces: 1250, days: 90},
	}
	for _, shape := range shapes {
		b.Run(shape.name, func(b *testing.B) {
			grouped, counts := oomMergeBenchmarkData(shape.namespaces, shape.days)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				MergeOOMCounts(grouped, counts)
			}
		})
	}
}

func oomEngineBenchmarkConfig(now, end time.Time) NamespaceEngineConfig {
	cfg := DefaultNamespaceEngineConfig("org-oom-bench", "cluster-oom-bench", now, end)
	cfg.Sizing = oomTestSizing()
	cfg.OOMBaseBump = 0.50
	cfg.OOMMaxBump = 2.0
	cfg.ClusterLastReported = end
	return cfg
}

// BenchmarkRecommendNamespaces_OOM covers the namespace engine's per-term OOM
// sum and memory bump on realistic full digest rows; MergeOOMCounts above
// isolates only the overlay step.
func BenchmarkRecommendNamespaces_OOM(b *testing.B) {
	shapes := []oomBenchmarkShape{
		{name: "4K_100ns_15d", namespaces: 100, days: 15},
		{name: "50K_1250ns_15d", namespaces: 1250, days: 15},
		{name: "50K_1250ns_90d_max_lookback", namespaces: 1250, days: 90},
	}
	for _, shape := range shapes {
		b.Run(shape.name, func(b *testing.B) {
			start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			end := start.AddDate(0, 0, shape.days-1)
			grouped := make(map[NamespaceKey][]types.DigestRow, shape.namespaces)
			for i := 0; i < shape.namespaces; i++ {
				key := NamespaceKey{Namespace: fmt.Sprintf("ns-%05d", i)}
				rows := make([]types.DigestRow, shape.days)
				for d := 0; d < shape.days; d++ {
					day := start.AddDate(0, 0, d)
					oom := int64(0)
					if (i*31+d)%13 == 0 {
						oom = 1
					}
					rows[d] = oomTestDigestRow(day, 524288, oom)
				}
				grouped[key] = rows
			}
			cfg := oomEngineBenchmarkConfig(end, end)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				recs, err := RecommendNamespaces(context.Background(), grouped, cfg)
				if err != nil {
					b.Fatal(err)
				}
				if len(recs) == 0 {
					b.Fatal("expected namespace recommendations")
				}
			}
		})
	}
}
