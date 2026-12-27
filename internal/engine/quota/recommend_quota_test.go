package quota

import (
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/stretchr/testify/assert"
)

func TestQuotaRecConfigFromApp(t *testing.T) {
	appCfg := &config.Config{
		QuotaHeadroomPercent:            10,
		QuotaHighRiskThresholdPercent:   90,
		QuotaMediumRiskThresholdPercent: 70,
	}
	cfg := QuotaRecConfigFromApp(appCfg)
	assert.Equal(t, 11000, cfg.HeadroomBasisPoints)
	assert.Equal(t, 9000, cfg.HighRiskThresholdBP)
	assert.Equal(t, 7000, cfg.MediumRiskThresholdBP)
	assert.Equal(t, money.DefaultCurrency, cfg.Currency)
}

func TestQuotaRecConfigFromApp_TenPercentHeadroom(t *testing.T) {
	cfg := QuotaRecConfigFromApp(&config.Config{QuotaHeadroomPercent: 10})
	assert.Equal(t, 11000, cfg.HeadroomBasisPoints)
	assert.Equal(t, money.DefaultCurrency, cfg.Currency)
}

func TestApplyQuotaSavings_NilCostData(t *testing.T) {
	recs := []QuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityFreed:      QuotaCapacityFreed{CPUMillicores: 1000},
	}}
	ApplyQuotaSavings(recs, nil, 730)
	assert.Zero(t, recs[0].EstimatedSavingsCents)
}

func TestApplyQuotaSavings_TightenOnly(t *testing.T) {
	recs := []QuotaRec{
		{
			RecommendationType: QuotaRecTypeTighten,
			CapacityComplete:   true,
			CapacityFreed:      QuotaCapacityFreed{CPUMillicores: 2000, MemoryBytes: 0},
		},
		{
			RecommendationType: QuotaRecTypeRaise,
			CapacityComplete:   true,
			CapacityFreed:      QuotaCapacityFreed{CPUMillicores: 5000},
		},
	}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour":  {Supplementary: 100_000_000},
			"memory_gb_usage_per_hour": {Supplementary: 200_000_000},
		},
	}
	ApplyQuotaSavings(recs, cd, 730)

	// 2 cores freed * $1/core-hour * 730 h/month = $1460
	assert.Equal(t, int64(146000), recs[0].EstimatedSavingsCents)
	assert.Zero(t, recs[1].EstimatedSavingsCents)
}

func TestApplyQuotaSavings_StorageFreed(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	recs := []QuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      QuotaCapacityFreed{StorageBytes: gib},
	}}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"storage_gb_request_per_month": {Supplementary: 10_000_000},
		},
	}
	ApplyQuotaSavings(recs, cd, 730)
	assert.Equal(t, int64(10), recs[0].EstimatedSavingsCents)
}

func TestApplyQuotaSavings_MemoryFreed(t *testing.T) {
	const gib = 1024 * 1024 * 1024
	recs := []QuotaRec{{
		RecommendationType: QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      QuotaCapacityFreed{MemoryBytes: 2 * gib},
	}}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"memory_gb_usage_per_hour": {Supplementary: 100_000_000},
		},
	}
	ApplyQuotaSavings(recs, cd, 730)

	// 2 GiB * $1/GiB-hour * 730 h = $1460
	assert.Equal(t, int64(146000), recs[0].EstimatedSavingsCents)
}

// Object-count-only unknown must keep the public tightening economics: the
// final verdict is unknown, but the independently complete public operands
// still describe 890 mc of reclaimable CPU capacity.
func TestApplyQuotaSavings_ObjectCountUnknownKeepsPublicTightening(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		QuotaName:        "budget",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(100),
		ObjectCountHard:  50,
		ObjectCountUsed:  UnknownUsed(),
	}
	agg := ContainerQuotaAggregate{
		Initialized:     true,
		Known:           UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestSumMC: 100,
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, DefaultQuotaRecConfig())

	assert.Equal(t, QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Equal(t, QuotaRiskUnknown, rec.RiskLevel)
	assert.Equal(t, QuotaReasonObjectCountUsedUnknown, rec.Expl.RecommendationReason)
	assert.True(t, rec.CapacityComplete)
	assert.Equal(t, int64(890), rec.CapacityFreed.CPUMillicores)

	recs := []QuotaRec{rec}
	cd := &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Supplementary: 100_000_000},
		},
	}
	ApplyQuotaSavings(recs, cd, 730)

	// 890 mc = 0.89 core; 0.89 * $1/core-hour * 730 h = $649.70.
	assert.Equal(t, int64(64970), recs[0].EstimatedSavingsCents)
}

// A known object-count high is a verdict/risk signal, not a license to price
// public capacity. The public classification also carries the raise veto, so
// removing the final-type-only gate must not make this row monetizable.
func TestApplyQuotaSavings_KnownObjectCountHighRaiseRemainsUnpriced(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		Namespace:        "app",
		QuotaName:        "budget",
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(100),
		ObjectCountHard:  50,
		ObjectCountUsed:  KnownUsed(45),
	}
	agg := ContainerQuotaAggregate{
		Initialized:     true,
		Known:           UsedInputCPURequest | UsedInputCPULimit | UsedInputMemoryRequest | UsedInputMemoryLimit,
		CPURequestSumMC: 100,
	}
	rec := ComputeQuotaRecommendation("org1", "cluster1", snap, agg, DefaultQuotaRecConfig())

	assert.Equal(t, QuotaRecTypeRaise, rec.RecommendationType)
	assert.Equal(t, QuotaRiskHigh, rec.RiskLevel)
	assert.Equal(t, QuotaRecTypeRaise, rec.PublicRecommendationType)
	assert.True(t, rec.CapacityComplete)
	assert.Equal(t, int64(890), rec.CapacityFreed.CPUMillicores)

	recs := []QuotaRec{rec}
	ApplyQuotaSavings(recs, &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Supplementary: 100_000_000},
		},
	}, 730)
	assert.Zero(t, recs[0].EstimatedSavingsCents)
}
