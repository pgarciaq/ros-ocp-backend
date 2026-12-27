package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// task1233RawObject fetches one top-level JSON object (detail responses).
func task1233RawObject(t *testing.T, h http.Handler, path string) map[string]json.RawMessage {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var obj map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &obj))
	return obj
}

// task1233AssertCPURequestUsedNull proves the fixture really carries an applicable
// unknown used value, so the derived-field assertions cannot pass for the
// wrong reason (e.g. a row with no public inputs at all).
func task1233AssertCPURequestUsedNull(t *testing.T, obj map[string]json.RawMessage) {
	t.Helper()
	const resource = "cpu_request_millicores"
	raw, ok := obj["quota_used"]
	require.True(t, ok, "missing quota_used in %s", obj)
	var used map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &used))
	value, ok := used[resource]
	require.True(t, ok, "missing %s in quota_used: %s", resource, raw)
	assert.Equal(t, "null", string(value),
		"%s must be explicit null (applicable unknown), got %s", resource, value)
}

func task1233AssertNoDerivedClaims(t *testing.T, obj map[string]json.RawMessage, context string) {
	t.Helper()
	assert.False(t, task8aHasJSONKey(obj, "capacity_freed"),
		"%s: legacy marker-0 ambiguous zero used must not expose a capacity_freed claim (D3/D7 unknown-to-zero)", context)
	assert.False(t, task8aHasJSONKey(obj, "estimated_savings"),
		"%s: incomplete public inputs must not expose estimated_savings, including a recalculated zero (D7 unknown-to-zero)", context)
}

// Legacy marker-0 rows predate capacity_complete. Their ambiguous zero used
// values are unknown under D3, so a stale persisted capacity tuple and a
// recalculated zero savings value are not public claims. This covers the
// namespace list and detail paths, which read capacity_complete directly.
func TestNamespaceLegacyAmbiguousUsedSuppressesDerivedClaims(t *testing.T) {
	orgID := "org-legacy-derived-ns-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409c1"
	e := setupQuotaRecommendationsHandler(t, orgID)
	e.GET("/api/cost-management/v1/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertNamespaceGroupRow(t, orgID, cluster, task8aNamespaceGroupRow{
		namespace: "ns-legacy-ambiguous", usedMarker: 0,
		cpuHard: ptr64(10000), cpuUsed: ptr64(0), cpuRec: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(0), memRec: ptr64(4 * task8aGiB),
		capacityComplete: false, savingsCents: ptr64(0),
		savedCPU: ptr64(900), savedMem: ptr64(0),
	})

	listPath := "/api/cost-management/v1/recommendations/openshift/quota"
	req := httptest.NewRequest(http.MethodGet, listPath, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	raw := task8aRawGroupData(t, rec.Body.Bytes())
	require.Len(t, raw, 1)
	task1233AssertCPURequestUsedNull(t, raw[0])
	task1233AssertNoDerivedClaims(t, raw[0], "namespace list")

	detail := task1233RawObject(t, e, listPath+"/detail?cluster_uuid="+cluster+
		"&namespace=ns-legacy-ambiguous&quota_name=budget")
	task1233AssertCPURequestUsedNull(t, detail)
	task1233AssertNoDerivedClaims(t, detail, "namespace detail")

	csvReq := httptest.NewRequest(http.MethodGet, listPath+"?format=csv", nil)
	csvRec := httptest.NewRecorder()
	e.ServeHTTP(csvRec, csvReq)
	require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
	csvRow := task8aCSVRow(t, csvRec.Body.Bytes())
	assert.Empty(t, csvRow["capacity_freed_cpu_millicores"],
		"CSV must not export legacy ambiguous capacity as a known value")
	assert.Empty(t, csvRow["estimated_savings_value"],
		"CSV must not export incomplete recalculated zero savings as observed")
}

