package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMapQueryParameters(t *testing.T) {
	// setup
	type tests struct {
		name     string
		qinputs  map[string]string
		qoutputs map[string]interface{}
		errmsg   string
	}

	now := time.Now().UTC().Truncate(time.Second)
	firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	startTime := time.Date(2023, 3, 23, 0, 0, 0, 0, time.UTC)
	endTime := time.Date(2023, 3, 24, 0, 0, 0, 0, time.UTC)
	inclusiveEndTime := endTime.Add(24 * time.Hour)

	all_tests := []tests{
		{
			name:    "When start date and end date are not provided",
			qinputs: map[string]string{"start_date": "", "end_date": ""},
			qoutputs: map[string]interface{}{
				"recommendation_sets.monitoring_end_time < ?":  now,
				"recommendation_sets.monitoring_end_time >= ?": firstOfMonth,
				"recommendation_sets.stale = ?":                false,
			},
			errmsg: `The startTime should be 1st of current month. The endTime should the current time.`,
		},
		{
			name:    "When start date and end date are provided",
			qinputs: map[string]string{"start_date": startTime.Format("2006-01-02"), "end_date": endTime.Format("2006-01-02")},
			qoutputs: map[string]interface{}{
				"recommendation_sets.monitoring_end_time < ?":  inclusiveEndTime,
				"recommendation_sets.monitoring_end_time >= ?": startTime,
				"recommendation_sets.stale = ?":                false,
			},
			errmsg: `The recommendation_sets.monitoring_end_time should be less than or equal to end date!
				The recommendation_sets.monitoring_end_time should be greater than or equal to start date!`,
		},
	}

	for _, tt := range all_tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Create a fresh request and recorder for each parallel test
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)

			for k, v := range tt.qinputs {
				c.QueryParams().Add(k, v)
			}
			defer func() {
				// Cleanup query params regardless of test result
				for k := range c.QueryParams() {
					delete(c.QueryParams(), k)
				}
			}()
			result, _ := MapQueryParameters(c)
			if reflect.DeepEqual(result, tt.qoutputs) != true {
				t.Errorf("%s", tt.errmsg)
			}
		})
	}
}

// #874: the legacy mappers behind the Kruize namespace fallback, the Kruize-mode
// container list, the /container compatibility list and the HCP list must carry
// the same filter[stale] tri-state the native mappers do — otherwise a request
// that falls back is answered by rows the native leg just hid.
func TestLegacyMappersApplyStaleTriState(t *testing.T) {
	mappers := map[string]struct {
		mapFn func(echo.Context) (map[string]interface{}, error)
		key   string
	}{
		"container": {MapQueryParameters, "recommendation_sets.stale = ?"},
		"namespace": {MapNamespaceQueryParameters, "namespace_recommendation_sets.stale = ?"},
	}
	for name, m := range mappers {
		m := m
		t.Run(name, func(t *testing.T) {
			cases := []struct {
				query   string
				present bool
				want    interface{}
			}{
				{"", true, false},
				{"?filter%5Bstale%5D=false", true, false},
				{"?filter%5Bstale%5D=only", true, true},
				{"?filter%5Bstale%5D=true", false, nil},
			}
			for _, tc := range cases {
				e := echo.New()
				req := httptest.NewRequest(http.MethodGet, "/"+tc.query, nil)
				c := e.NewContext(req, httptest.NewRecorder())
				got, err := m.mapFn(c)
				require.NoErrorf(t, err, "query %q", tc.query)
				value, present := got[m.key]
				require.Equalf(t, tc.present, present, "query %q: stale predicate presence", tc.query)
				if tc.present {
					assert.Equalf(t, tc.want, value, "query %q: stale predicate value", tc.query)
				}
			}
		})
	}
}

func TestMapNativeCompatQueryParametersUsesUpdatedAt(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/?start_date=2026-10-25&end_date=2026-10-31", nil)
	c := e.NewContext(req, httptest.NewRecorder())

	queryParams, err := MapNativeCompatQueryParameters(c)
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), queryParams["recommendation_sets.updated_at >= ?"])
	assert.Equal(t, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), queryParams["recommendation_sets.updated_at < ?"])
	assert.NotContains(t, queryParams, "recommendation_sets.monitoring_end_time >= ?")
	assert.NotContains(t, queryParams, "recommendation_sets.monitoring_end_time < ?")
}

func TestMapQueryParametersKokuFilterSyntax(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/?filter%5Bproject%5D=alpha&filter%5Bexact%3Aworkload_type%5D=deployment", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	result, err := MapQueryParameters(c)
	require.NoError(t, err)
	assert.Equal(t, []string{"%alpha%"}, result["recommendation_sets.namespace ILIKE ? ESCAPE '\\'"])
	assert.Equal(t, []string{"deployment"}, result["LOWER(recommendation_sets.workload_type) = ?"])
}

