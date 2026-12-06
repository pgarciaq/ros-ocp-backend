package api

// #1071: the heavy statement-timeout path for fleet-wide container lists
// existed but never engaged. MapNativeQueryParameters stamps the request
// window (rs.updated_at >= / <) on EVERY call, and the old predicate treated
// any key outside {TagFiltersQueryKey, rs.stale} as narrowing — so the default
// unfiltered month list, the most expensive shape, ran under the regular
// statement timeout while the documented heavy path sat unused.
//
// These tests pin the coupling at the boundary that broke it: the params a
// real bare request produces must select the heavy path.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

func heavyTimeoutSelection(t *testing.T, rawQuery string) bool {
	t.Helper()
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/?"+rawQuery, nil)
	c := e.NewContext(req, httptest.NewRecorder())
	params, err := MapNativeQueryParameters(c)
	require.NoError(t, err)
	return model.NativeListUsesHeavyTimeout(params)
}

func TestNativeListHeavyTimeout_DefaultMonthWindowUsesHeavyPath(t *testing.T) {
	assert.True(t, heavyTimeoutSelection(t, ""),
		"the unfiltered default list scans the whole fleet; the always-present "+
			"rs.updated_at window keys must not be mistaken for narrowing filters")
}

func TestNativeListHeavyTimeout_ExplicitWindowStillFleetWide(t *testing.T) {
	assert.True(t, heavyTimeoutSelection(t, "start_date=2026-10-01&end_date=2026-10-31"),
		"a custom window narrows by time, not by identity — the scan shape is unchanged")
}

func TestNativeListHeavyTimeout_IdentityFiltersUseRegularPath(t *testing.T) {
	for name, query := range map[string]string{
		"cluster":  "filter%5Bcluster%5D=550e8400-e29b-41d4-a716-446655440000",
		"project":  "filter%5Bproject%5D=payments",
		"workload": "filter%5Bworkload%5D=web",
		"idle":     "filter%5Bidle_state%5D=idle",
		"has_gpu":  "filter%5Bhas_gpu%5D=true",
	} {
		t.Run(name, func(t *testing.T) {
			assert.False(t, heavyTimeoutSelection(t, query),
				"an identity filter narrows the scan and must keep the regular timeout")
		})
	}
}
