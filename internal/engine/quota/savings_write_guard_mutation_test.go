package quota

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestTask7SavingsWriteGuardEveryPredicate is the one-field-at-a-time
// mutation oracle for the savings precondition. For every guarded column it
// proves both directions:
//   - the full precondition rejects a row whose only changed field is that
//     column;
//   - removing exactly that column's predicate makes the same write succeed,
//     so no other mismatch or fixture collision can be masking the predicate.
func TestTask7SavingsWriteGuardEveryPredicate(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t7-guard-mutation-ns", uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		bindings := SavingsWriteGuard{}.namespaceBindings()
		for i, binding := range bindings {
			t.Run(binding.column, func(t *testing.T) {
				guard := t7GuardMutationGuard(int64(i + 1))
				guard.OrgID = orgID
				guard.ClusterUUID = clusterUUID
				guard.Namespace = fmt.Sprintf("ns-%02d", i)
				guard.QuotaName = "quota"
				if binding.column == "used_semantics" {
					// Marker 0 -> 1 is the only legal one-field semantics change;
					// 1 -> 0 is intentionally forbidden by the row guard.
					guard.UsedSemantics = int16(UsedSemanticsLegacy)
					guard.UsedInputMask = 0
					guard.CapacityComplete = false
				}
				actual := guard.namespaceBindings()
				t7InsertGuardRow(t, pool, guard, actual, "namespace")

				rec := QuotaRec{
					OrgID:                 orgID,
					ClusterUUID:           clusterUUID,
					Namespace:             guard.Namespace,
					QuotaName:             guard.QuotaName,
					EstimatedSavingsCents: *guard.OldEstimatedSavingsCents + 777,
				}
				t7MutateGuardColumn(t, pool, guard, actual[i], "namespace")

				err := updateQuotaSavingsWithStatement(ctx, pool,
					[]QuotaRec{rec}, []SavingsWriteGuard{guard}, quotaSavingsUpdateSQL)
				require.ErrorIs(t, err, ErrQuotaSavingsWriteConflict,
					"full guard must reject a changed %s", binding.column)

				reduced := t7OmitGuardBinding(actual, i)
				statement := savingsUpdateSQL(
					"quota_recommendation_sets",
					"org_id = $2 AND cluster_uuid = $3::uuid AND namespace = $4 AND quota_name = $5",
					4,
					reduced,
				)
				err = updateQuotaSavingsWithBindings(ctx, pool,
					[]QuotaRec{rec}, []SavingsWriteGuard{guard}, statement,
					func(SavingsWriteGuard) []savingsGuardBinding { return reduced })
				require.NoError(t, err,
					"removing only the %s predicate must make the write succeed", binding.column)
			})
		}
	})

	t.Run("cluster", func(t *testing.T) {
		pool := testutil.SetupTestDB(t)
		ctx := context.Background()
		orgID, clusterUUID := "org-t7-guard-mutation-crq", uuid.NewString()
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		bindings := SavingsWriteGuard{}.clusterBindings()
		for i, binding := range bindings {
			t.Run(binding.column, func(t *testing.T) {
				guard := t7GuardMutationGuard(int64(i + 101))
				guard.OrgID = orgID
				guard.ClusterUUID = clusterUUID
				guard.ClusterQuotaName = fmt.Sprintf("crq-%02d", i)
				if binding.column == "used_semantics" {
					guard.UsedSemantics = int16(UsedSemanticsLegacy)
					guard.UsedInputMask = 0
					guard.CapacityComplete = false
				}
				actual := guard.clusterBindings()
				t7InsertGuardRow(t, pool, guard, actual, "cluster")

				rec := ClusterQuotaRec{
					OrgID:                 orgID,
					ClusterUUID:           clusterUUID,
					ClusterQuotaName:      guard.ClusterQuotaName,
					EstimatedSavingsCents: *guard.OldEstimatedSavingsCents + 777,
				}
				t7MutateGuardColumn(t, pool, guard, actual[i], "cluster")

				err := updateClusterQuotaSavingsWithStatement(ctx, pool,
					[]ClusterQuotaRec{rec}, []SavingsWriteGuard{guard}, clusterQuotaSavingsUpdateSQL)
				require.ErrorIs(t, err, ErrQuotaSavingsWriteConflict,
					"full guard must reject a changed %s", binding.column)

				reduced := t7OmitGuardBinding(actual, i)
				statement := savingsUpdateSQL(
					"cluster_quota_recommendation_sets",
					"org_id = $2 AND cluster_uuid = $3::uuid AND cluster_quota_name = $4",
					3,
					reduced,
				)
				err = updateClusterQuotaSavingsWithBindings(ctx, pool,
					[]ClusterQuotaRec{rec}, []SavingsWriteGuard{guard}, statement,
					func(SavingsWriteGuard) []savingsGuardBinding { return reduced })
				require.NoError(t, err,
					"removing only the %s predicate must make the write succeed", binding.column)
			})
		}
	})
}

