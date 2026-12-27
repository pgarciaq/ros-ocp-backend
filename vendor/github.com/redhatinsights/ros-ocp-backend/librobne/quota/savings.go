package quota

import "github.com/redhatinsights/ros-ocp-backend/librobne/types"

// QuotaSavingsRates is the provider-neutral integer rate input shared by the
// server and CLI. Rates are micro-cents per core-hour, GiB-hour, and
// GiB-month respectively; the conversion to millicores and cents happens only
// in this package so both surfaces round identically.
type QuotaSavingsRates struct {
	CPUCoreHourMicroCents     int64
	MemoryGiBHourMicroCents   int64
	StorageGiBMonthMicroCents int64
}

// PublicSavingsEligible is the only savings population gate. The final verdict
// is not authoritative: an object-count-only unknown can retain public
// tightening economics. PublicRecommendationType is transient formula
// provenance; legacy/persisted rows without it fall back to the final type.
func PublicSavingsEligible(capacityComplete bool, publicType, finalType string) bool {
	if !capacityComplete {
		return false
	}
	if publicType == "" {
		publicType = finalType
	}
	return publicType == QuotaRecTypeTighten
}

// PricedSavingsCents returns the savings value when a pricing pass produced
// one. A priced zero is a real value; an unpriced zero is absent. Legacy
// manually constructed records with nonzero savings remain priced even when
// the transient flag is unset.
func PricedSavingsCents(estimated int64, priced bool) *int64 {
	if !priced && estimated == 0 {
		return nil
	}
	v := estimated
	return &v
}

// PricedSavingsCents returns the namespace row's priced savings value, or nil
// when the row has no pricing outcome.
func (r QuotaRec) PricedSavingsCents() *int64 {
	return PricedSavingsCents(r.EstimatedSavingsCents, r.SavingsPriced)
}

// PricedSavingsCents returns the cluster row's priced savings value, or nil
// when the row has no pricing outcome.
func (r ClusterQuotaRec) PricedSavingsCents() *int64 {
	return PricedSavingsCents(r.EstimatedSavingsCents, r.SavingsPriced)
}

// ApplyQuotaSavings zeroes the savings field of every row, then prices the
// eligible namespace rows in place. Zeroing first is deliberate: a successful
// pricing pass (including a valid zero-rate model) must clear money left by a
// row that became ineligible. Callers that could not obtain a valid cost
// outcome must not invoke this function at all.
func ApplyQuotaSavings(recs []QuotaRec, rates QuotaSavingsRates, hoursPerMonth int64) {
	cpuRate := types.RateMicroCentsPerMCHourFromCoreHour(rates.CPUCoreHourMicroCents)
	for i := range recs {
		recs[i].EstimatedSavingsCents = 0
		recs[i].SavingsPriced = false
		if !PublicSavingsEligible(
			recs[i].CapacityComplete,
			recs[i].PublicRecommendationType,
			recs[i].RecommendationType,
		) {
			continue
		}
		recs[i].SavingsPriced = true
		recs[i].EstimatedSavingsCents = types.MicroCentsToCents(
			types.QuotaTightenSavingsMicroCents(
				recs[i].CapacityFreed.CPUMillicores,
				recs[i].CapacityFreed.MemoryBytes,
				recs[i].CapacityFreed.StorageBytes,
				cpuRate,
				rates.MemoryGiBHourMicroCents,
				rates.StorageGiBMonthMicroCents,
				hoursPerMonth,
			),
		)
	}
}

// ApplyClusterQuotaSavings is the cluster-grain counterpart of
// ApplyQuotaSavings.
func ApplyClusterQuotaSavings(recs []ClusterQuotaRec, rates QuotaSavingsRates, hoursPerMonth int64) {
	cpuRate := types.RateMicroCentsPerMCHourFromCoreHour(rates.CPUCoreHourMicroCents)
	for i := range recs {
		recs[i].EstimatedSavingsCents = 0
		recs[i].SavingsPriced = false
		if !PublicSavingsEligible(
			recs[i].CapacityComplete,
			recs[i].PublicRecommendationType,
			recs[i].RecommendationType,
		) {
			continue
		}
		recs[i].SavingsPriced = true
		recs[i].EstimatedSavingsCents = types.MicroCentsToCents(
			types.QuotaTightenSavingsMicroCents(
				recs[i].CapacityFreed.CPUMillicores,
				recs[i].CapacityFreed.MemoryBytes,
				recs[i].CapacityFreed.StorageBytes,
				cpuRate,
				rates.MemoryGiBHourMicroCents,
				rates.StorageGiBMonthMicroCents,
				hoursPerMonth,
			),
		)
	}
}
