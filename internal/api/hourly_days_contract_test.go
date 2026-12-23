package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

type hourlyDaysContractCase struct {
	name        string
	query       string
	wantStatus  int
	wantDays    int
	wantMessage string
}

func hourlyDaysContractCases() []hourlyDaysContractCase {
	const valid = " (valid: positive integer >= 1; values above 90 are capped at 90)"
	return []hourlyDaysContractCase{
		{
			name:       "filter spelling remains valid",
			query:      "filter[days]=7",
			wantStatus: http.StatusOK,
			wantDays:   7,
		},
		{
			name:       "flat spelling wins between valid values",
			query:      "days=7&filter[days]=30",
			wantStatus: http.StatusOK,
			wantDays:   7,
		},
		{
			name:       "positive integer larger than the platform int still caps",
			query:      "days=9999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999999",
			wantStatus: http.StatusOK,
			wantDays:   90,
		},
		{
			name:        "flat non-numeric",
			query:       "days=abc",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid days value: "abc"` + valid,
		},
		{
			name:        "flat zero",
			query:       "days=0",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid days value: "0"` + valid,
		},
		{
			name:        "flat negative",
			query:       "days=-3",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid days value: "-3"` + valid,
		},
		{
			name:        "flat fractional",
			query:       "days=1.5",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid days value: "1.5"` + valid,
		},
		{
			name:        "flat empty",
			query:       "days=",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid days value: ""` + valid,
		},
		{
			name:        "filter non-numeric",
			query:       "filter[days]=abc",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid filter[days] value: "abc"` + valid,
		},
		{
			name:        "filter empty",
			query:       "filter[days]=",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid filter[days] value: ""` + valid,
		},
		{
			name:        "invalid bracket value is not hidden by valid flat winner",
			query:       "days=7&filter[days]=abc",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid filter[days] value: "abc"` + valid,
		},
		{
			name:        "invalid flat value is not hidden by valid bracket value",
			query:       "days=abc&filter[days]=7",
			wantStatus:  http.StatusBadRequest,
			wantMessage: `invalid days value: "abc"` + valid,
		},
	}
}

func exerciseHourlyDaysContract(
	t *testing.T,
	app *echo.Echo,
	path string,
	cases []hourlyDaysContractCase,
) {
	t.Helper()
	identityHeader := makeIdentityHeader(testutil.TestOrgID)
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path+tt.query, nil)
			req.Header.Set("X-Rh-Identity", identityHeader)
			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, req)

			require.Equal(t, tt.wantStatus, rec.Code, "body: %s", rec.Body.String())
			if tt.wantStatus == http.StatusOK {
				var resp struct {
					Meta struct {
						Days int `json:"days"`
					} `json:"meta"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				// A valid filter spelling and valid flat precedence must not
				// silently fall back to the 14-day default.
				assert.Equal(t, tt.wantDays, resp.Meta.Days)
				return
			}

			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, "error", body["status"])
			// The status alone is insufficient: the body must identify the
			// offending spelling and the accepted positive-integer range.
			assert.Equal(t, tt.wantMessage, body["message"])
		})
	}
}

// Both hourly routes share the resolver, but each owns its own handler wiring
// and 400 branch. Exercise both surfaces with the same adversarial matrix.
func TestHourlyRoutesDaysContract(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	useVMHourlyPool(t, pool)
	seedVMHourlyFixtures(t, ctx)
	seedNodeHourlyFixtures(t, ctx)

	cases := hourlyDaysContractCases()
	vmBase := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/vm/hourly-activity?cluster_uuid=%s&vm_name=test-vm&namespace=%s&",
		testutil.TestClusterUUID, testutil.TestNamespace,
	)
	nodeBase := fmt.Sprintf(
		"/api/cost-management/v1/recommendations/openshift/node/worker-01/hourly-utilization?cluster_uuid=%s&",
		testutil.TestClusterUUID,
	)

	t.Run("vm", func(t *testing.T) {
		exerciseHourlyDaysContract(t, vmHourlyApp(), vmBase, cases)
	})
	t.Run("node", func(t *testing.T) {
		exerciseHourlyDaysContract(t, nodeHourlyApp(), nodeBase, cases)
	})
}
