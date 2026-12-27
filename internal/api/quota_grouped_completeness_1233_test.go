package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1233 D7: grouped totals are claims only when every visible contributing
// row is complete for that formula. These fixtures deliberately mix complete,
// object-count-only, legacy-zero, and per-resource incomplete rows at both
// grains, with colliding tenant cluster UUIDs.

type qgNamespaceRow struct {
	orgID, clusterUUID, namespace, quotaName string
	cpuHard, cpuUsed, cpuRec, cpuFreed       any
	memHard, memUsed, memRec, memFreed       any
	storageHard, storageUsed, storageRec     any
	storageFreed, podsHard, podsUsed         any
	podsRec, podsFreed, savings              any
	recType, risk                            string
	semantics, mask                          int
	capacityComplete                         bool
	objectHard, objectUsed                   any
	explCPU, explMem                         any
}

type qgClusterRow struct {
	orgID, clusterUUID, name           string
	cpuHard, cpuUsed, cpuRec, cpuFreed any
	memHard, memUsed, memRec, memFreed any
	storageHard, storageUsed           any
	storageRec, storageFreed           any
	podsHard, podsUsed                 any
	podsRec, podsFreed, savings        any
	recType, risk                      string
	semantics, mask                    int
	capacityComplete                   bool
	objectHard, objectUsed             any
	explBaseCPU, explNSMem             any
}

func qgCompleteNamespace(orgID, clusterUUID, namespace, name string, scale int64) qgNamespaceRow {
	return qgNamespaceRow{
		orgID: orgID, clusterUUID: clusterUUID, namespace: namespace, quotaName: name,
		cpuHard: 1000 * scale, cpuUsed: 700 * scale, cpuRec: 400 * scale, cpuFreed: 600 * scale,
		memHard: 2000 * scale, memUsed: 1000 * scale, memRec: 500 * scale, memFreed: 1500 * scale,
		storageHard: 3000 * scale, storageUsed: 1000 * scale, storageRec: 1000 * scale, storageFreed: 2000 * scale,
		podsHard: 10 * scale, podsUsed: 4 * scale, podsRec: 5 * scale, podsFreed: 5 * scale,
		savings: 111 * scale, recType: "tighten", risk: "low",
		semantics: 1, mask: 53, capacityComplete: true,
		explCPU: 500 * scale, explMem: 900 * scale,
	}
}

func qgCompleteCluster(orgID, clusterUUID, name string, scale int64) qgClusterRow {
	return qgClusterRow{
		orgID: orgID, clusterUUID: clusterUUID, name: name,
		cpuHard: 1000 * scale, cpuUsed: 700 * scale, cpuRec: 400 * scale, cpuFreed: 600 * scale,
		memHard: 2000 * scale, memUsed: 1000 * scale, memRec: 500 * scale, memFreed: 1500 * scale,
		storageHard: 3000 * scale, storageUsed: 1000 * scale, storageRec: 1000 * scale, storageFreed: 2000 * scale,
		podsHard: 10 * scale, podsUsed: 4 * scale, podsRec: 5 * scale, podsFreed: 5 * scale,
		savings: 111 * scale, recType: "tighten", risk: "low",
		semantics: 1, mask: 53, capacityComplete: true,
		explBaseCPU: 700 * scale, explNSMem: 900 * scale,
	}
}