func TestMapNativeQueryParametersKokuFilterSyntax(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/?filter%5Bcluster%5D=550e8400-e29b-41d4-a716-446655440000&filter%5Bproject%5D=payments", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	result, err := MapNativeQueryParameters(c)
	require.NoError(t, err)
	assert.Equal(t, []string{"550e8400-e29b-41d4-a716-446655440000"}, result["c.cluster_uuid = ?"])
	assert.Equal(t, []string{"%payments%"}, result["rs.namespace ILIKE ? ESCAPE '\\'"])
}

func TestMapNativeQueryParametersFilterClauses(t *testing.T) {
	workloadCol := "rs.workload"
	workloadTypeCol := "rs.workload_type"

	tests := []struct {
		name        string
		queryParams map[string][]string
		wantErr     bool
		errContains string
		checkResult func(t *testing.T, result map[string]interface{})
	}{
		{
			name:        "workload filter allows display names with parentheses",
			queryParams: map[string][]string{"filter[workload]": {"my-app (prod)"}},
			wantErr:     false,
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"%my-app (prod)%"}, result[workloadCol+" ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "workload_type filter uses case-insensitive exact match",
			queryParams: map[string][]string{"filter[workload_type]": {"deployment"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"deployment"}, result["LOWER("+workloadTypeCol+") = ?"])
				assert.Nil(t, result[workloadTypeCol+" ILIKE ? ESCAPE '\\'"], "workload_type plain param must not use ILIKE")
			},
		},
		{
			name:        "workload_type filter accepts canonical K8s casing",
			queryParams: map[string][]string{"filter[workload_type]": {"DaemonSet"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"daemonset"}, result["LOWER("+workloadTypeCol+") = ?"])
			},
		},
		{
			name:        "workload_type accepts arbitrary CRD types",
			queryParams: map[string][]string{"filter[workload_type]": {"not-a-real-type"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"not-a-real-type"}, result["LOWER("+workloadTypeCol+") = ?"])
			},
		},
		{
			// #997: exclude[term] is a subtraction. Before the fix the exclude
			// family was merged into AllFilterValues and bound as the positive
			// selection, so this request returned exactly the rows it asked to
			// be rid of.
			name:        "term exclude is a subtraction, not a positive selection",
			queryParams: map[string][]string{"exclude[term]": {"long_term"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"long"}, result["rs.term NOT IN ?"])
				assert.Nil(t, result["rs.term IN ?"],
					"an excluded term must never bind as a positive IN")
			},
		},
		{
			name: "term include and exclude compose",
			queryParams: map[string][]string{
				"filter[term]":  {"short_term", "medium_term"},
				"exclude[term]": {"medium_term"},
			},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"short", "medium"}, result["rs.term IN ?"])
				assert.Equal(t, []string{"medium"}, result["rs.term NOT IN ?"])
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			for k, vals := range tt.queryParams {
				for _, v := range vals {
					c.QueryParams().Add(k, v)
				}
			}
			result, err := MapNativeQueryParameters(c)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}
			require.NoError(t, err)
			if tt.checkResult != nil {
				tt.checkResult(t, result)
			}
		})
	}
}

func TestMapNativeNamespaceQueryParameters_TermExclude(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/?exclude%5Bterm%5D=long_term", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	result, err := MapNativeNamespaceQueryParameters(c)
	require.NoError(t, err)
	// #997: the namespace list binds the same merged term list as the
	// container list; an excluded term is a subtraction, never a selection.
	assert.Equal(t, []string{"long"}, result["ns.term NOT IN ?"])
	assert.Nil(t, result["ns.term IN ?"],
		"an excluded term must never bind as a positive IN")
}

// TestMapNativeNamespaceQueryParametersAliasExactAndExclude is #1030 at the
// mapper boundary. The query vocabulary accepts filter[exact:<name>] and
// exclude[<name>] for every alias FilterParamNames returns, so the mapper must
// turn those spellings into clauses. Before the fix the two readers keyed only
// on the canonical name and the request answered 200 with nothing filtered.
func TestMapNativeNamespaceQueryParametersAliasExactAndExclude(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet,
		"/?exclude%5Bnamespace%5D=ns-a&filter%5Bexact%3Anamespace%5D=ns-b", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	result, err := MapNativeNamespaceQueryParameters(c)
	require.NoError(t, err)
	assert.Equal(t, []string{"ns-a"}, result["ns.namespace_name != ?"],
		"exclude[namespace] is the alias spelling the gate accepts; it must subtract ns-a")
	assert.Equal(t, []string{"ns-b"}, result["ns.namespace_name = ?"],
		"filter[exact:namespace] must bind ns-b exactly")
}

