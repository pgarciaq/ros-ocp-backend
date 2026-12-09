package api_test

import (
	"context"
	"encoding/json"
	"fmt"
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
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func vmHourlyApp() *echo.Echo {
	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.GET("/recommendations/openshift/vm/hourly-activity", api.GetVMHourlyActivity)
	return app
}

func seedVMHourlyData(t *testing.T, ctx context.Context) {
	t.Helper()
	seedVMHourlyFixtures(t, ctx)
	seedVMHourlyRowsAt(t, ctx, time.Now().UTC().AddDate(0, 0, -1))
}

// seedVMHourlyFixtures creates the tenant and cluster rows the hourly routes
// resolve their filter against.
func seedVMHourlyFixtures(t *testing.T, ctx context.Context) {
	t.Helper()
	pool := database.GetPool()

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'vm-hourly-cluster', 'src-vh', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)
}

// seedVMHourlyRowsAt inserts three hourly rows for test-vm at reportDate.
func seedVMHourlyRowsAt(t *testing.T, ctx context.Context, reportDate time.Time) {
	t.Helper()
	pool := database.GetPool()

	day := reportDate.UTC().Truncate(24 * time.Hour)
	testutil.EnsureMonthlyPartition(t, pool, "hourly_vm_digests", day)

	for hour := 0; hour < 3; hour++ {
		_, err := pool.Exec(ctx, `
			INSERT INTO hourly_vm_digests (org_id, cluster_uuid, namespace, vm_name, report_date, hour,
				cpu_usage_p95_mc, mem_usage_p95_kib, sample_count, disk_read_iops_p95, disk_write_iops_p95)
			VALUES ($1, $2::uuid, $3, 'test-vm', $4, $5, $6, $7, $8, $9, $10)`,
			testutil.TestOrgID, testutil.TestClusterUUID, testutil.TestNamespace, day, hour,
			150*(hour+1), 4096*(hour+1), 4, 50*(hour+1), 30*(hour+1),
		)
		require.NoError(t, err)
	}
}

func TestGetVMHourlyActivity_HappyPath(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	seedVMHourlyData(t, ctx)

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	url := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=%s&vm_name=test-vm&namespace=%s",
		testutil.TestClusterUUID, testutil.TestNamespace,
	)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp api.VMHourlyActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 3, resp.Meta.Count)
	assert.Equal(t, 14, resp.Meta.Days)
	assert.False(t, resp.Meta.Stale, "a series read from the anchored window is not stale")
	assert.Equal(t, time.Now().UTC().Truncate(24*time.Hour).Format("2006-01-02"), resp.Meta.WindowEnd)
	require.Len(t, resp.Data, 3)

	assert.Equal(t, 0, resp.Data[0].Hour)
	assert.Equal(t, 150, resp.Data[0].CPUUsageP95MC)
	assert.Equal(t, 4096, resp.Data[0].MemUsageP95KiB)
	assert.Equal(t, 4, resp.Data[0].SampleCount)
	assert.Equal(t, 50, resp.Data[0].DiskReadIOPSP95)
	assert.Equal(t, 30, resp.Data[0].DiskWriteIOPSP95)
	assert.NotEmpty(t, resp.Data[0].ReportDate)

	assert.Equal(t, 1, resp.Data[1].Hour)
	assert.Equal(t, 300, resp.Data[1].CPUUsageP95MC)

	assert.Equal(t, 2, resp.Data[2].Hour)
	assert.Equal(t, 450, resp.Data[2].CPUUsageP95MC)
}

func TestGetVMHourlyActivity_EmptyData(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'empty-vh-cluster', 'src-empty-vh', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	url := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=%s&vm_name=nonexistent&namespace=gone",
		testutil.TestClusterUUID,
	)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp api.VMHourlyActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 0, resp.Meta.Count)
	assert.Empty(t, resp.Data)
	assert.False(t, resp.Meta.Stale)
	assert.Nil(t, resp.Meta.LatestReportDate, "a VM with no hourly rows has no newest report_date to report")
	assert.NotEmpty(t, resp.Meta.WindowStart)
	assert.NotEmpty(t, resp.Meta.WindowEnd)
}

