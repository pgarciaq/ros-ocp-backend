package api_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

func setupContractTestApp(t *testing.T) (*echo.Echo, string, context.Context) {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() {
		database.DB = nil
		database.Pool = nil
	})

	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES (1, $1) ON CONFLICT DO NOTHING`, testutil.TestOrgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'contract-cluster', 'src-1', now()) ON CONFLICT DO NOTHING`, testutil.TestClusterUUID)
	require.NoError(t, err)

	start := testutil.RecentStart()
	testutil.SeedDigestSeriesFrom(t, pool, start, 7, 200, 10, 524288, 1024)
	end := start.AddDate(0, 0, 6)
	recs, err := engine.RecommendAllWorkloads(ctx, pool, testutil.TestOrgID, testutil.TestClusterUUID, start, end, engine.OOMConfig{})
	require.NoError(t, err)
	require.NotEmpty(t, recs)
	require.NoError(t, engine.WriteRecommendationsAndRefreshOrg(ctx, pool, recs))

	engine.EnsureHistoryPartitions(ctx, pool)
	require.NoError(t, engine.WriteRecommendationHistory(ctx, pool, recs, ""))

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	api.RegisterV1RoutesForTest(v1, nil)

	return app, makeIdentityHeader(testutil.TestOrgID), ctx
}

func seedContractIdleStates(t *testing.T, ctx context.Context) {
	t.Helper()
	pool := database.Pool
	require.NotNil(t, pool)

	_, err := pool.Exec(ctx, `
		UPDATE recommendation_sets SET
			idle_state = 'zombie',
			idle_since = now() - interval '15 days',
			idle_duration_days = 15,
			estimated_waste_cents = 500000,
			peak_cpu_millicores = 1,
			peak_memory_bytes = 1048576
		WHERE org_id = $1 AND cluster_uuid = $2 AND container_name = $3`,
		testutil.TestOrgID, testutil.TestClusterUUID, testutil.TestContainer)
	require.NoError(t, err)

	tag, err := pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			term, engine, stale, notification_codes, estimated_savings_cents,
			idle_state, idle_since, idle_duration_days, estimated_waste_cents, updated_at,
			rec_cpu_request_millicores, rec_cpu_limit_millicores,
			rec_memory_request_kib, rec_memory_limit_kib,
			current_cpu_request_millicores, current_cpu_limit_millicores,
			current_memory_request_kib, current_memory_limit_kib
		)
		SELECT org_id, cluster_uuid, namespace, workload, workload_type, 'idle-sidecar',
			term, engine, stale, notification_codes, estimated_savings_cents,
			'idle', now() - interval '10 days', 10, 250000, now(),
			rec_cpu_request_millicores, rec_cpu_limit_millicores,
			rec_memory_request_kib, rec_memory_limit_kib,
			current_cpu_request_millicores, current_cpu_limit_millicores,
			current_memory_request_kib, current_memory_limit_kib
		FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND container_name = $3
			AND term = 'medium' AND engine = 'cost'
		ON CONFLICT DO NOTHING`,
		testutil.TestOrgID, testutil.TestClusterUUID, testutil.TestContainer)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected(), "expected idle-sidecar recommendation row")

	require.NoError(t, model.RefreshOrgContainerKeys(ctx, pool, testutil.TestOrgID))

	var keyCount int64
	err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM org_container_keys WHERE org_id = $1`, testutil.TestOrgID).Scan(&keyCount)
	require.NoError(t, err)
	require.Equal(t, int64(2), keyCount, "expected main and idle-sidecar in org_container_keys")
}

func contractGET(t *testing.T, app *echo.Echo, identityHeader, path string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	var body map[string]interface{}
	if rec.Code == http.StatusOK && rec.Header().Get(echo.HeaderContentType) != "text/csv" {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	}
	return rec.Code, body
}

func contractGETRaw(t *testing.T, app *echo.Echo, identityHeader, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func contractGETWithQuery(t *testing.T, app *echo.Echo, identityHeader, path string, query map[string]string) (int, map[string]interface{}) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	q := req.URL.Query()
	for k, v := range query {
		q.Set(k, v)
	}
	req.URL.RawQuery = q.Encode()
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	var body map[string]interface{}
	if rec.Code == http.StatusOK && rec.Header().Get(echo.HeaderContentType) != "text/csv" {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	}
	return rec.Code, body
}

func assertMoneyAmountShape(t *testing.T, raw interface{}) {
	t.Helper()
	obj, ok := raw.(map[string]interface{})
	require.True(t, ok, "expected savings object map")
	assert.Equal(t, "USD", obj["units"])
	value, ok := obj["value"].(string)
	require.True(t, ok)
	assert.Regexp(t, `^\d+\.\d{2}$`, value)
}

