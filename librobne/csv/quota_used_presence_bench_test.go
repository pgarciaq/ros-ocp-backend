package csv

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

var (
	benchmarkNamespaceQuotaAgg   *quotaDigestAgg
	benchmarkClusterQuotaAgg     *clusterQuotaDigestAgg
	benchmarkNamespaceParsedRows []NamespaceRow
)

func benchmarkNamespaceMergeRows(day time.Time) []NamespaceRow {
	unknown := namespaceRowWithAllUsed(day, quota.UnknownUsed(), quota.UsedInputCPURequest)
	known := namespaceRowWithAllUsed(day, quota.KnownUsed(9), quota.UsedInputCPURequest)
	zero := namespaceRowWithAllUsed(day, quota.KnownUsed(0), quota.UsedInputCPURequest)
	return []NamespaceRow{unknown, known, zero}
}

func benchmarkClusterMergeRows(day time.Time) []ClusterQuotaRow {
	unknown := clusterRowWithAllUsed(day, quota.UnknownUsed(), quota.UsedInputCPURequest)
	known := clusterRowWithAllUsed(day, quota.KnownUsed(9), quota.UsedInputCPURequest)
	zero := clusterRowWithAllUsed(day, quota.KnownUsed(0), quota.UsedInputCPURequest)
	return []ClusterQuotaRow{unknown, known, zero}
}

// BenchmarkNamespaceQuotaUsedMerge includes an unknown first operand so the
// merge cannot collapse to a known-only max.
func BenchmarkNamespaceQuotaUsedMerge(b *testing.B) {
	day := time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC)
	rows := benchmarkNamespaceMergeRows(day)
	key := quotaDigestKey{Namespace: "app", QuotaName: "compute", Date: day}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agg := aggregateNamespaceQuotaDays(rows)[key]
		if agg == nil || agg.cpuRequestUsed.Known {
			b.Fatal("unknown first operand must remain unknown")
		}
		benchmarkNamespaceQuotaAgg = agg
	}
}

// BenchmarkClusterQuotaUsedMerge includes an unknown first operand so the
// merge cannot collapse to a known-only max.
func BenchmarkClusterQuotaUsedMerge(b *testing.B) {
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	rows := benchmarkClusterMergeRows(day)
	key := clusterQuotaDigestKey{Name: "team-a", Date: day}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agg := aggregateClusterQuotaDays(rows)[key]
		if agg == nil || agg.cpuRequestUsed.Known {
			b.Fatal("unknown first operand must remain unknown")
		}
		benchmarkClusterQuotaAgg = agg
	}
}

// BenchmarkParseNamespaceQuotaUsedPresence parses missing-value, explicit-zero,
// and positive used cells. The empty cell must stay unknown.
func BenchmarkParseNamespaceQuotaUsedPresence(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(nsUsedHeader)
	sb.WriteByte('\n')
	for i := 0; i < 64; i++ {
		fmt.Fprintf(&sb,
			"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,app,quota-%d,2.000,4.000,0.250,2147483648,4294967296,536870912,%s,%s,%s,%s,999999,%s,50,%s,60,%s\n",
			i, "", "0.000", "0", "0", "0", "0", "0")
	}
	data := []byte(sb.String())
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows, skipped, err := ParseNamespaceRows(bytes.NewReader(data))
		if err != nil || skipped != 0 || len(rows) != 64 {
			b.Fatalf("parse: rows=%d skipped=%d err=%v", len(rows), skipped, err)
		}
		if rows[0].CPURequestUsedMC.Known {
			b.Fatal("empty used cell must stay unknown")
		}
		if rows[0].CPULimitUsedMC != quota.KnownUsed(0) {
			b.Fatal("explicit zero must stay observed zero")
		}
		benchmarkNamespaceParsedRows = rows
	}
}
