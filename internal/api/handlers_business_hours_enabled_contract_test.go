package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1173 (V21-LEG3-S06-04): encoding/json decodes an absent key and an explicit
// null into the same nil *bool, so a client that serialized `"enabled": null`
// silently took the "leave it alone" path and was told 202. The documented
// spelling of "no value" is an omitted field (#1066); a null names no state and
// must be rejected rather than guessed.
func TestSettingsAPI_PUT_EnabledNull_Rejected(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	orgID := "org-bh-enabled-null"
	cleanupBHSchedules(t, pool, orgID)
	t.Cleanup(func() { cleanupBHSchedules(t, pool, orgID) })

	e := setupBHTestEcho(t, pool, &recordingReshipTrigger{}, orgID)
	payload := validBHPayload()
	payload["enabled"] = nil // marshals as "enabled": null
	path := "/api/cost-management/v1/recommendations/openshift/settings/business-hours"

	rec := serveBH(t, e, http.MethodPut, path, payload)
	require.Equal(t, http.StatusBadRequest, rec.Code, "an explicit null must not be accepted as a state")
	assert.Contains(t, rec.Body.String(), "enabled")

	ctx := context.Background()
	stored, err := engine.LoadBusinessHoursScheduleAtScope(ctx, pool, orgID, engine.OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	assert.Nil(t, stored, "a rejected body must not store a schedule")
}

// The accepted spellings keep their meanings: omitting the key leaves a stored
// value alone, and naming it applies it.
func TestSettingsAPI_PUT_EnabledOmittedKeepsStoredDisabled(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	orgID := "org-bh-enabled-omitted"
	cleanupBHSchedules(t, pool, orgID)
	t.Cleanup(func() { cleanupBHSchedules(t, pool, orgID) })

	ctx := context.Background()
	require.NoError(t, engine.UpsertBusinessHoursSchedule(ctx, pool, engine.BusinessHoursSchedule{
		OrgID: orgID, ClusterUUID: engine.OrgClusterSentinelUUID, Namespace: "",
		Timezone: "America/New_York", Days: []string{"monday"}, StartTime: "08:00", EndTime: "17:00",
		Enabled: false,
	}))

	e := setupBHTestEcho(t, pool, &recordingReshipTrigger{}, orgID)
	payload := validBHPayload()
	delete(payload, "enabled")
	path := "/api/cost-management/v1/recommendations/openshift/settings/business-hours"

	rec := serveBH(t, e, http.MethodPut, path, payload)
	require.Equal(t, http.StatusAccepted, rec.Code)

	var resp businessHoursSettingsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Enabled, "the response must report the row as committed, not the request default")

	stored, err := engine.LoadBusinessHoursScheduleAtScope(ctx, pool, orgID, engine.OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.False(t, stored.Enabled, "an omitted enabled must not re-enable a disabled scope")
}

// A scope with no stored row takes the documented default when the body omits
// the key.
func TestSettingsAPI_PUT_EnabledOmittedOnNewScopeStartsEnabled(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	orgID := "org-bh-enabled-new-scope"
	cleanupBHSchedules(t, pool, orgID)
	t.Cleanup(func() { cleanupBHSchedules(t, pool, orgID) })

	e := setupBHTestEcho(t, pool, &recordingReshipTrigger{}, orgID)
	payload := validBHPayload()
	delete(payload, "enabled")
	path := "/api/cost-management/v1/recommendations/openshift/settings/business-hours"

	rec := serveBH(t, e, http.MethodPut, path, payload)
	require.Equal(t, http.StatusAccepted, rec.Code)

	var resp businessHoursSettingsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Enabled)

	ctx := context.Background()
	stored, err := engine.LoadBusinessHoursScheduleAtScope(ctx, pool, orgID, engine.OrgClusterSentinelUUID, "")
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.True(t, stored.Enabled)
}
