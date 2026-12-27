package quota

import "testing"

func benchmarkNamespacePresenceInputs() map[string]struct {
	snap NamespaceQuotaSnapshot
	agg  ContainerQuotaAggregate
} {
	return map[string]struct {
		snap NamespaceQuotaSnapshot
		agg  ContainerQuotaAggregate
	}{
		"known": {
			snap: NamespaceQuotaSnapshot{
				Namespace:               "ns-a",
				QuotaName:               "budget",
				CPURequestHardMC:        10_000,
				CPURequestUsedMC:        KnownUsed(1_000),
				CPULimitHardMC:          20_000,
				CPULimitUsedMC:          KnownUsed(2_000),
				MemoryRequestHardBytes:  100_000,
				MemoryRequestUsedBytes:  KnownUsed(10_000),
				MemoryLimitHardBytes:    200_000,
				MemoryLimitUsedBytes:    KnownUsed(20_000),
				StorageRequestHardBytes: 10_000,
				StorageRequestUsedBytes: KnownUsed(1_000),
				PodsHard:                100,
				PodsUsed:                KnownUsed(10),
				ObjectCountHard:         50,
				ObjectCountUsed:         KnownUsed(5),
				UsedSemantics:           UsedSemanticsPresenceV1,
				UsedInput: UsedInputCPURequest | UsedInputCPULimit |
					UsedInputMemoryRequest | UsedInputMemoryLimit |
					UsedInputStorageRequest | UsedInputPods | UsedInputObjectCount,
			},
			agg: ContainerQuotaAggregate{
				Initialized:           true,
				Known:                 UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
				CPURequestSumMC:       2_000,
				CPULimitSumMC:         3_000,
				MemoryRequestSumBytes: 20_000,
				MemoryLimitSumBytes:   30_000,
			},
		},
		"unknown": {
			snap: NamespaceQuotaSnapshot{
				Namespace:               "ns-a",
				QuotaName:               "budget",
				CPURequestHardMC:        10_000,
				CPURequestUsedMC:        UnknownUsed(),
				CPULimitHardMC:          20_000,
				CPULimitUsedMC:          UnknownUsed(),
				MemoryRequestHardBytes:  100_000,
				MemoryRequestUsedBytes:  UnknownUsed(),
				MemoryLimitHardBytes:    200_000,
				MemoryLimitUsedBytes:    UnknownUsed(),
				StorageRequestHardBytes: 10_000,
				StorageRequestUsedBytes: UnknownUsed(),
				PodsHard:                100,
				PodsUsed:                UnknownUsed(),
				ObjectCountHard:         50,
				ObjectCountUsed:         UnknownUsed(),
				UsedSemantics:           UsedSemanticsPresenceV1,
				UsedInput: UsedInputCPURequest | UsedInputCPULimit |
					UsedInputMemoryRequest | UsedInputMemoryLimit |
					UsedInputStorageRequest | UsedInputPods | UsedInputObjectCount,
			},
			agg: ContainerQuotaAggregate{Initialized: true},
		},
		"mixed": {
			snap: NamespaceQuotaSnapshot{
				Namespace:               "ns-a",
				QuotaName:               "budget",
				CPURequestHardMC:        10_000,
				CPURequestUsedMC:        KnownUsed(9_500),
				CPULimitHardMC:          20_000,
				CPULimitUsedMC:          UnknownUsed(),
				MemoryRequestHardBytes:  100_000,
				MemoryRequestUsedBytes:  KnownUsed(7_500),
				MemoryLimitHardBytes:    200_000,
				MemoryLimitUsedBytes:    UnknownUsed(),
				StorageRequestHardBytes: 10_000,
				StorageRequestUsedBytes: KnownUsed(1_000),
				PodsHard:                100,
				PodsUsed:                UnknownUsed(),
				ObjectCountHard:         50,
				ObjectCountUsed:         KnownUsed(5),
				UsedSemantics:           UsedSemanticsPresenceV1,
				UsedInput: UsedInputCPURequest | UsedInputCPULimit |
					UsedInputMemoryRequest | UsedInputMemoryLimit |
					UsedInputStorageRequest | UsedInputPods | UsedInputObjectCount,
			},
			agg: ContainerQuotaAggregate{
				Initialized:           true,
				Known:                 UsedInputCPURequest | UsedInputMemoryRequest,
				CPURequestSumMC:       2_000,
				MemoryRequestSumBytes: 20_000,
			},
		},
	}
}

func BenchmarkComputeQuotaRecommendationPresence(b *testing.B) {
	cfg := DefaultQuotaRecConfig()
	for name, input := range benchmarkNamespacePresenceInputs() {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = ComputeQuotaRecommendation("org1", "cluster1", input.snap, input.agg, cfg)
			}
		})
	}
}