// TestMapNativeNamespaceQueryParametersFlatExactAlias covers the flat legacy
// spelling of the same filter: the gate leaves bare top-level parameters alone,
// so before the fix `?exact:namespace=` was accepted and dropped.
func TestMapNativeNamespaceQueryParametersFlatExactAlias(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/?exact%3Anamespace=ns-c", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)

	result, err := MapNativeNamespaceQueryParameters(c)
	require.NoError(t, err)
	assert.Equal(t, []string{"ns-c"}, result["ns.namespace_name = ?"],
		"flat exact:namespace must bind exactly, like filter[exact:namespace]")
}

func TestNormalizedTermFilterIgnoresExclude(t *testing.T) {
	// #997: meta.min_data_days follows the term the rows are projected from.
	// An exclude value selects nothing, so it must not set that term.
	excludeOnly := echo.New().NewContext(
		httptest.NewRequest(http.MethodGet, "/?exclude%5Bterm%5D=long_term", nil),
		httptest.NewRecorder(),
	)
	assert.Equal(t, "", normalizedTermFilter(excludeOnly))

	include := echo.New().NewContext(
		httptest.NewRequest(http.MethodGet, "/?filter%5Bterm%5D=long_term", nil),
		httptest.NewRecorder(),
	)
	assert.Equal(t, "long", normalizedTermFilter(include))
}

func TestMapHistoryQueryParameters_ProjectFilterAlias(t *testing.T) {
	for _, rawQuery := range []string{
		"filter%5Bproject%5D=payments",
		"filter%5Bnamespace%5D=payments",
	} {
		t.Run(rawQuery, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/?"+rawQuery, nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)

			result, err := MapHistoryQueryParameters(c)
			require.NoError(t, err)
			assert.Equal(t, []string{"payments"}, result["h.namespace IN ?"])
		})
	}
}

