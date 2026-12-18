package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// #1173 (V21-LEG1-S10-06): the narrow clear is how a tenant releases an org
// from a rate the administrator later pinned. It used to be 403 for every org
// whenever ROS_SNAPSHOT_COST_PER_GIB_MONTH was set — including an org whose
// stored rate was still overriding the env value, which left the two in a
// deadlock: the env lock blocked the clear and the stored rate blocked the env.
func TestDeleteSnapshotCostRate_StoredRateCanBeReleasedUnderEnvLock(t *testing.T) {
	orgID := "org-snapshot-settings-clear-rate-under-lock-" + uuid.New().String()[:8]
	e := setupSnapshotSettingsTestEcho(t, orgID)

	engine.SetThresholdRecalcHookForTest(func(string, string) {})
	defer engine.ClearThresholdRecalcHookForTest()

	put := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut,
			"/api/cost-management/v1/recommendations/openshift/settings/snapshot",
			bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec
	}

	// The tenant stored a rate before the operator pinned one.
	require.Equal(t, http.StatusOK, put(`{"cost_per_gib_month_usd": 0.25}`).Code)

	t.Setenv("ROS_SNAPSHOT_COST_PER_GIB_MONTH", "0.2")
	config.ResetForTest()
	require.NotNil(t, config.GetConfig())

	delReq := httptest.NewRequest(http.MethodDelete,
		"/api/cost-management/v1/recommendations/openshift/settings/snapshot/cost-rate", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusNoContent, delRec.Code,
		"the org rate that was winning must be releasable: body %s", delRec.Body.String())

	getReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/settings/snapshot", nil)
	getRec := httptest.NewRecorder()
	e.ServeHTTP(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)

	var resp map[string]any
	require.NoError(t, json.Unmarshal(getRec.Body.Bytes(), &resp))
	assert.Equal(t, 0.2, resp["cost_per_gib_month_usd"],
		"after the release the administrator's rate is the one in force")
	assert.Equal(t, "env", resp["cost_per_gib_month_usd_source"])
	locked, ok := resp["locked_fields"].([]any)
	require.True(t, ok)
	assert.Contains(t, locked, "cost_per_gib_month_usd",
		"and it is honestly reported as locked from that point on")

	// The admin's rate is now in force, so PUT must refuse to shadow it.
	rec := put(`{"cost_per_gib_month_usd": 0.9}`)
	assert.Equal(t, http.StatusForbidden, rec.Code,
		"the lock follows the value: it applies once the env rate is in force")
}
