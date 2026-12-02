package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// quota_recommendation_sets stores NULL for every hard/used resource a namespace
// never declared (000085_quota_recommendations, 000125_namespace_quota_identity).
// #1089: scanning those straight into the snapshot's int64 fields aborted the
// read with "cannot scan NULL into *int64", which answered 503 for the whole
// cluster-quota list. A NULL must surface as the "unset" zero, and the columns
// that *are* set must still arrive intact.
func TestQueryNamespaceQuotaSnapshotsForNamespaces_NullHardAndUsedColumns(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-quota-null-" + t.Name()
	cluster := "550e8400-e29b-41d4-a716-4466554401f9"
	observed := time.Date(2026, 12, 1, 4, 5, 6, 0, time.UTC)

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM quota_recommendation_sets WHERE org_id = $1`, orgID)
	})

	// ns-undeclared is the row a namespace emits when it declares no storage or
	// pod quota: those columns — and the limit halves — are NULL. ns-declared
	// keeps every column populated with distinct values, so a fix that merely
	// zeroes the whole snapshot cannot pass.
	_, err := pool.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_limit_hard_millicores,
			memory_request_hard_bytes, memory_limit_hard_bytes,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_hard_bytes, storage_request_used_bytes,
			pods_hard, pods_used, last_observed_at
		) VALUES
			($1, $2::uuid, 'ns-undeclared', '', 8001, NULL, 17179869185, NULL,
			 2003, NULL, 4294967297, NULL, NULL, NULL, NULL, NULL, $3),
			($1, $2::uuid, 'ns-declared', '', 4001, 6001, 8589934593, 12884901889,
			 1009, 1507, 2147483649, 3221225473, 1073741825, 268435457, 13, 5, $3)`,
		orgID, cluster, observed,
	)
	require.NoError(t, err)

	snaps, err := QueryNamespaceQuotaSnapshotsForNamespaces(ctx, pool, orgID, cluster,
		[]string{"ns-undeclared", "ns-declared"})
	require.NoError(t, err, "a NULL hard/used column must not fail the namespace snapshot read")
	require.Len(t, snaps, 2, "both namespaces must be returned, including the one with NULL columns")

	byNamespace := make(map[string]int64)
	byNamespaceField := make(map[string]map[string]int64)
	for _, s := range snaps {
		require.NotZero(t, s.LastObservedAt, "last_observed_at is NOT NULL in the table")
		assert.WithinDuration(t, observed, s.LastObservedAt, time.Second, "%s", s.Namespace)
		byNamespaceField[s.Namespace] = map[string]int64{
			"cpu_request_hard":     s.CPURequestHardMC,
			"cpu_limit_hard":       s.CPULimitHardMC,
			"memory_request_hard":  s.MemoryRequestHardBytes,
			"memory_limit_hard":    s.MemoryLimitHardBytes,
			"cpu_request_used":     s.CPURequestUsedMC,
			"cpu_limit_used":       s.CPULimitUsedMC,
			"memory_request_used":  s.MemoryRequestUsedBytes,
			"memory_limit_used":    s.MemoryLimitUsedBytes,
			"storage_request_hard": s.StorageRequestHardBytes,
			"storage_request_used": s.StorageRequestUsedBytes,
			"pods_hard":            s.PodsHard,
			"pods_used":            s.PodsUsed,
		}
		byNamespace[s.Namespace] = s.StorageRequestHardBytes
	}

	// The NULL columns collapse to the "unset" zero the quota math reads; the
	// populated columns keep their own values (a shifted scan fails here).
	assert.Equal(t, map[string]int64{
		"cpu_request_hard":     8001,
		"cpu_limit_hard":       0,
		"memory_request_hard":  17179869185,
		"memory_limit_hard":    0,
		"cpu_request_used":     2003,
		"cpu_limit_used":       0,
		"memory_request_used":  4294967297,
		"memory_limit_used":    0,
		"storage_request_hard": 0,
		"storage_request_used": 0,
		"pods_hard":            0,
		"pods_used":            0,
	}, byNamespaceField["ns-undeclared"])

	assert.Equal(t, map[string]int64{
		"cpu_request_hard":     4001,
		"cpu_limit_hard":       6001,
		"memory_request_hard":  8589934593,
		"memory_limit_hard":    12884901889,
		"cpu_request_used":     1009,
		"cpu_limit_used":       1507,
		"memory_request_used":  2147483649,
		"memory_limit_used":    3221225473,
		"storage_request_hard": 1073741825,
		"storage_request_used": 268435457,
		"pods_hard":            13,
		"pods_used":            5,
	}, byNamespaceField["ns-declared"])

	assert.Equal(t, int64(1073741825), byNamespace["ns-declared"],
		"a declared storage limit must survive: zeroing every row would silently remove it")
}