func TestMapQueryParametersFilterClauses(t *testing.T) {
	containerCol := "recommendation_sets.container_name"
	workloadCol := "recommendation_sets.workload"
	workloadTypeCol := "recommendation_sets.workload_type"
	projectContainerCol := "recommendation_sets.namespace"

	tests := []struct {
		name        string
		queryParams map[string][]string
		wantErr     bool
		errContains string
		checkResult func(t *testing.T, result map[string]interface{})
	}{
		{
			name:        "container include (partial match)",
			queryParams: map[string][]string{"filter[container]": {"web-server"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"%web-server%"}, result[containerCol+" ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "container exact match",
			queryParams: map[string][]string{"filter[exact:container]": {"web-server"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"web-server"}, result[containerCol+" = ?"])
			},
		},
		{
			name:        "container exclude",
			queryParams: map[string][]string{"exclude[container]": {"web-server"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"web-server"}, result[containerCol+" != ?"])
			},
		},
		{
			name: "container exclude and exact together",
			queryParams: map[string][]string{
				"filter[exact:container]": {"api-server"},
				"exclude[container]":      {"web-server"},
			},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"api-server"}, result[containerCol+" = ?"])
				assert.Equal(t, []string{"web-server"}, result[containerCol+" != ?"])
			},
		},
		{
			name:        "workload exact match",
			queryParams: map[string][]string{"filter[exact:workload]": {"my-deploy"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"my-deploy"}, result[workloadCol+" = ?"])
			},
		},
		{
			name:        "workload exclude",
			queryParams: map[string][]string{"exclude[workload]": {"my-deploy"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"my-deploy"}, result[workloadCol+" != ?"])
			},
		},
		{
			name:        "workload_type filter uses case-insensitive exact match",
			queryParams: map[string][]string{"filter[workload_type]": {"deployment"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"deployment"}, result["LOWER("+workloadTypeCol+") = ?"])
				assert.Nil(t, result[workloadTypeCol+" ILIKE ? ESCAPE '\\'"], "workload_type plain param must not use ILIKE")
			},
		},
		{
			name:        "workload_type exact match",
			queryParams: map[string][]string{"filter[exact:workload_type]": {"deployment"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"deployment"}, result["LOWER("+workloadTypeCol+") = ?"])
			},
		},
		{
			name:        "workload_type exclude",
			queryParams: map[string][]string{"exclude[workload_type]": {"daemonset"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"daemonset"}, result["LOWER("+workloadTypeCol+") != ?"])
			},
		},
		{
			name:        "workload_type accepts arbitrary CRD types (namespace handler)",
			queryParams: map[string][]string{"filter[workload_type]": {"not-a-real-type"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"not-a-real-type"}, result["LOWER("+workloadTypeCol+") = ?"])
			},
		},
		{
			name:        "project exact match",
			queryParams: map[string][]string{"filter[exact:project]": {"default"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"default"}, result[projectContainerCol+" = ?"])
			},
		},
		{
			name:        "project exclude",
			queryParams: map[string][]string{"exclude[project]": {"kube-system"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"kube-system"}, result[projectContainerCol+" != ?"])
			},
		},
		{
			name:        "exclude and exact same container value - error",
			queryParams: map[string][]string{"exclude[container]": {"web"}, "filter[exact:container]": {"web"}},
			wantErr:     true,
			errContains: "exclude and exact cannot share values",
		},
		{
			name:        "project koku filter bracket syntax",
			queryParams: map[string][]string{"filter[project]": {"payments,frontend"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := projectContainerCol + " ILIKE ? ESCAPE '\\' OR " + projectContainerCol + " ILIKE ? ESCAPE '\\'"
				assert.Equal(t, []string{"%payments%", "%frontend%"}, result[key])
			},
		},
		{
			name:        "container koku filter partial match",
			queryParams: map[string][]string{"filter[container]": {"web-server"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Equal(t, []string{"%web-server%"}, result[containerCol+" ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "container partial match multiple values",
			queryParams: map[string][]string{"filter[container]": {"web-server", "api-server"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := containerCol + " ILIKE ? ESCAPE '\\' OR " + containerCol + " ILIKE ? ESCAPE '\\'"
				assert.Equal(t, []string{"%web-server%", "%api-server%"}, result[key])
			},
		},
		{
			name:        "container exact match multiple values",
			queryParams: map[string][]string{"filter[exact:container]": {"web-server", "api-server"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := containerCol + " = ? OR " + containerCol + " = ?"
				assert.Equal(t, []string{"web-server", "api-server"}, result[key])
			},
		},
		{
			name:        "workload partial match multiple values",
			queryParams: map[string][]string{"filter[workload]": {"cart-svc", "pay-svc"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := workloadCol + " ILIKE ? ESCAPE '\\' OR " + workloadCol + " ILIKE ? ESCAPE '\\'"
				assert.Equal(t, []string{"%cart-svc%", "%pay-svc%"}, result[key])
			},
		},
		{
			name:        "project partial match multiple values",
			queryParams: map[string][]string{"filter[project]": {"ns-alpha", "ns-beta"}},
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := projectContainerCol + " ILIKE ? ESCAPE '\\' OR " + projectContainerCol + " ILIKE ? ESCAPE '\\'"
				assert.Equal(t, []string{"%ns-alpha%", "%ns-beta%"}, result[key])
			},
		},
		{
			name:        "container exceeds max length - passes through (sanitization skipped)",
			queryParams: map[string][]string{"filter[container]": {strings.Repeat("a", model.NamespaceMaxLen+1)}},
			wantErr:     false,
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := containerCol + " ILIKE ? ESCAPE '\\'"
				val, ok := result[key]
				assert.True(t, ok, "oversized container should still produce a clause")
				assert.Equal(t, []string{"%" + strings.Repeat("a", model.NamespaceMaxLen+1) + "%"}, val)
			},
		},
		{
			name:        "project exceeds max length - passes through (sanitization skipped)",
			queryParams: map[string][]string{"filter[project]": {strings.Repeat("a", model.NamespaceMaxLen+1)}},
			wantErr:     false,
			checkResult: func(t *testing.T, result map[string]interface{}) {
				key := projectContainerCol + " ILIKE ? ESCAPE '\\'"
				val, ok := result[key]
				assert.True(t, ok, "oversized project should still produce a clause")
				assert.Equal(t, []string{"%" + strings.Repeat("a", model.NamespaceMaxLen+1) + "%"}, val)
			},
		},
		{
			name: "multiple filters exceed max length - both pass through",
			queryParams: map[string][]string{
				"filter[container]": {strings.Repeat("a", model.NamespaceMaxLen+1)},
				"filter[project]":   {strings.Repeat("b", model.NamespaceMaxLen+1)},
			},
			wantErr: false,
			checkResult: func(t *testing.T, result map[string]interface{}) {
				assert.Contains(t, result, containerCol+" ILIKE ? ESCAPE '\\'")
				assert.Contains(t, result, projectContainerCol+" ILIKE ? ESCAPE '\\'")
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			c := e.NewContext(req, rec)
			for k, vals := range tt.queryParams {
				for _, v := range vals {
					c.QueryParams().Add(k, v)
				}
			}
			result, err := MapQueryParameters(c)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}
			assert.NoError(t, err)
			if tt.checkResult != nil {
				tt.checkResult(t, result)
			}
		})
	}
}

var FlattenedCSVHeaderFixture = []string{
	"id",
	"cluster_uuid",
	"cluster_alias",
	"container",
	"project",
	"workload",
	"workload_type",
	"last_reported",
	"source_id",
	"current_cpu_limit_amount",
	"current_cpu_limit_format",
	"current_memory_limit_amount",
	"current_memory_limit_format",
	"current_cpu_request_amount",
	"current_cpu_request_format",
	"current_memory_request_amount",
	"current_memory_request_format",
	"monitoring_end_time",
	"recommendation_term",
	"duration_in_hours",
	"monitoring_start_time",
	"recommendation_type",
	"config_cpu_limit_amount",
	"config_cpu_limit_format",
	"config_memory_limit_amount",
	"config_memory_limit_format",
	"config_cpu_request_amount",
	"config_cpu_request_format",
	"config_memory_request_amount",
	"config_memory_request_format",
	"variation_cpu_limit_amount",
	"variation_cpu_limit_format",
	"variation_memory_limit_amount",
	"variation_memory_limit_format",
	"variation_cpu_request_amount",
	"variation_cpu_request_format",
	"variation_memory_request_amount",
	"variation_memory_request_format",
	"hosted_cluster_id",
	"management",
	"incomplete",
}

func TestFlattenedCSVHeader(t *testing.T) {
	header := FlattenedCSVHeader
	assert.Len(t, header, len(FlattenedCSVHeaderFixture), "header length mismatch")
	assert.Equal(t, FlattenedCSVHeaderFixture, header, "header content or order is incorrect")
}

func buildClauseForParam(param string, includeVals, exactVals, excludeVals []string, column string) (map[string]any, error) {
	maxLen, allowDot := model.NamespaceMaxLen, false
	if param == "cluster" {
		maxLen, allowDot = model.ClusterMaxLen, true
	}
	return buildSQLClauseWithFilterType(param, includeVals, exactVals, excludeVals, column, maxLen, allowDot, false, "org-clause-test")
}

func TestBuildSQLClauseWithFilterType(t *testing.T) {
	projectCol := "namespace_recommendation_sets.namespace_name"

	tests := []struct {
		name        string
		param       string
		includeVals []string
		exactVals   []string
		excludeVals []string
		column      string
		wantErr     bool
		errContains string
		checkClause func(t *testing.T, clause map[string]any)
	}{
		{
			name:        "include only, project",
			param:       "project",
			includeVals: []string{"foo"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				key := projectCol + " ILIKE ? ESCAPE '\\'"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"%foo%"}, clause[key])
			},
		},
		{
			name:      "exact only, project",
			param:     "project",
			exactVals: []string{"foo"},
			column:    projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				key := projectCol + " = ?"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"foo"}, clause[key])
			},
		},
		{
			name:        "exclude only, project",
			param:       "project",
			excludeVals: []string{"foo"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				key := projectCol + " != ?"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"foo"}, clause[key])
			},
		},
		{
			name:      "cluster with UUID, exact",
			param:     "cluster",
			exactVals: []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"},
			column:    "",
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				assert.Contains(t, clause, "clusters.cluster_uuid = ?")
				assert.Equal(t, []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"}, clause["clusters.cluster_uuid = ?"])
			},
		},
		{
			name:        "cluster with alias, include",
			param:       "cluster",
			includeVals: []string{"foo-cluster"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				assert.Contains(t, clause, "clusters.cluster_alias ILIKE ? ESCAPE '\\'")
				assert.Equal(t, []string{"%foo-cluster%"}, clause["clusters.cluster_alias ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "cluster with alias, exclude",
			param:       "cluster",
			excludeVals: []string{"foo-cluster"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				assert.Contains(t, clause, "LOWER(clusters.cluster_alias) != LOWER(?)")
				assert.Equal(t, []string{"foo-cluster"}, clause["LOWER(clusters.cluster_alias) != LOWER(?)"], "the raw value binds; the comparison is case-insensitive in SQL")
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			clause, err := buildClauseForParam(tt.param, tt.includeVals, tt.exactVals, tt.excludeVals, tt.column)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}
			assert.NoError(t, err)
			if tt.checkClause != nil {
				tt.checkClause(t, clause)
			}
		})
	}
}