func qgInsertNamespace(ctx context.Context, tx pgx.Tx, r qgNamespaceRow) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores, cpu_request_recommended_millicores,
			memory_request_hard_bytes, memory_request_used_bytes, memory_request_recommended_bytes,
			storage_request_hard_bytes, storage_request_used_bytes, storage_request_recommended_bytes,
			pods_hard, pods_used, pods_recommended,
			cpu_freed_millicores, memory_freed_bytes, storage_freed_bytes, pods_freed,
			estimated_savings_cents, recommendation_type, risk_level,
			used_semantics, used_input_mask, capacity_complete,
			object_count_hard, object_count_used,
			expl_container_cpu_sum_mc, expl_container_mem_sum_bytes
		) VALUES (
			$1, $2::uuid, $3, $4,
			$5, $6, $7,
			$8, $9, $10,
			$11, $12, $13,
			$14, $15, $16,
			$17, $18, $19, $20,
			$21, $22, $23,
			$24, $25, $26,
			$27, $28,
			$29, $30
		)`,
		r.orgID, r.clusterUUID, r.namespace, r.quotaName,
		r.cpuHard, r.cpuUsed, r.cpuRec,
		r.memHard, r.memUsed, r.memRec,
		r.storageHard, r.storageUsed, r.storageRec,
		r.podsHard, r.podsUsed, r.podsRec,
		r.cpuFreed, r.memFreed, r.storageFreed, r.podsFreed,
		r.savings, r.recType, r.risk,
		r.semantics, r.mask, r.capacityComplete,
		r.objectHard, r.objectUsed,
		r.explCPU, r.explMem)
	return err
}

func qgInsertCluster(ctx context.Context, tx pgx.Tx, r qgClusterRow) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			cpu_request_hard, cpu_request_used, cpu_request_recommended,
			memory_request_hard, memory_request_used, memory_request_recommended,
			storage_request_hard, storage_request_used, storage_request_recommended,
			pods_hard, pods_used, pods_recommended,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents, recommendation_type, risk_level,
			used_semantics, used_input_mask, capacity_complete,
			object_count_hard, object_count_used,
			expl_base_cpu_mc, expl_ns_quota_mem_sum_bytes
		) VALUES (
			$1, $2::uuid, $3,
			$4, $5, $6,
			$7, $8, $9,
			$10, $11, $12,
			$13, $14, $15,
			$16, $17, $18, $19,
			$20, $21, $22,
			$23, $24, $25,
			$26, $27,
			$28, $29
		)`,
		r.orgID, r.clusterUUID, r.name,
		r.cpuHard, r.cpuUsed, r.cpuRec,
		r.memHard, r.memUsed, r.memRec,
		r.storageHard, r.storageUsed, r.storageRec,
		r.podsHard, r.podsUsed, r.podsRec,
		r.cpuFreed, r.memFreed, r.storageFreed, r.podsFreed,
		r.savings, r.recType, r.risk,
		r.semantics, r.mask, r.capacityComplete,
		r.objectHard, r.objectUsed,
		r.explBaseCPU, r.explNSMem)
	return err
}

func qgSeedClusters(t *testing.T, ctx context.Context, orgID string, tenantID int, clusters ...string) {
	t.Helper()
	pool := database.GetPool()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tenantID, orgID)
	require.NoError(t, err)
	for i, clusterUUID := range clusters {
		_, err = pool.Exec(ctx, `
			INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
			VALUES ($1, $2, $3::uuid, $4, $5, now()) ON CONFLICT DO NOTHING`,
			tenantID, orgID, clusterUUID, "qg-cluster-"+orgID+"-"+string(rune('a'+i)), "qg-src-"+orgID+"-"+string(rune('a'+i)))
		require.NoError(t, err)
	}
}

func qgActivateAndWrite(t *testing.T, fn func(context.Context, pgx.Tx) error) {
	t.Helper()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, qgRealPool(t)))
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, qgRealPool(t), fn))
}

func qgRealPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return database.GetPool()
}

type qgResponse struct {
	Meta struct {
		Count int `json:"count"`
	} `json:"meta"`
	Data []map[string]any `json:"data"`
}

func qgGET(t *testing.T, perms map[string][]string, path string) qgResponse {
	t.Helper()
	status, body := readerScopeGET(t, perms, path)
	require.Equal(t, http.StatusOK, status, "body: %s", body)
	var resp qgResponse
	require.NoError(t, json.Unmarshal([]byte(body), &resp), "body: %s", body)
	return resp
}

func qgCapacity(t *testing.T, row map[string]any) map[string]any {
	t.Helper()
	raw, ok := row["capacity_freed"]
	if !ok || raw == nil {
		return nil
	}
	capacity, ok := raw.(map[string]any)
	require.True(t, ok, "capacity_freed must be an object, got %#v", raw)
	return capacity
}

