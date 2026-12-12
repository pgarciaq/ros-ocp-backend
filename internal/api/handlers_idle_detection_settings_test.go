package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func setupIdleDetectionSettingsTestEcho(t *testing.T, orgID string) *echo.Echo {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	db.Pool = pool
	t.Cleanup(func() { db.Pool = nil })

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
	v1.GET("/recommendations/openshift/settings/idle-detection", GetIdleDetectionSettings)
	v1.PUT("/recommendations/openshift/settings/idle-detection", PutIdleDetectionSettings)
	v1.DELETE("/recommendations/openshift/settings/idle-detection", DeleteIdleDetectionSettings)
	return e
}

func TestGetIdleDetectionSettings_ReturnsDefaults(t *testing.T) {
	orgID := "org-idle-settings-get-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	req := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	idle, ok := resp["idle_detection"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, idle["enabled"])
	thresholds, ok := idle["thresholds"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(2), thresholds["cpu_utilization_percent"])
}

func TestPutIdleDetectionSettings_UpdatesSettings(t *testing.T) {
	orgID := "org-idle-settings-put-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	body := bytes.NewReader([]byte(`{"idle_detection": {"enabled": false}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	idle := resp["idle_detection"].(map[string]any)
	assert.Equal(t, false, idle["enabled"])
}

func TestPutIdleDetectionSettings_TriggersAsyncRecalculation(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")

	orgID := "org-idle-settings-recalc-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	var mu sync.Mutex
	var triggeredOrg string
	var triggeredTypes []string
	engine.SetThresholdRecalcHookForTest(func(oid, rt string) {
		mu.Lock()
		triggeredOrg = oid
		triggeredTypes = append(triggeredTypes, rt)
		mu.Unlock()
	})
	defer engine.ClearThresholdRecalcHookForTest()

	body := bytes.NewReader([]byte(`{"idle_detection": {"thresholds": {"cpu_utilization_percent": 5}}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, orgID, triggeredOrg)
	assert.ElementsMatch(t, []string{"container", "gpu", "namespace", "node", "pvc"}, triggeredTypes)
}

func TestPutIdleDetectionSettings_ForbiddenWhenEnvLocksField(t *testing.T) {
	t.Setenv("ROS_IDLE_DETECTION_ENABLED", "true")
	orgID := "org-idle-settings-locked-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	body := bytes.NewReader([]byte(`{"idle_detection": {"enabled": false}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code)
}

func TestPutIdleDetectionSettings_RejectsInvalidValues(t *testing.T) {
	orgID := "org-idle-settings-invalid-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	body := bytes.NewReader([]byte(`{"idle_detection": {"thresholds": {"cpu_utilization_percent": 99}}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, "error", resp["status"])
	errs, ok := resp["validation_errors"].([]any)
	require.True(t, ok)
	assert.NotEmpty(t, errs)
}

func TestPutIdleDetectionSettings_RejectsInvalidWorkloadType(t *testing.T) {
	orgID := "org-idle-settings-bad-wt-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "sentinel_value",
			body: `{"idle_detection":{"exclusions":{"workload_types":["<none>"]}}}`,
			want: "sentinel",
		},
		{
			name: "whitespace_in_value",
			body: `{"idle_detection":{"exclusions":{"workload_types":["deploy ment"]}}}`,
			want: "whitespace",
		},
		{
			name: "whitespace_only",
			body: `{"idle_detection":{"exclusions":{"workload_types":["   "]}}}`,
			want: "empty",
		},
		{
			name: "unknown_kind",
			body: `{"idle_detection":{"exclusions":{"workload_types":["NotARealKind"]}}}`,
			want: "recognized",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := bytes.NewReader([]byte(tc.body))
			req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

			var resp map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.Equal(t, "error", resp["status"])
			errs, ok := resp["validation_errors"].([]any)
			require.True(t, ok)
			require.NotEmpty(t, errs)
			assert.Contains(t, errs[0].(string), tc.want)
		})
	}
}

func TestPutIdleDetectionSettings_AcceptsValidWorkloadType(t *testing.T) {
	orgID := "org-idle-settings-valid-wt-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	body := bytes.NewReader([]byte(`{"idle_detection":{"exclusions":{"workload_types":["deployment","DaemonSet"]}}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
}

func TestDeleteIdleDetectionSettings_ResetsToDefaults(t *testing.T) {
	orgID := "org-idle-settings-delete-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	putBody := bytes.NewReader([]byte(`{"idle_detection": {"enabled": false}}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	delReq := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code,
		"a settings DELETE answers 204, matching every other settings route and koku (#1192)")

	getReq := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	idle := resp["idle_detection"].(map[string]any)
	assert.Equal(t, true, idle["enabled"])
}

