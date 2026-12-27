package quota

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
)

// ErrQuotaSavingsWriteConflict marks a guarded savings UPDATE that no longer
// matches the state from which its price was computed. The caller must not
// treat the row as repriced or replay its old cents; it may reload and price
// again from a fresh snapshot.
var ErrQuotaSavingsWriteConflict = errors.New("quota savings write conflict")

// SavingsWriteGuard is the optimistic precondition for a savings-only write.
// It carries identity, every nullable/non-nullable column loaded to reconstruct
// savings eligibility and amount, and the old savings value. A concurrent
// repair that changes used/provenance/derived values therefore invalidates the
// delayed price instead of allowing stale cents to overwrite the repair.
//
// The same structure serves both grains. Namespace updates use the millicore /
// byte column names; cluster updates bind the same logical values to the CRQ
// schema names.
type SavingsWriteGuard struct {
	OrgID            string
	ClusterUUID      string
	Namespace        string
	QuotaName        string
	ClusterQuotaName string

	RecommendationType string
	CapacityComplete   bool
	UsedSemantics      int16
	UsedInputMask      int16

	CPURequestHard            *int64
	CPULimitHard              *int64
	MemoryRequestHard         *int64
	MemoryLimitHard           *int64
	CPURequestUsed            *int64
	CPULimitUsed              *int64
	MemoryRequestUsed         *int64
	MemoryLimitUsed           *int64
	StorageRequestHard        *int64
	StorageRequestUsed        *int64
	PodsHard                  *int64
	PodsUsed                  *int64
	ObjectCountHard           *int64
	ObjectCountUsed           *int64
	CPURequestRecommended     *int64
	CPULimitRecommended       *int64
	MemoryRequestRecommended  *int64
	MemoryLimitRecommended    *int64
	StorageRequestRecommended *int64
	PodsRecommended           *int64

	CPURequestUtilization     *int64
	CPULimitUtilization       *int64
	MemoryRequestUtilization  *int64
	MemoryLimitUtilization    *int64
	StorageRequestUtilization *int64
	PodsUtilization           *int64

	CPUFreed     *int64
	MemoryFreed  *int64
	StorageFreed *int64
	PodsFreed    *int64

	ExplContainerCPU         *int64
	ExplContainerMemory      *int64
	ExplNamespaceCPU         *int64
	ExplNamespaceMemory      *int64
	ExplBaseCPU              *int64
	OldEstimatedSavingsCents *int64
}

type savingsGuardBinding struct {
	column string
	value  any
}

