package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// unsetSnapshotCostEnvForAPITest keeps the "unset rate" cases independent of the
// CI environment's rate lock.
func unsetSnapshotCostEnvForAPITest(t *testing.T) {
	t.Helper()
	const key = "ROS_SNAPSHOT_COST_PER_GIB_MONTH"
	prev, ok := os.LookupEnv(key)
	if !ok {
		return
	}
	require.NoError(t, os.Unsetenv(key))
	t.Cleanup(func() { _ = os.Setenv(key, prev) })
}

func setupSnapshotSettingsTestEcho(t *testing.T, orgID string) *echo.Echo {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool
	t.Cleanup(func() { database.Pool = nil })

	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("Identity", identity.XRHID{
				Identity: identity.Identity{OrgID: orgID},
			})
			c.Set("user.permissions", map[string][]string{"*": {}})
			return next(c)
		}
	})
	v1 := e.Group("/api/cost-management/v1")
	v1.GET("/recommendations/openshift/settings/snapshot", GetSnapshotSettings)
	v1.PUT("/recommendations/openshift/settings/snapshot", PutSnapshotSettings)
	v1.DELETE("/recommendations/openshift/settings/snapshot", DeleteSnapshotSettings)
	v1.DELETE("/recommendations/openshift/settings/snapshot/cost-rate", DeleteSnapshotCostRate)
	return e
}

func TestGetSnapshotSettings_ReturnsDefaults(t *testing.T) {
	orgID := "org-snapshot-settings-get-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, float64(snapshot.SnapshotSettingsDefaults.StaleDays), resp["stale_days"])
	assert.Equal(t, float64(snapshot.SnapshotSettingsDefaults.InventoryFreshHours), resp["inventory_fresh_hours"])
}

// TestGetSnapshotSettings_ReportsUnsetRateAsNull is the HTTP contract for
// #1092: with no tenant/env rate the payload carries a null value and the
// source that explains it, so a UI cannot mistake the compiled default for the
// rate snapshots are priced at.
func TestGetSnapshotSettings_ReportsUnsetRateAsNull(t *testing.T) {
	unsetSnapshotCostEnvForAPITest(t)
	orgID := "org-snapshot-settings-unset-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Contains(t, resp, "cost_per_gib_month_usd")
	assert.Nil(t, resp["cost_per_gib_month_usd"])
	assert.Equal(t, "unset", resp["cost_per_gib_month_usd_source"])
}

// TestPutSnapshotSettings_NullRateStaysUnset keeps the #1001 regression closed
// through the UI path: a client that echoes the GET payload back (null rate)
// must not materialize an explicit 0.05.
func TestPutSnapshotSettings_NullRateStaysUnset(t *testing.T) {
	unsetSnapshotCostEnvForAPITest(t)
	orgID := "org-snapshot-settings-null-put-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	putBody := bytes.NewReader([]byte(`{"cost_per_gib_month_usd": null, "stale_days": 100}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(putRec.Body.Bytes(), &resp))
	assert.Equal(t, float64(100), resp["stale_days"])
	assert.Nil(t, resp["cost_per_gib_month_usd"],
		"echoing the null back must leave the rate unset")
	assert.Equal(t, "unset", resp["cost_per_gib_month_usd_source"])

	var stored float64
	require.NoError(t, database.Pool.QueryRow(context.Background(),
		`SELECT cost_per_gib_month_usd FROM snapshot_settings WHERE org_id = $1`, orgID).Scan(&stored))
	assert.Negative(t, stored, "the null round trip must not write a rate")
}

// unsetSnapshotThresholdEnvForAPITest keeps the #1093 "unsent resolves to the
// compiled default" cases independent of a CI threshold lock.
func unsetSnapshotThresholdEnvForAPITest(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"ROS_SNAPSHOT_ORPHAN_AGE_DAYS",
		"ROS_SNAPSHOT_NEVER_RESTORED_DAYS",
		"ROS_SNAPSHOT_STALE_DAYS",
		"ROS_SNAPSHOT_REDUNDANT_THRESHOLD",
		"ROS_SNAPSHOT_INVENTORY_FRESH_HOURS",
	} {
		prev, ok := os.LookupEnv(key)
		if !ok {
			continue
		}
		require.NoError(t, os.Unsetenv(key))
		env, value := key, prev
		t.Cleanup(func() { _ = os.Setenv(env, value) })
	}
}

