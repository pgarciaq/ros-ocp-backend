package api_test

// #1039: the dashboard's KPI cards and trend lines were computed from the
// current page of at most 50 quality rows, so they moved when the user paged or
// re-sorted. GET /quality/summary aggregates the population the list pages
// through. These tests pin the population (fleet-weighted, filtered, RBAC
// scoped) and prove the numbers do not depend on pagination or ordering.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

type qualitySummaryFixture struct {
	app        *echo.Echo
	startDate  string
	endDate    string
	dayA, dayB time.Time
}

// seedQualitySummaryRows inserts four rows with deliberately distinct values
// across two UTC days, two projects and two engines. A page-scoped aggregate
// can reproduce only a subset of them, and no two expected KPI values collide
// (stability 0.7, adoption 2/3, OOM 3), so a wrong denominator or a single page
// cannot pass by coincidence.
func seedQualitySummaryRows(t *testing.T, pool *pgxpool.Pool) (time.Time, time.Time) {
	t.Helper()
	ctx := context.Background()

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'quality-summary-cluster', 'src-quality-summary', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	now := time.Now().UTC()
	dayB := now.Truncate(time.Second)
	dayA := time.Date(now.Year(), now.Month(), now.Day(), 12, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	ensureQualityPartitions(t, ctx, pool, dayA, dayB)

	rows := []struct {
		measuredAt time.Time
		namespace  string
		container  string
		engine     string
		stability  *float64
		adopted    bool
		oom        int64
	}{
		{dayA, "ns-alpha", "ctr-a1", "cost", floatPtr(1.0), true, 2},
		{dayA, "ns-beta", "ctr-a2", "cost", floatPtr(0.7), false, 1},
		{dayB, "ns-alpha", "ctr-b1", "cost", floatPtr(0.4), true, 0},
		{dayB, "ns-beta", "ctr-b2", "performance", nil, false, 4},
	}
	for _, row := range rows {
		_, err = pool.Exec(ctx, `INSERT INTO recommendation_quality
			(measured_at, org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			 engine, stability_pct, adoption_detected, oom_events_after_rec, recommendation_age_hours)
			VALUES ($1, $2, $3::uuid, $4, 'wl-'||$5, 'deployment', $5, $6, $7, $8, $9, 24)`,
			row.measuredAt, testutil.TestOrgID, testutil.TestClusterUUID, row.namespace, row.container,
			row.engine, row.stability, row.adopted, row.oom)
		require.NoError(t, err)
	}

	return dayA, dayB
}

func floatPtr(v float64) *float64 { return &v }

func setupQualitySummaryTest(t *testing.T) qualitySummaryFixture {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	dayA, dayB := seedQualitySummaryRows(t, pool)

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/quality/summary", api.GetRecommendationQualitySummary)

	return qualitySummaryFixture{
		app:       app,
		startDate: dayA.Format("2006-01-02"),
		endDate:   dayB.Format("2006-01-02"),
		dayA:      dayA,
		dayB:      dayB,
	}
}

func (f qualitySummaryFixture) get(t *testing.T, query string) model.QualitySummary {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/quality/summary"+query, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	f.app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var summary model.QualitySummary
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &summary))
	return summary
}

func (f qualitySummaryFixture) dateRange() string {
	return "?start_date=" + f.startDate + "&end_date=" + f.endDate
}

