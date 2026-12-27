package engine

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	enginequota "github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

func task8aSavingsCostData() *costdata.ClusterCostData {
	return &costdata.ClusterCostData{
		ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Supplementary: 100_000_000}, // $1/core-hour
		},
	}
}

func task8aExpectedSavings(t *testing.T, rec enginequota.QuotaRec, costData *costdata.ClusterCostData) int64 {
	t.Helper()
	now := time.Now().UTC()
	recs := []enginequota.QuotaRec{rec}
	enginequota.ApplyQuotaSavings(recs, costData, HoursInMonth(now.Year(), now.Month()))
	return recs[0].EstimatedSavingsCents
}

func task8aExpectedClusterSavings(t *testing.T, rec enginequota.ClusterQuotaRec, costData *costdata.ClusterCostData) int64 {
	t.Helper()
	now := time.Now().UTC()
	recs := []enginequota.ClusterQuotaRec{rec}
	enginequota.ApplyClusterQuotaSavings(recs, costData, HoursInMonth(now.Year(), now.Month()))
	return recs[0].EstimatedSavingsCents
}

// TestTask8AQuotaSavingsRecalculatePublicPopulation proves the loader no longer
// treats the final recommendation_type as the savings population. The
// object-count-only row is publicly tighten/capacity-complete but finally
// unknown; it must be repriced without laundering the final verdict, reason, or
// object-count presence.
func TestTask8AQuotaSavingsRecalculatePublicPopulation(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-task8a-savings-ns"
	cluster := "550e8400-e29b-41d4-a716-4466554408a1"
	cfg, err := ResolveQuotaRecConfig(ctx, pool, orgID)
	require.NoError(t, err)

	objectOnly := enginequota.ComputeQuotaRecommendation(orgID, cluster,
		enginequota.NamespaceQuotaSnapshot{
			Namespace:        "ns-object-only",
			QuotaName:        "budget",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: enginequota.KnownUsed(100),
			ObjectCountHard:  50,
			ObjectCountUsed:  enginequota.UnknownUsed(),
			UsedSemantics:    enginequota.UsedSemanticsPresenceV1,
			UsedInput:        enginequota.UsedInputCPURequest | enginequota.UsedInputObjectCount,
			LastObservedAt:   time.Now().UTC(),
		}, enginequota.ContainerQuotaAggregate{
			Initialized:     true,
			Known:           enginequota.UsedInputCPURequest | enginequota.UsedInputCPULimit | enginequota.UsedInputMemoryRequest | enginequota.UsedInputMemoryLimit,
			CPURequestSumMC: 100,
		}, cfg)
	require.Equal(t, enginequota.QuotaRecTypeUnknown, objectOnly.RecommendationType)
	require.Equal(t, enginequota.QuotaRiskUnknown, objectOnly.RiskLevel)
	require.Equal(t, enginequota.QuotaRecTypeTighten, objectOnly.PublicRecommendationType)
	require.True(t, objectOnly.CapacityComplete)
	objectOnly.Currency = "USD"
	objectOnly.NotificationCodes = []int16{}
	objectOnly.EstimatedSavingsCents = 1
	require.NoError(t, enginequota.WriteQuotaRecommendations(ctx, pool, []enginequota.QuotaRec{objectOnly}))

	// A public-incomplete row may carry stale money from an older input set.
	// Recalculation must explicitly clear it rather than omit the row.
	incomplete := enginequota.ComputeQuotaRecommendation(orgID, cluster,
		enginequota.NamespaceQuotaSnapshot{
			Namespace:        "ns-incomplete",
			QuotaName:        "budget",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: enginequota.UnknownUsed(),
			UsedSemantics:    enginequota.UsedSemanticsPresenceV1,
			UsedInput:        enginequota.UsedInputCPURequest,
			LastObservedAt:   time.Now().UTC(),
		}, enginequota.ContainerQuotaAggregate{
			Initialized:     true,
			Known:           enginequota.UsedInputCPURequest | enginequota.UsedInputCPULimit | enginequota.UsedInputMemoryRequest | enginequota.UsedInputMemoryLimit,
			CPURequestSumMC: 100,
		}, cfg)
	require.False(t, incomplete.CapacityComplete)
	incomplete.Currency = "USD"
	incomplete.NotificationCodes = []int16{}
	incomplete.EstimatedSavingsCents = 999
	require.NoError(t, enginequota.WriteQuotaRecommendations(ctx, pool, []enginequota.QuotaRec{incomplete}))

	// Known object-count high is an authoritative raise. Even if stale money is
	// present, the reconstructed public type must keep it unpriced.
	knownHigh := enginequota.ComputeQuotaRecommendation(orgID, cluster,
		enginequota.NamespaceQuotaSnapshot{
			Namespace:        "ns-known-high",
			QuotaName:        "budget",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: enginequota.KnownUsed(100),
			ObjectCountHard:  50,
			ObjectCountUsed:  enginequota.KnownUsed(45),
			UsedSemantics:    enginequota.UsedSemanticsPresenceV1,
			UsedInput:        enginequota.UsedInputCPURequest | enginequota.UsedInputObjectCount,
			LastObservedAt:   time.Now().UTC(),
		}, enginequota.ContainerQuotaAggregate{
			Initialized:     true,
			Known:           enginequota.UsedInputCPURequest | enginequota.UsedInputCPULimit | enginequota.UsedInputMemoryRequest | enginequota.UsedInputMemoryLimit,
			CPURequestSumMC: 100,
		}, cfg)
	require.Equal(t, enginequota.QuotaRecTypeRaise, knownHigh.PublicRecommendationType)
	knownHigh.Currency = "USD"
	knownHigh.NotificationCodes = []int16{}
	knownHigh.EstimatedSavingsCents = 888
	require.NoError(t, enginequota.WriteQuotaRecommendations(ctx, pool, []enginequota.QuotaRec{knownHigh}))

	costData := task8aSavingsCostData() // $1/core-hour
	wantObjectSavings := task8aExpectedSavings(t, objectOnly, costData)
	require.NotEqual(t, int64(1), wantObjectSavings)
	require.NoError(t, recalculateQuotaSavings(ctx, pool, orgID, cluster, costData))

	var (
		gotSavings, gotObjectHard, gotObjectUsed *int64
		gotType, gotRisk, gotReason              string
		gotCapacityComplete                      bool
	)
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents, recommendation_type, risk_level,
		       expl_recommendation_reason, object_count_hard, object_count_used,
		       capacity_complete
		FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND namespace = 'ns-object-only' AND quota_name = 'budget'`,
		orgID, cluster).Scan(&gotSavings, &gotType, &gotRisk, &gotReason,
		&gotObjectHard, &gotObjectUsed, &gotCapacityComplete)
	require.NoError(t, err)
	require.NotNil(t, gotSavings)
	assert.Equal(t, wantObjectSavings, *gotSavings)
	assert.Equal(t, enginequota.QuotaRecTypeUnknown, gotType, "final verdict must not be laundered")
	assert.Equal(t, enginequota.QuotaRiskUnknown, gotRisk)
	assert.Equal(t, enginequota.QuotaReasonObjectCountUsedUnknown, gotReason)
	require.NotNil(t, gotObjectHard)
	assert.Equal(t, int64(50), *gotObjectHard)
	assert.Nil(t, gotObjectUsed, "object-count unknown must stay SQL NULL")
	assert.True(t, gotCapacityComplete)

	for _, tc := range []struct {
		namespace string
		wantType  string
	}{
		{namespace: "ns-incomplete", wantType: enginequota.QuotaRecTypeUnknown},
		{namespace: "ns-known-high", wantType: enginequota.QuotaRecTypeRaise},
	} {
		var savings sql.NullInt64
		var recType string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT estimated_savings_cents, recommendation_type
			FROM quota_recommendation_sets
			WHERE org_id = $1 AND cluster_uuid = $2::uuid
			  AND namespace = $3 AND quota_name = 'budget'`,
			orgID, cluster, tc.namespace).Scan(&savings, &recType))
		assert.False(t, savings.Valid, "%s must be unpriced SQL NULL", tc.namespace)
		assert.Equal(t, tc.wantType, recType)
	}
}

