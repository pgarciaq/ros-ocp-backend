package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgfence"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func t7SetCostConfig(t *testing.T, enabled bool, url string) {
	t.Helper()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", strconv.FormatBool(enabled))
	t.Setenv("KOKU_MASU_URL", url)
	t.Setenv("GLOBAL_HTTP_CLIENT_TIMEOUT_SECS", "2")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
}

func t7CostJSON(configuredRates string) string {
	if configuredRates == "" {
		configuredRates = "{}"
	}
	return fmt.Sprintf(`{
		"cluster_id":"cost-matrix","money_scale":"microcents",
		"currency":"USD","configured_rates":%s,"namespace_aggregates":{}
	}`, configuredRates)
}

func t7InsertLegacyNamespaceCurrent(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace string, hard, used int64,
) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
	_, err = tx.Exec(ctx, `
		INSERT INTO quota_recommendation_sets (
			org_id, cluster_uuid, namespace, quota_name,
			cpu_request_hard_millicores, cpu_request_used_millicores,
			memory_request_hard_bytes, memory_request_used_bytes,
			estimated_savings_cents, currency, recommendation_type, risk_level,
			last_observed_at, updated_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, 1234, 'USD', 'tighten', 'low', now(), now())`,
		orgID, clusterUUID, namespace, "quota-a", hard, used, hard*10, used*10)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func t7InsertLegacyClusterCurrent(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string, hard, used int64,
) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
	_, err = tx.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name, namespaces,
			cpu_request_hard, cpu_request_used,
			memory_request_hard, memory_request_used,
			estimated_savings_cents, recommendation_type, risk_level, updated_at
		) VALUES ($1, $2::uuid, $3, 'ns-a', $4, $5, $6, $7, 4321, 'tighten', 'low', now())`,
		orgID, clusterUUID, name, hard, used, hard*10, used*10)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

// t7SeedNamespaceStorageDigest makes storage the only participating public
// dimension. Storage is observed directly on the quota snapshot, so the
// resulting recommendation is savings-eligible without a container fixture.
func t7SeedNamespaceStorageDigest(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID string,
	day time.Time, hard, used *int64, _ int16,
) {
	t.Helper()
	testutil.SeedNamespaceQuotaDigestPresenceV1(t, pool, testutil.NamespaceQuotaDigestRow{
		OrgID: orgID, ClusterUUID: clusterUUID, Namespace: "ns-a", QuotaName: "quota-a",
		ReportDate: day, StorageRequestHard: hard, StorageRequestUsed: used,
		UsedSemantics: 1, UsedInputMask: int16(libquota.UsedInputStorageRequest),
	})
}

func t7SeedClusterStorageDigest(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string,
	day time.Time, hard, used *int64, _ int16,
) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, pgfence.RequireActiveTx(ctx, tx))
	_, err = tx.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date,
			storage_request_hard, storage_request_used, namespaces,
			used_semantics, used_input_mask
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, 'ns-a', 1, $7)
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name, report_date)
		DO UPDATE SET
			storage_request_hard = EXCLUDED.storage_request_hard,
			storage_request_used = EXCLUDED.storage_request_used,
			used_semantics = 1,
			used_input_mask = EXCLUDED.used_input_mask`,
		orgID, clusterUUID, name, day, hard, used, int16(libquota.UsedInputStorageRequest))
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
}

func t7NamespaceCurrentState(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace string,
) (int16, *int64, string, string) {
	t.Helper()
	var semantics int16
	var cents *int64
	var recType, risk string
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT used_semantics, estimated_savings_cents, recommendation_type, risk_level
		FROM quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace=$3 AND quota_name=$4`,
		orgID, clusterUUID, namespace, "quota-a",
	).Scan(&semantics, &cents, &recType, &risk))
	return semantics, cents, recType, risk
}

func t7ClusterCurrentState(
	t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, name string,
) (int16, *int64, string) {
	t.Helper()
	var semantics int16
	var cents *int64
	var recType string
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT used_semantics, estimated_savings_cents, recommendation_type
		FROM cluster_quota_recommendation_sets
		WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name=$3`,
		orgID, clusterUUID, name,
	).Scan(&semantics, &cents, &recType))
	return semantics, cents, recType
}

