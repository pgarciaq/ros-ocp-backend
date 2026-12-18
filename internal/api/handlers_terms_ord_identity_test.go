package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/api"
	ros_middleware "github.com/redhatinsights/ros-ocp-backend/internal/api/middleware"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1173 (V21-LEG3-S06-03): the PUT loop keyed the write on termNameToOrd[t.Name]
// but the duplicate check — once there is one — must key on the same ord, and
// the administrator lock must be probed with the ord spelling. The payload
// language accepts two spellings per term (short and short_term); before this
// fix a body could name the same term twice and the second value silently
// replaced the first, and the display spelling skipped the lock entirely because
// IsTermLocked upper-cases the name it is given into an env var that startup
// validation rejects (`ROS_TERMS_CONTAINER_SHORT_TERM_*` is a dead spelling,
// #792), so the probe was always false.

// A locked term is locked under every spelling the route accepts.
func TestPutTermSettings_LockAppliesToDisplaySpelling(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	app, identity := setupTermsApp(t)
	engine.InvalidateTermCache(testutil.TestOrgID, "container")
	t.Cleanup(func() { engine.InvalidateTermCache(testutil.TestOrgID, "container") })

	// Seed a value the locked write would overwrite if it slipped through.
	seed := putTerms(t, app, identity, "container",
		`{"terms":[{"name":"short","window_days":6,"min_data_days":3}]}`)
	require.Equal(t, http.StatusOK, seed.Code, "seed body: %s", seed.Body.String())

	t.Setenv("ROS_TERMS_CONTAINER_SHORT_WINDOW_DAYS", "9")
	require.True(t, engine.IsTermLocked("container", "short"),
		"fixture must lock the short term under the ord spelling")

	rec := putTerms(t, app, identity, "container",
		`{"terms":[{"name":"short_term","window_days":30,"min_data_days":15}]}`)
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code,
		"the display spelling names the same locked term: body %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "short_term",
		"the 422 must name the spelling the caller used")

	var stored int
	require.NoError(t, database.Pool.QueryRow(context.Background(), `
		SELECT window_days FROM org_recommendation_terms
		WHERE org_id = $1 AND recommendation_type = 'container' AND term_ord = 1`,
		testutil.TestOrgID).Scan(&stored))
	assert.Equal(t, 6, stored, "a rejected payload must not touch the stored term")
}

// Naming one term twice is ambiguous, not last-wins: both spellings resolve to
// the same ord, so the payload asks for two different window_days for one term.
func TestPutTermSettings_RejectsDuplicateTermSpellings(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	app, identity := setupTermsApp(t)
	engine.InvalidateTermCache(testutil.TestOrgID, "container")
	t.Cleanup(func() { engine.InvalidateTermCache(testutil.TestOrgID, "container") })

	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(),
			`DELETE FROM org_recommendation_terms WHERE org_id = $1 AND recommendation_type = 'container'`,
			testutil.TestOrgID)
	})

	rec := putTerms(t, app, identity, "container",
		`{"terms":[
			{"name":"short","window_days":3,"min_data_days":2},
			{"name":"short_term","window_days":7,"min_data_days":4}
		]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code,
		"one term named twice must be rejected, not resolved last-wins: body %s", rec.Body.String())

	var rows int
	require.NoError(t, database.Pool.QueryRow(context.Background(), `
		SELECT count(*) FROM org_recommendation_terms
		WHERE org_id = $1 AND recommendation_type = 'container'`,
		testutil.TestOrgID).Scan(&rows))
	assert.Zero(t, rows, "a rejected payload must not store a term")
}

// The dedicated VM terms route has its own loop and its own canonicalizer, so
// the same two rules are asserted there rather than assumed to be shared.
func TestPutVMTermSettings_RejectsDuplicateTermSpellings(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	app, identity := setupVMTermsApp(t)
	engine.InvalidateTermCache(testutil.TestOrgID, "vm")
	t.Cleanup(func() {
		engine.InvalidateTermCache(testutil.TestOrgID, "vm")
		_, _ = database.Pool.Exec(context.Background(),
			`DELETE FROM org_recommendation_terms WHERE org_id = $1 AND recommendation_type = 'vm'`,
			testutil.TestOrgID)
	})

	rec := putVMTerms(t, app, identity, `{"terms":[
		{"name":"short_term","window_days":3,"min_data_days":2},
		{"name":"short","window_days":9,"min_data_days":4}
	]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code,
		"the VM route must reject one term named twice as well: body %s", rec.Body.String())

	var rows int
	require.NoError(t, database.Pool.QueryRow(context.Background(), `
		SELECT count(*) FROM org_recommendation_terms
		WHERE org_id = $1 AND recommendation_type = 'vm'`,
		testutil.TestOrgID).Scan(&rows))
	assert.Zero(t, rows, "a rejected payload must not store a term")
}

// The VM terms route must honour the lock under the display spelling too.
func TestPutVMTermSettings_LockAppliesToDisplaySpelling(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	app, identity := setupVMTermsApp(t)
	engine.InvalidateTermCache(testutil.TestOrgID, "vm")
	t.Cleanup(func() { engine.InvalidateTermCache(testutil.TestOrgID, "vm") })

	t.Setenv("ROS_TERMS_VM_SHORT_WINDOW_DAYS", "9")
	require.True(t, engine.IsTermLocked("vm", "short"),
		"fixture must lock the short term under the ord spelling")

	rec := putVMTerms(t, app, identity,
		`{"terms":[{"name":"short_term","window_days":30,"min_data_days":15}]}`)
	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code,
		"the display spelling names the same locked term: body %s", rec.Body.String())
}

func putTerms(t *testing.T, app *echo.Echo, identity, recommendationType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut,
		"/api/cost-management/v1/recommendations/openshift/settings/terms?recommendation_type="+recommendationType,
		strings.NewReader(body))
	req.Header.Set("X-Rh-Identity", identity)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func setupVMTermsApp(t *testing.T) (*echo.Echo, string) {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	database.DB = testutil.OpenTestGORM(pool)
	database.Pool = pool
	t.Cleanup(func() { database.DB = nil; database.Pool = nil })

	app := echo.New()
	v1 := app.Group("/api/cost-management/v1")
	v1.Use(ros_middleware.Identity)
	v1.PUT("/recommendations/openshift/settings/vm/terms", api.PutVMTermSettings)

	return app, makeIdentityHeader(testutil.TestOrgID)
}

func putVMTerms(t *testing.T, app *echo.Echo, identity, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut,
		"/api/cost-management/v1/recommendations/openshift/settings/vm/terms",
		strings.NewReader(body))
	req.Header.Set("X-Rh-Identity", identity)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}