func benchmarkClusterPresenceInputs() map[string]struct {
	snap  ClusterQuotaSnapshot
	nsAgg NamespaceQuotaClusterAggregate
} {
	return map[string]struct {
		snap  ClusterQuotaSnapshot
		nsAgg NamespaceQuotaClusterAggregate
	}{
		"known": {
			snap: ClusterQuotaSnapshot{
				ClusterQuotaName:        "team-a",
				Namespaces:              "ns-a,ns-b",
				CPURequestHardMC:        10_000,
				CPURequestUsedMC:        KnownUsed(1_000),
				CPULimitHardMC:          20_000,
				CPULimitUsedMC:          KnownUsed(2_000),
				MemoryRequestHardBytes:  100_000,
				MemoryRequestUsedBytes:  KnownUsed(10_000),
				MemoryLimitHardBytes:    200_000,
				MemoryLimitUsedBytes:    KnownUsed(20_000),
				StorageRequestHardBytes: 10_000,
				StorageRequestUsedBytes: KnownUsed(1_000),
				PodsHard:                100,
				PodsUsed:                KnownUsed(10),
				ObjectCountHard:         50,
				ObjectCountUsed:         KnownUsed(5),
				UsedSemantics:           UsedSemanticsPresenceV1,
				UsedInput: UsedInputCPURequest | UsedInputCPULimit |
					UsedInputMemoryRequest | UsedInputMemoryLimit |
					UsedInputStorageRequest | UsedInputPods | UsedInputObjectCount,
			},
			nsAgg: NamespaceQuotaClusterAggregate{
				Initialized:                   true,
				Known:                         UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
				CPURequestRecommendedMC:       2_000,
				CPULimitRecommendedMC:         3_000,
				MemoryRequestRecommendedBytes: 20_000,
				MemoryLimitRecommendedBytes:   30_000,
			},
		},
		"unknown": {
			snap: ClusterQuotaSnapshot{
				ClusterQuotaName:        "team-a",
				Namespaces:              "ns-a,ns-b",
				CPURequestHardMC:        10_000,
				CPURequestUsedMC:        UnknownUsed(),
				CPULimitHardMC:          20_000,
				CPULimitUsedMC:          UnknownUsed(),
				MemoryRequestHardBytes:  100_000,
				MemoryRequestUsedBytes:  UnknownUsed(),
				MemoryLimitHardBytes:    200_000,
				MemoryLimitUsedBytes:    UnknownUsed(),
				StorageRequestHardBytes: 10_000,
				StorageRequestUsedBytes: UnknownUsed(),
				PodsHard:                100,
				PodsUsed:                UnknownUsed(),
				ObjectCountHard:         50,
				ObjectCountUsed:         UnknownUsed(),
				UsedSemantics:           UsedSemanticsPresenceV1,
				UsedInput: UsedInputCPURequest | UsedInputCPULimit |
					UsedInputMemoryRequest | UsedInputMemoryLimit |
					UsedInputStorageRequest | UsedInputPods | UsedInputObjectCount,
			},
			nsAgg: NamespaceQuotaClusterAggregate{Initialized: true},
		},
		"mixed": {
			snap: ClusterQuotaSnapshot{
				ClusterQuotaName:        "team-a",
				Namespaces:              "ns-a,ns-b",
				CPURequestHardMC:        10_000,
				CPURequestUsedMC:        KnownUsed(9_500),
				CPULimitHardMC:          20_000,
				CPULimitUsedMC:          UnknownUsed(),
				MemoryRequestHardBytes:  100_000,
				MemoryRequestUsedBytes:  KnownUsed(7_500),
				MemoryLimitHardBytes:    200_000,
				MemoryLimitUsedBytes:    UnknownUsed(),
				StorageRequestHardBytes: 10_000,
				StorageRequestUsedBytes: KnownUsed(1_000),
				PodsHard:                100,
				PodsUsed:                UnknownUsed(),
				ObjectCountHard:         50,
				ObjectCountUsed:         KnownUsed(5),
				UsedSemantics:           UsedSemanticsPresenceV1,
				UsedInput: UsedInputCPURequest | UsedInputCPULimit |
					UsedInputMemoryRequest | UsedInputMemoryLimit |
					UsedInputStorageRequest | UsedInputPods | UsedInputObjectCount,
			},
			nsAgg: NamespaceQuotaClusterAggregate{
				Initialized:                   true,
				Known:                         UsedInputCPURequest | UsedInputMemoryRequest,
				CPURequestRecommendedMC:       2_000,
				MemoryRequestRecommendedBytes: 20_000,
			},
		},
	}
}

func BenchmarkComputeClusterQuotaRecommendationPresence(b *testing.B) {
	cfg := DefaultQuotaRecConfig()
	for name, input := range benchmarkClusterPresenceInputs() {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = ComputeClusterQuotaRecommendation("org1", "cluster1", input.snap, input.nsAgg, cfg)
			}
		})
	}
}