func TestQuotaReconcileCostOutcomeMatrix(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	asOf := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	t.Run("usable rates price eligible rows", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(t7CostJSON(`{"storage_gb_request_per_month":{"infrastructure":0,"supplementary":10000000}}`)))
		}))
		t.Cleanup(srv.Close)
		t7SetCostConfig(t, true, srv.URL)
		orgID, clusterUUID := "org-t7-cost-usable", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
		t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day,
			t4Int64(100<<30), t4Int64(10<<30), 1)

		dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf})
		require.NoError(t, err)
		applied, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: t7ReviewedPlan(dry),
		})
		require.NoError(t, err)
		require.Equal(t, ReconcileTargetStatusCommitted, applied.Targets[0].Status)
		semantics, cents, _, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
		assert.Equal(t, int16(1), semantics)
		require.NotNil(t, cents)
		assert.Positive(t, *cents)
		assert.NotEqual(t, int64(1234), *cents)
		assert.Equal(t, int32(2), atomic.LoadInt32(&calls), "review and apply both revalidate rates")
	})

	t.Run("valid empty model prices eligible rows at zero", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(t7CostJSON("")))
		}))
		t.Cleanup(srv.Close)
		t7SetCostConfig(t, true, srv.URL)
		orgID, clusterUUID := "org-t7-cost-empty", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
		t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day, t4Int64(1000), t4Int64(100), 1)

		dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf})
		require.NoError(t, err)
		applied, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: t7ReviewedPlan(dry),
		})
		require.NoError(t, err)
		require.Equal(t, ReconcileTargetStatusCommitted, applied.Targets[0].Status)
		semantics, cents, _, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
		assert.Equal(t, int16(1), semantics)
		if cents != nil {
			assert.Zero(t, *cents)
		}
	})

	for _, tc := range []struct {
		name    string
		enabled bool
		url     string
	}{
		{name: "disabled", enabled: false, url: "http://127.0.0.1:1/unreachable"},
		{name: "unconfigured", enabled: true, url: ""},
	} {
		t.Run(tc.name+" preserves existing savings without a request", func(t *testing.T) {
			t7SetCostConfig(t, tc.enabled, tc.url)
			orgID, clusterUUID := "org-t7-cost-"+tc.name, uuid.NewString()
			t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
			t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day, t4Int64(1000), t4Int64(100), 1)

			dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf})
			require.NoError(t, err)
			applied, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
				OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: t7ReviewedPlan(dry),
			})
			require.NoError(t, err)
			require.Equal(t, ReconcileTargetStatusCommitted, applied.Targets[0].Status)
			semantics, cents, _, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
			assert.Equal(t, int16(1), semantics)
			require.NotNil(t, cents)
			assert.Equal(t, int64(1234), *cents)
		})
	}

	for _, tc := range []struct {
		name       string
		status     int
		body       string
		outcome    costdata.CostDataOutcome
		errMatch   error
		wantCalls  int32
		corruptURL bool
	}{
		{name: "404 customer", status: http.StatusNotFound, body: `{"error":"customer not found"}`, outcome: costdata.CostOutcomeNotFound, errMatch: costdata.ErrEffectiveRatesNotFound, wantCalls: 1},
		{name: "404 provider", status: http.StatusNotFound, body: `{"error":"provider not found"}`, outcome: costdata.CostOutcomeNotFound, errMatch: costdata.ErrEffectiveRatesNotFound, wantCalls: 1},
		{name: "http 500", status: http.StatusInternalServerError, body: `{"error":"boom"}`, outcome: costdata.CostOutcomeHTTPError, wantCalls: 1},
		{name: "invalid payload", status: http.StatusOK, body: `{"money_scale":"microcents","configured_rates":`, outcome: costdata.CostOutcomeInvalidPayload, wantCalls: 1},
		{name: "invalid config", corruptURL: true, outcome: costdata.CostOutcomeInvalidConfig},
	} {
		t.Run(tc.name+" aborts before writes", func(t *testing.T) {
			var calls int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&calls, 1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			url := srv.URL
			if tc.corruptURL {
				url = "://bad-url"
			}
			t7SetCostConfig(t, true, url)
			orgID, clusterUUID := "org-t7-cost-"+tc.name, uuid.NewString()
			t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
			t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day, t4Int64(1000), t4Int64(100), 1)

			_, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf})
			require.Error(t, err)
			assert.Equal(t, tc.outcome, costdata.CostDataOutcomeOf(err))
			if tc.errMatch != nil {
				assert.ErrorIs(t, err, tc.errMatch)
			}
			assert.Equal(t, tc.wantCalls, atomic.LoadInt32(&calls))
			semantics, cents, recType, risk := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
			assert.Equal(t, int16(0), semantics)
			require.NotNil(t, cents)
			assert.Equal(t, int64(1234), *cents)
			assert.Equal(t, "tighten", recType)
			assert.Equal(t, "low", risk)
		})
	}

	t.Run("transport error aborts before writes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close()
		t7SetCostConfig(t, true, url)
		orgID, clusterUUID := "org-t7-cost-transport", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
		t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day, t4Int64(1000), t4Int64(100), 1)

		_, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf})
		require.Error(t, err)
		assert.Equal(t, costdata.CostOutcomeTransportError, costdata.CostDataOutcomeOf(err))
		semantics, cents, _, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
		assert.Equal(t, int16(0), semantics)
		require.NotNil(t, cents)
		assert.Equal(t, int64(1234), *cents)
	})

	t.Run("empty and stale-only targets do not call Koku", func(t *testing.T) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)
		t7SetCostConfig(t, true, srv.URL)
		orgID, clusterUUID := "org-t7-cost-stale-only", uuid.NewString()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-stale", 900, 90)

		dry, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf})
		require.NoError(t, err)
		require.Len(t, dry.Targets, 1)
		assert.Equal(t, 1, dry.Targets[0].NamespaceRows)
		applied, err := ReconcileQuotaUsedPresence(ctx, pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf, Apply: true, Reviewed: t7ReviewedPlan(dry),
		})
		require.NoError(t, err)
		require.Equal(t, ReconcileTargetStatusCommitted, applied.Targets[0].Status)
		assert.Zero(t, atomic.LoadInt32(&calls))
		semantics, cents, recType, risk := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-stale")
		assert.Equal(t, int16(1), semantics)
		if cents != nil {
			assert.Zero(t, *cents)
		}
		assert.Equal(t, "unknown", recType)
		assert.Equal(t, "unknown", risk)
	})
}