// TestParseClusterParams_OuterColumn pins #601: with an outer uuid column
// (container path) UUIDs map directly and aliases become a clusters
// subquery, per mode. Empty outer column preserves legacy clusters.* keys
// (namespace compat — byte-identical, untouched).
func TestParseClusterParams_OuterColumn(t *testing.T) {
	outer := "recommendation_sets.cluster_uuid"

	// #797: the subquery is org-scoped, the org bound FIRST — an unscoped
	// resolution crosses tenant boundaries on colliding UUIDs, and a
	// swapped binding resolves aliases against the wrong predicate.
	const org = "org-clause-test"

	clauses, vals, err := parseClusterParams("11111111-1111-1111-1111-111111111111", FilterModeInclude, outer, org)
	require.NoError(t, err)
	assert.Equal(t, []string{outer + " = ?"}, clauses)
	assert.Equal(t, []string{"11111111-1111-1111-1111-111111111111"}, vals)

	clauses, vals, err = parseClusterParams("some-alias", FilterModeInclude, outer, org)
	require.NoError(t, err)
	assert.Equal(t, []string{outer + " IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND cluster_alias ILIKE ? ESCAPE '\\')"}, clauses)
	assert.Equal(t, []string{org, "%some-alias%"}, vals)

	clauses, vals, err = parseClusterParams("some-alias", FilterModeExact, outer, org)
	require.NoError(t, err)
	assert.Equal(t, []string{outer + " IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND LOWER(cluster_alias) = LOWER(?))"}, clauses)
	assert.Equal(t, []string{org, "some-alias"}, vals)

	clauses, vals, err = parseClusterParams("some-alias", FilterModeExclude, outer, org)
	require.NoError(t, err)
	assert.Equal(t, []string{outer + " NOT IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND LOWER(cluster_alias) = LOWER(?))"}, clauses)
	assert.Equal(t, []string{org, "some-alias"}, vals)

	// The empty org (identity-less unit-test contexts) fails closed: the
	// predicate still binds, matching no rows.
	clauses, vals, err = parseClusterParams("some-alias", FilterModeInclude, outer, "")
	require.NoError(t, err)
	assert.Equal(t, []string{outer + " IN (SELECT cluster_uuid FROM clusters WHERE org_id = ? AND cluster_alias ILIKE ? ESCAPE '\\')"}, clauses)
	assert.Equal(t, []string{"", "%some-alias%"}, vals)

	clauses, _, err = parseClusterParams("some-alias", FilterModeInclude, "", org)
	require.NoError(t, err)
	assert.Equal(t, []string{"clusters.cluster_alias ILIKE ? ESCAPE '\\'"}, clauses)
}

