package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

type task10PageMeta struct {
	Count      int    `json:"count"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
	HasNext    bool   `json:"has_next"`
	NextCursor string `json:"next_cursor"`
}

func task10GetPage(t testing.TB, e http.Handler, path string, query url.Values) ([]map[string]json.RawMessage, task10PageMeta) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path+"?"+query.Encode(), nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Meta task10PageMeta               `json:"meta"`
		Data []map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Data, resp.Meta
}

func task10Names(rows []map[string]json.RawMessage, key string) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		var value string
		_ = json.Unmarshal(row[key], &value)
		out = append(out, value)
	}
	return out
}

func task10SeedNamespaceCursorRows(t *testing.T, orgID, cluster string) {
	t.Helper()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))
	for _, namespace := range []string{"ns-a", "ns-b", "ns-c", "ns-d", "ns-e"} {
		task8aInsertNamespaceGroupRow(t, orgID, cluster, task8aNamespaceGroupRow{
			namespace: namespace,
		})
	}
}

func task10SeedClusterCursorRows(t *testing.T, orgID, cluster string) {
	t.Helper()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))
	for _, name := range []string{"crq-a", "crq-b", "crq-c", "crq-d", "crq-e"} {
		task8aInsertClusterGroupRow(t, orgID, cluster, task8aClusterGroupRow{name: name})
	}
}

// A parseable cursor that cannot apply to this request (direction, order-by, or
// flat/grouped mode changed) restarts at page 1. It must not leave the
// caller-supplied offset in force.
func TestTask10NamespaceParseableInapplicableCursorResetsOffset(t *testing.T) {
	orgID := "org-task10-ns-offset"
	cluster := "550e8400-e29b-41d4-a716-446655441001"
	e := setupQuotaRecommendationsHandler(t, orgID)
	task10SeedNamespaceCursorRows(t, orgID, cluster)

	cursor := EncodeQuotaCursor(QuotaCursor{
		ClusterUUID: cluster,
		Namespace:   "ns-b",
		QuotaName:   "budget",
		SortValue:   json.RawMessage(`"ns-b"`),
		OrderBy:     "namespace",
		SortState:   "known",
		OrderHow:    "desc",
		Mode:        "flat",
	})
	rows, meta := task10GetPage(t, e,
		"/api/cost-management/v1/recommendations/openshift/quota",
		url.Values{
			"order_by":  {"namespace"},
			"order_how": {"asc"},
			"limit":     {"2"},
			"offset":    {"2"},
			"after":     {cursor},
		})
	assert.Zero(t, meta.Offset)
	assert.Equal(t, []string{"ns-a", "ns-b"}, task10Names(rows, "namespace"))
}

func TestTask10ClusterParseableInapplicableCursorResetsOffset(t *testing.T) {
	orgID := "org-task10-crq-offset"
	cluster := "550e8400-e29b-41d4-a716-446655441002"
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	task10SeedClusterCursorRows(t, orgID, cluster)

	cursor := EncodeClusterQuotaCursor(ClusterQuotaCursor{
		ClusterUUID:      cluster,
		ClusterQuotaName: "crq-b",
		SortValue:        json.RawMessage(`"crq-b"`),
		OrderBy:          "cluster_quota_name",
		SortState:        "known",
		OrderHow:         "desc",
		Mode:             "flat",
	})
	rows, meta := task10GetPage(t, e,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota",
		url.Values{
			"order_by":  {"cluster_quota_name"},
			"order_how": {"asc"},
			"limit":     {"2"},
			"offset":    {"2"},
			"after":     {cursor},
		})
	assert.Zero(t, meta.Offset)
	assert.Equal(t, []string{"crq-a", "crq-b"}, task10Names(rows, "cluster_quota_name"))
}

func TestTask10FlatGroupedCursorModeChangeRestarts(t *testing.T) {
	orgID := "org-task10-ns-mode"
	cluster := "550e8400-e29b-41d4-a716-446655441003"
	e := setupQuotaRecommendationsHandler(t, orgID)
	task10SeedNamespaceCursorRows(t, orgID, cluster)

	_, first := task10GetPage(t, e,
		"/api/cost-management/v1/recommendations/openshift/quota",
		url.Values{"limit": {"2"}})
	require.NotEmpty(t, first.NextCursor)

	rows, meta := task10GetPage(t, e,
		"/api/cost-management/v1/recommendations/openshift/quota",
		url.Values{
			"group_by": {"cluster"},
			"limit":    {"2"},
			"offset":   {"2"},
			"after":    {first.NextCursor},
		})
	assert.Zero(t, meta.Offset)
	require.Len(t, rows, 1)
	assert.Equal(t, cluster, task10Names(rows, "cluster_uuid")[0])

	groupedCursor := EncodeQuotaCursor(QuotaCursor{
		GroupKey:  cluster,
		SortState: "known",
		OrderHow:  "asc",
		Mode:      "grouped",
	})
	rows, meta = task10GetPage(t, e,
		"/api/cost-management/v1/recommendations/openshift/quota",
		url.Values{
			"limit":  {"2"},
			"offset": {"2"},
			"after":  {groupedCursor},
		})
	assert.Zero(t, meta.Offset)
	assert.Equal(t, []string{"ns-a", "ns-b"}, task10Names(rows, "namespace"))
}

func TestTask10MalformedCursorKeepsBadRequest(t *testing.T) {
	orgID := "org-task10-bad-cursor"
	e := setupQuotaRecommendationsHandler(t, orgID)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?after=not-valid-base64!!!", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