func qgSavingsValue(t *testing.T, row map[string]any) (string, bool) {
	t.Helper()
	raw, ok := row["estimated_savings"]
	if !ok || raw == nil {
		return "", false
	}
	savings, ok := raw.(map[string]any)
	require.True(t, ok, "estimated_savings must be an object, got %#v", raw)
	value, _ := savings["value"].(string)
	return value, true
}

func TestQuotaGroupedCompletenessRespectsTenantAndProjectRBAC(t *testing.T) {
	const secondOrg = "org-qg-collision"
	const (
		clusterA = testutil.TestClusterUUID
		clusterB = "99999999-9999-9999-9999-999999999999"
	)

	t.Run("namespace groups are tenant and project scoped", func(t *testing.T) {
		setupEligibilityTest(t)
		ctx := context.Background()
		qgSeedClusters(t, ctx, testutil.TestOrgID, 1, clusterA, clusterB)
		qgSeedClusters(t, ctx, secondOrg, 2, clusterA, clusterB)

		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			rows := []qgNamespaceRow{
				qgCompleteNamespace(testutil.TestOrgID, clusterA, "ns-rs", "quota-a", 1),
				qgCompleteNamespace(testutil.TestOrgID, clusterB, "ns-rs", "quota-b", 2),
				// Hidden project, legacy-zero: huge persisted derived claims are
				// ambiguous and must not enter the visible group at all.
				{
					orgID: testutil.TestOrgID, clusterUUID: clusterA, namespace: "ns-other", quotaName: "quota-hidden",
					cpuHard: 9000, cpuUsed: 0, cpuRec: 1, cpuFreed: 8999,
					memHard: 9000, memUsed: 0, memRec: 1, memFreed: 8999,
					storageHard: 9000, storageUsed: 0, storageRec: 1, storageFreed: 8999,
					podsHard: 90, podsUsed: 0, podsRec: 1, podsFreed: 89,
					savings: 999999, recType: "tighten", risk: "low",
					semantics: 0, mask: 0, capacityComplete: false,
				},
				// Same tenant-visible cluster UUID and namespace, different org.
				// A missing org predicate changes count, sums, and savings.
				qgCompleteNamespace(secondOrg, clusterA, "ns-rs", "quota-foreign", 100),
			}
			for _, row := range rows {
				if err := qgInsertNamespace(ctx, tx, row); err != nil {
					return err
				}
			}
			return nil
		})

		resp := qgGET(t, projectOnlyPerms(),
			"/api/cost-management/v1/recommendations/openshift/quota?group_by[project]=*")
		require.Len(t, resp.Data, 1)
		assert.Equal(t, 1, resp.Meta.Count)
		row := resp.Data[0]
		assert.Equal(t, "ns-rs", row["namespace"])
		assert.Equal(t, float64(2), row["count"], "foreign tenant and hidden project rows must not contribute")
		capacity := qgCapacity(t, row)
		require.NotNil(t, capacity)
		assert.Equal(t, int64(1800), int64(capacity["cpu_millicores"].(float64)))
		assert.Equal(t, int64(4500), int64(capacity["memory_bytes"].(float64)))
		assert.Equal(t, int64(6000), int64(capacity["storage_request_bytes"].(float64)))
		assert.Equal(t, int64(15), int64(capacity["pods_freed"].(float64)))
		value, ok := qgSavingsValue(t, row)
		require.True(t, ok)
		assert.Equal(t, "3.33", value)
	})

	t.Run("cluster groups are tenant scoped and project-only stays empty", func(t *testing.T) {
		setupEligibilityTest(t)
		ctx := context.Background()
		qgSeedClusters(t, ctx, testutil.TestOrgID, 1, clusterA, clusterB)
		qgSeedClusters(t, ctx, secondOrg, 2, clusterA, clusterB)

		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			rows := []qgClusterRow{
				qgCompleteCluster(testutil.TestOrgID, clusterA, "crq-a", 1),
				qgCompleteCluster(testutil.TestOrgID, clusterB, "crq-b", 2),
				qgCompleteCluster(secondOrg, clusterA, "crq-foreign", 100),
			}
			for _, row := range rows {
				if err := qgInsertCluster(ctx, tx, row); err != nil {
					return err
				}
			}
			return nil
		})

		resp := qgGET(t, readerClusterAPerms(),
			"/api/cost-management/v1/recommendations/openshift/cluster-quota?group_by[cluster]=*")
		require.Len(t, resp.Data, 1)
		assert.Equal(t, 1, resp.Meta.Count)
		row := resp.Data[0]
		assert.Equal(t, clusterA, row["cluster_uuid"])
		assert.Equal(t, float64(1), row["count"])
		capacity := qgCapacity(t, row)
		require.NotNil(t, capacity)
		assert.Equal(t, int64(600), int64(capacity["cpu_millicores"].(float64)))
		value, ok := qgSavingsValue(t, row)
		require.True(t, ok)
		assert.Equal(t, "1.11", value)

		projectOnly := qgGET(t, projectOnlyPerms(),
			"/api/cost-management/v1/recommendations/openshift/cluster-quota?group_by[cluster]=*")
		assert.Equal(t, 0, projectOnly.Meta.Count)
		assert.Empty(t, projectOnly.Data)
	})
}