func TestBuildSQLClauseWithFilterTypeConflict(t *testing.T) {
	projectCol := "namespace_recommendation_sets.namespace_name"

	tests := []struct {
		name        string
		param       string
		includeVals []string
		exactVals   []string
		excludeVals []string
		column      string
		errContains string
	}{
		{
			name:        "exclude and include same value - error",
			param:       "project",
			includeVals: []string{"foo"},
			excludeVals: []string{"foo"},
			column:      projectCol,
			errContains: "exclude and include cannot share values",
		},
		{
			name:        "exclude and exact same value - error",
			param:       "cluster",
			exactVals:   []string{"prod-cluster"},
			excludeVals: []string{"prod-cluster"},
			column:      "",
			errContains: "exclude and exact cannot share values",
		},
		{
			// #973: exclude matches the alias case-insensitively, so a value
			// that differs only in case is the same cluster and would empty the
			// page if both were applied.
			name:        "cluster exclude and include differ only in case - error",
			param:       "cluster",
			includeVals: []string{"PROD-CLUSTER"},
			excludeVals: []string{"prod-cluster"},
			column:      "",
			errContains: "exclude and include cannot share values",
		},
		{
			// Other parameters keep the exact comparison their matching uses:
			// `filter[namespace]` is case-sensitive, so Foo and foo are two
			// different namespaces and the request is not self-contradictory.
			name:        "namespace exclude and include differ only in case - allowed",
			param:       "project",
			includeVals: []string{"Foo"},
			excludeVals: []string{"foo"},
			column:      projectCol,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			_, err := buildClauseForParam(tt.param, tt.includeVals, tt.exactVals, tt.excludeVals, tt.column)
			if tt.errContains == "" {
				assert.NoError(t, err, "only the cluster parameter compares case-insensitively")
				return
			}
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tt.errContains)
		})
	}
}

