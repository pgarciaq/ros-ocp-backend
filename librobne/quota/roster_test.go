package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func rosterTestConfig() QuotaRecConfig {
	return QuotaRecConfig{
		HeadroomBasisPoints:   12000,
		HighRiskThresholdBP:   9000,
		MediumRiskThresholdBP: 7000,
		Currency:              "USD",
	}
}

func rosterTestContainerAgg() ContainerQuotaAggregate {
	return ContainerQuotaAggregate{
		Initialized:           true,
		Known:                 UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestSumMC:       100,
		CPULimitSumMC:         200,
		MemoryRequestSumBytes: 1000,
		MemoryLimitSumBytes:   2000,
	}
}

func TestTask7AggregateNamespaceQuotaForRosterCoverage(t *testing.T) {
	cfg := rosterTestConfig()
	positiveA := NamespaceQuotaSnapshot{
		Namespace: "ns-a", QuotaName: "quota-a",
		CPURequestHardMC: 1000, CPURequestUsedMC: KnownUsed(100),
		UsedSemantics: UsedSemanticsPresenceV1, UsedInput: UsedInputCPURequest,
	}
	positiveA2 := NamespaceQuotaSnapshot{
		Namespace: "ns-a", QuotaName: "quota-b",
		MemoryRequestHardBytes: 4096, MemoryRequestUsedBytes: KnownUsed(1024),
		UsedSemantics: UsedSemanticsPresenceV1, UsedInput: UsedInputMemoryRequest,
	}
	noHardB := NamespaceQuotaSnapshot{
		Namespace: "ns-b", QuotaName: "quota-a",
		UsedSemantics: UsedSemanticsPresenceV1,
	}

	t.Run("all roster is snapshot union container keys", func(t *testing.T) {
		agg := AggregateNamespaceQuotaForRoster("org", "cluster",
			NamespaceRoster{All: true},
			[]NamespaceQuotaSnapshot{positiveA, noHardB},
			map[string]ContainerQuotaAggregate{
				"ns-a": rosterTestContainerAgg(),
				"ns-c": rosterTestContainerAgg(), // expected member, not authoritative
			}, cfg)

		var want NamespaceQuotaClusterAggregate
		want.AddRecommendation(ComputeQuotaRecommendation("org", "cluster", positiveA, rosterTestContainerAgg(), cfg))
		want.AddObservedNoRecommendation() // ns-b is observed but has no recommendation
		want.AddMissing()                  // ns-c is container-only, not observed
		assert.Equal(t, want, agg)
		assert.True(t, agg.Initialized)
		assert.False(t, agg.ResourceKnown(UsedInputCPURequest),
			"observed/container-only coverage must not turn missing recommendations into known-zero sums")
	})

	t.Run("explicit roster uses only named members", func(t *testing.T) {
		roster := NamespaceRoster{Names: []string{"ns-a", "ns-b", "ns-missing"}}
		agg := AggregateNamespaceQuotaForRoster("org", "cluster", roster,
			[]NamespaceQuotaSnapshot{positiveA, positiveA2, noHardB},
			map[string]ContainerQuotaAggregate{"ns-a": rosterTestContainerAgg()}, cfg)

		var want NamespaceQuotaClusterAggregate
		want.AddRecommendation(ComputeQuotaRecommendation("org", "cluster", positiveA, rosterTestContainerAgg(), cfg))
		want.AddRecommendation(ComputeQuotaRecommendation("org", "cluster", positiveA2, rosterTestContainerAgg(), cfg))
		want.AddObservedNoRecommendation()
		want.AddMissing()
		assert.Equal(t, want, agg)
	})

	t.Run("all-no-hard remains observed no recommendation not known zero", func(t *testing.T) {
		agg := AggregateNamespaceQuotaForRoster("org", "cluster",
			NamespaceRoster{All: true}, []NamespaceQuotaSnapshot{noHardB}, nil, cfg)
		assert.True(t, agg.Initialized)
		assert.Zero(t, agg.Known)
		assert.Zero(t, agg.CPURequestRecommendedMC)
	})

	t.Run("explicit empty roster selects nothing", func(t *testing.T) {
		agg := AggregateNamespaceQuotaForRoster("org", "cluster",
			NamespaceRoster{}, []NamespaceQuotaSnapshot{positiveA}, nil, cfg)
		assert.False(t, agg.Initialized)
	})

	t.Run("absent container aggregate is not known zero", func(t *testing.T) {
		rec := ComputeQuotaRecommendation("org", "cluster", positiveA,
			ContainerQuotaAggregate{}, cfg)
		assert.False(t, rec.RecommendedKnown.Has(UsedInputCPURequest))
		assert.Zero(t, rec.Recommended.CPURequestMillicores)
		assert.Nil(t, rec.Expl.ContainerCPUSumMC)
	})
}

func TestTask7AddObservedNoRecommendationInitializesUnknown(t *testing.T) {
	var agg NamespaceQuotaClusterAggregate
	agg.AddRecommendation(QuotaRec{
		RecommendedKnown: UsedInputCPURequest,
		Recommended:      QuotaResourceBundle{CPURequestMillicores: 42},
	})
	agg.AddObservedNoRecommendation()
	assert.True(t, agg.Initialized)
	assert.False(t, agg.ResourceKnown(UsedInputCPURequest))
	assert.Zero(t, agg.CPURequestRecommendedMC)
}