func t7GuardMutationGuard(seed int64) SavingsWriteGuard {
	p := func(offset int64) *int64 {
		v := seed*1000 + offset
		return &v
	}
	return SavingsWriteGuard{
		RecommendationType:        QuotaRecTypeTighten,
		CapacityComplete:          true,
		UsedSemantics:             int16(UsedSemanticsPresenceV1),
		UsedInputMask:             127,
		CPURequestHard:            p(1),
		CPULimitHard:              p(2),
		MemoryRequestHard:         p(3),
		MemoryLimitHard:           p(4),
		CPURequestUsed:            p(5),
		CPULimitUsed:              p(6),
		MemoryRequestUsed:         p(7),
		MemoryLimitUsed:           p(8),
		StorageRequestHard:        p(9),
		StorageRequestUsed:        p(10),
		PodsHard:                  p(11),
		PodsUsed:                  p(12),
		ObjectCountHard:           p(13),
		ObjectCountUsed:           p(14),
		CPURequestRecommended:     p(15),
		CPULimitRecommended:       p(16),
		MemoryRequestRecommended:  p(17),
		MemoryLimitRecommended:    p(18),
		StorageRequestRecommended: p(19),
		PodsRecommended:           p(20),
		CPURequestUtilization:     p(21),
		CPULimitUtilization:       p(22),
		MemoryRequestUtilization:  p(23),
		MemoryLimitUtilization:    p(24),
		StorageRequestUtilization: p(25),
		PodsUtilization:           p(26),
		CPUFreed:                  p(27),
		MemoryFreed:               p(28),
		StorageFreed:              p(29),
		PodsFreed:                 p(30),
		ExplContainerCPU:          p(31),
		ExplContainerMemory:       p(32),
		ExplNamespaceCPU:          p(33),
		ExplNamespaceMemory:       p(34),
		ExplBaseCPU:               p(35),
		OldEstimatedSavingsCents:  p(36),
	}
}

func t7InsertGuardRow(
	t *testing.T,
	pool *pgxpool.Pool,
	guard SavingsWriteGuard,
	bindings []savingsGuardBinding,
	grain string,
) {
	t.Helper()
	var table string
	var columns []string
	var args []any
	switch grain {
	case "namespace":
		table = "quota_recommendation_sets"
		columns = []string{"org_id", "cluster_uuid", "namespace", "quota_name"}
		args = []any{guard.OrgID, guard.ClusterUUID, guard.Namespace, guard.QuotaName}
	case "cluster":
		table = "cluster_quota_recommendation_sets"
		columns = []string{"org_id", "cluster_uuid", "cluster_quota_name"}
		args = []any{guard.OrgID, guard.ClusterUUID, guard.ClusterQuotaName}
	default:
		t.Fatalf("unknown grain %q", grain)
	}

	placeholders := make([]string, 0, len(args)+len(bindings))
	for i := range args {
		placeholders = append(placeholders, fmt.Sprintf("$%d", i+1))
	}
	placeholders[1] += "::uuid"
	for _, binding := range bindings {
		columns = append(columns, binding.column)
		args = append(args, binding.value)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	statement := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		table, strings.Join(columns, ", "), strings.Join(placeholders, ", "))
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement, args...)
			return err
		}))
}

func t7MutateGuardColumn(
	t *testing.T,
	pool *pgxpool.Pool,
	guard SavingsWriteGuard,
	binding savingsGuardBinding,
	grain string,
) {
	t.Helper()
	var value any
	switch v := binding.value.(type) {
	case string:
		if v == QuotaRecTypeTighten {
			value = QuotaRecTypeRaise
		} else {
			value = QuotaRecTypeTighten
		}
	case bool:
		value = !v
	case int16:
		if binding.column == "used_input_mask" {
			value = int16(126)
		} else {
			value = v + 1
		}
	case int64:
		value = v + 1
	case nil:
		value = int64(1)
	default:
		t.Fatalf("unsupported guard value %T for %s", binding.value, binding.column)
	}

	var table, identity string
	var args []any
	switch grain {
	case "namespace":
		table = "quota_recommendation_sets"
		identity = "org_id = $2 AND cluster_uuid = $3::uuid AND namespace = $4 AND quota_name = $5"
		args = []any{value, guard.OrgID, guard.ClusterUUID, guard.Namespace, guard.QuotaName}
	case "cluster":
		table = "cluster_quota_recommendation_sets"
		identity = "org_id = $2 AND cluster_uuid = $3::uuid AND cluster_quota_name = $4"
		args = []any{value, guard.OrgID, guard.ClusterUUID, guard.ClusterQuotaName}
	default:
		t.Fatalf("unknown grain %q", grain)
	}
	statement := fmt.Sprintf("UPDATE %s SET %s = $1 WHERE %s", table, binding.column, identity)
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement, args...)
			return err
		}))
}

func t7OmitGuardBinding(bindings []savingsGuardBinding, omit int) []savingsGuardBinding {
	out := make([]savingsGuardBinding, 0, len(bindings)-1)
	for i, binding := range bindings {
		if i != omit {
			out = append(out, binding)
		}
	}
	return out
}