func TestBuildSQLClauseWithFilterTypeMultipleParams(t *testing.T) {
	projectCol := "namespace_recommendation_sets.namespace_name"

	tests := []struct {
		name        string
		param       string
		includeVals []string
		exactVals   []string
		excludeVals []string
		column      string
		checkClause func(t *testing.T, clause map[string]any)
	}{
		{
			name:        "project exact and include same value - exact priority",
			param:       "project",
			includeVals: []string{"foo"},
			exactVals:   []string{"foo"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				assert.Equal(t, []string{"foo"}, clause[projectCol+" = ?"])
			},
		},
		{
			name:        "project exact and include different values - both",
			param:       "project",
			includeVals: []string{"foo"},
			exactVals:   []string{"bar"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 2)
				assert.Equal(t, []string{"bar"}, clause[projectCol+" = ?"])
				assert.Equal(t, []string{"%foo%"}, clause[projectCol+" ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "project include multiple values",
			param:       "project",
			includeVals: []string{"foo", "bar"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				key := projectCol + " ILIKE ? ESCAPE '\\' OR " + projectCol + " ILIKE ? ESCAPE '\\'"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"%foo%", "%bar%"}, clause[key])
			},
		},
		{
			name:        "project exclude and include different values",
			param:       "project",
			includeVals: []string{"foo"},
			excludeVals: []string{"bar"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 2)
				assert.Equal(t, []string{"bar"}, clause[projectCol+" != ?"])
				assert.Equal(t, []string{"%foo%"}, clause[projectCol+" ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "cluster include and exact different values - both",
			param:       "cluster",
			includeVals: []string{"prod"},
			exactVals:   []string{"dev"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 2)
				assert.Equal(t, []string{"%prod%"}, clause["clusters.cluster_alias ILIKE ? ESCAPE '\\'"])
				assert.Equal(t, []string{"dev"}, clause["LOWER(clusters.cluster_alias) = LOWER(?)"])
			},
		},
		{
			name:        "cluster include, exact, exclude - all different values",
			param:       "cluster",
			includeVals: []string{"prod"},
			exactVals:   []string{"dev"},
			excludeVals: []string{"staging"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 3)
				assert.Equal(t, []string{"staging"}, clause["LOWER(clusters.cluster_alias) != LOWER(?)"])
				assert.Equal(t, []string{"dev"}, clause["LOWER(clusters.cluster_alias) = LOWER(?)"])
				assert.Equal(t, []string{"%prod%"}, clause["clusters.cluster_alias ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "project include, exact, exclude - all different values",
			param:       "project",
			includeVals: []string{"foo"},
			exactVals:   []string{"bar"},
			excludeVals: []string{"baz"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 3)
				assert.Equal(t, []string{"baz"}, clause[projectCol+" != ?"])
				assert.Equal(t, []string{"bar"}, clause[projectCol+" = ?"])
				assert.Equal(t, []string{"%foo%"}, clause[projectCol+" ILIKE ? ESCAPE '\\'"])
			},
		},
		{
			name:        "cluster UUID exact takes precedence over include when same value",
			param:       "cluster",
			includeVals: []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"},
			exactVals:   []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				assert.Len(t, clause, 1)
				assert.Contains(t, clause, "clusters.cluster_uuid = ?")
				assert.Equal(t, []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"}, clause["clusters.cluster_uuid = ?"])
			},
		},
		{
			name:        "cluster include multiple values",
			param:       "cluster",
			includeVals: []string{"prod", "dev"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				key := "clusters.cluster_alias ILIKE ? ESCAPE '\\' OR clusters.cluster_alias ILIKE ? ESCAPE '\\'"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"%prod%", "%dev%"}, clause[key])
			},
		},
		{
			name:        "cluster include multiple UUIDs",
			param:       "cluster",
			includeVals: []string{"1b36b20f-7fa0-4454-a6d2-008294e06378", "a1b2c3d4-e5f6-7890-abcd-ef1234567890"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				key := "clusters.cluster_uuid = ? OR clusters.cluster_uuid = ?"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"1b36b20f-7fa0-4454-a6d2-008294e06378", "a1b2c3d4-e5f6-7890-abcd-ef1234567890"}, clause[key])
			},
		},
		{
			name:      "cluster exact multiple values",
			param:     "cluster",
			exactVals: []string{"prod", "dev"},
			column:    "",
			checkClause: func(t *testing.T, clause map[string]any) {
				key := "LOWER(clusters.cluster_alias) = LOWER(?) OR LOWER(clusters.cluster_alias) = LOWER(?)"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"prod", "dev"}, clause[key])
			},
		},
		{
			name:      "project exact multiple values",
			param:     "project",
			exactVals: []string{"foo", "bar"},
			column:    projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				key := projectCol + " = ? OR " + projectCol + " = ?"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"foo", "bar"}, clause[key])
			},
		},
		{
			name:        "project exclude multiple values",
			param:       "project",
			excludeVals: []string{"foo", "bar"},
			column:      projectCol,
			checkClause: func(t *testing.T, clause map[string]any) {
				key := projectCol + " != ? AND " + projectCol + " != ?"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"foo", "bar"}, clause[key])
			},
		},
		{
			name:        "cluster exclude multiple values",
			param:       "cluster",
			excludeVals: []string{"prod", "dev"},
			column:      "",
			checkClause: func(t *testing.T, clause map[string]any) {
				key := "LOWER(clusters.cluster_alias) != LOWER(?) AND LOWER(clusters.cluster_alias) != LOWER(?)"
				assert.Contains(t, clause, key)
				assert.Equal(t, []string{"prod", "dev"}, clause[key])
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			clause, err := buildClauseForParam(tt.param, tt.includeVals, tt.exactVals, tt.excludeVals, tt.column)
			assert.NoError(t, err)
			if tt.checkClause != nil {
				tt.checkClause(t, clause)
			}
		})
	}

	t.Run("cluster exact UUID and project exclude - both in single request", func(t *testing.T) {
		clusterClause, err := buildClauseForParam("cluster", nil, []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"}, nil, "")
		assert.NoError(t, err)
		projectClause, err := buildClauseForParam("project", nil, nil, []string{"baz"}, projectCol)
		assert.NoError(t, err)

		queryParams := make(map[string]any)
		maps.Copy(queryParams, clusterClause)
		maps.Copy(queryParams, projectClause)

		assert.Contains(t, queryParams, "clusters.cluster_uuid = ?")
		assert.Contains(t, queryParams, projectCol+" != ?")
		assert.Equal(t, []string{"1b36b20f-7fa0-4454-a6d2-008294e06378"}, queryParams["clusters.cluster_uuid = ?"])
		assert.Equal(t, []string{"baz"}, queryParams[projectCol+" != ?"])
	})
}