// TestTask8ALegacySavingsUsePositiveAndClearAmbiguousZero pins D3 at the
// savings boundary: marker-0 positive used is usable, while marker-0 zero is
// ambiguous and must not leave stale money behind. capacity_complete defaults
// false on legacy rows, so the loader must reconstruct the public gate from
// the persisted operands rather than trust that new column.
func TestTask8ALegacySavingsUsePositiveAndClearAmbiguousZero(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-task8a-savings-legacy"
	cluster := "550e8400-e29b-41d4-a716-4466554408a3"
	seedClustersForRecalcTest(t, pool, orgID, cluster)

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			cpu_request_recommended_millicores, cpu_freed_millicores,
			recommendation_type, risk_level, used_semantics,
			capacity_complete, estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'ns-legacy-positive', 'budget', 1000, 100, 100, 900, 'tighten', 'low', 0, FALSE, 0),
			($1, $2::uuid, 'ns-legacy-zero', 'budget', 1000, 0, 100, 900, 'tighten', 'low', 0, FALSE, 999)`,
		orgID, cluster)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			cpu_request_hard, cpu_request_used, cpu_request_recommended,
			savings_cpu_millicores_freed,
			recommendation_type, risk_level, used_semantics,
			capacity_complete, estimated_savings_cents
		) VALUES
			($1, $2::uuid, 'crq-legacy-positive', 1000, 100, 100, 900, 'tighten', 'low', 0, FALSE, 0),
			($1, $2::uuid, 'crq-legacy-zero', 1000, 0, 100, 900, 'tighten', 'low', 0, FALSE, 999)`,
		orgID, cluster)
	require.NoError(t, err)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	costData := task8aSavingsCostData()
	wantPositive := task8aExpectedSavings(t, enginequota.QuotaRec{
		RecommendationType: enginequota.QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      enginequota.QuotaCapacityFreed{CPUMillicores: 900},
	}, costData)
	wantClusterPositive := task8aExpectedClusterSavings(t, enginequota.ClusterQuotaRec{
		RecommendationType: enginequota.QuotaRecTypeTighten,
		CapacityComplete:   true,
		CapacityFreed:      enginequota.QuotaCapacityFreed{CPUMillicores: 900},
	}, costData)
	require.NotZero(t, wantPositive)
	require.NotZero(t, wantClusterPositive)
	require.NoError(t, recalculateQuotaSavings(ctx, pool, orgID, cluster, costData))
	require.NoError(t, recalculateClusterQuotaSavings(ctx, pool, orgID, cluster, costData))

	var positive int64
	var zero sql.NullInt64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-legacy-positive'`,
		orgID, cluster).Scan(&positive))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-legacy-zero'`,
		orgID, cluster).Scan(&zero))
	assert.Equal(t, wantPositive, positive, "legacy positive used remains savings-eligible")
	assert.False(t, zero.Valid, "legacy zero used is unknown and stale savings must clear to SQL NULL")

	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = 'crq-legacy-positive'`,
		orgID, cluster).Scan(&positive))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = 'crq-legacy-zero'`,
		orgID, cluster).Scan(&zero))
	assert.Equal(t, wantClusterPositive, positive)
	assert.False(t, zero.Valid)
}