func assertIdleRecommendationShape(t *testing.T, raw interface{}) {
	t.Helper()
	rec, ok := raw.(map[string]interface{})
	require.True(t, ok)
	for _, key := range []string{"action", "confidence", "reason"} {
		assert.NotEmpty(t, rec[key], "idle_recommendation.%s", key)
	}
}

func TestContractResponseShape_ContainerList(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift?limit=5&offset=0", nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))

	meta, ok := body["meta"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "USD", meta["currency"])
	assert.Equal(t, float64(5), meta["limit"])
	if offset, ok := meta["offset"]; ok {
		assert.Equal(t, float64(0), offset)
	}
	count, ok := meta["count"].(float64)
	require.True(t, ok)
	assert.Greater(t, count, float64(0))

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)

	item, ok := data[0].(map[string]interface{})
	require.True(t, ok)

	assert.NotEmpty(t, item["cluster_uuid"])
	assert.NotEmpty(t, item["cluster_alias"])
	assert.NotEmpty(t, item["project"])
	assert.NotEmpty(t, item["workload"])
	assert.NotEmpty(t, item["workload_type"])
	assert.NotEmpty(t, item["container"])

	lastReported, ok := item["last_reported"].(string)
	require.True(t, ok)
	assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T`, lastReported)

	recs, ok := item["recommendations"].(map[string]interface{})
	require.True(t, ok)
	_, hasCurrent := recs["current"]
	assert.True(t, hasCurrent)

	terms, ok := recs["recommendation_terms"].(map[string]interface{})
	require.True(t, ok)
	for _, termKey := range []string{"short_term", "medium_term", "long_term"} {
		term, ok := terms[termKey].(map[string]interface{})
		if !ok {
			continue
		}
		engines, ok := term["recommendation_engines"].(map[string]interface{})
		require.True(t, ok)
		cost, ok := engines["cost"].(map[string]interface{})
		if ok {
			_, hasConfig := cost["config"]
			assert.True(t, hasConfig)
		}
	}
}

func TestContractResponseShape_Savings(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)

	_, err := database.Pool.Exec(ctx, `
		INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine, stale, notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2, 'ns1', 'w1', 'Deployment', 'c1', 'medium', 'cost', false, '{}', 123456, now())
		ON CONFLICT DO NOTHING`, testutil.TestOrgID, testutil.TestClusterUUID)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/savings-summary", nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))

	savings, ok := body["estimated_monthly_savings"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "USD", savings["units"])
	value, ok := savings["value"].(string)
	require.True(t, ok)
	assert.Regexp(t, `^-?\d+\.\d{2}$`, value)
}

func TestContractResponseShape_History(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/history?limit=1", nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)

	row, ok := data[0].(map[string]interface{})
	require.True(t, ok)

	savings, ok := row["estimated_monthly_savings"].(map[string]interface{})
	if ok {
		assert.Equal(t, "USD", savings["units"])
		value, ok := savings["value"].(string)
		require.True(t, ok)
		assert.Regexp(t, `^-?\d+\.\d{2}$`, value)
	}
}

func TestContractQueryParams_FlatSyntax(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	url := "/api/cost-management/v1/recommendations/openshift?" +
		"project=" + testutil.TestNamespace +
		"&cluster=contract-cluster" +
		"&order_by=last_reported&order_how=desc&limit=10"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	for _, raw := range data {
		item := raw.(map[string]interface{})
		assert.Equal(t, testutil.TestNamespace, item["project"])
	}
}

func TestContractQueryParams_BracketSyntax(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	url := "/api/cost-management/v1/recommendations/openshift?" +
		"filter%5Bproject%5D=" + testutil.TestNamespace +
		"&filter%5Bcluster%5D=contract-cluster" +
		"&order_by%5Blast_reported%5D=desc&limit=10"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var body map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	for _, raw := range data {
		item := raw.(map[string]interface{})
		assert.Equal(t, testutil.TestNamespace, item["project"])
	}
}

func TestContractIdleDetection_ContainerListIdleStateDefault(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	code, body := contractGET(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift?limit=5")
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)
	for _, raw := range data {
		item := raw.(map[string]interface{})
		idleState, ok := item["idle_state"].(string)
		require.True(t, ok, "idle_state must be present")
		assert.Equal(t, "active", idleState)
	}
}

func TestContractIdleDetection_NonActiveIncludesIdleFields(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	code, body := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift?filter%5Bidle_state%5D=zombie&limit=10")
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)

	item := data[0].(map[string]interface{})
	assert.Equal(t, "zombie", item["idle_state"])
	assert.NotEmpty(t, item["idle_since"])
	assert.NotNil(t, item["idle_duration_days"])
	assertIdleRecommendationShape(t, item["idle_recommendation"])
	assertMoneyAmountShape(t, item["estimated_monthly_waste"])
}

func TestContractIdleDetection_ActiveOmitsWasteAndRecommendation(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	code, body := contractGET(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift?limit=20")
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	var activeItem map[string]interface{}
	for _, raw := range data {
		item := raw.(map[string]interface{})
		if item["idle_state"] == "active" {
			activeItem = item
			break
		}
	}
	require.NotNil(t, activeItem)
	_, hasWaste := activeItem["estimated_monthly_waste"]
	_, hasRec := activeItem["idle_recommendation"]
	assert.False(t, hasWaste)
	assert.False(t, hasRec)
}

func TestContractIdleDetection_IdleRecommendationShape(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	code, body := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift?filter%5Bidle_state%5D=idle&limit=5")
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)
	assertIdleRecommendationShape(t, data[0].(map[string]interface{})["idle_recommendation"])
}

func TestContractIdleDetection_FilterZombieOnly(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	code, body := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift?filter%5Bidle_state%5D=zombie&limit=50")
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)
	for _, raw := range data {
		assert.Equal(t, "zombie", raw.(map[string]interface{})["idle_state"])
	}
}

func TestContractIdleDetection_FilterZombieAndIdle(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	code, body := contractGETWithQuery(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift",
		map[string]string{"filter[idle_state]": "zombie,idle", "limit": "50"})
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.GreaterOrEqual(t, len(data), 2)
	states := make(map[string]struct{})
	for _, raw := range data {
		states[raw.(map[string]interface{})["idle_state"].(string)] = struct{}{}
	}
	assert.Contains(t, states, "zombie")
	assert.Contains(t, states, "idle")
	assert.NotContains(t, states, "active")
}

func TestContractIdleDetection_SavingsSummaryGroupByIdleState(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	code, body := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift/savings-summary?group_by%5Bidle_state%5D=*")
	require.Equal(t, http.StatusOK, code)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)

	row := data[0].(map[string]interface{})
	assert.NotEmpty(t, row["idle_state"])
	assert.NotNil(t, row["container_count"])
	assertMoneyAmountShape(t, row["estimated_monthly_waste"])

	meta, ok := body["meta"].(map[string]interface{})
	require.True(t, ok)
	assert.NotNil(t, meta["count"])
}

// TestContractIdleDetection_SavingsSummaryGroupedCSV is #1222: the grouped
// savings shapes answer CSV instead of refusing the pair. Before this the route
// answered 400 for format=csv + group_by — the only grouped surface that
// refused, while its six neighbours silently served JSON.
func TestContractIdleDetection_SavingsSummaryGroupedCSV(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	rec := contractGETRaw(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift/savings-summary?group_by%5Bidle_state%5D=*&format=csv")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(records), 2, "header + at least one idle state")
	assert.Equal(t, []string{
		"idle_state", "estimated_monthly_waste_value", "estimated_monthly_waste_units",
		"container_count",
	}, records[0])

	states := map[string]bool{}
	for _, row := range records[1:] {
		states[row[0]] = true
	}
	assert.Contains(t, states, "zombie")
	assert.Contains(t, states, "idle")
}

func TestContractIdleDetection_CSVExportIdleColumns(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	seedContractIdleStates(t, ctx)

	rec := contractGETRaw(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift?format=csv&limit=10")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get(echo.HeaderContentType), "text/csv")

	reader := csv.NewReader(strings.NewReader(rec.Body.String()))
	records, err := reader.ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, records)

	// Pinned literally, not via api.NativeCSVHeader: comparing against the
	// variable the writer emits changes both sides at once, so a renamed column
	// passed (#1061). Renaming a column is now a deliberate contract change.
	assert.Equal(t, []string{
		"cluster_uuid",
		"cluster_alias",
		"container",
		"project",
		"workload",
		"workload_type",
		"last_reported",
		"source_id",
		"pod_count_min",
		"pod_count_max",
		"pod_count_avg",
		"estimated_monthly_savings",
		"cpu_savings",
		"memory_savings",
		"estimated_monthly_waste",
		"estimated_monthly_waste_currency",
		"currency",
		"idle_state",
		"idle_since",
		"idle_duration_days",
		"peak_cpu_millicores",
		"peak_memory_bytes",
		"recommendation_term",
		"recommendation_engine",
		"rec_cpu_request_millicores",
		"rec_cpu_limit_millicores",
		"rec_memory_request_kib",
		"rec_memory_limit_kib",
		"current_cpu_request_millicores",
		"current_cpu_limit_millicores",
		"current_memory_request_kib",
		"current_memory_limit_kib",
		"variation_cpu_request_pct",
		"variation_cpu_limit_pct",
		"variation_memory_request_pct",
		"variation_memory_limit_pct",
		"confidence_level",
		"notification_codes",
	}, records[0], "container CSV header is a published contract; renaming a column needs a deliberate change here")

	required := []string{
		"idle_state",
		"idle_since",
		"idle_duration_days",
		"estimated_monthly_waste",
		"estimated_monthly_waste_currency",
	}
	for _, col := range required {
		assert.Contains(t, records[0], col, "CSV header missing %s", col)
	}
}

// TestContractResponseShape_ContainerListDirect pins the /container path to
// the plain GetRecommendationSetList handler (migration 000041 changed
// recommendation_sets.cluster_uuid TEXT→UUID, breaking its COALESCE with
// the text cluster_alias — every /container call 503'd while the bare
// fallback path stayed green and masked it in CI).
func TestContractResponseShape_ContainerListDirect(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	code, body := contractGET(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container?limit=5")
	require.Equal(t, http.StatusOK, code, "direct /container path must serve, not 503: %v", body)

	data, ok := body["data"].([]interface{})
	require.True(t, ok)
	require.NotEmpty(t, data)
	item, ok := data[0].(map[string]interface{})
	require.True(t, ok)
	// setupContractTestApp seeds a matching clusters row, so this direct route
	// must surface its friendly alias; the missing-row UUID fallback is pinned
	// separately by the orphan branch in TestContractCompatListDisplayParity.
	assert.Equal(t, "contract-cluster", item["cluster_alias"])
	assert.NotEmpty(t, item["cluster_uuid"])
}

// TestContractResponseShape_ContainerDetailByID pins the /container detail
// path: GORM First() without explicit order falls back to an `id` primary
// key convention the table doesn't have (no id column — identity is
// container_id), 404ing every detail call. The id comes from any seeded
// row: engine-written recs carry NULL recommendations JSON (built at read
// time instead), so content-gating the fixture would test nothing.
func TestContractResponseShape_ContainerDetailByID(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	var id string
	require.NoError(t, database.Pool.QueryRow(
		context.Background(),
		`SELECT container_id FROM recommendation_sets LIMIT 1`,
	).Scan(&id))
	require.NotEmpty(t, id)

	code, body := contractGET(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container/"+id)
	require.Equal(t, http.StatusOK, code, "detail must serve content rows, not 404: %v", body)
	// Detail returns the rec object directly (no data envelope).
	raw := contractGETRaw(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container/"+id)
	var item map[string]interface{}
	require.NoError(t, json.Unmarshal(raw.Body.Bytes(), &item))
	assert.Equal(t, id, item["id"])
	assert.NotEmpty(t, item["container"])
}

// TestContractContainerDetailPinsCostEngine pins the legacy single-blob
// semantic: compat detail serves the cost-engine row. A container with only
// performance rows 404s (nothing legacy to serve); adding the cost row
// flips it to 200. Reverting the engine constraint returns 200 for the
// perf-only container — this test names that regression.
func TestContractContainerDetailPinsCostEngine(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	pool := database.Pool

	cid := pgrec.NativeContainerID(testutil.TestClusterUUID, "pin-ns", "pin-wl", "Deployment", "pin-c")
	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, container_id, term, engine, stale, notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2, 'pin-ns', 'pin-wl', 'Deployment', 'pin-c', $3, 'medium_term', 'performance', false, '{}', 0, now())`,
		testutil.TestOrgID, testutil.TestClusterUUID, cid)
	require.NoError(t, err)

	code, _ := contractGET(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container/"+cid)
	require.Equal(t, http.StatusNotFound, code, "perf-only container must 404 on compat detail")

	_, err = pool.Exec(ctx, `
		INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, container_id, term, engine, stale, notification_codes, estimated_savings_cents, updated_at)
		VALUES ($1, $2, 'pin-ns', 'pin-wl', 'Deployment', 'pin-c', $3, 'short_term', 'cost', false, '{}', 0, now())`,
		testutil.TestOrgID, testutil.TestClusterUUID, cid)
	require.NoError(t, err)

	code, _ = contractGET(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container/"+cid)
	require.Equal(t, http.StatusOK, code, "cost row present must serve 200")
}

// TestContractContainerListFiltersMatchDenormalized pins #596: compat list
// filters must hit denormalized recommendation_sets columns, not the dead
// workloads/clusters JOINs (workloads has zero rows and zero writers, so
// every filtered call returns 200-empty today). Each filter below must
// return the seeded rows.
func TestContractContainerListFiltersMatchDenormalized(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)
	// NOTE: the /container route is the compat list (what legacy koku-ui
	// calls); the bare path serves native and would mask this regression.
	base := "/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[offset]=0"

	for name, filter := range map[string]string{
		"project":       "filter[project]=" + testutil.TestNamespace,
		"workload":      "filter[workload]=" + testutil.TestWorkload,
		"workload_type": "filter[workload_type]=" + testutil.TestWorkloadType,
		"cluster":       "filter[cluster]=" + testutil.TestClusterUUID,
	} {
		code, resp := contractGET(t, app, identityHeader, base+"&"+filter)
		require.Equal(t, http.StatusOK, code, "%s filter must serve 200", name)
		data, _ := resp["data"].([]interface{})
		assert.NotEmpty(t, data, "%s filter must match seeded rows, not 200-empty", name)
	}
}