func TestQuotaGroupedCompletenessPerDimensionAndExceptions(t *testing.T) {
	const path = "/api/cost-management/v1/recommendations/openshift/quota?group_by[project]=*"

	t.Run("complete dimensions are summed", func(t *testing.T) {
		setupEligibilityTest(t)
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertNamespace(ctx, tx, qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-complete", "quota", 1))
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		capacity := qgCapacity(t, resp.Data[0])
		require.NotNil(t, capacity)
		assert.Equal(t, int64(600), int64(capacity["cpu_millicores"].(float64)))
		assert.Equal(t, int64(1500), int64(capacity["memory_bytes"].(float64)))
		assert.Equal(t, int64(2000), int64(capacity["storage_request_bytes"].(float64)))
		assert.Equal(t, int64(5), int64(capacity["pods_freed"].(float64)))
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok)
		assert.Equal(t, "1.11", value)
	})

	t.Run("object-count-only unknown keeps public economics", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-object", "quota", 1)
		row.objectHard = 5
		row.objectUsed = nil
		row.recType = "unknown"
		row.risk = "unknown"
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertNamespace(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		require.NotNil(t, qgCapacity(t, resp.Data[0]))
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok)
		assert.Equal(t, "1.11", value)
	})

	t.Run("legacy zero cannot create public claims", func(t *testing.T) {
		setupEligibilityTest(t)
		legacy := qgNamespaceRow{
			orgID: testutil.TestOrgID, clusterUUID: testutil.TestClusterUUID, namespace: "ns-legacy", quotaName: "quota",
			cpuHard: 1000, cpuUsed: 0, cpuRec: 400, cpuFreed: 600,
			memHard: 2000, memUsed: 0, memRec: 500, memFreed: 1500,
			storageHard: 3000, storageUsed: 0, storageRec: 1000, storageFreed: 2000,
			podsHard: 10, podsUsed: 0, podsRec: 5, podsFreed: 5,
			savings: 999, recType: "tighten", risk: "low",
			semantics: 0, mask: 0, capacityComplete: false,
		}
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertNamespace(ctx, tx, legacy)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Nil(t, qgCapacity(t, resp.Data[0]), "legacy zero is ambiguous, not observed zero")
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok, "legacy zero must not make persisted savings computable")
	})

	t.Run("complete public row with unpriceable verdict contributes zero savings", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-raise", "quota", 1)
		row.recType = "raise"
		row.risk = "high"
		row.savings = 999
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertNamespace(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		require.NotNil(t, qgCapacity(t, resp.Data[0]))
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok, "public raise is unpriced; stale positive cents must not enter grouped savings")
	})

	t.Run("complete unpriced member does not suppress priced savings", func(t *testing.T) {
		setupEligibilityTest(t)
		ctx := context.Background()
		qgSeedClusters(t, ctx, testutil.TestOrgID, 1, testutil.TestClusterUUID, readerClusterB)
		unpriced := qgCompleteNamespace(testutil.TestOrgID, readerClusterB, "ns-priced", "quota", 1)
		unpriced.recType = "raise"
		unpriced.risk = "high"
		unpriced.savings = 999
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			if err := qgInsertNamespace(ctx, tx, qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-priced", "quota", 1)); err != nil {
				return err
			}
			return qgInsertNamespace(ctx, tx, unpriced)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Equal(t, float64(2), resp.Data[0]["count"])
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok)
		assert.Equal(t, "1.11", value, "a known unpriced raise contributes zero, not its stale cents and not group suppression")
	})

	t.Run("priced zero stays present", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-priced-zero", "quota", 1)
		row.savings = 0
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertNamespace(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok, "eligible priced zero must be present")
		assert.Equal(t, "0.00", value)
	})

	t.Run("priced zero plus unpriced member stays present", func(t *testing.T) {
		setupEligibilityTest(t)
		ctx := context.Background()
		qgSeedClusters(t, ctx, testutil.TestOrgID, 1, testutil.TestClusterUUID, readerClusterB)
		pricedZero := qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-zero-mixed", "priced-zero", 1)
		pricedZero.savings = 0
		unpriced := qgCompleteNamespace(testutil.TestOrgID, readerClusterB, "ns-zero-mixed", "unpriced", 1)
		unpriced.recType = "raise"
		unpriced.risk = "high"
		unpriced.savings = nil
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			if err := qgInsertNamespace(ctx, tx, pricedZero); err != nil {
				return err
			}
			return qgInsertNamespace(ctx, tx, unpriced)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Equal(t, float64(2), resp.Data[0]["count"])
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok, "an unpriced member must not erase another member's priced zero")
		assert.Equal(t, "0.00", value)
	})

	t.Run("eligible row without a persisted price is unpriced", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-eligible-null", "quota", 1)
		row.savings = nil
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertNamespace(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok, "eligibility alone must not turn a NULL persisted price into an observed zero")
	})

	t.Run("one incomplete member suppresses the whole group claim", func(t *testing.T) {
		setupEligibilityTest(t)
		legacy := qgNamespaceRow{
			orgID: testutil.TestOrgID, clusterUUID: readerClusterB, namespace: "ns-mixed", quotaName: "legacy",
			cpuHard: 1000, cpuUsed: 0, cpuRec: 1, cpuFreed: 999,
			memHard: 1000, memUsed: 0, memRec: 1, memFreed: 999,
			storageHard: 1000, storageUsed: 0, storageRec: 1, storageFreed: 999,
			podsHard: 10, podsUsed: 0, podsRec: 1, podsFreed: 9,
			savings: 999, recType: "tighten", risk: "low",
			semantics: 0, mask: 0, capacityComplete: false,
		}
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			if err := qgInsertNamespace(ctx, tx, qgCompleteNamespace(testutil.TestOrgID, testutil.TestClusterUUID, "ns-mixed", "complete", 1)); err != nil {
				return err
			}
			return qgInsertNamespace(ctx, tx, legacy)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Equal(t, float64(2), resp.Data[0]["count"])
		assert.Nil(t, qgCapacity(t, resp.Data[0]), "BOOL_AND must suppress partial SUMs")
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok)
	})
}