func int64GuardArg(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func int16GuardArg(v int16) any { return v }
func boolGuardArg(v bool) any   { return v }
func stringGuardArg(v string) any {
	return v
}

func (g SavingsWriteGuard) namespaceBindings() []savingsGuardBinding {
	return []savingsGuardBinding{
		{"recommendation_type", stringGuardArg(g.RecommendationType)},
		{"capacity_complete", boolGuardArg(g.CapacityComplete)},
		{"used_semantics", int16GuardArg(g.UsedSemantics)},
		{"used_input_mask", int16GuardArg(g.UsedInputMask)},
		{"cpu_request_hard_millicores", int64GuardArg(g.CPURequestHard)},
		{"cpu_limit_hard_millicores", int64GuardArg(g.CPULimitHard)},
		{"memory_request_hard_bytes", int64GuardArg(g.MemoryRequestHard)},
		{"memory_limit_hard_bytes", int64GuardArg(g.MemoryLimitHard)},
		{"cpu_request_used_millicores", int64GuardArg(g.CPURequestUsed)},
		{"cpu_limit_used_millicores", int64GuardArg(g.CPULimitUsed)},
		{"memory_request_used_bytes", int64GuardArg(g.MemoryRequestUsed)},
		{"memory_limit_used_bytes", int64GuardArg(g.MemoryLimitUsed)},
		{"storage_request_hard_bytes", int64GuardArg(g.StorageRequestHard)},
		{"storage_request_used_bytes", int64GuardArg(g.StorageRequestUsed)},
		{"pods_hard", int64GuardArg(g.PodsHard)},
		{"pods_used", int64GuardArg(g.PodsUsed)},
		{"object_count_hard", int64GuardArg(g.ObjectCountHard)},
		{"object_count_used", int64GuardArg(g.ObjectCountUsed)},
		{"cpu_request_recommended_millicores", int64GuardArg(g.CPURequestRecommended)},
		{"cpu_limit_recommended_millicores", int64GuardArg(g.CPULimitRecommended)},
		{"memory_request_recommended_bytes", int64GuardArg(g.MemoryRequestRecommended)},
		{"memory_limit_recommended_bytes", int64GuardArg(g.MemoryLimitRecommended)},
		{"storage_request_recommended_bytes", int64GuardArg(g.StorageRequestRecommended)},
		{"pods_recommended", int64GuardArg(g.PodsRecommended)},
		{"cpu_request_utilization_bp", int64GuardArg(g.CPURequestUtilization)},
		{"cpu_limit_utilization_bp", int64GuardArg(g.CPULimitUtilization)},
		{"memory_request_utilization_bp", int64GuardArg(g.MemoryRequestUtilization)},
		{"memory_limit_utilization_bp", int64GuardArg(g.MemoryLimitUtilization)},
		{"utilization_storage_request_bp", int64GuardArg(g.StorageRequestUtilization)},
		{"utilization_pods_bp", int64GuardArg(g.PodsUtilization)},
		{"cpu_freed_millicores", int64GuardArg(g.CPUFreed)},
		{"memory_freed_bytes", int64GuardArg(g.MemoryFreed)},
		{"storage_freed_bytes", int64GuardArg(g.StorageFreed)},
		{"pods_freed", int64GuardArg(g.PodsFreed)},
		{"expl_container_cpu_sum_mc", int64GuardArg(g.ExplContainerCPU)},
		{"expl_container_mem_sum_bytes", int64GuardArg(g.ExplContainerMemory)},
		{"estimated_savings_cents", int64GuardArg(g.OldEstimatedSavingsCents)},
	}
}

func (g SavingsWriteGuard) clusterBindings() []savingsGuardBinding {
	return []savingsGuardBinding{
		{"recommendation_type", stringGuardArg(g.RecommendationType)},
		{"capacity_complete", boolGuardArg(g.CapacityComplete)},
		{"used_semantics", int16GuardArg(g.UsedSemantics)},
		{"used_input_mask", int16GuardArg(g.UsedInputMask)},
		{"cpu_request_hard", int64GuardArg(g.CPURequestHard)},
		{"cpu_request_used", int64GuardArg(g.CPURequestUsed)},
		{"cpu_request_recommended", int64GuardArg(g.CPURequestRecommended)},
		{"cpu_limit_hard", int64GuardArg(g.CPULimitHard)},
		{"cpu_limit_used", int64GuardArg(g.CPULimitUsed)},
		{"cpu_limit_recommended", int64GuardArg(g.CPULimitRecommended)},
		{"memory_request_hard", int64GuardArg(g.MemoryRequestHard)},
		{"memory_request_used", int64GuardArg(g.MemoryRequestUsed)},
		{"memory_request_recommended", int64GuardArg(g.MemoryRequestRecommended)},
		{"memory_limit_hard", int64GuardArg(g.MemoryLimitHard)},
		{"memory_limit_used", int64GuardArg(g.MemoryLimitUsed)},
		{"memory_limit_recommended", int64GuardArg(g.MemoryLimitRecommended)},
		{"storage_request_hard", int64GuardArg(g.StorageRequestHard)},
		{"storage_request_used", int64GuardArg(g.StorageRequestUsed)},
		{"storage_request_recommended", int64GuardArg(g.StorageRequestRecommended)},
		{"pods_hard", int64GuardArg(g.PodsHard)},
		{"pods_used", int64GuardArg(g.PodsUsed)},
		{"pods_recommended", int64GuardArg(g.PodsRecommended)},
		{"object_count_hard", int64GuardArg(g.ObjectCountHard)},
		{"object_count_used", int64GuardArg(g.ObjectCountUsed)},
		{"utilization_cpu_request_percent", int64GuardArg(g.CPURequestUtilization)},
		{"utilization_memory_request_percent", int64GuardArg(g.MemoryRequestUtilization)},
		{"utilization_storage_request_percent", int64GuardArg(g.StorageRequestUtilization)},
		{"utilization_pods_percent", int64GuardArg(g.PodsUtilization)},
		{"savings_cpu_millicores_freed", int64GuardArg(g.CPUFreed)},
		{"savings_memory_bytes_freed", int64GuardArg(g.MemoryFreed)},
		{"savings_storage_bytes_freed", int64GuardArg(g.StorageFreed)},
		{"savings_pods_freed", int64GuardArg(g.PodsFreed)},
		{"expl_ns_quota_cpu_sum_mc", int64GuardArg(g.ExplNamespaceCPU)},
		{"expl_ns_quota_mem_sum_bytes", int64GuardArg(g.ExplNamespaceMemory)},
		{"expl_base_cpu_mc", int64GuardArg(g.ExplBaseCPU)},
		{"estimated_savings_cents", int64GuardArg(g.OldEstimatedSavingsCents)},
	}
}

func savingsUpdateSQL(
	table, identityPredicate string,
	identityArgs int,
	bindings []savingsGuardBinding,
) string {
	var sql strings.Builder
	sql.WriteString("UPDATE ")
	sql.WriteString(table)
	sql.WriteString(" SET estimated_savings_cents = $1, updated_at = now() WHERE ")
	sql.WriteString(identityPredicate)
	for i, binding := range bindings {
		fmt.Fprintf(&sql, " AND %s IS NOT DISTINCT FROM $%d", binding.column, i+identityArgs+2)
	}
	return sql.String()
}

var quotaSavingsUpdateSQL = savingsUpdateSQL(
	"quota_recommendation_sets",
	"org_id = $2 AND cluster_uuid = $3::uuid AND namespace = $4 AND quota_name = $5",
	4,
	SavingsWriteGuard{}.namespaceBindings(),
)

var clusterQuotaSavingsUpdateSQL = savingsUpdateSQL(
	"cluster_quota_recommendation_sets",
	"org_id = $2 AND cluster_uuid = $3::uuid AND cluster_quota_name = $4",
	3,
	SavingsWriteGuard{}.clusterBindings(),
)

func savingsGuardArgs(identity []any, bindings []savingsGuardBinding) []any {
	args := make([]any, 0, 5+len(bindings))
	args = append(args, nil) // $1 is supplied by the caller
	args = append(args, identity...)
	for _, binding := range bindings {
		args = append(args, binding.value)
	}
	return args
}

func execSavingsGuardBatch(
	ctx context.Context,
	tx pgx.Tx,
	batch *pgx.Batch,
	grain string,
	identities []string,
) error {
	n := batch.Len()
	br := tx.SendBatch(ctx, batch)
	defer func() { _ = br.Close() }()
	for i := 0; i < n; i++ {
		tag, err := br.Exec()
		if err != nil {
			return fmt.Errorf("update %s savings: %w", grain, err)
		}
		if tag.RowsAffected() != 1 {
			identity := ""
			if i < len(identities) {
				identity = identities[i]
			}
			return fmt.Errorf("%w: %s %s", ErrQuotaSavingsWriteConflict, grain, identity)
		}
	}
	return nil
}

func validateSavingsGuards(grain string, recCount int, guards []SavingsWriteGuard) error {
	if len(guards) != recCount {
		return fmt.Errorf("%s savings guard count %d does not match priced rows %d",
			grain, len(guards), recCount)
	}
	return nil
}

// UpdateQuotaSavings writes recalculated namespace savings in one fenced
// transaction. Only savings and updated_at change; every other loaded column
// participates in the optimistic precondition.
func UpdateQuotaSavings(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []QuotaRec,
	guards []SavingsWriteGuard,
) error {
	return updateQuotaSavingsWithStatement(ctx, pool, recs, guards, quotaSavingsUpdateSQL)
}

// updateQuotaSavingsWithStatement is the testable execution core. Production
// always passes the full generated precondition; same-package mutation tests
// pass a statement with one binding omitted to prove that predicate is
// load-bearing.
func updateQuotaSavingsWithStatement(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []QuotaRec,
	guards []SavingsWriteGuard,
	statement string,
) error {
	return updateQuotaSavingsWithBindings(ctx, pool, recs, guards, statement,
		func(g SavingsWriteGuard) []savingsGuardBinding { return g.namespaceBindings() })
}

func updateQuotaSavingsWithBindings(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []QuotaRec,
	guards []SavingsWriteGuard,
	statement string,
	bindingsFor func(SavingsWriteGuard) []savingsGuardBinding,
) error {
	if len(recs) == 0 {
		return nil
	}
	if err := validateSavingsGuards("namespace", len(recs), guards); err != nil {
		return err
	}
	return withQuotaSavingsWriteTx(ctx, pool, func(tx pgx.Tx) error {
		for chunkStart := 0; chunkStart < len(recs); chunkStart += db.MaxPgxBatchQueue {
			chunkEnd := min(chunkStart+db.MaxPgxBatchQueue, len(recs))
			batch := &pgx.Batch{}
			identities := make([]string, 0, chunkEnd-chunkStart)
			for i := chunkStart; i < chunkEnd; i++ {
				r, guard := recs[i], guards[i]
				if r.OrgID != guard.OrgID || r.ClusterUUID != guard.ClusterUUID ||
					r.Namespace != guard.Namespace || r.QuotaName != guard.QuotaName {
					return fmt.Errorf("%w: namespace guard identity does not match priced row %s/%s",
						ErrQuotaSavingsWriteConflict, r.Namespace, r.QuotaName)
				}
				args := savingsGuardArgs(
					[]any{guard.OrgID, guard.ClusterUUID, guard.Namespace, guard.QuotaName},
					bindingsFor(guard),
				)
				args[0] = r.PricedSavingsCents()
				batch.Queue(statement, args...)
				identities = append(identities, r.Namespace+"/"+r.QuotaName)
			}
			if err := execSavingsGuardBatch(ctx, tx, batch, "namespace", identities); err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateClusterQuotaSavings is the cluster-grain counterpart of
// UpdateQuotaSavings.
func UpdateClusterQuotaSavings(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []ClusterQuotaRec,
	guards []SavingsWriteGuard,
) error {
	return updateClusterQuotaSavingsWithStatement(ctx, pool, recs, guards, clusterQuotaSavingsUpdateSQL)
}

func updateClusterQuotaSavingsWithStatement(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []ClusterQuotaRec,
	guards []SavingsWriteGuard,
	statement string,
) error {
	return updateClusterQuotaSavingsWithBindings(ctx, pool, recs, guards, statement,
		func(g SavingsWriteGuard) []savingsGuardBinding { return g.clusterBindings() })
}

func updateClusterQuotaSavingsWithBindings(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []ClusterQuotaRec,
	guards []SavingsWriteGuard,
	statement string,
	bindingsFor func(SavingsWriteGuard) []savingsGuardBinding,
) error {
	if len(recs) == 0 {
		return nil
	}
	if err := validateSavingsGuards("cluster-quota", len(recs), guards); err != nil {
		return err
	}
	return withQuotaSavingsWriteTx(ctx, pool, func(tx pgx.Tx) error {
		for chunkStart := 0; chunkStart < len(recs); chunkStart += db.MaxPgxBatchQueue {
			chunkEnd := min(chunkStart+db.MaxPgxBatchQueue, len(recs))
			batch := &pgx.Batch{}
			identities := make([]string, 0, chunkEnd-chunkStart)
			for i := chunkStart; i < chunkEnd; i++ {
				r, guard := recs[i], guards[i]
				if r.OrgID != guard.OrgID || r.ClusterUUID != guard.ClusterUUID ||
					r.ClusterQuotaName != guard.ClusterQuotaName {
					return fmt.Errorf("%w: cluster-quota guard identity does not match priced row %s",
						ErrQuotaSavingsWriteConflict, r.ClusterQuotaName)
				}
				args := savingsGuardArgs(
					[]any{guard.OrgID, guard.ClusterUUID, guard.ClusterQuotaName},
					bindingsFor(guard),
				)
				args[0] = r.PricedSavingsCents()
				batch.Queue(statement, args...)
				identities = append(identities, r.ClusterQuotaName)
			}
			if err := execSavingsGuardBatch(ctx, tx, batch, "cluster-quota", identities); err != nil {
				return err
			}
		}
		return nil
	})
}