// TestContractCompatListDisplayParity pins the compat list display contract.
// #600 established denormalized fallbacks for every display field; #692
// superseded the alias rule with COALESCE(scalar subquery into clusters,
// cluster_uuid text): a seeded clusters row surfaces its friendly alias, an
// orphan cluster (no clusters row) falls back to the UUID text. The scalar
// subquery (not JOIN) survives clusters having no UNIQUE(org_id, cluster_uuid).
func TestContractCompatListDisplayParity(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)

	// Orphan cluster: a recommendation row whose UUID has no clusters row.
	// monitoring_end is 40 days old — ALWAYS before the first-of-current-month
	// default window start (40 > any month length), so this row is visible
	// ONLY through the test's explicit start_date/end_date params: the test
	// proves the explicit window does the work instead of relying on the
	// calendar-relative default (which, on the 1st of a month, also excludes
	// the engine fixture's latest row — RecentStart is now-7d at midnight).
	const orphanUUID = "77777777-7777-7777-7777-777777777777"
	pool := database.Pool
	require.NotNil(t, pool)
	_, err := pool.Exec(ctx, `INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, term, engine, stale, notification_codes, updated_at, container_id,
			monitoring_start_time, monitoring_end_time
		) VALUES ($1, $2::uuid, 'ns-a', 'orphan-deploy', 'Deployment', 'orphan-ctr',
			'short', 'cost', false, '{}', now(), $3,
			now() - interval '47 days', now() - interval '40 days')`,
		testutil.TestOrgID, orphanUUID,
		pgrec.NativeContainerID(orphanUUID, "ns-a", "orphan-deploy", "Deployment", "orphan-ctr"))
	require.NoError(t, err)

	// Explicit window, independent of the calendar-relative default
	// (first-of-month..now): covers the engine fixture (latest
	// monitoring_end = yesterday midnight) and the 40-day-old orphan on
	// every date. Without it, the 1st of any month excludes the engine
	// rows and the orphan is never visible at all.
	startDate := time.Now().UTC().AddDate(0, 0, -45).Format("2006-01-02")
	endDate := time.Now().UTC().Format("2006-01-02")

	for _, tc := range []struct {
		name      string
		container string
		wantAlias string
		rulesOut  string
	}{
		{
			name:      "aliased cluster",
			container: testutil.TestContainer,
			wantAlias: "contract-cluster",
			// Pre-fix (pre-#692) behavior ruled out: alias hardcoded to UUID
			// text, ignoring the clusters row the ingest path maintains.
			rulesOut: "losing #692 alias resolution — alias must come from the clusters row",
		},
		{
			name:      "orphan cluster",
			container: "orphan-ctr",
			wantAlias: orphanUUID,
			// Rules out the opposite regression: dropping the COALESCE
			// fallback would leave orphan aliases NULL/empty.
			rulesOut: "losing the UUID fallback — orphan with no clusters row must alias to its UUID text",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := contractGET(t, app, identityHeader,
				"/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[container]="+
					tc.container+"&start_date="+startDate+"&end_date="+endDate)
			require.Equal(t, http.StatusOK, code)
			data, _ := resp["data"].([]interface{})
			require.NotEmpty(t, data)
			matched := false
			for _, row := range data {
				item, _ := row.(map[string]interface{})
				if item["container"] != tc.container {
					continue
				}
				matched = true
				assert.Equal(t, tc.wantAlias, item["cluster_alias"], "%s", tc.rulesOut)
				// source_id stays '' (denormalized, linkage-free) — #600 remnant.
				assert.Equal(t, "", item["source_id"])
				assert.NotEmpty(t, item["last_reported"])
			}
			require.True(t, matched, "seeded container row must be present")
		})
	}

	// The aliased cluster's remaining display fields stay denormalized-stable (#600).
	code, resp := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[container]="+
			testutil.TestContainer+"&start_date="+startDate+"&end_date="+endDate)
	require.Equal(t, http.StatusOK, code)
	data, _ := resp["data"].([]interface{})
	require.NotEmpty(t, data)
	for _, row := range data {
		item, _ := row.(map[string]interface{})
		if item["container"] != testutil.TestContainer {
			continue
		}
		assert.Equal(t, testutil.TestNamespace, item["project"])
		assert.Equal(t, testutil.TestWorkload, item["workload"])
		assert.Equal(t, testutil.TestWorkloadType, item["workload_type"])
		assert.Equal(t, testutil.TestClusterUUID, item["cluster_uuid"])
	}
}

