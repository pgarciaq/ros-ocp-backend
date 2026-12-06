package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// These tests pin #1066: what a settings write *does*, not just what it stores.
//
// The four legs are one shape — validate, persist, side effect, respond — and
// the defects were all side effects wired to the wrong place: absent on DELETE,
// coupled to the read-back's success, unbounded because they are per-handler,
// and one field whose absence meant "enable" instead of "unchanged".

const settingsBasePath = "/api/cost-management/v1/recommendations/openshift/settings"

// collectRecalcTriggers records every recalculation trigger that fires while the
// hook is installed. fireThresholdRecalcTrigger runs synchronously inside the
// handler, before the async job starts, so a DELETE test needs no waiting.
func collectRecalcTriggers(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	engine.SetThresholdRecalcHookForTest(func(_ string, recType string) {
		mu.Lock()
		seen = append(seen, recType)
		mu.Unlock()
	})
	t.Cleanup(engine.ClearThresholdRecalcHookForTest)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(seen))
		copy(out, seen)
		return out
	}
}

// TestSettingsDelete_TriggersRecalculation covers V20-LEG1-S06-01: DELETE
// removed the org's overrides and returned, leaving every recommendation
// computed under them in place until the next operator upload, while the same
// route's PUT fired the recalculation.
func TestSettingsDelete_TriggersRecalculation(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}

	cases := []struct {
		name     string
		path     string
		wantType string
		setup    func(*testing.T, string) *echo.Echo
	}{
		{
			name:     "quota",
			path:     settingsBasePath + "/quota",
			wantType: "quota",
			setup:    setupQuotaSettingsTestEcho,
		},
		{
			name:     "cluster-quota",
			path:     settingsBasePath + "/cluster-quota",
			wantType: "cluster-quota",
			setup:    setupClusterQuotaSettingsTestEcho,
		},
		{
			name:     "snapshot",
			path:     settingsBasePath + "/snapshot",
			wantType: "snapshot",
			setup:    setupSnapshotSettingsTestEcho,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The trigger is gated on threshold recalculation being enabled;
			// set it before the setup helper resets config.
			t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")
			orgID := "org-1066-del-" + tc.name
			e := tc.setup(t, orgID)
			triggers := collectRecalcTriggers(t)

			req := httptest.NewRequest(http.MethodDelete, tc.path, nil)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.True(t, rec.Code == http.StatusOK || rec.Code == http.StatusNoContent,
				"DELETE %s: %s", tc.path, rec.Body.String())

			assert.Contains(t, triggers(), tc.wantType,
				"a settings DELETE must recalculate the recommendations computed under the deleted overrides")
		})
	}
}

