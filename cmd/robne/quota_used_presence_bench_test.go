package main

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// #1233 T9 benchmarks. Each fixture mixes unknown and observed-zero used
// values so the benchmark cannot silently measure an all-zero/all-known shape.

var qupBenchSizes = []int{4000, 10000, 50000}

var qupBenchDigestSink int

func qupBenchNamespaceDigestRows(n int, day time.Time) []quota.NamespaceQuotaSnapshot {
	rows := make([]quota.NamespaceQuotaSnapshot, n)
	for i := range rows {
		used := quota.KnownUsed(0)
		if i%2 == 0 {
			used = quota.UsedValue{}
		}
		rows[i] = quota.NamespaceQuotaSnapshot{
			Namespace:               fmt.Sprintf("ns-%05d", i),
			QuotaName:               "compute",
			CPURequestHardMC:        1000,
			CPURequestUsedMC:        used,
			CPULimitHardMC:          0,
			CPULimitUsedMC:          quota.KnownUsed(0),
			MemoryRequestHardBytes:  0,
			MemoryRequestUsedBytes:  quota.UsedValue{},
			MemoryLimitHardBytes:    2048,
			MemoryLimitUsedBytes:    quota.KnownUsed(0),
			StorageRequestHardBytes: 0,
			StorageRequestUsedBytes: quota.UsedValue{},
			PodsHard:                0,
			PodsUsed:                quota.KnownUsed(0),
			ObjectCountHard:         10,
			ObjectCountUsed:         used,
			UsedSemantics:           quota.UsedSemanticsPresenceV1,
			UsedInput: quota.UsedInputCPULimit.
				With(quota.UsedInputMemoryRequest).
				With(quota.UsedInputPods).
				With(quota.UsedInputObjectCount),
			LastObservedAt: day,
		}
	}
	return rows
}

func qupBenchClusterDigestRows(n int, day time.Time) []quota.ClusterQuotaSnapshot {
	rows := make([]quota.ClusterQuotaSnapshot, n)
	for i := range rows {
		used := quota.KnownUsed(0)
		if i%2 == 0 {
			used = quota.UsedValue{}
		}
		rows[i] = quota.ClusterQuotaSnapshot{
			ClusterQuotaName:        fmt.Sprintf("cq-%05d", i),
			Namespaces:              "ns-a",
			CPURequestHardMC:        1000,
			CPURequestUsedMC:        used,
			CPULimitUsedMC:          quota.KnownUsed(0),
			MemoryRequestUsedBytes:  quota.UsedValue{},
			MemoryLimitUsedBytes:    quota.KnownUsed(0),
			StorageRequestUsedBytes: quota.UsedValue{},
			PodsUsed:                quota.KnownUsed(0),
			ObjectCountUsed:         used,
			UsedSemantics:           quota.UsedSemanticsPresenceV1,
			UsedInput: quota.UsedInputCPULimit.
				With(quota.UsedInputMemoryRequest).
				With(quota.UsedInputPods).
				With(quota.UsedInputObjectCount),
			LastObservedAt: day,
		}
	}
	return rows
}

func BenchmarkQuotaDigestReadPresence(b *testing.B) {
	ctx := context.Background()
	day := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	for _, size := range qupBenchSizes {
		b.Run(fmt.Sprintf("namespace/rows=%d", size), func(b *testing.B) {
			pool := testutil.SetupTestDB(b)
			if !testutil.ActivateQuotaUsedWriterFenceForTest(b, pool) {
				b.Fatal("fence activation lost")
			}
			rows := qupBenchNamespaceDigestRows(size, day)
			if err := pgdigest.WriteNamespaceQuotaDigests(ctx, pool, "org-bench", testutil.TestClusterUUID, rows); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got, err := pgdigest.ReadNamespaceQuotaDigests(ctx, pool, "org-bench", testutil.TestClusterUUID, day, day)
				if err != nil {
					b.Fatal(err)
				}
				qupBenchDigestSink += len(got)
			}
		})
		b.Run(fmt.Sprintf("cluster/rows=%d", size), func(b *testing.B) {
			pool := testutil.SetupTestDB(b)
			if !testutil.ActivateQuotaUsedWriterFenceForTest(b, pool) {
				b.Fatal("fence activation lost")
			}
			rows := qupBenchClusterDigestRows(size, day)
			if err := pgdigest.WriteClusterQuotaDigests(ctx, pool, "org-bench", testutil.TestClusterUUID, rows); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got, err := pgdigest.ReadClusterQuotaDigests(ctx, pool, "org-bench", testutil.TestClusterUUID, day, day)
				if err != nil {
					b.Fatal(err)
				}
				qupBenchDigestSink += len(got)
			}
		})
	}
}