func TestQuotaNormalRun404AbortsBothGrainsWithoutWrites(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	ctx := context.Background()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	for _, body := range []string{`{"error":"customer not found"}`, `{"error":"provider not found"}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(body))
		}))
		t7SetCostConfig(t, true, srv.URL)

		t.Run("namespace "+body, func(t *testing.T) {
			orgID, clusterUUID := "org-t7-normal-404-ns", uuid.NewString()
			t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
			t7SeedNamespaceStorageDigest(t, pool, orgID, clusterUUID, day, t4Int64(1000), t4Int64(100), 1)
			err := RunQuotaRecommendations(ctx, pool, orgID, clusterUUID)
			require.Error(t, err)
			assert.True(t, errors.Is(err, costdata.ErrEffectiveRatesNotFound))
			semantics, cents, recType, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
			assert.Equal(t, int16(0), semantics)
			require.NotNil(t, cents)
			assert.Equal(t, int64(1234), *cents)
			assert.Equal(t, "tighten", recType)
		})

		t.Run("cluster "+body, func(t *testing.T) {
			orgID, clusterUUID := "org-t7-normal-404-crq", uuid.NewString()
			t7InsertLegacyClusterCurrent(t, pool, orgID, clusterUUID, "team-a", 2000, 200)
			t7SeedClusterStorageDigest(t, pool, orgID, clusterUUID, "team-a", day, t4Int64(2000), t4Int64(200), 1)
			err := RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID)
			require.Error(t, err)
			assert.True(t, errors.Is(err, costdata.ErrEffectiveRatesNotFound))
			semantics, cents, recType := t7ClusterCurrentState(t, pool, orgID, clusterUUID, "team-a")
			assert.Equal(t, int16(0), semantics)
			require.NotNil(t, cents)
			assert.Equal(t, int64(4321), *cents)
			assert.Equal(t, "tighten", recType)
		})
		srv.Close()
	}
}