func TestGetRecommendationQualitySummary_Integration(t *testing.T) {
	f := setupQualitySummaryTest(t)

	t.Run("aggregates the whole period, not a page", func(t *testing.T) {
		summary := f.get(t, f.dateRange())

		// cost rows: 1.0@A, 0.7@A, 0.4@B -> mean 0.7; 2 of 3 adopted; OOM 2+1+0.
		assert.Equal(t, int64(3), summary.RecommendationCount)
		require.NotNil(t, summary.StabilityPct)
		assert.InDelta(t, 0.7, *summary.StabilityPct, 0.0001)
		require.NotNil(t, summary.AdoptionPct)
		assert.InDelta(t, 2.0/3.0, *summary.AdoptionPct, 0.0001)
		assert.Equal(t, int64(3), summary.OOMEventsTotal)
	})

	t.Run("pagination and ordering do not change the numbers", func(t *testing.T) {
		whole := f.get(t, f.dateRange())

		// The exact params the list uses to select page two, sorted the other way:
		// the summary must ignore every one of them (#1039).
		pageTwo := f.get(t, f.dateRange()+"&limit=2&offset=2&order_by=stability&order_how=asc")
		pageOne := f.get(t, f.dateRange()+"&limit=2&offset=0&order_by=measured_at&order_how=desc")

		assert.Equal(t, whole, pageTwo, "summary changed when the requested page changed")
		assert.Equal(t, whole, pageOne, "summary changed when the requested page changed")
	})

	t.Run("filter project narrows the population", func(t *testing.T) {
		summary := f.get(t, f.dateRange()+"&filter%5Bproject%5D=ns-alpha")

		assert.Equal(t, int64(2), summary.RecommendationCount)
		require.NotNil(t, summary.StabilityPct)
		assert.InDelta(t, 0.7, *summary.StabilityPct, 0.0001)
		require.NotNil(t, summary.AdoptionPct)
		assert.InDelta(t, 1.0, *summary.AdoptionPct, 0.0001)
		assert.Equal(t, int64(2), summary.OOMEventsTotal)
	})

	t.Run("cluster filter narrows the population", func(t *testing.T) {
		// The seeded rows live on the fixture cluster; an alias nobody has must
		// produce an empty aggregate, which proves the filter reaches the query
		// rather than being dropped for the summary path.
		matching := f.get(t, f.dateRange()+"&filter%5Bcluster%5D=quality-summary-cluster")
		assert.Equal(t, int64(3), matching.RecommendationCount)

		other := f.get(t, f.dateRange()+"&filter%5Bcluster%5D=no-such-cluster")
		assert.Equal(t, int64(0), other.RecommendationCount)
		assert.Nil(t, other.AdoptionPct)
		assert.Empty(t, other.Buckets)
	})

	t.Run("engine defaults to cost and the filter switches it", func(t *testing.T) {
		cost := f.get(t, f.dateRange())
		require.NotNil(t, cost.AdoptionPct)

		performance := f.get(t, f.dateRange()+"&filter%5Bengine%5D=performance")
		assert.Equal(t, int64(1), performance.RecommendationCount)
		assert.Nil(t, performance.StabilityPct, "the only performance row has no stability score")
		require.NotNil(t, performance.AdoptionPct)
		assert.InDelta(t, 0.0, *performance.AdoptionPct, 0.0001)
		assert.Equal(t, int64(4), performance.OOMEventsTotal)
	})

	t.Run("buckets describe the same population, one entry per UTC day", func(t *testing.T) {
		summary := f.get(t, f.dateRange())

		require.Len(t, summary.Buckets, 2, "one bucket per populated day")
		assert.Equal(t, f.dayA.Format("2006-01-02"), summary.Buckets[0].Date)
		assert.Equal(t, f.dayB.Format("2006-01-02"), summary.Buckets[1].Date)

		var bucketRows, bucketOOM int64
		for _, bucket := range summary.Buckets {
			bucketRows += bucket.RecommendationCount
			bucketOOM += bucket.OOMEventsTotal
		}
		assert.Equal(t, summary.RecommendationCount, bucketRows, "bucket rows must sum to the population")
		assert.Equal(t, summary.OOMEventsTotal, bucketOOM, "bucket OOM totals must sum to the population")

		assert.Equal(t, int64(2), summary.Buckets[0].RecommendationCount)
		require.NotNil(t, summary.Buckets[0].StabilityPct)
		assert.InDelta(t, 0.85, *summary.Buckets[0].StabilityPct, 0.0001)
		require.NotNil(t, summary.Buckets[1].StabilityPct)
		assert.InDelta(t, 0.4, *summary.Buckets[1].StabilityPct, 0.0001)
	})

	t.Run("empty population is zero rows and null rates, not a page of zeros", func(t *testing.T) {
		farFuture := time.Now().AddDate(1, 0, 0).Format("2006-01-02")
		summary := f.get(t, "?start_date="+farFuture)

		assert.Equal(t, int64(0), summary.RecommendationCount)
		assert.Nil(t, summary.StabilityPct)
		assert.Nil(t, summary.AdoptionPct)
		assert.Equal(t, int64(0), summary.OOMEventsTotal)
		require.NotNil(t, summary.Buckets, "buckets is an empty array, not null")
		assert.Empty(t, summary.Buckets)
	})

	t.Run("invalid engine and missing identity are rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/quality/summary?filter%5Bengine%5D=bogus", nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
		rec := httptest.NewRecorder()
		f.app.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code)

		req = httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/quality/summary", nil)
		rec = httptest.NewRecorder()
		f.app.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})
}

// TestGetRecommendationQualitySummary_RBACScope proves the summary applies the
// same scope as the list: the numbers a project-scoped identity sees are its
// own rows, not the org's (#1039).
func TestGetRecommendationQualitySummary_RBACScope(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	t.Cleanup(func() { database.DB = nil })

	t.Setenv("RBAC_ENABLE", "true")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)

	seedQualitySummaryRows(t, pool)

	queryParams := map[string]interface{}{"q.engine = ?": "cost"}
	projectScoped, err := model.GetRecommendationQualitySummary(testutil.TestOrgID, queryParams, map[string][]string{
		"openshift.project": {"ns-beta"},
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), projectScoped.RecommendationCount, "only the ns-beta cost row is in scope")
	assert.Equal(t, int64(1), projectScoped.OOMEventsTotal)
	require.Len(t, projectScoped.Buckets, 1)

	orgWide, err := model.GetRecommendationQualitySummary(testutil.TestOrgID, queryParams, map[string][]string{
		"openshift.cluster": {"*"},
		"openshift.project": {"*"},
	})
	require.NoError(t, err)
	assert.Equal(t, int64(3), orgWide.RecommendationCount)

	// Node-only grants name no namespace, so the container-grain summary is
	// denied rather than widened (same rule as the list).
	denied, err := model.GetRecommendationQualitySummary(testutil.TestOrgID, queryParams, map[string][]string{
		"openshift.node": {"node-a"},
	})
	require.NoError(t, err)
	assert.Equal(t, int64(0), denied.RecommendationCount)
	assert.Equal(t, int64(0), denied.OOMEventsTotal)
}
