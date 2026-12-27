package engine

import (
	"fmt"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func task8cNamespaceSnapshot(namespace, quotaName string, cpuHard, cpuUsed int64) libquota.NamespaceQuotaSnapshot {
	return libquota.NamespaceQuotaSnapshot{
		Namespace:              namespace,
		QuotaName:              quotaName,
		CPURequestHardMC:       cpuHard,
		CPULimitHardMC:         cpuHard * 2,
		MemoryRequestHardBytes: 1 << 30,
		MemoryLimitHardBytes:   2 << 30,
		CPURequestUsedMC:       libquota.KnownUsed(cpuUsed),
		CPULimitUsedMC:         libquota.KnownUsed(cpuUsed * 2),
		MemoryRequestUsedBytes: libquota.KnownUsed(1 << 28),
		MemoryLimitUsedBytes:   libquota.KnownUsed(1 << 29),
		UsedSemantics:          libquota.UsedSemanticsPresenceV1,
		UsedInput:              libquota.UsedInputCPURequest | libquota.UsedInputCPULimit | libquota.UsedInputMemoryRequest | libquota.UsedInputMemoryLimit,
	}
}

func task8cContainerAggregate(cpuRequest, cpuLimit, memoryRequest, memoryLimit int64) libquota.ContainerQuotaAggregate {
	return libquota.ContainerQuotaAggregate{
		Initialized:           true,
		Known:                 libquota.UsedInputCPURequest | libquota.UsedInputCPULimit | libquota.UsedInputMemoryRequest | libquota.UsedInputMemoryLimit,
		CPURequestSumMC:       cpuRequest,
		CPULimitSumMC:         cpuLimit,
		MemoryRequestSumBytes: memoryRequest,
		MemoryLimitSumBytes:   memoryLimit,
	}
}

// task8cReferenceAggregate is the pre-optimization implementation. It is the
// parity oracle for the namespace-indexed path: every cluster snapshot scans
// the full namespace population and sizes its observed map to that population.
func task8cReferenceAggregate(
	orgID, clusterUUID string,
	namespaceSnapshots []libquota.NamespaceQuotaSnapshot,
	containerAggregates map[string]libquota.ContainerQuotaAggregate,
	clusterSnapshots []libquota.ClusterQuotaSnapshot,
) map[string]libquota.NamespaceQuotaClusterAggregate {
	out := make(map[string]libquota.NamespaceQuotaClusterAggregate, len(clusterSnapshots))
	cfg := libquota.DefaultQuotaRecConfig()
	for _, clusterSnapshot := range clusterSnapshots {
		if !clusterSnapshot.HasHardLimits() {
			continue
		}
		roster := libquota.ParseNamespaceRoster(clusterSnapshot.Namespaces)
		var aggregate libquota.NamespaceQuotaClusterAggregate
		observed := make(map[string]struct{}, len(namespaceSnapshots))
		for _, namespaceSnapshot := range namespaceSnapshots {
			if !roster.Selects(namespaceSnapshot.Namespace) {
				continue
			}
			observed[namespaceSnapshot.Namespace] = struct{}{}
			member := libquota.ComputeQuotaRecommendation(
				orgID, clusterUUID, namespaceSnapshot,
				containerAggregates[namespaceSnapshot.Namespace], cfg,
			)
			aggregate.AddRecommendation(member)
		}
		for range roster.Missing(observed) {
			aggregate.AddMissing()
		}
		out[clusterSnapshot.ClusterQuotaName] = aggregate
	}
	return out
}

func task8cClusterSnapshot(name, namespaces string) libquota.ClusterQuotaSnapshot {
	const cpuHardMC = 10000
	return libquota.ClusterQuotaSnapshot{
		ClusterQuotaName: name,
		Namespaces:       namespaces,
		CPURequestHardMC: cpuHardMC,
		CPURequestUsedMC: libquota.KnownUsed(cpuHardMC / 10),
		UsedSemantics:    libquota.UsedSemanticsPresenceV1,
		UsedInput:        libquota.UsedInputCPURequest,
	}
}

// TestTask8CRosterAggregationParity proves the indexed path is result-identical
// to the full-population scan for all-roster, explicit, duplicate, missing, and
// multi-quota-per-namespace cases. It also proves namespace isolation: an
// explicit roster must not absorb snapshots from unselected namespaces.
func TestTask8CRosterAggregationParity(t *testing.T) {
	namespaceSnapshots := []libquota.NamespaceQuotaSnapshot{
		task8cNamespaceSnapshot("ns-a", "budget", 1000, 100),
		task8cNamespaceSnapshot("ns-a", "burst", 2000, 200),
		task8cNamespaceSnapshot("ns-b", "budget", 3000, 300),
		task8cNamespaceSnapshot("ns-c", "budget", 4000, 400),
		task8cNamespaceSnapshot("ns-d", "budget", 5000, 500),
	}
	containerAggregates := map[string]libquota.ContainerQuotaAggregate{
		"ns-a": task8cContainerAggregate(100, 200, 1<<20, 2<<20),
		"ns-b": task8cContainerAggregate(300, 400, 3<<20, 4<<20),
		"ns-c": task8cContainerAggregate(500, 600, 5<<20, 6<<20),
		// ns-d intentionally has no container aggregate: it stays uninitialized.
	}
	clusterSnapshots := []libquota.ClusterQuotaSnapshot{
		task8cClusterSnapshot("all-empty", ""),
		task8cClusterSnapshot("all-separators", " , "),
		task8cClusterSnapshot("ns-a-only", "ns-a"),
		task8cClusterSnapshot("ns-a-duplicate", " ns-a , ns-a , ns-missing "),
		task8cClusterSnapshot("ns-c-then-b", "ns-c,ns-b"),
		task8cClusterSnapshot("missing-only", "ns-missing"),
		task8cClusterSnapshot("ns-a-and-b", "ns-a,ns-b"),
		// No hard limits: must not appear in the result.
		{ClusterQuotaName: "no-hard-limits", Namespaces: "ns-a"},
	}

	want := task8cReferenceAggregate("org-8c", "cluster-8c", namespaceSnapshots, containerAggregates, clusterSnapshots)
	got := aggregateNamespaceQuotasForClusterSnapshots("org-8c", "cluster-8c", namespaceSnapshots, containerAggregates, clusterSnapshots)
	require.Equal(t, want, got)
	require.NotContains(t, got, "no-hard-limits")

	// Explicit namespace isolation: ns-a-only must not include ns-b/c/d values.
	nsAOnly := got["ns-a-only"]
	require.True(t, nsAOnly.Initialized)
	require.True(t, nsAOnly.ResourceKnown(libquota.UsedInputCPURequest))
	require.Equal(t, int64(220), nsAOnly.CPURequestRecommendedMC,
		"ns-a has two quota snapshots (100+200 millicores at 10%% headroom); ns-b/c/d must not leak in")
	require.Equal(t, want["ns-a-only"].CPURequestRecommendedMC, nsAOnly.CPURequestRecommendedMC)

	// All-roster includes the namespace with no container aggregate, which
	// clears only the affected resource sums; explicit missing members clear all.
	all := got["all-empty"]
	require.True(t, all.Initialized)
	require.False(t, all.ResourceKnown(libquota.UsedInputCPURequest))
	missing := got["missing-only"]
	require.True(t, missing.Initialized)
	for _, bit := range []libquota.UsedInputMask{
		libquota.UsedInputCPURequest,
		libquota.UsedInputCPULimit,
		libquota.UsedInputMemoryRequest,
		libquota.UsedInputMemoryLimit,
	} {
		require.False(t, missing.ResourceKnown(bit), "bit %d must be unknown for a missing member", bit)
	}
}

// TestTask8CRosterAggregationAvoidsFullPopulationObservedMaps is the RED
// regression for the 50K blowup. The old implementation allocated one observed
// map sized to the entire namespace population for every cluster snapshot, even
// when the roster selected one namespace. The indexed implementation must keep
// allocation bounded by the index plus the actual roster sizes.
func TestTask8CRosterAggregationAvoidsFullPopulationObservedMaps(t *testing.T) {
	const (
		namespaces = 2000
		clusters   = 2000
	)
	namespaceSnapshots := make([]libquota.NamespaceQuotaSnapshot, namespaces)
	containerAggregates := make(map[string]libquota.ContainerQuotaAggregate, namespaces)
	for i := 0; i < namespaces; i++ {
		ns := fmt.Sprintf("ns-%04d", i)
		namespaceSnapshots[i] = task8cNamespaceSnapshot(ns, "budget", 1000, 100)
		containerAggregates[ns] = task8cContainerAggregate(100, 200, 1<<20, 2<<20)
	}
	clusterSnapshots := make([]libquota.ClusterQuotaSnapshot, clusters)
	for i := 0; i < clusters; i++ {
		clusterSnapshots[i] = task8cClusterSnapshot(
			fmt.Sprintf("crq-%04d", i),
			fmt.Sprintf("ns-%04d", i),
		)
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out := aggregateNamespaceQuotasForClusterSnapshots(
		"org-8c-scale", "cluster-8c-scale",
		namespaceSnapshots, containerAggregates, clusterSnapshots,
	)
	runtime.ReadMemStats(&after)

	require.Len(t, out, clusters)
	allocated := after.TotalAlloc - before.TotalAlloc
	// Pre-fix this fixture allocates >100MB (2,000 observed maps sized for
	// 2,000 namespaces). The indexed/right-sized path stays in the low MB range.
	require.Less(t, allocated, uint64(64<<20),
		"roster aggregation allocated %d bytes; expected namespace indexing and right-sized observed maps", allocated)
	t.Logf("roster aggregation allocated %d bytes for %d namespaces x %d explicit rosters", allocated, namespaces, clusters)
}