func TestGetVMHourlyActivity_MissingClusterUUID(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?vm_name=test-vm&namespace=ns", nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "error", body["status"])
	assert.Contains(t, body["message"], "cluster_uuid is required")
}

func TestGetVMHourlyActivity_MissingVMNameAndNamespace(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	url := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=%s",
		testutil.TestClusterUUID,
	)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "error", body["status"])
	assert.Contains(t, body["message"], "vm_name and namespace are required")
}

func TestGetVMHourlyActivity_CustomDays(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	seedVMHourlyData(t, ctx)

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	url := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=%s&vm_name=test-vm&namespace=%s&days=7",
		testutil.TestClusterUUID, testutil.TestNamespace,
	)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp api.VMHourlyActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 7, resp.Meta.Days)
	assert.Equal(t, 3, resp.Meta.Count)
}

func TestGetVMHourlyActivity_DaysCappedAtMax(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	seedVMHourlyData(t, ctx)

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	url := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=%s&vm_name=test-vm&namespace=%s&days=999",
		testutil.TestClusterUUID, testutil.TestNamespace,
	)
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp api.VMHourlyActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 90, resp.Meta.Days, "days should be capped at maxHourlyDays (90)")
}

func TestGetVMHourlyActivity_UnknownClusterReturnsEmpty(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'known-vh-cluster', 'src-known-vh', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	app := vmHourlyApp()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)

	url := "/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=99999999-9999-9999-9999-999999999999&vm_name=test-vm&namespace=ns"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)

	var resp api.VMHourlyActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	assert.Equal(t, 0, resp.Meta.Count, "unknown cluster should return empty data (RBAC filter)")
	assert.Empty(t, resp.Data)
}

// useVMHourlyPool installs the shared test pool as the handler's database.
func useVMHourlyPool(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })
}

// getVMHourly calls the route and returns the decoded body. It fails the test
// on any status but 200.
func getVMHourly(t *testing.T, app *echo.Echo, query string) api.VMHourlyActivityResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?"+query, nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp api.VMHourlyActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

func vmHourlyQuery(extra string) string {
	query := fmt.Sprintf("cluster_uuid=%s&vm_name=test-vm&namespace=%s",
		testutil.TestClusterUUID, testutil.TestNamespace)
	if extra != "" {
		query += "&" + extra
	}
	return query
}

// #1147: the window is anchored to wall-clock now, so a VM whose newest hourly
// row is 30 days old answered 200 with an empty series even though the rows were
// retained. The series must re-anchor to the VM's newest report_date at the same
// width and flag it, so the UI can caption the window instead of showing the
// empty state.
//
// Mutation: delete the re-anchor block in readHourlySeries — this test then sees
// count 0 and stale false.
func TestGetVMHourlyActivity_StaleWindowReanchorsToNewestReportDate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	useVMHourlyPool(t, pool)

	seedVMHourlyFixtures(t, ctx)
	newest := time.Now().UTC().AddDate(0, 0, -30).Truncate(24 * time.Hour)
	seedVMHourlyRowsAt(t, ctx, newest)

	resp := getVMHourly(t, vmHourlyApp(), vmHourlyQuery(""))

	newestDay := newest.Format("2006-01-02")
	assert.Equal(t, 3, resp.Meta.Count)
	assert.True(t, resp.Meta.Stale, "a window re-anchored to the newest report_date must report stale")
	assert.Equal(t, 14, resp.Meta.Days, "the re-anchored window keeps the requested width")
	assert.Equal(t, newestDay, resp.Meta.WindowEnd)
	require.NotNil(t, resp.Meta.LatestReportDate)
	assert.Equal(t, newestDay, *resp.Meta.LatestReportDate)
	require.NotEmpty(t, resp.Data)
	assert.Equal(t, newestDay, resp.Data[0].ReportDate)
}