// TestSettingsDelete_DeprecatedThresholdAlias_TriggersRecalculation covers the
// same leg on the deprecated /settings/thresholds alias, which takes its
// recommendation type from the query string.
func TestSettingsDelete_DeprecatedThresholdAlias_TriggersRecalculation(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")

	pool := testutil.SetupTestDB(t)
	orgID := "org-1066-del-thresholds"
	e := setupThresholdTestEcho(t, pool, orgID)
	triggers := collectRecalcTriggers(t)

	req := httptest.NewRequest(http.MethodDelete,
		settingsBasePath+"/thresholds?recommendation_type=container", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.True(t, rec.Code == http.StatusOK || rec.Code == http.StatusNoContent,
		"DELETE %s: %s", settingsBasePath+"/thresholds", rec.Body.String())

	assert.Contains(t, triggers(), "container",
		"the deprecated alias must recalculate like the canonical route it mirrors")
}

// TestSettingsIdle_TriggersBeforeReadBack covers the read-back leg on the idle
// route: the trigger used to run after the read-back, so a failed read answered
// 503 having changed the classification inputs and recomputed nothing. Both
// verbs now trigger first; this asserts the PUT and DELETE each dispatch the
// idle recalculation set synchronously, before any read can fail.
func TestSettingsIdle_TriggersBeforeReadBack(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	t.Setenv("ROS_THRESHOLD_RECALCULATION_ENABLED", "true")

	orgID := "org-1066-idle"
	e := setupIdleDetectionSettingsTestEcho(t, orgID)
	triggers := collectRecalcTriggers(t)

	putBody := bytes.NewReader([]byte(`{"idle_detection":{"thresholds":{"cpu_utilization_percent":5}}}`))
	putReq := httptest.NewRequest(http.MethodPut, settingsBasePath+"/idle-detection", putBody)
	putReq.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	putRec := httptest.NewRecorder()
	e.ServeHTTP(putRec, putReq)
	require.Equal(t, http.StatusOK, putRec.Code, putRec.Body.String())

	// The dispatch set is engine.idleRecalcTypes; spelled out here so dropping
	// one from it fails this test rather than silently narrowing the recalc.
	afterPut := triggers()
	for _, rt := range []string{"container", "gpu", "namespace", "node", "pvc"} {
		assert.Contains(t, afterPut, rt,
			"an idle PUT changes container/gpu/namespace/node/pvc classification; %q must recalculate", rt)
	}

	delReq := httptest.NewRequest(http.MethodDelete, settingsBasePath+"/idle-detection", nil)
	delRec := httptest.NewRecorder()
	e.ServeHTTP(delRec, delReq)
	require.Equal(t, http.StatusOK, delRec.Code, delRec.Body.String())

	assert.Greater(t, len(triggers()), len(afterPut),
		"an idle DELETE must recalculate too, not just the PUT")
}

// TestSettingsWrites_TriggerBeforeReadBack pins the ordering the read-back leg
// depends on, which no request can exercise: the response read has to fail for
// the old shape to appear, and a test cannot make it fail after a successful
// write on the same pool. Reading the handler text is the only honest way to
// keep "the trigger comes first" from silently reverting.
func TestSettingsWrites_TriggerBeforeReadBack(t *testing.T) {
	cases := []struct {
		file      string
		funcName  string
		trigger   string
		readBack  string
		legSource string
	}{
		{
			file: "handlers_threshold_settings.go", funcName: "func respondPutThresholdSettings(",
			trigger:  "engine.TriggerThresholdRecalculationAsync(pool, orgID, rt)",
			readBack: "engine.GetThresholdSettingsForAPI(",
		},
		{
			file: "handlers_quota_settings.go", funcName: "func PutQuotaSettings(",
			trigger:  `engine.TriggerThresholdRecalculationAsync(pool, orgID, "quota")`,
			readBack: "engine.GetQuotaSettingsForAPI(",
		},
		{
			file: "handlers_cluster_quota_settings.go", funcName: "func PutClusterQuotaSettings(",
			trigger:  `engine.TriggerThresholdRecalculationAsync(pool, orgID, "cluster-quota")`,
			readBack: "engine.GetClusterQuotaSettingsForAPI(",
		},
		{
			file: "handlers_snapshot_settings.go", funcName: "func PutSnapshotSettings(",
			trigger:  `engine.TriggerThresholdRecalculationAsync(pool, orgID, "snapshot")`,
			readBack: "snapshot.GetSnapshotSettingsForAPI(",
		},
		{
			file: "handlers_idle_detection_settings.go", funcName: "func PutIdleDetectionSettings(",
			trigger:  "engine.TriggerIdleRecalculationAsync(pool, orgID)",
			readBack: "engine.GetIdleDetectionSettingsForAPI(",
		},
		{
			file: "handlers_idle_detection_settings.go", funcName: "func DeleteIdleDetectionSettings(",
			trigger:  "engine.TriggerIdleRecalculationAsync(pool, orgID)",
			readBack: "engine.GetIdleDetectionSettingsForAPI(",
		},
	}

	for _, tc := range cases {
		t.Run(tc.file+"/"+tc.funcName, func(t *testing.T) {
			src, err := os.ReadFile(tc.file)
			require.NoError(t, err)

			body := string(src)
			start := strings.Index(body, tc.funcName)
			require.GreaterOrEqual(t, start, 0, "%s not found in %s", tc.funcName, tc.file)
			body = body[start:]
			if next := strings.Index(body[1:], "\nfunc "); next >= 0 {
				body = body[:next+1]
			}

			triggerAt := strings.Index(body, tc.trigger)
			require.GreaterOrEqual(t, triggerAt, 0, "%s does not fire %s", tc.funcName, tc.trigger)
			readAt := strings.Index(body, tc.readBack)
			require.GreaterOrEqual(t, readAt, 0, "%s does not read back via %s", tc.funcName, tc.readBack)

			assert.Less(t, triggerAt, readAt,
				"the recalculation must be triggered before the read-back, so a failed response read cannot cancel it")
		})
	}
}

// TestSettingsWriteBodyLimitIsWired pins that the cap is installed on the v1
// group before the routes are registered. The middleware test below proves the
// cap works; without this, nothing would notice its removal from server.go.
func TestSettingsWriteBodyLimitIsWired(t *testing.T) {
	src, err := os.ReadFile("server.go")
	require.NoError(t, err)
	body := string(src)

	groupAt := strings.Index(body, `v1 := app.Group("/api/cost-management/v1")`)
	require.GreaterOrEqual(t, groupAt, 0)
	limitAt := strings.Index(body, "v1.Use(settingsWriteBodyLimit(cfg.SettingsBodyLimit()))")
	require.GreaterOrEqual(t, limitAt, 0,
		"the settings body cap must be installed on the v1 group, not per handler")
	routesAt := strings.Index(body, "RegisterV1Routes(v1,")
	require.GreaterOrEqual(t, routesAt, 0)

	assert.Greater(t, limitAt, groupAt, "the cap must be installed on the group")
	assert.Less(t, limitAt, routesAt, "the cap must be installed before the routes it protects")
}

// TestSettingsWriteBodyLimit covers V20-LEG1-S06-06: settings handlers read the
// whole body with io.ReadAll or c.Bind, so one entitled request could buffer an
// unbounded document in the API pod. One middleware now caps the settings write
// prefix and nothing else.
func TestSettingsWriteBodyLimit(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 2<<20) // 2 MiB, twice the default cap

	newApp := func() *echo.Echo {
		e := echo.New()
		e.Use(settingsWriteBodyLimit(config.GetConfig().SettingsBodyLimit()))
		read := func(c echo.Context) error {
			n, err := io.Copy(io.Discard, c.Request().Body)
			if err != nil {
				return err
			}
			return c.String(http.StatusOK, string(rune('0'+n%10)))
		}
		e.PUT(settingsBasePath+"/quota", read)
		e.DELETE(settingsBasePath+"/quota", read)
		e.POST("/api/cost-management/v1/internal/tags/sync", read)
		return e
	}

	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	require.Equal(t, "1M", config.GetConfig().SettingsBodyLimit())

	t.Run("oversized settings write is rejected before a handler reads it", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, settingsBasePath+"/quota", bytes.NewReader(big))
		rec := httptest.NewRecorder()
		newApp().ServeHTTP(rec, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code,
			"an oversized settings document must 413, not buffer in the API pod")
	})

	t.Run("oversized settings DELETE body is rejected too", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, settingsBasePath+"/quota", bytes.NewReader(big))
		rec := httptest.NewRecorder()
		newApp().ServeHTTP(rec, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	})

	t.Run("other routes keep their own limits", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/cost-management/v1/internal/tags/sync", bytes.NewReader(big))
		rec := httptest.NewRecorder()
		newApp().ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code,
			"the settings cap must not shrink unrelated endpoints")
	})
}

