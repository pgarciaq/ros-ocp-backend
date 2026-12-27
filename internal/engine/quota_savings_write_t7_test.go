package engine

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	enginequota "github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestTask7SavingsOnlyUpdatesPreserveUsedProvenance(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		t4DisableSavings(t)
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t7-savings-preserve-ns", uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO quota_recommendation_sets (
					org_id, cluster_uuid, namespace, quota_name,
					cpu_request_hard_millicores, cpu_request_used_millicores,
					cpu_request_recommended_millicores, cpu_request_utilization_bp,
					cpu_freed_millicores, estimated_savings_cents,
					recommendation_type, risk_level, used_semantics, used_input_mask,
					capacity_complete, expl_container_cpu_sum_mc,
					last_observed_at, updated_at
				) VALUES
				($1, $2::uuid, 'ns-legacy', 'quota-legacy',
					10000, 2000, 6000, 2000, 4000, 111,
					'tighten', 'low', 0, 0, FALSE, 2000, now(), now()),
				($1, $2::uuid, 'ns-presence', 'quota-presence',
					20000, 0, 8000, 0, 12000, 222,
					'tighten', 'low', 1, 1, TRUE, 0, now(), now())`,
				orgID, clusterUUID)
			return err
		}))

		cfg, err := ResolveQuotaRecConfig(ctx, pool, orgID)
		require.NoError(t, err)
		recs, guards, err := loadQuotaRecsForSavingsRecalcWithGuards(ctx, pool, orgID, clusterUUID, cfg)
		require.NoError(t, err)
		require.Len(t, recs, 2)
		require.Len(t, guards, 2)

		legacyIdx, presenceIdx := -1, -1
		for i := range recs {
			switch recs[i].Namespace {
			case "ns-legacy":
				legacyIdx = i
				assert.False(t, guards[i].CapacityComplete, "guard must retain raw marker-0 capacity_complete")
				assert.True(t, recs[i].CapacityComplete, "legacy public gate is reconstructed for pricing")
				assert.Zero(t, guards[i].UsedInputMask)
			case "ns-presence":
				presenceIdx = i
				assert.True(t, guards[i].CapacityComplete)
				assert.Equal(t, int16(1), guards[i].UsedInputMask)
			}
		}
		require.NotEqual(t, -1, legacyIdx)
		require.NotEqual(t, -1, presenceIdx)

		snapshot := func() map[string]string {
			t.Helper()
			rows, err := pool.Query(ctx, `
				SELECT namespace, (to_jsonb(q) - 'estimated_savings_cents' - 'updated_at')::text
				FROM quota_recommendation_sets q
				WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID)
			require.NoError(t, err)
			defer rows.Close()
			out := map[string]string{}
			for rows.Next() {
				var namespace, state string
				require.NoError(t, rows.Scan(&namespace, &state))
				out[namespace] = state
			}
			require.NoError(t, rows.Err())
			return out
		}
		before := snapshot()

		cost := &costdata.ClusterCostData{ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour":    {Infrastructure: 0, Supplementary: 100_000_000},
			"memory_gb_usage_per_hour":   {Infrastructure: 0, Supplementary: 2_000_000},
			"storage_gb_usage_per_month": {Infrastructure: 0, Supplementary: 1_000_000},
		}}
		enginequota.ApplyQuotaSavings(recs, cost, 730)
		require.Positive(t, recs[legacyIdx].EstimatedSavingsCents)
		require.Positive(t, recs[presenceIdx].EstimatedSavingsCents)
		require.NoError(t, updateQuotaSavings(ctx, pool, recs, guards))

		after := snapshot()
		assert.Equal(t, before, after, "savings-only maintenance must preserve used, provenance, and derived columns")
		var legacySavings, presenceSavings int64
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT
				COALESCE(MAX(estimated_savings_cents) FILTER (WHERE namespace='ns-legacy'), 0),
				COALESCE(MAX(estimated_savings_cents) FILTER (WHERE namespace='ns-presence'), 0)
			FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).
			Scan(&legacySavings, &presenceSavings))
		assert.Equal(t, recs[legacyIdx].EstimatedSavingsCents, legacySavings)
		assert.Equal(t, recs[presenceIdx].EstimatedSavingsCents, presenceSavings)

		// A priced zero is a real savings value; an unpriced row is SQL NULL.
		// Both must survive the direct writer, not collapse to integer zero.
		legacyStored := recs[legacyIdx].EstimatedSavingsCents
		presenceStored := recs[presenceIdx].EstimatedSavingsCents
		guards[legacyIdx].OldEstimatedSavingsCents = &legacyStored
		guards[presenceIdx].OldEstimatedSavingsCents = &presenceStored
		recs[legacyIdx].EstimatedSavingsCents = 0
		recs[legacyIdx].SavingsPriced = true
		recs[presenceIdx].EstimatedSavingsCents = 0
		recs[presenceIdx].SavingsPriced = false
		require.NoError(t, updateQuotaSavings(ctx, pool, recs, guards))
		var pricedZero, unpriced sql.NullInt64
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT
				MAX(estimated_savings_cents) FILTER (WHERE namespace='ns-legacy'),
				MAX(estimated_savings_cents) FILTER (WHERE namespace='ns-presence')
			FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).
			Scan(&pricedZero, &unpriced))
		assert.True(t, pricedZero.Valid, "priced zero must persist as integer 0")
		assert.Zero(t, pricedZero.Int64)
		assert.False(t, unpriced.Valid, "unpriced savings must persist as SQL NULL")
	})

	t.Run("cluster", func(t *testing.T) {
		t4DisableSavings(t)
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t7-savings-preserve-crq", uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO cluster_quota_recommendation_sets (
					org_id, cluster_uuid, cluster_quota_name, namespaces,
					cpu_request_hard, cpu_request_used, cpu_request_recommended,
					utilization_cpu_request_percent, savings_cpu_millicores_freed,
					estimated_savings_cents, recommendation_type, risk_level,
					used_semantics, used_input_mask, capacity_complete,
					expl_base_cpu_mc, expl_ns_quota_cpu_sum_mc, updated_at
				) VALUES
				($1, $2::uuid, 'crq-legacy', 'ns-a',
					10000, 2000, 6000, 20, 4000, 111,
					'tighten', 'low', 0, 0, FALSE, 2000, 2000, now()),
				($1, $2::uuid, 'crq-presence', 'ns-b',
					20000, 0, 8000, 0, 12000, 222,
					'tighten', 'low', 1, 1, TRUE, 0, 0, now())`,
				orgID, clusterUUID)
			return err
		}))

		cfg, err := ResolveClusterQuotaRecConfig(ctx, pool, orgID)
		require.NoError(t, err)
		recs, guards, err := loadClusterQuotaRecsForSavingsRecalcWithGuards(ctx, pool, orgID, clusterUUID, cfg)
		require.NoError(t, err)
		require.Len(t, recs, 2)
		require.Len(t, guards, 2)

		legacyIdx, presenceIdx := -1, -1
		for i := range recs {
			switch recs[i].ClusterQuotaName {
			case "crq-legacy":
				legacyIdx = i
				assert.False(t, guards[i].CapacityComplete)
				assert.True(t, recs[i].CapacityComplete)
				assert.Zero(t, guards[i].UsedInputMask)
			case "crq-presence":
				presenceIdx = i
				assert.True(t, guards[i].CapacityComplete)
				assert.Equal(t, int16(1), guards[i].UsedInputMask)
			}
		}
		require.NotEqual(t, -1, legacyIdx)
		require.NotEqual(t, -1, presenceIdx)

		snapshot := func() map[string]string {
			t.Helper()
			rows, err := pool.Query(ctx, `
				SELECT cluster_quota_name,
					(to_jsonb(q) - 'estimated_savings_cents' - 'updated_at')::text
				FROM cluster_quota_recommendation_sets q
				WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID)
			require.NoError(t, err)
			defer rows.Close()
			out := map[string]string{}
			for rows.Next() {
				var name, state string
				require.NoError(t, rows.Scan(&name, &state))
				out[name] = state
			}
			require.NoError(t, rows.Err())
			return out
		}
		before := snapshot()

		cost := &costdata.ClusterCostData{ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour":    {Infrastructure: 0, Supplementary: 100_000_000},
			"memory_gb_usage_per_hour":   {Infrastructure: 0, Supplementary: 2_000_000},
			"storage_gb_usage_per_month": {Infrastructure: 0, Supplementary: 1_000_000},
		}}
		enginequota.ApplyClusterQuotaSavings(recs, cost, 730)
		require.Positive(t, recs[legacyIdx].EstimatedSavingsCents)
		require.Positive(t, recs[presenceIdx].EstimatedSavingsCents)
		require.NoError(t, updateClusterQuotaSavings(ctx, pool, recs, guards))

		after := snapshot()
		assert.Equal(t, before, after, "savings-only maintenance must preserve used, provenance, and derived columns")

		legacyStored := recs[legacyIdx].EstimatedSavingsCents
		presenceStored := recs[presenceIdx].EstimatedSavingsCents
		guards[legacyIdx].OldEstimatedSavingsCents = &legacyStored
		guards[presenceIdx].OldEstimatedSavingsCents = &presenceStored
		recs[legacyIdx].EstimatedSavingsCents = 0
		recs[legacyIdx].SavingsPriced = true
		recs[presenceIdx].EstimatedSavingsCents = 0
		recs[presenceIdx].SavingsPriced = false
		require.NoError(t, updateClusterQuotaSavings(ctx, pool, recs, guards))
		var pricedZero, unpriced sql.NullInt64
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT
				MAX(estimated_savings_cents) FILTER (WHERE cluster_quota_name='crq-legacy'),
				MAX(estimated_savings_cents) FILTER (WHERE cluster_quota_name='crq-presence')
			FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid`, orgID, clusterUUID).
			Scan(&pricedZero, &unpriced))
		assert.True(t, pricedZero.Valid, "priced zero must persist as integer 0")
		assert.Zero(t, pricedZero.Int64)
		assert.False(t, unpriced.Valid, "unpriced savings must persist as SQL NULL")
	})
}

func TestQuotaSavingsRecalculationConcurrentRepair(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		t4DisableSavings(t)
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t7-savings-race-ns", uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO quota_recommendation_sets (
					org_id, cluster_uuid, namespace, quota_name,
					cpu_request_hard_millicores, cpu_request_used_millicores,
					cpu_request_recommended_millicores, cpu_request_utilization_bp,
					cpu_freed_millicores, estimated_savings_cents,
					recommendation_type, risk_level,
					used_semantics, used_input_mask, capacity_complete,
					expl_container_cpu_sum_mc, last_observed_at, updated_at
				) VALUES (
					$1, $2::uuid, 'ns-race', 'quota-a',
					10000, 2000, 5000, 2000, 5000, 111,
					'tighten', 'low', 1, 1, TRUE, 2000, now(), now()
				)`, orgID, clusterUUID)
			return err
		}))

		cfg, err := ResolveQuotaRecConfig(ctx, pool, orgID)
		require.NoError(t, err)
		recs, guards, err := loadQuotaRecsForSavingsRecalcWithGuards(ctx, pool, orgID, clusterUUID, cfg)
		require.NoError(t, err)
		require.Len(t, recs, 1)
		require.Len(t, guards, 1)
		require.True(t, recs[0].CapacityComplete)
		require.Equal(t, enginequota.QuotaRecTypeTighten, recs[0].PublicRecommendationType)

		// T4 stale repair commits after the savings read. It clears used state,
		// provenance, and the unsupported savings claim.
		require.NoError(t, RunQuotaRecommendations(ctx, pool, orgID, clusterUUID))

		cost := &costdata.ClusterCostData{ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Infrastructure: 0, Supplementary: 100_000_000},
		}}
		enginequota.ApplyQuotaSavings(recs, cost, 730)
		require.Positive(t, recs[0].EstimatedSavingsCents)

		err = updateQuotaSavings(ctx, pool, recs, guards)
		assert.Error(t, err, "a stale savings write must be rejected after the repair")

		var savings *int64
		var used *int64
		var semantics, mask int16
		var recType string
		var complete bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT estimated_savings_cents, cpu_request_used_millicores,
				used_semantics, used_input_mask, recommendation_type, capacity_complete
			FROM quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-race' AND quota_name='quota-a'`,
			orgID, clusterUUID).Scan(&savings, &used, &semantics, &mask, &recType, &complete))
		assert.Nil(t, savings, "stale pricing must not restore savings over the repair")
		assert.Nil(t, used)
		assert.Equal(t, int16(1), semantics)
		assert.NotZero(t, mask&1)
		assert.Equal(t, enginequota.QuotaRecTypeUnknown, recType)
		assert.False(t, complete)
	})

	t.Run("cluster", func(t *testing.T) {
		t4DisableSavings(t)
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t7-savings-race-crq", uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO cluster_quota_recommendation_sets (
					org_id, cluster_uuid, cluster_quota_name, namespaces,
					cpu_request_hard, cpu_request_used, cpu_request_recommended,
					utilization_cpu_request_percent, savings_cpu_millicores_freed,
					estimated_savings_cents, recommendation_type, risk_level,
					used_semantics, used_input_mask, capacity_complete,
					expl_base_cpu_mc, expl_ns_quota_cpu_sum_mc, updated_at
				) VALUES (
					$1, $2::uuid, 'crq-race', 'ns-a',
					10000, 2000, 5000, 20, 5000, 111,
					'tighten', 'low', 1, 1, TRUE, 2000, 2000, now()
				)`, orgID, clusterUUID)
			return err
		}))

		cfg, err := ResolveClusterQuotaRecConfig(ctx, pool, orgID)
		require.NoError(t, err)
		recs, guards, err := loadClusterQuotaRecsForSavingsRecalcWithGuards(ctx, pool, orgID, clusterUUID, cfg)
		require.NoError(t, err)
		require.Len(t, recs, 1)
		require.Len(t, guards, 1)
		require.True(t, recs[0].CapacityComplete)
		require.Equal(t, enginequota.QuotaRecTypeTighten, recs[0].PublicRecommendationType)

		require.NoError(t, RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID))

		cost := &costdata.ClusterCostData{ConfiguredRates: map[string]costdata.RatePair{
			"cpu_core_usage_per_hour": {Infrastructure: 0, Supplementary: 100_000_000},
		}}
		enginequota.ApplyClusterQuotaSavings(recs, cost, 730)
		require.Positive(t, recs[0].EstimatedSavingsCents)

		err = updateClusterQuotaSavings(ctx, pool, recs, guards)
		assert.Error(t, err, "a stale savings write must be rejected after the repair")

		var savings *int64
		var used *int64
		var semantics, mask int16
		var recType string
		var complete bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT estimated_savings_cents, cpu_request_used,
				used_semantics, used_input_mask, recommendation_type, capacity_complete
			FROM cluster_quota_recommendation_sets
			WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-race'`,
			orgID, clusterUUID).Scan(&savings, &used, &semantics, &mask, &recType, &complete))
		assert.Nil(t, savings, "stale pricing must not restore savings over the repair")
		assert.Nil(t, used)
		assert.Equal(t, int16(1), semantics)
		assert.NotZero(t, mask&1)
		assert.Equal(t, enginequota.QuotaRecTypeUnknown, recType)
		assert.False(t, complete)
	})
}