// #1147: the heatmap ignored the selected term, so long_term's 30-day VM
// evidence window was shown as the last 14 days. A named term must widen the
// window to the term's lookback.
//
// Mutation: drop the term branch in resolveHourlyDays — days reverts to 14 and
// the 20-day-old rows fall out of the window.
func TestGetVMHourlyActivity_TermWidensWindowToTermLookback(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	useVMHourlyPool(t, pool)

	seedVMHourlyFixtures(t, ctx)
	// 20 days old: inside long_term's 30-day VM window, outside the 14-day default.
	seedVMHourlyRowsAt(t, ctx, time.Now().UTC().AddDate(0, 0, -20))
	seedVMHourlyRowsAt(t, ctx, time.Now().UTC().AddDate(0, 0, -3))
	// The resolver caches terms per org+type for 60s; another test may have
	// loaded them while a tenant override was present.
	engine.InvalidateTermCache(testutil.TestOrgID, "vm")

	resp := getVMHourly(t, vmHourlyApp(), vmHourlyQuery("term=long_term"))

	assert.Equal(t, 30, resp.Meta.Days, "long_term's VM evidence window is 30 days")
	assert.Equal(t, 6, resp.Meta.Count, "both days must be inside the term window")
	assert.False(t, resp.Meta.Stale)
}

// #1150: short_term is 7 days of VM evidence, but every term was floored at 14,
// so the heatmap drew twice the evidence the recommendation used — the same
// mismatch that showed "Last 24 hrs (24h)" over a week-wide dropdown label.
//
// Mutation: restore the 14-day floor in resolveHourlyDays — days reports 14 and
// the 10-day-old rows come back into the series.
func TestGetVMHourlyActivity_ShortTermFollowsTermLookback(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	useVMHourlyPool(t, pool)

	seedVMHourlyFixtures(t, ctx)
	// 10 days old: outside short_term's 7-day VM window, inside the old 14-day floor.
	seedVMHourlyRowsAt(t, ctx, time.Now().UTC().AddDate(0, 0, -10))
	seedVMHourlyRowsAt(t, ctx, time.Now().UTC().AddDate(0, 0, -3))
	engine.InvalidateTermCache(testutil.TestOrgID, "vm")

	resp := getVMHourly(t, vmHourlyApp(), vmHourlyQuery("term=short_term"))

	assert.Equal(t, 7, resp.Meta.Days, "short_term's 7-day VM lookback sets the width; no 14-day floor")
	assert.Equal(t, 3, resp.Meta.Count, "only the rows inside short_term's 7-day window belong to the series")
	assert.False(t, resp.Meta.Stale)
}

// An explicit days still wins over the term: the caller asked for a width, not
// for a term's evidence window.
//
// Mutation: let the term overwrite an explicit days — days becomes 30 here.
func TestGetVMHourlyActivity_ExplicitDaysBeatTerm(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	useVMHourlyPool(t, pool)

	seedVMHourlyFixtures(t, ctx)
	seedVMHourlyRowsAt(t, ctx, time.Now().UTC().AddDate(0, 0, -3))

	resp := getVMHourly(t, vmHourlyApp(), vmHourlyQuery("term=long_term&days=7"))

	assert.Equal(t, 7, resp.Meta.Days)
	assert.Equal(t, 3, resp.Meta.Count)
}

// An unknown term must be a 400 with the shared message, not a silent default:
// a caller that asks for a window the engine does not have would otherwise get
// a different window than it believes.
//
// Mutation: return ("", nil) for an unparsable term — this answers 200.
func TestGetVMHourlyActivity_UnknownTermIsRejected(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	useVMHourlyPool(t, pool)

	seedVMHourlyFixtures(t, ctx)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?"+vmHourlyQuery("term=quarterly"), nil)
	req.Header.Set("X-Rh-Identity", makeIdentityHeader(testutil.TestOrgID))
	rec := httptest.NewRecorder()
	vmHourlyApp().ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "error", body["status"])
	assert.Contains(t, body["message"], "invalid filter[term] value")
}