// TestPutSnapshotSettings_PartialUpdateLeavesUnsentThresholdsUnset is the HTTP
// half of #1093: the fields the request did not send are recorded as unset, not
// written as the compiled defaults, and the response still reports the defaults
// the resolver chose. Before the fix the row looked fully configured after one
// partial PUT.
func TestPutSnapshotSettings_PartialUpdateLeavesUnsentThresholdsUnset(t *testing.T) {
	unsetSnapshotThresholdEnvForAPITest(t)
	orgID := "org-snapshot-settings-partial-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	putBody := bytes.NewReader([]byte(`{"stale_days": 45}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code, "body: %s", putRec.Body.String())

	var resp map[string]any
	require.NoError(t, json.Unmarshal(putRec.Body.Bytes(), &resp))
	assert.Equal(t, float64(45), resp["stale_days"])
	assert.Equal(t, float64(snapshot.SnapshotSettingsDefaults.OrphanAgeDays), resp["orphan_age_days"],
		"the response still reports the compiled default for an unsent threshold")

	var storedOrphan, storedFresh *int
	require.NoError(t, database.Pool.QueryRow(context.Background(), `
		SELECT orphan_age_days, inventory_fresh_hours
		FROM snapshot_settings WHERE org_id = $1`, orgID,
	).Scan(&storedOrphan, &storedFresh))
	assert.Nil(t, storedOrphan, "an unsent threshold must be stored unset, not frozen to the default")
	assert.Nil(t, storedFresh, "an unsent threshold must be stored unset")
}

func TestPutSnapshotSettings_UpdatesSettings(t *testing.T) {
	orgID := "org-snapshot-settings-put-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	putBody := bytes.NewReader([]byte(`{"stale_days": 120, "inventory_fresh_hours": 12}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(putRec.Body.Bytes(), &resp))
	assert.Equal(t, float64(120), resp["stale_days"])
	assert.Equal(t, float64(12), resp["inventory_fresh_hours"])
}

func TestPutSnapshotSettings_TriggersAsyncRecalculation(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")

	orgID := "org-snapshot-settings-recalc-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	var triggeredOrg, triggeredType string
	engine.SetThresholdRecalcHookForTest(func(oid, rt string) {
		triggeredOrg = oid
		triggeredType = rt
	})
	defer engine.ClearThresholdRecalcHookForTest()

	putBody := bytes.NewReader([]byte(`{"stale_days": 100}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)
	assert.Equal(t, orgID, triggeredOrg)
	assert.Equal(t, "snapshot", triggeredType)
}

func TestPutSnapshotSettings_ForbiddenWhenEnvLocksField(t *testing.T) {
	t.Setenv("ROS_SNAPSHOT_STALE_DAYS", "90")
	orgID := "org-snapshot-settings-locked-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	putBody := bytes.NewReader([]byte(`{"stale_days": 120}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusForbidden, putRec.Code)
}

func TestPutSnapshotSettings_RejectsInvalidValues(t *testing.T) {
	orgID := "org-snapshot-settings-invalid-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	putBody := bytes.NewReader([]byte(`{"orphan_age_days": 0}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusBadRequest, putRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(putRec.Body.Bytes(), &resp))
	assert.Equal(t, "error", resp["status"])
	errs, ok := resp["validation_errors"].([]any)
	require.True(t, ok)
	assert.NotEmpty(t, errs)
}

func TestDeleteSnapshotSettings_ResetsToDefaults(t *testing.T) {
	orgID := "org-snapshot-settings-delete-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	putBody := bytes.NewReader([]byte(`{"stale_days": 120}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	delReq := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code)

	getReq := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	assert.Equal(t, float64(snapshot.SnapshotSettingsDefaults.StaleDays), resp["stale_days"])
}

// TestDeleteSnapshotCostRate_ClearsRateKeepsThresholds is the HTTP contract for
// the narrow clear (#1092): the Auto option on the settings page must be able to
// drop the org rate without wiping the age thresholds the tenant tuned.
func TestDeleteSnapshotCostRate_ClearsRateKeepsThresholds(t *testing.T) {
	unsetSnapshotCostEnvForAPITest(t)
	orgID := "org-snapshot-settings-clear-rate-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	putBody := bytes.NewReader([]byte(`{"cost_per_gib_month_usd": 0.25, "stale_days": 45}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code, "body: %s", putRec.Body.String())

	delReq := httptest.NewRequest(http.MethodDelete,
		"/api/cost-management/v1/recommendations/openshift/settings/snapshot/cost-rate", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code, "body: %s", delRec.Body.String())

	getReq := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	assert.Nil(t, resp["cost_per_gib_month_usd"],
		"after the clear the rate must be null, not the tenant's 0.25")
	assert.Equal(t, "unset", resp["cost_per_gib_month_usd_source"])
	assert.Equal(t, float64(45), resp["stale_days"],
		"the narrow clear must not reset the thresholds the tenant tuned")
}

// TestDeleteSnapshotCostRate_EnvLockedFieldIsForbidden keeps the admin lock
// honest for the new route: the operator's ROS_SNAPSHOT_COST_PER_GIB_MONTH must
// be as unremovable as it is unoverwritable, and the response names the field.
func TestDeleteSnapshotCostRate_EnvLockedFieldIsForbidden(t *testing.T) {
	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")
	orgID := "org-snapshot-settings-clear-rate-locked-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	delReq := httptest.NewRequest(http.MethodDelete,
		"/api/cost-management/v1/recommendations/openshift/settings/snapshot/cost-rate", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusForbidden, delRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(delRec.Body.Bytes(), &resp))
	locked, ok := resp["locked_fields"].([]any)
	require.True(t, ok, "the 403 must name the locked fields: %s", delRec.Body.String())
	assert.Contains(t, locked, "cost_per_gib_month_usd")
}