// TestContractCompatListOrderBy pins #600: sorted compat lists must resolve
// against denormalized columns (workloads./clusters. sort keys 503 once
// the JOINs are gone). Covers explicit keys plus the updated_at default.
func TestContractCompatListOrderBy(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)
	base := "/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10"

	for name, sort := range map[string]string{
		"default":  "",
		"project":  "&order_by[project]=asc",
		"cluster":  "&order_by[cluster]=desc",
		"workload": "&order_by[workload]=asc",
	} {
		code, resp := contractGET(t, app, identityHeader, base+sort)
		require.Equal(t, http.StatusOK, code, "%s sort must serve 200", name)
		data, _ := resp["data"].([]interface{})
		assert.NotEmpty(t, data, "%s sort must return rows", name)
	}
}

// TestContractCompatClusterAliasFilter pins #601: alias-form cluster
// filters must resolve via the populated clusters table (subquery), not
// the dead workloads linkage. Fixture cluster alias is 'contract-cluster'.
// Pure-alias include/exact match (were 200-empty); exclude-all is empty;
// mixed uuid+alias unions (OR).
func TestContractCompatClusterAliasFilter(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	pool := database.Pool
	// Second alias on the same uuid: proves exclude negates membership
	// (NOT IN) instead of pushing != inside (which multi-alias data voids).
	_, err := pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES (1, $1, 'contract-alias-2', 'src-1', now()) ON CONFLICT DO NOTHING`,
		testutil.TestClusterUUID)
	require.NoError(t, err)
	base := "/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10"

	for name, tc := range map[string]struct {
		filter string
		want   string // "rows" or "empty"
	}{
		"include":  {"filter[cluster]=contract-cluster", "rows"},
		"exact":    {"filter[exact:cluster]=contract-cluster", "rows"},
		"mixed":    {"filter[cluster]=" + testutil.TestClusterUUID + "&filter[cluster]=contract-cluster", "rows"},
		"mixed-or": {"filter[cluster]=contract-cluster&filter[cluster]=no-such-alias", "rows"},
		"exclude":  {"exclude[cluster]=contract-cluster", "empty"},
		// #973: exclude matches the alias case-insensitively, so a copied
		// alias in another case removes the same cluster instead of nothing.
		"exclude-uppercase": {"exclude[cluster]=CONTRACT-CLUSTER", "empty"},
	} {
		code, resp := contractGET(t, app, identityHeader, base+"&"+tc.filter)
		require.Equal(t, http.StatusOK, code, "%s must serve 200", name)
		data, _ := resp["data"].([]interface{})
		if tc.want == "rows" {
			assert.NotEmpty(t, data, "%s must match seeded rows", name)
		} else {
			assert.Empty(t, data, "%s must exclude all seeded rows", name)
		}
	}
}

// TestContractContainerDetailSynthesizesContent pins #599 Phase 3a: compat
// detail on native-written (blob-empty) rows serves synthesized content —
// short-term cost config with positive amounts — not hollow {}.
func TestContractContainerDetailSynthesizesContent(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	var id string
	require.NoError(t, database.Pool.QueryRow(
		context.Background(),
		`SELECT container_id FROM recommendation_sets LIMIT 1`,
	).Scan(&id))

	raw := contractGETRaw(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container/"+id)
	require.Equal(t, http.StatusOK, raw.Code)
	var item map[string]interface{}
	require.NoError(t, json.Unmarshal(raw.Body.Bytes(), &item))
	recs, _ := item["recommendations"].(map[string]interface{})
	require.NotNil(t, recs, "recommendations must be present")
	terms, _ := recs["recommendation_terms"].(map[string]interface{})
	require.NotNil(t, terms, "detail must synthesize recommendation_terms, not hollow {}")
	t.Logf("synthesized terms: %v", keysOfMap(terms))
	short, _ := terms["short_term"].(map[string]interface{})
	require.NotNil(t, short, "short_term must be present")
	engines, _ := short["recommendation_engines"].(map[string]interface{})
	require.NotNil(t, engines, "engines must be present")
	cost, _ := engines["cost"].(map[string]interface{})
	require.NotNil(t, cost, "cost engine must be present")
	cfg, _ := cost["config"].(map[string]interface{})
	cpu, _ := cfg["requests"].(map[string]interface{})["cpu"].(map[string]interface{})
	amount, _ := cpu["amount"].(float64)
	assert.Greater(t, amount, 0.0, "synthesized cpu request must be positive")
}

func keysOfMap(m map[string]interface{}) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// TestContractCompatListCollapsesToOneRowPerContainer pins #599 Phase 0:
// the compat list must serve one row per container (short/cost row
// carrying the full synthesized blob), with count == distinct containers.
// RED until Phase 3: native writes 6 rows per container (3 terms × 2
// engines) and compat currently serves all of them (legacy served 1).
func TestContractCompatListCollapsesToOneRowPerContainer(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	code, resp := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[container]="+testutil.TestContainer)
	require.Equal(t, http.StatusOK, code)
	data, _ := resp["data"].([]interface{})
	ids := map[string]int{}
	for _, row := range data {
		item, _ := row.(map[string]interface{})
		if item["container"] != testutil.TestContainer {
			continue
		}
		id, _ := item["id"].(string)
		ids[id]++
	}
	for id, n := range ids {
		assert.Equal(t, 1, n, "container %s must collapse to one row, got %d", id, n)
	}
	meta, _ := resp["meta"].(map[string]interface{})
	assert.Equal(t, float64(len(ids)), meta["count"],
		"count must equal distinct containers, not rows")
}

// TestContractCompatListCSVHasContentRows pins #607: compat CSV on native
// rows emits term×engine content rows from the synthesized blob (legacy
// expanded RecordLimitCSV*3*2 the same way). Pre-collapse the blob is
// hollow and CSV carries header only.
func TestContractCompatListCSVHasContentRows(t *testing.T) {
	app, identityHeader, _ := setupContractTestApp(t)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[container]="+testutil.TestContainer+"&format=csv", nil)
	req.Header.Set("X-Rh-Identity", identityHeader)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, testutil.TestContainer, "CSV must carry content rows, not header only")
}

// TestContractCompatIgnoresDeadLinkage drives #600: a recommendation_sets
// row pointed at a divergent workloads row must still serve denormalized
// values. Pre-fix the workloads branch wins (fails); post-fix the JOINs are
// gone (passes). Linkage never exists in prod — this is the removal proof.
func TestContractCompatIgnoresDeadLinkage(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	pool := database.Pool

	var clusterID int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT id FROM clusters WHERE cluster_uuid = $1`,
		testutil.TestClusterUUID).Scan(&clusterID))
	var workloadID int64
	_, err := pool.Exec(ctx, `
		INSERT INTO workloads (org_id, cluster_id, experiment_name, namespace, workload_type, workload_name, containers, metrics_upload_at)
		VALUES ($1, $2, 'exp-600', 'linked-ns', 'deployment', 'linked-wl', '{}', now())`,
		testutil.TestOrgID, clusterID)
	require.NoError(t, err)
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT id FROM workloads WHERE org_id = $1 AND namespace = 'linked-ns'`,
		testutil.TestOrgID).Scan(&workloadID))
	_, err = pool.Exec(ctx, `
		UPDATE recommendation_sets SET workload_id = $1
		WHERE org_id = $2 AND cluster_uuid = $3 AND container_name = $4`,
		workloadID, testutil.TestOrgID, testutil.TestClusterUUID, testutil.TestContainer)
	require.NoError(t, err)

	code, resp := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[container]="+testutil.TestContainer)
	require.Equal(t, http.StatusOK, code)
	data, _ := resp["data"].([]interface{})
	require.NotEmpty(t, data)
	for _, row := range data {
		item, _ := row.(map[string]interface{})
		if item["container"] != testutil.TestContainer {
			continue
		}
		assert.Equal(t, testutil.TestNamespace, item["project"],
			"denormalized namespace must win over dead linkage")
		assert.Equal(t, testutil.TestWorkload, item["workload"],
			"denormalized workload must win over dead linkage")
	}
}

// TestContractDetailIgnoresStoredPctsOnSynthesizedBlob pins #616: a native
// row (empty stored blob) carrying stray legacy *_pct columns must serve
// reader-recomputed percentages, not the stored marker. Pre-fix the pinned
// row's pcts trigger skipRequests and the 9999 marker is injected verbatim.
func TestContractDetailIgnoresStoredPctsOnSynthesizedBlob(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	pool := database.Pool

	cid := pgrec.NativeContainerID(testutil.TestClusterUUID, "pct-ns", "pct-wl", "Deployment", "pct-c")
	for _, te := range [][2]string{
		{"short", "cost"}, {"short", "performance"},
		{"medium", "cost"}, {"medium", "performance"},
		{"long", "cost"}, {"long", "performance"},
	} {
		cpuPct := `NULL`
		memPct := `NULL`
		if te[0] == "short" && te[1] == "cost" {
			cpuPct = `9999.0`
			memPct = `9999.0`
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, container_id, term, engine, stale, notification_codes, estimated_savings_cents, updated_at,
				rec_cpu_request_millicores, rec_memory_request_kib, current_cpu_request_millicores, current_memory_request_kib,
				cpu_variation_short_cost_pct, memory_variation_short_cost_pct)
			VALUES ($1, $2, 'pct-ns', 'pct-wl', 'Deployment', 'pct-c', $3, $4, $5, false, '{}', 0, now(),
				500, 524288, 1000, 1048576, `+cpuPct+`, `+memPct+`)`,
			testutil.TestOrgID, testutil.TestClusterUUID, cid, te[0], te[1])
		require.NoError(t, err)
	}

	raw := contractGETRaw(t, app, identityHeader, "/api/cost-management/v1/recommendations/openshift/container/"+cid)
	require.Equal(t, http.StatusOK, raw.Code)
	var item map[string]interface{}
	require.NoError(t, json.Unmarshal(raw.Body.Bytes(), &item))
	recs, _ := item["recommendations"].(map[string]interface{})
	terms, _ := recs["recommendation_terms"].(map[string]interface{})
	short, _ := terms["short_term"].(map[string]interface{})
	cost, _ := short["recommendation_engines"].(map[string]interface{})["cost"].(map[string]interface{})
	cpu, _ := cost["variation"].(map[string]interface{})["requests"].(map[string]interface{})["cpu"].(map[string]interface{})
	amount, _ := cpu["amount"].(float64)
	assert.InDelta(t, -50.0, amount, 1e-6, "synthesized blob must serve recomputed percent, not the stored 9999 marker")
	assert.Equal(t, "percent", cpu["format"])
}

