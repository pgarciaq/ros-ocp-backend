package pgrec

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

func task8bTestNamespaceRec(namespace string, savings int64) quota.QuotaRec {
	cpuUsed := int64(100)
	return quota.QuotaRec{
		OrgID:       "org-8b",
		ClusterUUID: "550e8400-e29b-41d4-a716-4466554408b1",
		Namespace:   namespace,
		QuotaName:   "budget",
		Snapshot: quota.NamespaceQuotaSnapshot{
			Namespace:        namespace,
			QuotaName:        "budget",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: quota.KnownUsed(cpuUsed),
			UsedSemantics:    quota.UsedSemanticsPresenceV1,
			UsedInput:        quota.UsedInputCPURequest,
			LastObservedAt:   time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		},
		Recommended:              quota.QuotaResourceBundle{CPURequestMillicores: 110},
		HeadroomBP:               11000,
		CapacityFreed:            quota.QuotaCapacityFreed{CPUMillicores: 890},
		EstimatedSavingsCents:    savings,
		Currency:                 "USD",
		RecommendationType:       quota.QuotaRecTypeUnknown,
		RiskLevel:                quota.QuotaRiskUnknown,
		NotificationCodes:        []int16{},
		RecommendedKnown:         quota.UsedInputCPURequest,
		CapacityComplete:         true,
		PublicRecommendationType: quota.QuotaRecTypeTighten,
		Expl: types.QuotaExplanationFactors{
			HeadroomBP:           11000,
			ContainerCPUSumMC:    &cpuUsed,
			SignalCCPUUsedMC:     &cpuUsed,
			RecommendationReason: quota.QuotaReasonObjectCountUsedUnknown,
		},
	}
}

func task8bTestClusterRec(name string, savings int64) quota.ClusterQuotaRec {
	cpuUsed := int64(100)
	return quota.ClusterQuotaRec{
		OrgID:            "org-8b",
		ClusterUUID:      "550e8400-e29b-41d4-a716-4466554408b1",
		ClusterQuotaName: name,
		Namespaces:       "ns-a",
		Snapshot: quota.ClusterQuotaSnapshot{
			ClusterQuotaName: name,
			Namespaces:       "ns-a",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: quota.KnownUsed(cpuUsed),
			UsedSemantics:    quota.UsedSemanticsPresenceV1,
			UsedInput:        quota.UsedInputCPURequest,
			LastObservedAt:   time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		},
		Recommended:              quota.QuotaResourceBundle{CPURequestMillicores: 110},
		CapacityFreed:            quota.QuotaCapacityFreed{CPUMillicores: 890},
		EstimatedSavingsCents:    savings,
		RecommendationType:       quota.QuotaRecTypeUnknown,
		RiskLevel:                quota.QuotaRiskUnknown,
		NotificationCodes:        []int16{},
		RecommendedKnown:         quota.UsedInputCPURequest,
		CapacityComplete:         true,
		PublicRecommendationType: quota.QuotaRecTypeTighten,
		Expl: types.ClusterQuotaExplanationFactors{
			HeadroomBP:           11000,
			NSQuotaCPUSumMC:      &cpuUsed,
			BaseCPUMC:            &cpuUsed,
			RecommendationReason: quota.QuotaReasonObjectCountUsedUnknown,
		},
	}
}

// TestTask8BReconciledQuotaUsedResultDeterministic proves the result hash and
// all four population arrays are input-order independent. This is the
// regression for nondeterministic key ordering in the reconciliation writer.
func TestTask8BReconciledQuotaUsedResultDeterministic(t *testing.T) {
	nsA := task8bTestNamespaceRec("ns-b", 10)
	nsB := task8bTestNamespaceRec("ns-a", 20)
	clA := task8bTestClusterRec("team-b", 30)
	clB := task8bTestClusterRec("team-a", 40)

	keysA := ReconciledQuotaUsedInput{
		NamespaceRecommendations:    []quota.QuotaRec{nsA, nsB},
		ClusterRecommendations:      []quota.ClusterQuotaRec{clA, clB},
		NamespaceDigestKeys:         []NamespaceQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: nsA.ClusterUUID, Namespace: "ns-b", QuotaName: "budget"}, {OrgID: "org-8b", ClusterUUID: nsA.ClusterUUID, Namespace: "ns-a", QuotaName: "budget"}},
		NamespaceRecommendationKeys: []NamespaceQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: nsA.ClusterUUID, Namespace: "ns-b", QuotaName: "budget"}, {OrgID: "org-8b", ClusterUUID: nsA.ClusterUUID, Namespace: "ns-a", QuotaName: "budget"}},
		ClusterDigestKeys:           []ClusterQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: clA.ClusterUUID, ClusterQuotaName: "team-b"}, {OrgID: "org-8b", ClusterUUID: clA.ClusterUUID, ClusterQuotaName: "team-a"}},
		ClusterRecommendationKeys:   []ClusterQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: clA.ClusterUUID, ClusterQuotaName: "team-b"}, {OrgID: "org-8b", ClusterUUID: clA.ClusterUUID, ClusterQuotaName: "team-a"}},
	}
	keysB := ReconciledQuotaUsedInput{
		NamespaceRecommendations:    []quota.QuotaRec{nsB, nsA},
		ClusterRecommendations:      []quota.ClusterQuotaRec{clB, clA},
		NamespaceDigestKeys:         []NamespaceQuotaRecommendationKey{keysA.NamespaceDigestKeys[1], keysA.NamespaceDigestKeys[0]},
		NamespaceRecommendationKeys: []NamespaceQuotaRecommendationKey{keysA.NamespaceRecommendationKeys[1], keysA.NamespaceRecommendationKeys[0]},
		ClusterDigestKeys:           []ClusterQuotaRecommendationKey{keysA.ClusterDigestKeys[1], keysA.ClusterDigestKeys[0]},
		ClusterRecommendationKeys:   []ClusterQuotaRecommendationKey{keysA.ClusterRecommendationKeys[1], keysA.ClusterRecommendationKeys[0]},
	}

	first, err := BuildReconciledQuotaUsedResult(keysA, true)
	require.NoError(t, err)
	second, err := BuildReconciledQuotaUsedResult(keysB, true)
	require.NoError(t, err)

	assert.Equal(t, first.ResultSHA256, second.ResultSHA256)
	assert.True(t, first.DryRun)
	assert.False(t, first.Changed)
	assert.Equal(t, 2, first.NamespaceRows)
	assert.Equal(t, 2, first.ClusterRows)
	assert.Equal(t, []string{"ns-a", "ns-b"}, []string{first.NamespaceDigestKeys[0].Namespace, first.NamespaceDigestKeys[1].Namespace})
	assert.Equal(t, []string{"team-a", "team-b"}, []string{first.ClusterDigestKeys[0].ClusterQuotaName, first.ClusterDigestKeys[1].ClusterQuotaName})
	assert.Regexp(t, `^v1:[0-9a-f]{64}$`, first.ResultSHA256)
}