// TestSnapshotSettings_CostRateRoundTripsExactly is the wire contract for
// #1216: a rate the tenant typed must come back as that decimal, not as the
// float32 widening a REAL column produces (0.07 -> "0.07000000029802322").
//
// The assertion is on the response BYTES, not on a decoded float: an
// approximate comparison is exactly the assertion that passed for years while
// the artefact was on the wire.
func TestSnapshotSettings_CostRateRoundTripsExactly(t *testing.T) {
	unsetSnapshotCostEnvForAPITest(t)
	orgID := "org-snapshot-settings-rate-exact-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	put := func(body string) (int, string) {
		req := httptest.NewRequest(http.MethodPut,
			"/api/cost-management/v1/recommendations/openshift/settings/snapshot", bytes.NewReader([]byte(body)))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	get := func() string {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil))
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		return rec.Body.String()
	}
	// servedRate reads the rate off the wire and refuses a value carrying more
	// decimal places than the column can store — the artefact class itself, not
	// one literal string that would go stale with a different rate.
	servedRate := func(body string) string {
		m := snapshotRateJSON.FindStringSubmatch(body)
		require.NotNil(t, m, "the response must carry cost_per_gib_month_usd: %s", body)
		if dot := strings.IndexByte(m[1], '.'); dot >= 0 {
			require.LessOrEqual(t, len(m[1])-dot-1, 6,
				"served rate %s carries more decimal places than numeric(12,6) can hold", m[1])
		}
		return m[1]
	}

	for _, rate := range []string{"0.07", "0.123456", "0.05"} {
		code, body := put(`{"cost_per_gib_month_usd": ` + rate + `}`)
		require.Equal(t, http.StatusOK, code, "PUT %s: %s", rate, body)
		assert.Equal(t, rate, servedRate(body), "PUT must echo the decimal it stored")
		assert.Equal(t, rate, servedRate(get()), "GET must serve the decimal the tenant typed")
		assert.Contains(t, get(), `"cost_per_gib_month_usd_source":"tenant"`)
	}

	// A threshold-only PUT must not disturb the stored rate (#1093's contract,
	// re-asserted on the wire after the column type change).
	code, body := put(`{"stale_days": 45}`)
	require.Equal(t, http.StatusOK, code, "threshold-only PUT: %s", body)
	got := get()
	assert.Equal(t, "0.05", servedRate(got), "a partial PUT must leave the stored rate untouched")
	assert.Contains(t, got, `"stale_days":45`)
}

// snapshotRateJSON captures the served rate with its digits intact.
var snapshotRateJSON = regexp.MustCompile(`"cost_per_gib_month_usd":(-?[0-9]+(?:\.[0-9]+)?)`)