// storedIdleThresholds reads the persisted idle-detection overrides for orgID.
func storedIdleThresholds(t *testing.T, orgID string) map[string]any {
	t.Helper()
	var raw []byte
	err := db.GetPool().QueryRow(context.Background(), `
		SELECT thresholds FROM recommendation_thresholds
		WHERE org_id = $1 AND recommendation_type = 'idle_detection'`, orgID).Scan(&raw)
	if err != nil {
		return nil
	}
	var stored map[string]any
	require.NoError(t, json.Unmarshal(raw, &stored))
	return stored
}

// #1103: the nested shape must hit the same env lock as the flat shape, report
// the canonical field name, and persist nothing for the rejected request.
func TestPutIdleDetectionSettings_ForbiddenForNestedLockedThreshold(t *testing.T) {
	t.Setenv("ROS_IDLE_ZOMBIE_CPU_MILLICORES", "1")
	orgID := "org-idle-settings-nested-lock-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	body := bytes.NewReader([]byte(`{"idle_detection":{"thresholds":{"zombie_cpu_millicores":0}}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, []any{"zombie_cpu_millicores"}, resp["locked_fields"])
	assert.Nil(t, storedIdleThresholds(t, orgID), "a rejected update must persist nothing")
}

// #1103: nested exclusions report the stored names GET uses in locked_fields,
// not the request-local namespaces/workload_types.
func TestPutIdleDetectionSettings_ForbiddenForNestedLockedExclusion(t *testing.T) {
	t.Setenv("ROS_IDLE_EXCLUDE_NAMESPACES", "kube-system")
	orgID := "org-idle-settings-nested-excl-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	body := bytes.NewReader([]byte(`{"idle_detection":{"exclusions":{"namespaces":["kube-public"]}}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, []any{"exclude_namespaces"}, resp["locked_fields"])
	assert.Nil(t, storedIdleThresholds(t, orgID), "a rejected update must persist nothing")
}

// #1103: a locked field must not block an unlocked one in either shape.
func TestPutIdleDetectionSettings_UnlockedKeysSucceedWhileAnotherIsLocked(t *testing.T) {
	t.Setenv("ROS_IDLE_ZOMBIE_CPU_MILLICORES", "1")
	orgID := "org-idle-settings-partial-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	for _, body := range []string{
		`{"idle_detection":{"thresholds":{"burst_ratio":5}}}`,
		`{"idle_detection":{"burst_ratio":6}}`,
	} {
		req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", bytes.NewReader([]byte(body)))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "body %s: %s", body, rec.Body.String())
	}
	stored := storedIdleThresholds(t, orgID)
	require.NotNil(t, stored)
	assert.Equal(t, float64(6), stored["burst_ratio"], "the nested then flat unlocked keys must persist")
	assert.NotContains(t, stored, "zombie_cpu_millicores", "the locked field must stay unpersisted")
}

// #1103: with no env lock the same nested request succeeds and the stored value
// matches the response.
func TestPutIdleDetectionSettings_NestedShapePersistsWhenUnlocked(t *testing.T) {
	orgID := "org-idle-settings-nested-ok-" + uuid.New().String()[:8]
	e := setupIdleDetectionSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	body := bytes.NewReader([]byte(`{"idle_detection":{"thresholds":{"zombie_cpu_millicores":3}}}`))
	req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	idle := resp["idle_detection"].(map[string]any)
	thresholds := idle["thresholds"].(map[string]any)
	assert.Equal(t, float64(3), thresholds["zombie_cpu_millicores"], "response must echo the persisted value")

	stored := storedIdleThresholds(t, orgID)
	require.NotNil(t, stored)
	assert.Equal(t, float64(3), stored["zombie_cpu_millicores"])
}

// #1108: an unknown key nested under thresholds or exclusions is a 400 and
// persists nothing, matching the flat body's rejection. Before the fix both
// shapes answered 200: the threshold typo was written into the tenant row as an
// inert override, and the exclusion typo was dropped by the struct decode.
func TestPutIdleDetectionSettings_RejectsUnknownNestedKey(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "typo under thresholds",
			body: `{"idle_detection":{"thresholds":{"zombie_cpu_millicores_typo":0}}}`,
			want: "zombie_cpu_millicores_typo",
		},
		{
			name: "wrong name under exclusions",
			body: `{"idle_detection":{"exclusions":{"namespace":["kube-system"]}}}`,
			want: "namespace",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			orgID := "org-idle-settings-unknown-" + uuid.New().String()[:8]
			e := setupIdleDetectionSettingsTestEcho(t, orgID)

			engine.SetThresholdRecalcHookForTest(func(string, string) {})
			defer engine.ClearThresholdRecalcHookForTest()

			body := bytes.NewReader([]byte(tc.body))
			req := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/idle-detection", body)
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

			var resp map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.Equal(t, "error", resp["status"])
			errs, ok := resp["validation_errors"].([]any)
			require.True(t, ok)
			require.NotEmpty(t, errs)
			assert.Contains(t, errs[0].(string), tc.want)

			assert.Nil(t, storedIdleThresholds(t, orgID), "a rejected update must persist nothing")
		})
	}
}