// TestContractListIgnoresStoredPctsOnSynthesizedBlob pins #616 on the
// compat list path: same stray-pcts fixture, served through the collapsed
// list instead of detail.
func TestContractListIgnoresStoredPctsOnSynthesizedBlob(t *testing.T) {
	app, identityHeader, ctx := setupContractTestApp(t)
	pool := database.Pool

	cid := pgrec.NativeContainerID(testutil.TestClusterUUID, "pct-lns", "pct-lwl", "Deployment", "pct-lc")
	for _, te := range [][2]string{
		{"short", "cost"}, {"short", "performance"},
		{"medium", "cost"}, {"medium", "performance"},
		{"long", "cost"}, {"long", "performance"},
	} {
		cpuPct := `NULL`
		if te[0] == "short" && te[1] == "cost" {
			cpuPct = `9999.0`
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, container_id, term, engine, stale, notification_codes, estimated_savings_cents, updated_at,
				rec_cpu_request_millicores, rec_memory_request_kib, current_cpu_request_millicores, current_memory_request_kib,
				monitoring_start_time, monitoring_end_time,
				cpu_variation_short_cost_pct)
			VALUES ($1, $2, 'pct-lns', 'pct-lwl', 'Deployment', 'pct-lc', $3, $4, $5, false, '{}', 0, now(),
				500, 524288, 1000, 1048576, now() - interval '3 days', now() - interval '1 hour', `+cpuPct+`)`,
			testutil.TestOrgID, testutil.TestClusterUUID, cid, te[0], te[1])
		require.NoError(t, err)
	}

	code, resp := contractGET(t, app, identityHeader,
		"/api/cost-management/v1/recommendations/openshift/container?filter[limit]=10&filter[container]=pct-lc")
	require.Equal(t, http.StatusOK, code)
	data, _ := resp["data"].([]interface{})
	require.NotEmpty(t, data)
	var found bool
	for _, row := range data {
		item, _ := row.(map[string]interface{})
		if item["container"] != "pct-lc" {
			continue
		}
		found = true
		recs, _ := item["recommendations"].(map[string]interface{})
		terms, _ := recs["recommendation_terms"].(map[string]interface{})
		short, _ := terms["short_term"].(map[string]interface{})
		cost, _ := short["recommendation_engines"].(map[string]interface{})["cost"].(map[string]interface{})
		cpu, _ := cost["variation"].(map[string]interface{})["requests"].(map[string]interface{})["cpu"].(map[string]interface{})
		amount, _ := cpu["amount"].(float64)
		assert.InDelta(t, -50.0, amount, 1e-6, "list must serve recomputed percent, not the stored 9999 marker")
	}
	assert.True(t, found, "pct-marker container must surface in the list")
}
