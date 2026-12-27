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

// D7 known-zero end-to-end: when a complete row has a positive sibling, the
// optional capacity_freed storage/pods members must still appear as observed
// zeroes. The writer persists those zeroes as SQL NULL, so the read path must
// use public completeness and applicability, not NULL-vs-zero, to distinguish
// them from incomplete dimensions. JSON and CSV must agree.
func TestNamespaceCapacityFreedCompleteOptionalZeroes(t *testing.T) {
	orgID := "org-complete-zero-ns-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409b1"
	e := setupQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertNamespaceGroupRow(t, orgID, cluster, task8aNamespaceGroupRow{
		namespace: "ns-complete-zero", usedMarker: 1,
		cpuHard: ptr64(10000), cpuUsed: ptr64(1000), cpuRec: ptr64(4000), explCPUSum: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(task8aGiB), memRec: ptr64(4 * task8aGiB), explMemSum: ptr64(4 * task8aGiB),
		storageHard: ptr64(100 * task8aGiB), storageUsed: ptr64(40 * task8aGiB), storRec: ptr64(100 * task8aGiB),
		podsHard: ptr64(100), podsUsed: ptr64(40), podsRec: ptr64(100),
		capacityComplete: true, savingsCents: ptr64(1000),
		savedCPU: ptr64(6000), savedMem: ptr64(6 * task8aGiB),
		// Complete zero savings are stored as NULL by pgrec.nullableInt64.
		savedStorage: nil, savedPods: nil,
	})

	assertCompleteOptionalZeroes := func(t *testing.T, body []byte, grouped bool) {
		t.Helper()
		raw := task8aRawGroupData(t, body)
		require.Len(t, raw, 1)
		freed := task8aFreedObject(t, raw[0])
		assert.Equal(t, int64(6000), task8aJSONInt(t, freed, "cpu_millicores"))
		assert.Equal(t, int64(6*task8aGiB), task8aJSONInt(t, freed, "memory_bytes"))
		assert.Equal(t, int64(0), task8aJSONInt(t, freed, "storage_request_bytes"),
			"complete zero storage must be an explicit JSON member (grouped=%v)", grouped)
		assert.Equal(t, int64(0), task8aJSONInt(t, freed, "pods_freed"),
			"complete zero pods must be an explicit JSON member (grouped=%v)", grouped)
	}

	for _, tc := range []struct {
		name  string
		path  string
		group bool
	}{
		{name: "flat", path: "/api/cost-management/v1/recommendations/openshift/quota"},
		{name: "grouped", path: "/api/cost-management/v1/recommendations/openshift/quota?group_by[cluster]=*", group: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
			assertCompleteOptionalZeroes(t, rec.Body.Bytes(), tc.group)

			csvReq := httptest.NewRequest(http.MethodGet, tc.path+"&format=csv", nil)
			if tc.path == "/api/cost-management/v1/recommendations/openshift/quota" {
				csvReq = httptest.NewRequest(http.MethodGet, tc.path+"?format=csv", nil)
			}
			csvRec := httptest.NewRecorder()
			e.ServeHTTP(csvRec, csvReq)
			require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
			row := task8aCSVRow(t, csvRec.Body.Bytes())
			assert.Equal(t, "6000", row["capacity_freed_cpu_millicores"])
			assert.Equal(t, "0", row["capacity_freed_storage_request_bytes"],
				"CSV and JSON must both expose complete zero storage (grouped=%v)", tc.group)
			assert.Equal(t, "0", row["capacity_freed_pods"],
				"CSV and JSON must both expose complete zero pods (grouped=%v)", tc.group)
		})
	}

	var resp QuotaRecommendationListResponse
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, 1)
	require.NotNil(t, resp.Data[0].CapacityFreed)
	assert.Zero(t, resp.Data[0].CapacityFreed.StorageRequestBytes)
	assert.Zero(t, resp.Data[0].CapacityFreed.PodsFreed)
}

func TestClusterCapacityFreedCompleteOptionalZeroes(t *testing.T) {
	orgID := "org-complete-zero-crq-" + uuid.New().String()[:8]
	cluster := "550e8400-e29b-41d4-a716-4466554409b2"
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task8aInsertClusterGroupRow(t, orgID, cluster, task8aClusterGroupRow{
		name: "crq-complete-zero", usedMarker: 1,
		cpuHard: ptr64(10000), cpuUsed: ptr64(1000), cpuRec: ptr64(4000), explBaseCPU: ptr64(4000),
		memHard: ptr64(10 * task8aGiB), memUsed: ptr64(task8aGiB), memRec: ptr64(4 * task8aGiB), explNSMem: ptr64(4 * task8aGiB),
		storageHard: ptr64(100 * task8aGiB), storageUsed: ptr64(40 * task8aGiB), storRec: ptr64(100 * task8aGiB),
		podsHard: ptr64(100), podsUsed: ptr64(40), podsRec: ptr64(100),
		capacityComplete: true, savingsCents: ptr64(1000),
		savedCPU: ptr64(6000), savedMem: ptr64(6 * task8aGiB),
		savedStorage: nil, savedPods: nil,
	})

	for _, tc := range []struct {
		name  string
		path  string
		group bool
	}{
		{name: "flat", path: "/api/cost-management/v1/recommendations/openshift/cluster-quota"},
		{name: "grouped", path: "/api/cost-management/v1/recommendations/openshift/cluster-quota?group_by[cluster]=true", group: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
			raw := task8aRawGroupData(t, rec.Body.Bytes())
			require.Len(t, raw, 1)
			freed := task8aFreedObject(t, raw[0])
			assert.Equal(t, int64(6000), task8aJSONInt(t, freed, "cpu_millicores"))
			assert.Equal(t, int64(0), task8aJSONInt(t, freed, "storage_request_bytes"),
				"complete zero storage must be an explicit JSON member (grouped=%v)", tc.group)
			assert.Equal(t, int64(0), task8aJSONInt(t, freed, "pods_freed"),
				"complete zero pods must be an explicit JSON member (grouped=%v)", tc.group)

			csvPath := tc.path + "&format=csv"
			if !tc.group {
				csvPath = tc.path + "?format=csv"
			}
			csvReq := httptest.NewRequest(http.MethodGet, csvPath, nil)
			csvRec := httptest.NewRecorder()
			e.ServeHTTP(csvRec, csvReq)
			require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
			row := task8aCSVRow(t, csvRec.Body.Bytes())
			assert.Equal(t, "6000", row["capacity_freed_cpu_millicores"])
			assert.Equal(t, "0", row["capacity_freed_storage_request_bytes"],
				"CSV and JSON must both expose complete zero storage (grouped=%v)", tc.group)
			assert.Equal(t, "0", row["capacity_freed_pods"],
				"CSV and JSON must both expose complete zero pods (grouped=%v)", tc.group)
		})
	}
}
