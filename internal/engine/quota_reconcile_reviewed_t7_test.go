package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestQuotaReconcileReviewedPlanAcrossUTCMonth(t *testing.T) {
	_, pool := newQuotaUsedMigrationDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	day := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	asOf := time.Date(2026, 1, 31, 23, 59, 59, 0, time.UTC)

	seed := func(t *testing.T, orgID, clusterUUID string) {
		t.Helper()
		t7InsertLegacyNamespaceCurrent(t, pool, orgID, clusterUUID, "ns-a", 1000, 100)
		t4SeedNamespaceDigest(t, pool, orgID, clusterUUID, "ns-a", day, t4Int64(1000), t4Int64(100), 1)
		t7SeedContainerCPU(t, pool, orgID, clusterUUID)
	}
	requireUnchanged := func(t *testing.T, orgID, clusterUUID string) {
		t.Helper()
		semantics, cents, recType, risk := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
		assert.Equal(t, int16(0), semantics)
		require.NotNil(t, cents)
		assert.Equal(t, int64(1234), *cents)
		assert.Equal(t, "tighten", recType)
		assert.Equal(t, "low", risk)
	}

	t.Run("reviewed as-of pins cost dates and January hours", func(t *testing.T) {
		orgID, clusterUUID := "org-t7-month-pinned", uuid.NewString()
		seed(t, orgID, clusterUUID)

		type rateQuery struct{ start, end string }
		var mu sync.Mutex
		var queries []rateQuery
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			q := r.URL.Query()
			mu.Lock()
			queries = append(queries, rateQuery{start: q.Get("start_date"), end: q.Get("end_date")})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(t7CostJSON(
				`{"cpu_core_usage_per_hour":{"infrastructure":0,"supplementary":100000000}}`,
			)))
		}))
		t.Cleanup(srv.Close)
		t7SetCostConfig(t, true, srv.URL)

		dry, err := ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
		})
		require.NoError(t, err)
		require.Equal(t, asOf, dry.AsOf)
		require.Len(t, dry.Targets, 1)

		// The apply is validated against the January review even when the
		// caller reaches it after the UTC month boundary. Passing the reviewed
		// as-of explicitly is the production T10 contract; no wall clock may
		// change its cost dates, monthly hours, or hash.
		applied, err := ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: dry.AsOf,
			Apply: true, Reviewed: t7ReviewedPlan(dry),
		})
		require.NoError(t, err)
		require.Equal(t, ReconcileTargetStatusCommitted, applied.Targets[0].Status)
		assert.Equal(t, dry.Targets[0].ResultSHA256, applied.Targets[0].ResultSHA256)

		_, cents, _, _ := t7NamespaceCurrentState(t, pool, orgID, clusterUUID, "ns-a")
		require.NotNil(t, cents)
		// 890 freed millicores = 0.89 core; $1/core-hour for January's
		// 744 hours = $662.16 = 66,216 cents. February would be 59,808.
		assert.Equal(t, int64(66216), *cents)

		mu.Lock()
		defer mu.Unlock()
		require.Len(t, queries, 2)
		wantStart := asOf.AddDate(0, 0, -config.GetConfig().MaxLookbackDays).Format("2006-01-02")
		for _, query := range queries {
			assert.Equal(t, wantStart, query.start)
			assert.Equal(t, "2026-01-31", query.end)
		}
		assert.Equal(t, int32(2), calls.Load(), "strict apply must revalidate rates")
	})

	t.Run("changed rates reject the reviewed plan before mutation", func(t *testing.T) {
		orgID, clusterUUID := "org-t7-month-rates", uuid.NewString()
		seed(t, orgID, clusterUUID)

		var rate atomic.Int64
		rate.Store(100_000_000)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(t7CostJSON(fmt.Sprintf(
				`{"cpu_core_usage_per_hour":{"infrastructure":0,"supplementary":%d}}`, rate.Load(),
			))))
		}))
		t.Cleanup(srv.Close)
		t7SetCostConfig(t, true, srv.URL)

		dry, err := ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
		})
		require.NoError(t, err)
		rate.Store(200_000_000)
		_, err = ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
			OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
			Apply: true, Reviewed: t7ReviewedPlan(dry),
		})
		require.ErrorIs(t, err, ErrReconcileReviewedPlan)
		assert.GreaterOrEqual(t, calls.Load(), int32(2))
		requireUnchanged(t, orgID, clusterUUID)
	})

	t.Run("missing and mismatched as-of fail before mutation", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			mutate  func(*ReconcileOptions)
			wantErr error
		}{
			{
				name: "apply as-of missing",
				mutate: func(opts *ReconcileOptions) {
					opts.AsOf = time.Time{}
				},
				wantErr: ErrReconcileInvalidOptions,
			},
			{
				name: "reviewed as-of missing",
				mutate: func(opts *ReconcileOptions) {
					opts.Reviewed.AsOf = time.Time{}
				},
				wantErr: ErrReconcileReviewedPlan,
			},
			{
				name: "as-of mismatch",
				mutate: func(opts *ReconcileOptions) {
					opts.AsOf = opts.AsOf.Add(time.Hour)
				},
				wantErr: ErrReconcileReviewedPlan,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t4DisableSavings(t)
				orgID, clusterUUID := "org-t7-month-asof-"+tc.name, uuid.NewString()
				seed(t, orgID, clusterUUID)
				dry, err := ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
					OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
				})
				require.NoError(t, err)
				opts := ReconcileOptions{
					OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
					Apply: true, Reviewed: t7ReviewedPlan(dry),
				}
				tc.mutate(&opts)
				_, err = ReconcileQuotaUsedPresence(t.Context(), pool, opts)
				require.ErrorIs(t, err, tc.wantErr)
				requireUnchanged(t, orgID, clusterUUID)
			})
		}
	})

	t.Run("target count and hash mismatches fail before mutation", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*ReviewedReconcilePlan)
		}{
			{
				name: "target identity",
				mutate: func(plan *ReviewedReconcilePlan) {
					plan.Targets[0].ClusterUUID = uuid.NewString()
				},
			},
			{
				name: "output count",
				mutate: func(plan *ReviewedReconcilePlan) {
					plan.Targets[0].NamespaceRows++
				},
			},
			{
				name: "result hash",
				mutate: func(plan *ReviewedReconcilePlan) {
					plan.Targets[0].ResultSHA256 = "v1:deadbeef"
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t4DisableSavings(t)
				orgID, clusterUUID := "org-t7-month-plan-"+tc.name, uuid.NewString()
				seed(t, orgID, clusterUUID)
				dry, err := ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
					OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
				})
				require.NoError(t, err)
				reviewed := t7ReviewedPlan(dry)
				tc.mutate(reviewed)
				_, err = ReconcileQuotaUsedPresence(t.Context(), pool, ReconcileOptions{
					OrgID: orgID, ClusterUUID: clusterUUID, AsOf: asOf,
					Apply: true, Reviewed: reviewed,
				})
				require.ErrorIs(t, err, ErrReconcileReviewedPlan)
				requireUnchanged(t, orgID, clusterUUID)
			})
		}
	})

}
