package testutil

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
)

// SeedNamespaceQuotaDigestPresenceV1 is the sole ordinary test fixture path
// that mints a presence-v1 namespace quota digest. The fence must already be
// active; marker-1 state is written only through the production
// pgfence.RequireActiveTx attestation, never through trigger-disabled SQL.
//
// Row used pointers carry explicit presence: nil is unknown (SQL NULL), and a
// non-nil pointer is known even when it points at zero. The mask is copied
// verbatim so tests can exercise applicability with all used values NULL.
func SeedNamespaceQuotaDigestPresenceV1(t *testing.T, pool *pgxpool.Pool, row NamespaceQuotaDigestRow) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx),
		"SeedNamespaceQuotaDigestPresenceV1 requires an active quota-used writer fence")
	_, err = tx.Exec(ctx, `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			cpu_limit_hard, cpu_limit_used,
			memory_request_hard, memory_request_used,
			memory_limit_hard, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18, $19, 1, $20
		)
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name, report_date)
		DO UPDATE SET
			cpu_request_hard = EXCLUDED.cpu_request_hard,
			cpu_request_used = EXCLUDED.cpu_request_used,
			cpu_limit_hard = EXCLUDED.cpu_limit_hard,
			cpu_limit_used = EXCLUDED.cpu_limit_used,
			memory_request_hard = EXCLUDED.memory_request_hard,
			memory_request_used = EXCLUDED.memory_request_used,
			memory_limit_hard = EXCLUDED.memory_limit_hard,
			memory_limit_used = EXCLUDED.memory_limit_used,
			storage_request_hard = EXCLUDED.storage_request_hard,
			storage_request_used = EXCLUDED.storage_request_used,
			pods_hard = EXCLUDED.pods_hard,
			pods_used = EXCLUDED.pods_used,
			object_count_hard = EXCLUDED.object_count_hard,
			object_count_used = EXCLUDED.object_count_used,
			used_semantics = 1,
			used_input_mask = EXCLUDED.used_input_mask`,
		row.OrgID, row.ClusterUUID, row.Namespace, row.QuotaName, row.ReportDate,
		row.CPURequestHard, row.CPURequestUsed,
		row.CPULimitHard, row.CPULimitUsed,
		row.MemoryRequestHard, row.MemoryRequestUsed,
		row.MemoryLimitHard, row.MemoryLimitUsed,
		row.StorageRequestHard, row.StorageRequestUsed,
		row.PodsHard, row.PodsUsed,
		row.ObjectCountHard, row.ObjectCountUsed,
		row.UsedInputMask,
	)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}