func TestTask8AClusterQuotaSavingsRecalculatePublicPopulation(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-task8a-savings-crq"
	cluster := "550e8400-e29b-41d4-a716-4466554408a2"
	cfg, err := ResolveClusterQuotaRecConfig(ctx, pool, orgID)
	require.NoError(t, err)

	objectOnly := enginequota.ComputeClusterQuotaRecommendation(orgID, cluster,
		enginequota.ClusterQuotaSnapshot{
			ClusterQuotaName: "object-only",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: enginequota.KnownUsed(100),
			ObjectCountHard:  50,
			ObjectCountUsed:  enginequota.UnknownUsed(),
			UsedSemantics:    enginequota.UsedSemanticsPresenceV1,
			UsedInput:        enginequota.UsedInputCPURequest | enginequota.UsedInputObjectCount,
		}, enginequota.NamespaceQuotaClusterAggregate{
			Initialized:             true,
			Known:                   enginequota.UsedInputCPURequest | enginequota.UsedInputCPULimit | enginequota.UsedInputMemoryRequest | enginequota.UsedInputMemoryLimit,
			CPURequestRecommendedMC: 100,
		}, cfg)
	require.Equal(t, enginequota.QuotaRecTypeUnknown, objectOnly.RecommendationType)
	require.Equal(t, enginequota.QuotaRecTypeTighten, objectOnly.PublicRecommendationType)
	require.True(t, objectOnly.CapacityComplete)
	objectOnly.NotificationCodes = []int16{}
	objectOnly.EstimatedSavingsCents = 1
	require.NoError(t, enginequota.WriteClusterQuotaRecommendations(ctx, pool, []enginequota.ClusterQuotaRec{objectOnly}))

	incomplete := enginequota.ComputeClusterQuotaRecommendation(orgID, cluster,
		enginequota.ClusterQuotaSnapshot{
			ClusterQuotaName: "incomplete",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: enginequota.UnknownUsed(),
			UsedSemantics:    enginequota.UsedSemanticsPresenceV1,
			UsedInput:        enginequota.UsedInputCPURequest,
		}, enginequota.NamespaceQuotaClusterAggregate{
			Initialized:             true,
			Known:                   enginequota.UsedInputCPURequest | enginequota.UsedInputCPULimit | enginequota.UsedInputMemoryRequest | enginequota.UsedInputMemoryLimit,
			CPURequestRecommendedMC: 100,
		}, cfg)
	require.False(t, incomplete.CapacityComplete)
	incomplete.NotificationCodes = []int16{}
	incomplete.EstimatedSavingsCents = 999
	require.NoError(t, enginequota.WriteClusterQuotaRecommendations(ctx, pool, []enginequota.ClusterQuotaRec{incomplete}))

	knownHigh := enginequota.ComputeClusterQuotaRecommendation(orgID, cluster,
		enginequota.ClusterQuotaSnapshot{
			ClusterQuotaName: "known-high",
			CPURequestHardMC: 1000,
			CPURequestUsedMC: enginequota.KnownUsed(100),
			ObjectCountHard:  50,
			ObjectCountUsed:  enginequota.KnownUsed(45),
			UsedSemantics:    enginequota.UsedSemanticsPresenceV1,
			UsedInput:        enginequota.UsedInputCPURequest | enginequota.UsedInputObjectCount,
		}, enginequota.NamespaceQuotaClusterAggregate{
			Initialized:             true,
			Known:                   enginequota.UsedInputCPURequest | enginequota.UsedInputCPULimit | enginequota.UsedInputMemoryRequest | enginequota.UsedInputMemoryLimit,
			CPURequestRecommendedMC: 100,
		}, cfg)
	require.Equal(t, enginequota.QuotaRecTypeRaise, knownHigh.PublicRecommendationType)
	knownHigh.NotificationCodes = []int16{}
	knownHigh.EstimatedSavingsCents = 888
	require.NoError(t, enginequota.WriteClusterQuotaRecommendations(ctx, pool, []enginequota.ClusterQuotaRec{knownHigh}))

	costData := task8aSavingsCostData()
	wantObjectSavings := task8aExpectedClusterSavings(t, objectOnly, costData)
	require.NotEqual(t, int64(1), wantObjectSavings)
	require.NoError(t, recalculateClusterQuotaSavings(ctx, pool, orgID, cluster, costData))

	var (
		gotSavings                  *int64
		gotType, gotRisk, gotReason string
		gotObjectUsed               *int64
		gotCapacityComplete         bool
	)
	err = pool.QueryRow(ctx, `
		SELECT estimated_savings_cents, recommendation_type, risk_level,
		       expl_recommendation_reason, object_count_used, capacity_complete
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		  AND cluster_quota_name = 'object-only'`,
		orgID, cluster).Scan(&gotSavings, &gotType, &gotRisk, &gotReason,
		&gotObjectUsed, &gotCapacityComplete)
	require.NoError(t, err)
	require.NotNil(t, gotSavings)
	assert.Equal(t, wantObjectSavings, *gotSavings)
	assert.Equal(t, enginequota.QuotaRecTypeUnknown, gotType)
	assert.Equal(t, enginequota.QuotaRiskUnknown, gotRisk)
	assert.Equal(t, enginequota.QuotaReasonObjectCountUsedUnknown, gotReason)
	assert.Nil(t, gotObjectUsed)
	assert.True(t, gotCapacityComplete)

	for _, tc := range []struct {
		name     string
		wantType string
	}{
		{name: "incomplete", wantType: enginequota.QuotaRecTypeUnknown},
		{name: "known-high", wantType: enginequota.QuotaRecTypeRaise},
	} {
		var savings sql.NullInt64
		var recType string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT estimated_savings_cents, recommendation_type
			FROM cluster_quota_recommendation_sets
			WHERE org_id = $1 AND cluster_uuid = $2::uuid
			  AND cluster_quota_name = $3`,
			orgID, cluster, tc.name).Scan(&savings, &recType))
		assert.False(t, savings.Valid, "%s must be unpriced SQL NULL", tc.name)
		assert.Equal(t, tc.wantType, recType)
	}
}

func TestTask8AQuotaSavingsWritesRequireFence(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	testutil.EnsureInactiveQuotaUsedWriterFence(t, pool)
	ctx := context.Background()
	orgID := "org-task8a-savings-fence"
	cluster := "550e8400-e29b-41d4-a716-4466554408a3"

	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			recommendation_type, risk_level, estimated_savings_cents
		) VALUES ($1, $2::uuid, 'ns-a', 'budget', 'tighten', 'low', 0)`,
		orgID, cluster)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			recommendation_type, risk_level, estimated_savings_cents
		) VALUES ($1, $2::uuid, 'team-a', 'tighten', 'low', 0)`,
		orgID, cluster)
	require.NoError(t, err)

	err = updateQuotaSavings(ctx, pool, []enginequota.QuotaRec{{
		OrgID: orgID, ClusterUUID: cluster, Namespace: "ns-a", QuotaName: "budget",
		EstimatedSavingsCents: 123,
	}}, []enginequota.SavingsWriteGuard{{
		OrgID: orgID, ClusterUUID: cluster, Namespace: "ns-a", QuotaName: "budget",
	}})
	require.ErrorIs(t, err, pgfence.ErrFenceInactive)
	err = updateClusterQuotaSavings(ctx, pool, []enginequota.ClusterQuotaRec{{
		OrgID: orgID, ClusterUUID: cluster, ClusterQuotaName: "team-a",
		EstimatedSavingsCents: 456,
	}}, []enginequota.SavingsWriteGuard{{
		OrgID: orgID, ClusterUUID: cluster, ClusterQuotaName: "team-a",
	}})
	require.ErrorIs(t, err, pgfence.ErrFenceInactive)

	var namespaceSavings, clusterSavings int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-a'`,
		orgID, cluster).Scan(&namespaceSavings))
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT estimated_savings_cents FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = 'team-a'`,
		orgID, cluster).Scan(&clusterSavings))
	assert.Zero(t, namespaceSavings)
	assert.Zero(t, clusterSavings)
}
