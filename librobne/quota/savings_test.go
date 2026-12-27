package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTask7PublicSavingsEligibleUsesPublicProvenance(t *testing.T) {
	assert.False(t, PublicSavingsEligible(false, QuotaRecTypeTighten, QuotaRecTypeTighten),
		"incomplete public capacity must never be priced")
	assert.True(t, PublicSavingsEligible(true, QuotaRecTypeTighten, QuotaRecTypeUnknown),
		"object-count-only final unknown keeps public tightening economics")
	assert.False(t, PublicSavingsEligible(true, QuotaRecTypeUnknown, QuotaRecTypeTighten),
		"an explicitly unknown public verdict must not fall back to the final verdict")
	assert.True(t, PublicSavingsEligible(true, "", QuotaRecTypeTighten),
		"legacy rows without transient public provenance use their persisted final type")
}

func TestTask7ApplyQuotaSavingsZerosThenPricesEligibleRows(t *testing.T) {
	rates := QuotaSavingsRates{
		CPUCoreHourMicroCents:     100_000_000,
		MemoryGiBHourMicroCents:   100_000_000,
		StorageGiBMonthMicroCents: 1_000_000,
	}
	recs := []QuotaRec{
		{
			EstimatedSavingsCents:    999,
			RecommendationType:       QuotaRecTypeUnknown,
			PublicRecommendationType: QuotaRecTypeTighten,
			CapacityComplete:         true,
			CapacityFreed: QuotaCapacityFreed{
				CPUMillicores: 1000,
				MemoryBytes:   1 << 30,
				StorageBytes:  1 << 30,
			},
		},
		{
			EstimatedSavingsCents:    888,
			RecommendationType:       QuotaRecTypeTighten,
			PublicRecommendationType: QuotaRecTypeTighten,
			CapacityComplete:         false,
		},
	}

	ApplyQuotaSavings(recs, rates, 730)

	// CPU: 1000 mc * (100000000/1000) µ¢/mc-hour * 730h = 73,000 cents.
	// Memory: 1 GiB * 100000000 µ¢/GiB-hour * 730h = 73,000 cents.
	// Storage: 1 GiB * 1000000 µ¢/GiB-month = 1 cent.
	assert.Equal(t, int64(146_001), recs[0].EstimatedSavingsCents)
	assert.Zero(t, recs[1].EstimatedSavingsCents, "ineligible stale savings must be cleared by a valid pricing pass")
}

func TestTask7ApplyClusterQuotaSavingsUsesSameRates(t *testing.T) {
	rates := QuotaSavingsRates{CPUCoreHourMicroCents: 100_000_000}
	recs := []ClusterQuotaRec{{
		EstimatedSavingsCents:    42,
		RecommendationType:       QuotaRecTypeTighten,
		PublicRecommendationType: QuotaRecTypeTighten,
		CapacityComplete:         true,
		CapacityFreed:            QuotaCapacityFreed{CPUMillicores: 500},
	}}
	ApplyClusterQuotaSavings(recs, rates, 744)
	assert.Equal(t, int64(37_200), recs[0].EstimatedSavingsCents)
}