// TestTask8BReconciledQuotaUsedHashGolden pins the complete canonical field
// set. Omitting any reconciled field from the hash changes this value.
func TestTask8BReconciledQuotaUsedHashGolden(t *testing.T) {
	in := ReconciledQuotaUsedInput{
		NamespaceRecommendations:    []quota.QuotaRec{task8bTestNamespaceRec("ns-a", 12345)},
		ClusterRecommendations:      []quota.ClusterQuotaRec{task8bTestClusterRec("team-a", 23456)},
		NamespaceDigestKeys:         []NamespaceQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: "550e8400-e29b-41d4-a716-4466554408b1", Namespace: "ns-a", QuotaName: "budget"}},
		NamespaceRecommendationKeys: []NamespaceQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: "550e8400-e29b-41d4-a716-4466554408b1", Namespace: "ns-a", QuotaName: "budget"}},
		ClusterDigestKeys:           []ClusterQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: "550e8400-e29b-41d4-a716-4466554408b1", ClusterQuotaName: "team-a"}},
		ClusterRecommendationKeys:   []ClusterQuotaRecommendationKey{{OrgID: "org-8b", ClusterUUID: "550e8400-e29b-41d4-a716-4466554408b1", ClusterQuotaName: "team-a"}},
	}
	got, err := BuildReconciledQuotaUsedResult(in, false)
	require.NoError(t, err)
	assert.Equal(t, "v1:b8f1c5dde6e2f9c67b57d32a06a7ec1cf82716830b8d2625c9632e021965efc9", got.ResultSHA256)
}

// TestTask8BReconciledQuotaUsedHashCoversEffectiveSavingsState proves the
// canonical hash follows the value the writer persists: priced zero and
// unpriced zero are different states, while nonzero legacy savings remain
// priced even when the transient flag is unset.
func TestTask8BReconciledQuotaUsedHashCoversEffectiveSavingsState(t *testing.T) {
	base := func() ReconciledQuotaUsedInput {
		return ReconciledQuotaUsedInput{
			NamespaceRecommendations: []quota.QuotaRec{task8bTestNamespaceRec("ns-a", 0)},
			ClusterRecommendations:   []quota.ClusterQuotaRec{task8bTestClusterRec("team-a", 0)},
		}
	}
	hash := func(in ReconciledQuotaUsedInput) string {
		t.Helper()
		got, err := BuildReconciledQuotaUsedResult(in, true)
		require.NoError(t, err)
		return got.ResultSHA256
	}

	unpriced := base()
	unpriced.NamespaceRecommendations[0].SavingsPriced = false
	unpriced.ClusterRecommendations[0].SavingsPriced = false

	pricedZero := base()
	pricedZero.NamespaceRecommendations[0].SavingsPriced = true
	pricedZero.ClusterRecommendations[0].SavingsPriced = true

	legacyNonzero := base()
	legacyNonzero.NamespaceRecommendations[0].EstimatedSavingsCents = 1
	legacyNonzero.NamespaceRecommendations[0].SavingsPriced = false
	legacyNonzero.ClusterRecommendations[0].EstimatedSavingsCents = 1
	legacyNonzero.ClusterRecommendations[0].SavingsPriced = false

	explicitNonzero := base()
	explicitNonzero.NamespaceRecommendations[0].EstimatedSavingsCents = 1
	explicitNonzero.NamespaceRecommendations[0].SavingsPriced = true
	explicitNonzero.ClusterRecommendations[0].EstimatedSavingsCents = 1
	explicitNonzero.ClusterRecommendations[0].SavingsPriced = true

	assert.NotEqual(t, hash(unpriced), hash(pricedZero),
		"priced zero (SQL 0) and unpriced zero (SQL NULL) must not share a reviewed-plan hash")
	assert.Equal(t, hash(legacyNonzero), hash(explicitNonzero),
		"nonzero legacy savings are priced by compatibility; the raw transient flag is not a distinct persisted state")
}
