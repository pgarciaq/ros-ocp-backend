package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
)

func setupVMSettingsCRUDHandler(t *testing.T, orgID string) *echo.Echo {
	t.Helper()
	e := setupVMRecommendationsHandler(t, orgID)
	v1 := e.Group("/api/cost-management/v1")
	v1.PUT("/recommendations/openshift/settings/vm", PutVMSettings)
	v1.DELETE("/recommendations/openshift/settings/vm", DeleteVMSettings)
	v1.PUT("/recommendations/openshift/settings/vm/terms", PutVMTermSettings)
	v1.GET("/recommendations/openshift/settings/vm/terms", GetVMTermSettings)
	v1.DELETE("/recommendations/openshift/settings/vm/terms", DeleteVMTermSettings)
	return e
}

func TestPutVMTermSettings_DecayHalfLifeRange(t *testing.T) {
	tests := []struct {
		name       string
		decayHours int
		wantStatus int
	}{
		{name: "negative", decayHours: -1, wantStatus: http.StatusBadRequest},
		{name: "zero", decayHours: 0, wantStatus: http.StatusOK},
		{name: "one year", decayHours: 8760, wantStatus: http.StatusOK},
		{name: "above one year", decayHours: 8761, wantStatus: http.StatusBadRequest},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orgID := "org-vm-decay-range-" + uuid.New().String()[:8]
			e := setupVMSettingsCRUDHandler(t, orgID)
			body := fmt.Sprintf(`{"terms":[{"name":"short_term","window_days":7,"decay_halflife_hours":%d}]}`, tt.decayHours)
			req := httptest.NewRequest(http.MethodPut,
				"/api/cost-management/v1/recommendations/openshift/settings/vm/terms",
				bytes.NewBufferString(body))
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			// Changing VM range validation to 422, or moving either inclusive
			// boundary, must fail on this case with the handler's response body.
			require.Equal(t, tt.wantStatus, rec.Code, "case %q: body: %s", tt.name, rec.Body.String())
		})
	}
}

