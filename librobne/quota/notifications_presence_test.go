package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestQuotaNotificationsUnknownDoesNotFabricateBlocking(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		CPURequestHardMC: 1000,
		// A stale nonzero payload with Known=false is still unknown. Keeping
		// a nonzero value proves the blocking check consults Known, not just
		// the numeric zero value.
		CPURequestUsedMC:        UsedValue{Value: 1000},
		StorageRequestHardBytes: 4096,
		StorageRequestUsedBytes: UnknownUsed(),
		ObjectCountHard:         25,
		ObjectCountUsed:         UnknownUsed(),
	}
	rec := QuotaRec{
		RiskLevel:          QuotaRiskUnknown,
		RecommendationType: QuotaRecTypeUnknown,
	}
	codes := QuotaNotificationCodes(snap, rec)
	assert.NotContains(t, codes, NotifQuotaBlocking)
	assert.NotContains(t, codes, NotifQuotaNearCapacity)
	assert.NotContains(t, codes, NotifQuotaOversized)
	assert.Empty(t, codes)
}

func TestQuotaNotificationsObservedBlockingSurvivesOtherUnknown(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		CPURequestHardMC:       1000,
		CPURequestUsedMC:       KnownUsed(1000),
		MemoryRequestHardBytes: 4096,
		MemoryRequestUsedBytes: UnknownUsed(),
	}
	rec := QuotaRec{
		RiskLevel:          QuotaRiskHigh,
		RecommendationType: QuotaRecTypeRaise,
	}
	codes := QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaBlocking)
	assert.Contains(t, codes, NotifQuotaNearCapacity)
}

func TestQuotaNotificationsUnknownObjectCountDoesNotVetoKnownRaise(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(950),
		ObjectCountHard:  25,
		ObjectCountUsed:  UnknownUsed(),
	}
	rec := QuotaRec{
		RiskLevel:          QuotaRiskHigh,
		RecommendationType: QuotaRecTypeRaise,
	}
	codes := QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaNearCapacity)
	assert.NotContains(t, codes, NotifQuotaBlocking,
		"unknown object count cannot fabricate an at-hard signal")
}