func TestClusterQuotaGroupedCompletenessPerDimensionAndExceptions(t *testing.T) {
	const path = "/api/cost-management/v1/recommendations/openshift/cluster-quota?group_by[cluster]=*"

	t.Run("complete dimensions are summed", func(t *testing.T) {
		setupEligibilityTest(t)
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertCluster(ctx, tx, qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq", 1))
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		capacity := qgCapacity(t, resp.Data[0])
		require.NotNil(t, capacity)
		assert.Equal(t, int64(600), int64(capacity["cpu_millicores"].(float64)))
		assert.Equal(t, int64(1500), int64(capacity["memory_bytes"].(float64)))
		assert.Equal(t, int64(2000), int64(capacity["storage_request_bytes"].(float64)))
		assert.Equal(t, int64(5), int64(capacity["pods_freed"].(float64)))
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok)
		assert.Equal(t, "1.11", value)
	})

	t.Run("complete public row with unpriceable verdict contributes zero savings", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq", 1)
		row.recType = "raise"
		row.risk = "high"
		row.savings = 999
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertCluster(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		require.NotNil(t, qgCapacity(t, resp.Data[0]))
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok)
	})

	t.Run("complete unpriced member does not suppress priced savings", func(t *testing.T) {
		setupEligibilityTest(t)
		unpriced := qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq-raise", 1)
		unpriced.recType = "raise"
		unpriced.risk = "high"
		unpriced.savings = 999
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			if err := qgInsertCluster(ctx, tx, qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq-priced", 1)); err != nil {
				return err
			}
			return qgInsertCluster(ctx, tx, unpriced)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Equal(t, float64(2), resp.Data[0]["count"])
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok)
		assert.Equal(t, "1.11", value)
	})

	t.Run("priced zero stays present", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq-priced-zero", 1)
		row.savings = 0
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertCluster(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok, "eligible priced zero must be present")
		assert.Equal(t, "0.00", value)
	})

	t.Run("priced zero plus unpriced member stays present", func(t *testing.T) {
		setupEligibilityTest(t)
		pricedZero := qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq-priced-zero", 1)
		pricedZero.savings = 0
		unpriced := qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq-unpriced", 1)
		unpriced.recType = "raise"
		unpriced.risk = "high"
		unpriced.savings = nil
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			if err := qgInsertCluster(ctx, tx, pricedZero); err != nil {
				return err
			}
			return qgInsertCluster(ctx, tx, unpriced)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Equal(t, float64(2), resp.Data[0]["count"])
		value, ok := qgSavingsValue(t, resp.Data[0])
		require.True(t, ok, "an unpriced member must not erase another member's priced zero")
		assert.Equal(t, "0.00", value)
	})

	t.Run("eligible row without a persisted price is unpriced", func(t *testing.T) {
		setupEligibilityTest(t)
		row := qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "crq-eligible-null", 1)
		row.savings = nil
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			return qgInsertCluster(ctx, tx, row)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok, "eligibility alone must not turn a NULL persisted price into an observed zero")
	})

	t.Run("one incomplete member suppresses the whole group claim", func(t *testing.T) {
		setupEligibilityTest(t)
		legacy := qgClusterRow{
			orgID: testutil.TestOrgID, clusterUUID: testutil.TestClusterUUID, name: "legacy",
			cpuHard: 1000, cpuUsed: 0, cpuRec: 1, cpuFreed: 999,
			memHard: 1000, memUsed: 0, memRec: 1, memFreed: 999,
			storageHard: 1000, storageUsed: 0, storageRec: 1, storageFreed: 999,
			podsHard: 10, podsUsed: 0, podsRec: 1, podsFreed: 9,
			savings: 999, recType: "tighten", risk: "low",
			semantics: 0, mask: 0, capacityComplete: false,
		}
		qgActivateAndWrite(t, func(ctx context.Context, tx pgx.Tx) error {
			if err := qgInsertCluster(ctx, tx, qgCompleteCluster(testutil.TestOrgID, testutil.TestClusterUUID, "complete", 1)); err != nil {
				return err
			}
			return qgInsertCluster(ctx, tx, legacy)
		})
		resp := qgGET(t, map[string][]string{"*": {}}, path)
		require.Len(t, resp.Data, 1)
		assert.Equal(t, float64(2), resp.Data[0]["count"])
		assert.Nil(t, qgCapacity(t, resp.Data[0]))
		_, ok := qgSavingsValue(t, resp.Data[0])
		assert.False(t, ok)
	})
}