// The cluster paths read the same raw capacity_complete column. Legacy
// ambiguous zeroes must suppress both a stale capacity tuple and stale
// positive savings; the list/detail savings gates cannot rely on zero alone.
func TestClusterLegacyAmbiguousUsedSuppressesDerivedClaims(t *testing.T) {
	orgID := "org-legacy-derived-crq-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409c2"
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertClusterGroupRow(t, orgID, cluster, task8aClusterGroupRow{
		name: "crq-legacy-ambiguous", usedMarker: 0,
		cpuHard: ptr64(10000), cpuUsed: ptr64(0), cpuRec: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(0), memRec: ptr64(4 * task8aGiB),
		capacityComplete: false, savingsCents: ptr64(500),
		savedCPU: ptr64(900), savedMem: ptr64(0),
	})

	listPath := "/api/cost-management/v1/recommendations/openshift/cluster-quota"
	req := httptest.NewRequest(http.MethodGet, listPath, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	raw := task8aRawGroupData(t, rec.Body.Bytes())
	require.Len(t, raw, 1)
	task1233AssertCPURequestUsedNull(t, raw[0])
	task1233AssertNoDerivedClaims(t, raw[0], "cluster list")

	detail := task1233RawObject(t, e, listPath+"/detail?cluster_uuid="+cluster+
		"&cluster_quota_name=crq-legacy-ambiguous")
	task1233AssertCPURequestUsedNull(t, detail)
	task1233AssertNoDerivedClaims(t, detail, "cluster detail")
}

// A presence-v1 row with a participating unknown is incomplete even when the
// recalculator has written estimated_savings_cents=0. The namespace list and
// detail must omit that zero rather than presenting unknown economics as an
// observed zero. The object-count-only exception is the inverse guard: public
// capacity and savings survive a final unknown verdict.
func TestNamespaceIncompleteSavingsZeroOmitted(t *testing.T) {
	orgID := "org-incomplete-savings-ns-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409c3"
	e := setupQuotaRecommendationsHandler(t, orgID)
	e.GET("/api/cost-management/v1/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertNamespaceGroupRow(t, orgID, cluster, task8aNamespaceGroupRow{
		namespace: "ns-incomplete-savings", usedMarker: 1,
		cpuHard: ptr64(10000), cpuUsed: nil, cpuRec: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(task8aGiB), memRec: ptr64(4 * task8aGiB),
		capacityComplete: false, savingsCents: ptr64(0),
	})

	listPath := "/api/cost-management/v1/recommendations/openshift/quota"
	req := httptest.NewRequest(http.MethodGet, listPath, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	raw := task8aRawGroupData(t, rec.Body.Bytes())
	require.Len(t, raw, 1)
	task1233AssertCPURequestUsedNull(t, raw[0])
	assert.False(t, task8aHasJSONKey(raw[0], "estimated_savings"),
		"namespace list: recalculated incomplete zero must be omitted, not served as 0.00")
	assert.False(t, task8aHasJSONKey(raw[0], "capacity_freed"),
		"namespace list: incomplete public inputs must omit capacity_freed")

	detail := task1233RawObject(t, e, listPath+"/detail?cluster_uuid="+cluster+
		"&namespace=ns-incomplete-savings&quota_name=budget")
	task1233AssertCPURequestUsedNull(t, detail)
	assert.False(t, task8aHasJSONKey(detail, "estimated_savings"),
		"namespace detail: recalculated incomplete zero must be omitted, not served as 0.00")
}

func TestNamespaceObjectCountOnlyUnknownKeepsPublicSavings(t *testing.T) {
	orgID := "org-object-only-savings-ns-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409c4"
	e := setupQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertNamespaceGroupRow(t, orgID, cluster, task8aNamespaceGroupRow{
		namespace: "ns-object-only", usedMarker: 1,
		cpuHard: ptr64(10000), cpuUsed: ptr64(1000), cpuRec: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(task8aGiB), memRec: ptr64(4 * task8aGiB),
		objectHard: ptr64(10), objectUsed: nil,
		capacityComplete: true, recType: "unknown", risk: "unknown",
		reason:       "object_count_used_unknown",
		savingsCents: ptr64(250), savedCPU: ptr64(1000), savedMem: ptr64(task8aGiB),
	})

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	raw := task8aRawGroupData(t, rec.Body.Bytes())
	require.Len(t, raw, 1)
	require.True(t, task8aHasJSONKey(raw[0], "capacity_freed"),
		"object-count-only unknown must keep independently complete public capacity")
	require.True(t, task8aHasJSONKey(raw[0], "estimated_savings"),
		"object-count-only unknown must keep independently complete public savings")
	assert.Equal(t, "2.50", task8aJSONString(t, raw[0], "estimated_savings", "value"))
}

// Legacy positive used values remain known under D3. The marker-aware
// reconstruction must not degrade into blanket suppression of every legacy
// row whose capacity_complete column defaults to false.
func TestNamespaceLegacyPositiveUsedKeepsDerivedClaims(t *testing.T) {
	orgID := "org-legacy-positive-ns-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409c5"
	e := setupQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertNamespaceGroupRow(t, orgID, cluster, task8aNamespaceGroupRow{
		namespace: "ns-legacy-positive", usedMarker: 0,
		cpuHard: ptr64(10000), cpuUsed: ptr64(1000), cpuRec: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(task8aGiB), memRec: ptr64(4 * task8aGiB),
		capacityComplete: false, savingsCents: ptr64(500),
		savedCPU: ptr64(900), savedMem: ptr64(task8aGiB),
	})

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	raw := task8aRawGroupData(t, rec.Body.Bytes())
	require.Len(t, raw, 1)
	require.True(t, task8aHasJSONKey(raw[0], "capacity_freed"),
		"legacy positive used is known under D3 and must keep capacity_freed")
	require.True(t, task8aHasJSONKey(raw[0], "estimated_savings"),
		"legacy positive used is known under D3 and must keep estimated_savings")
	assert.Equal(t, int64(900), task8aJSONInt(t,
		task8aFreedObject(t, raw[0]), "cpu_millicores"))
}

func task8aJSONString(t *testing.T, obj map[string]json.RawMessage, key, field string) string {
	t.Helper()
	raw, ok := obj[key]
	require.True(t, ok, "missing %s in %s", key, obj)
	var nested map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &nested))
	var value string
	require.NoError(t, json.Unmarshal(nested[field], &value))
	return value
}