func qupBenchQuotaRecs(n int) []quota.QuotaRec {
	recs := make([]quota.QuotaRec, n)
	for i := range recs {
		cpuUsed := quota.KnownUsed(0)
		if i%2 == 0 {
			cpuUsed = quota.UsedValue{}
		}
		recs[i] = quota.QuotaRec{
			Namespace:          fmt.Sprintf("ns-%05d", i),
			QuotaName:          "compute",
			RecommendationType: quota.QuotaRecTypeUnknown,
			RiskLevel:          quota.QuotaRiskUnknown,
			Snapshot: quota.NamespaceQuotaSnapshot{
				Namespace:               fmt.Sprintf("ns-%05d", i),
				QuotaName:               "compute",
				CPURequestHardMC:        1000,
				CPURequestUsedMC:        cpuUsed,
				CPULimitUsedMC:          quota.KnownUsed(0),
				MemoryRequestUsedBytes:  quota.UsedValue{},
				MemoryLimitUsedBytes:    quota.KnownUsed(0),
				StorageRequestUsedBytes: quota.UsedValue{},
				PodsUsed:                quota.KnownUsed(0),
				UsedSemantics:           quota.UsedSemanticsPresenceV1,
				UsedInput: quota.UsedInputCPULimit.
					With(quota.UsedInputMemoryRequest).
					With(quota.UsedInputPods),
			},
		}
	}
	return recs
}

func qupBenchClusterRecs(n int) []quota.ClusterQuotaRec {
	recs := make([]quota.ClusterQuotaRec, n)
	for i := range recs {
		used := quota.KnownUsed(0)
		if i%2 == 0 {
			used = quota.UsedValue{}
		}
		recs[i] = quota.ClusterQuotaRec{
			ClusterQuotaName:   fmt.Sprintf("cq-%05d", i),
			Namespaces:         "ns-a",
			RecommendationType: quota.QuotaRecTypeUnknown,
			RiskLevel:          quota.QuotaRiskUnknown,
			Snapshot: quota.ClusterQuotaSnapshot{
				ClusterQuotaName:       fmt.Sprintf("cq-%05d", i),
				CPURequestHardMC:       1000,
				CPURequestUsedMC:       used,
				CPULimitUsedMC:         quota.KnownUsed(0),
				MemoryRequestUsedBytes: quota.UsedValue{},
				PodsUsed:               quota.KnownUsed(0),
				UsedSemantics:          quota.UsedSemanticsPresenceV1,
				UsedInput: quota.UsedInputCPULimit.
					With(quota.UsedInputMemoryRequest).
					With(quota.UsedInputPods),
			},
		}
	}
	return recs
}

func qupBenchOutputResult(size int) recommendResult {
	return recommendResult{
		ClusterID:        "cluster-bench",
		Now:              time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC),
		plugins:          []string{"quota", "cluster-quota"},
		QuotaRecs:        qupBenchQuotaRecs(size),
		ClusterQuotaRecs: qupBenchClusterRecs(size/10 + 1),
	}
}

func BenchmarkQuotaCLIJSONUsed(b *testing.B) {
	for _, size := range qupBenchSizes {
		b.Run(fmt.Sprintf("rows=%d", size), func(b *testing.B) {
			result := qupBenchOutputResult(size)
			var buf bytes.Buffer
			var totalBytes int64
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				buf.Reset()
				if err := writeRecs(&buf, result, "json"); err != nil {
					b.Fatal(err)
				}
				totalBytes += int64(buf.Len())
			}
			b.SetBytes(totalBytes / int64(b.N))
			b.ReportMetric(float64(totalBytes)/float64(b.N), "out_B/op")
		})
	}
}

func BenchmarkQuotaCLICSVUsed(b *testing.B) {
	for _, size := range qupBenchSizes {
		for _, entity := range []string{"quota", "cluster-quota"} {
			b.Run(fmt.Sprintf("%s/rows=%d", entity, size), func(b *testing.B) {
				result := qupBenchOutputResult(size)
				result.plugins = []string{entity}
				if entity == "quota" {
					result.ClusterQuotaRecs = nil
				} else {
					result.QuotaRecs = nil
				}
				var buf bytes.Buffer
				var totalBytes int64
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					buf.Reset()
					if err := writeRecs(&buf, result, "csv"); err != nil {
						b.Fatal(err)
					}
					totalBytes += int64(buf.Len())
				}
				b.SetBytes(totalBytes / int64(b.N))
				b.ReportMetric(float64(totalBytes)/float64(b.N), "out_B/op")
			})
		}
	}
}