func TestDeleteVMSettings_ResetsToDefaults(t *testing.T) {
	orgID := "org-vm-settings-delete-" + uuid.New().String()[:8]
	e := setupVMSettingsCRUDHandler(t, orgID)

	putBody := bytes.NewReader([]byte(`{"disk": {"projection_window_days": 21}}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/vm", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	delReq := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/vm", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code)

	getReq := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/vm", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	disk, ok := resp["disk"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, float64(vm.DefaultVMRecConfig().DiskProjectionWindowDays), disk["projection_window_days"])
}

func TestDeleteVMSettings_WhenNoOverride_Returns204(t *testing.T) {
	orgID := "org-vm-settings-delete-empty-" + uuid.New().String()[:8]
	e := setupVMSettingsCRUDHandler(t, orgID)

	delReq := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/vm", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code)
}

func TestDeleteVMTerms_ResetsToDefaults(t *testing.T) {
	orgID := "org-vm-terms-delete-" + uuid.New().String()[:8]
	e := setupVMSettingsCRUDHandler(t, orgID)

	putBody := bytes.NewReader([]byte(`{"terms": [{"name": "short_term", "window_days": 14}]}`))
	putReq := httptest.NewRequest(http.MethodPut, "/api/cost-management/v1/recommendations/openshift/settings/vm/terms", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code)

	delReq := httptest.NewRequest(http.MethodDelete, "/api/cost-management/v1/recommendations/openshift/settings/vm/terms", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code,
		"a settings DELETE answers 204, matching every other settings route and koku (#1192)")

	getReq := httptest.NewRequest(http.MethodGet, "/api/cost-management/v1/recommendations/openshift/settings/vm/terms", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	var resp vmTermSettingsResponse
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	require.Len(t, resp.Terms, 3)
	defaults := engine.DefaultTermsForPlugin("vm")
	assert.Equal(t, defaults[0].WindowDays, resp.Terms[0].WindowDays)
}

// TestPutVMTermSettings_LockedTermRowSurvivesOtherTermWrites (#1145): the VM
// term route had the same delete-then-insert as the generic one, so saving the
// unlocked terms dropped the locked term's stored row. The assertion is on the
// stored row and then on the post-unlock GET, which is where the loss became
// visible to a tenant.
func TestPutVMTermSettings_LockedTermRowSurvivesOtherTermWrites(t *testing.T) {
	orgID := "org-vm-terms-locked-" + uuid.New().String()[:8]
	e := setupVMSettingsCRUDHandler(t, orgID)
	engine.InvalidateTermCache(orgID, "vm")
	t.Cleanup(func() { engine.InvalidateTermCache(orgID, "vm") })

	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut,
			"/api/cost-management/v1/recommendations/openshift/settings/vm/terms",
			bytes.NewReader([]byte(body)))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	rec := put(`{"terms":[
		{"name":"short_term","window_days":10,"min_data_days":5,"decay_halflife_hours":0},
		{"name":"medium_term","window_days":20,"min_data_days":9,"decay_halflife_hours":100},
		{"name":"long_term","window_days":40,"min_data_days":17,"decay_halflife_hours":300}
	]}`)
	require.Equal(t, http.StatusOK, rec.Code, "seed body: %s", rec.Body.String())

	lockKey := "ROS_TERMS_VM_LONG_WINDOW_DAYS"
	t.Setenv(lockKey, "45")
	require.True(t, engine.IsTermLocked("vm", "long"),
		"the fixture must actually lock the long term for this test to mean anything")

	rec = put(`{"terms":[
		{"name":"short_term","window_days":11,"min_data_days":6},
		{"name":"medium_term","window_days":21,"min_data_days":10}
	]}`)
	require.Equal(t, http.StatusOK, rec.Code, "save body: %s", rec.Body.String())

	var windowDays, minDataDays int
	var decay *float64
	err := database.Pool.QueryRow(context.Background(), `
		SELECT window_days, min_data_days, decay_halflife_hours
		FROM org_recommendation_terms
		WHERE org_id = $1 AND recommendation_type = 'vm' AND term_ord = 3`,
		orgID).Scan(&windowDays, &minDataDays, &decay)
	require.NoErrorf(t, err,
		"the locked VM term's stored row must survive a PUT of the other terms (#1145): the delete-all removed it")
	assert.Equal(t, 40, windowDays,
		"the locked VM term's stored window must survive a PUT of the other terms (#1145)")
	assert.Equal(t, 17, minDataDays,
		"the locked VM term's stored min_data_days must survive a PUT of the other terms (#1145)")
	require.NotNil(t, decay, "the locked VM term's stored decay must survive a PUT of the other terms (#1145)")
	assert.Equal(t, 300.0, *decay)

	require.NoError(t, os.Unsetenv(lockKey))
	require.False(t, engine.IsTermLocked("vm", "long"),
		"the lock must be gone before asserting the restored values")
	engine.InvalidateTermCache(orgID, "vm")

	getReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/settings/vm/terms", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code, "get body: %s", getRec.Body.String())

	var resp vmTermSettingsResponse
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	require.Len(t, resp.Terms, 3)
	assert.Equal(t, "short_term", resp.Terms[0].Name)
	assert.Equal(t, 11, resp.Terms[0].WindowDays, "the submitted short_term must be saved")
	assert.Equal(t, 21, resp.Terms[1].WindowDays, "the submitted medium_term must be saved")
	assert.Equal(t, 40, resp.Terms[2].WindowDays,
		"unlocking must restore the tenant's stored VM long window, not the plugin default")
	assert.Equal(t, 17, resp.Terms[2].MinDataDays,
		"unlocking must restore the tenant's stored VM min_data_days, not the plugin default")
	assert.Equal(t, 300.0, resp.Terms[2].DecayHalfLifeHours,
		"unlocking must restore the tenant's stored VM decay, not the plugin default")
	assert.False(t, resp.Terms[2].IsDefault, "the restored VM long term must not read as a default")

	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(),
			`DELETE FROM org_recommendation_terms WHERE org_id = $1 AND recommendation_type = 'vm'`, orgID)
	})
}