// TestBusinessHoursPUT_OmittedEnabledKeepsStoredValue covers V20-LEG1-S06-07: an
// omitted `enabled` meant "true", so a PUT that never mentioned the field turned
// a disabled scope back on — roughly doubling its digest storage and arming an
// org-wide masu reship the caller did not ask for.
func TestBusinessHoursPUT_OmittedEnabledKeepsStoredValue(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}

	pool := testutil.SetupTestDB(t)
	orgID := "org-1066-bh-enabled"
	cleanupBHSchedules(t, pool, orgID)
	t.Cleanup(func() { cleanupBHSchedules(t, pool, orgID) })

	trigger := &recordingReshipTrigger{}
	e := setupBHTestEcho(t, pool, trigger, orgID)

	// 1. Store the scope disabled.
	disabled := validBHPayload()
	disabled["enabled"] = false
	rec := serveBH(t, e, http.MethodPut, settingsBasePath+"/business-hours", disabled)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())

	// 2. PUT the same schedule without the field at all.
	omitted := validBHPayload()
	delete(omitted, "enabled")
	omitted["off_hours_weight"] = 0.25
	rec = serveBH(t, e, http.MethodPut, settingsBasePath+"/business-hours", omitted)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())

	var resp struct {
		Enabled bool `json:"enabled"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Enabled,
		"a PUT that never mentions enabled must leave the stored false alone")

	// 3. And the row itself, not just the response, still says disabled.
	var stored bool
	require.NoError(t, pool.QueryRow(t.Context(), `
		SELECT enabled FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, engine.OrgClusterSentinelUUID).Scan(&stored))
	assert.False(t, stored, "the stored row must stay disabled")

	// 4. An explicit true still enables the scope.
	enabled := validBHPayload()
	enabled["enabled"] = true
	rec = serveBH(t, e, http.MethodPut, settingsBasePath+"/business-hours", enabled)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	require.NoError(t, pool.QueryRow(t.Context(), `
		SELECT enabled FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = ''`,
		orgID, engine.OrgClusterSentinelUUID).Scan(&stored))
	assert.True(t, stored, "an explicit enabled=true must still enable the scope")
}
