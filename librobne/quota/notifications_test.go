package quota

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestQuotaNotificationCodes_BlockingAndNearCapacity(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		CPURequestHardMC: 1000,
		CPURequestUsedMC: KnownUsed(1000),
	}
	rec := QuotaRec{
		RiskLevel:          QuotaRiskHigh,
		RecommendationType: QuotaRecTypeRaise,
	}
	codes := QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaBlocking)
	assert.Contains(t, codes, NotifQuotaNearCapacity)
}

func TestQuotaNotificationCodes_Oversized(t *testing.T) {
	snap := NamespaceQuotaSnapshot{CPURequestHardMC: 10000, CPURequestUsedMC: KnownUsed(1000)}
	rec := QuotaRec{RecommendationType: QuotaRecTypeTighten, RiskLevel: QuotaRiskLow}
	codes := QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaOversized)
	assert.NotContains(t, codes, NotifQuotaBlocking)
}

func TestClusterQuotaNotificationCodes_AtCapacity(t *testing.T) {
	rec := ClusterQuotaRec{
		RiskLevel:          QuotaRiskHigh,
		RecommendationType: QuotaRecTypeRaise,
		Snapshot: ClusterQuotaSnapshot{
			CPURequestHardMC: 1000,
			CPURequestUsedMC: KnownUsed(950),
		},
	}
	codes := ClusterQuotaNotificationCodes(rec)
	assert.Contains(t, codes, NotifQuotaNearCapacity)
	assert.Contains(t, codes, NotifClusterQuotaAtCapacity)
}

func TestQuotaNotificationCodes_StorageBlocking(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		StorageRequestHardBytes: 1000,
		StorageRequestUsedBytes: KnownUsed(1000),
	}
	rec := QuotaRec{RiskLevel: QuotaRiskLow, RecommendationType: QuotaRecTypeOptimal}
	codes := QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaBlocking)
}

func TestClusterQuotaNotificationCodes_BlockingAndOversized(t *testing.T) {
	rec := ClusterQuotaRec{
		Snapshot: ClusterQuotaSnapshot{
			PodsHard: 10,
			PodsUsed: KnownUsed(10),
		},
		RecommendationType: QuotaRecTypeTighten,
		RiskLevel:          QuotaRiskLow,
	}
	codes := ClusterQuotaNotificationCodes(rec)
	assert.Contains(t, codes, NotifQuotaBlocking)
	assert.Contains(t, codes, NotifQuotaOversized)
}

func TestQuotaNotificationCodes_UnknownUsedDoesNotFabricateBlocking(t *testing.T) {
	snap := NamespaceQuotaSnapshot{
		CPURequestHardMC: 1000,
		CPURequestUsedMC: UnknownUsed(),
	}
	rec := QuotaRec{RiskLevel: QuotaRiskLow, RecommendationType: QuotaRecTypeOptimal}
	codes := QuotaNotificationCodes(snap, rec)
	assert.NotContains(t, codes, NotifQuotaBlocking, "unknown used must not fabricate blocking")

	snap.CPURequestUsedMC = KnownUsed(0)
	codes = QuotaNotificationCodes(snap, rec)
	assert.NotContains(t, codes, NotifQuotaBlocking, "observed zero is not at hard")

	snap.CPURequestUsedMC = KnownUsed(1000)
	codes = QuotaNotificationCodes(snap, rec)
	assert.Contains(t, codes, NotifQuotaBlocking, "observed at-hard usage must still notify")
}