func ptr64(v int64) *int64      { return &v }
func ptrF32(v float32) *float32 { return &v }

func TestGenerateNativeCSV(t *testing.T) {
	results := []model.NativeContainerResult{
		{
			ClusterUUID:  "c1",
			ClusterAlias: "cluster-1",
			Container:    "app",
			Project:      "ns1",
			Workload:     "deploy-a",
			WorkloadType: "deployment",
			SourceID:     "s1",
			LastReported: "2026-04-07T00:00:00Z",
			IdleState:    "active",
			Recommendations: map[string]model.TermRecommendation{
				"short_term": {
					Cost: &model.EngineRecommendation{
						CPURequestMillicores: ptr64(100),
						CPULimitMillicores:   ptr64(200),
						MemRequestKiB:        ptr64(2048),
						MemLimitKiB:          ptr64(4096),
						ConfidenceLevel:      ptrF32(0.85),
					},
					Performance: &model.EngineRecommendation{
						CPURequestMillicores: ptr64(300),
						ConfidenceLevel:      ptrF32(0.90),
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	err := GenerateNativeCSV(context.Background(), &buf, results)
	require.NoError(t, err)

	reader := csv.NewReader(&buf)
	records, err := reader.ReadAll()
	require.NoError(t, err)

	assert.Equal(t, NativeCSVHeader, records[0])
	assert.Len(t, records, 3) // header + 2 engine rows

	costRow := records[1]
	assert.Equal(t, "c1", costRow[0])
	assert.Equal(t, "", costRow[8])        // pod_count_min (nil replicas)
	assert.Equal(t, "", costRow[9])        // pod_count_max
	assert.Equal(t, "", costRow[10])       // pod_count_avg
	assert.Equal(t, "", costRow[11])       // estimated_monthly_savings (nil)
	assert.Equal(t, "", costRow[12])       // cpu_savings (nil)
	assert.Equal(t, "", costRow[13])       // memory_savings (nil)
	assert.Equal(t, "", costRow[14])       // estimated_monthly_waste
	assert.Equal(t, "", costRow[15])       // estimated_monthly_waste_currency
	assert.Equal(t, "", costRow[16])       // currency (nil savings)
	assert.Equal(t, "active", costRow[17]) // idle_state default
	assert.Equal(t, "short_term", costRow[22])
	assert.Equal(t, "cost", costRow[23])
	assert.Equal(t, "100", costRow[24])
	assert.Equal(t, "200", costRow[25])
	assert.Equal(t, "2048", costRow[26])
	assert.Equal(t, "4096", costRow[27])

	perfRow := records[2]
	assert.Equal(t, "performance", perfRow[23])
	assert.Equal(t, "300", perfRow[24])
}

func TestGenerateNativeCSV_Empty(t *testing.T) {
	var buf bytes.Buffer
	err := GenerateNativeCSV(context.Background(), &buf, nil)
	require.NoError(t, err)

	reader := csv.NewReader(&buf)
	records, err := reader.ReadAll()
	require.NoError(t, err)
	assert.Len(t, records, 1) // header only
}
