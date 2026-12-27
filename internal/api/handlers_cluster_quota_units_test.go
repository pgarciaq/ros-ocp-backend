package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// insertClusterQuotaCapacityFreed seeds one recommendation with an explicit
// capacity-freed tuple, zeros included. The existing helpers always seed a
// non-zero memory figure, which is what hid the all-zero object (#1224).
func insertClusterQuotaCapacityFreed(t *testing.T, orgID, clusterUUID, crqName string, cpuMillicores, memBytes, storageBytes, pods int64) {
	t.Helper()
	_, err := database.Pool.Exec(context.Background(), `
		INSERT INTO cluster_quota_recommendation_sets (
			org_id, cluster_uuid, cluster_quota_name,
			cpu_request_hard, cpu_request_used, cpu_request_recommended,
			recommendation_type, risk_level,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents
		) VALUES ($1, $2::uuid, $3, 100000, 25000, 36000, 'tighten', 'low',
			$4, $5, $6, $7, 0)
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name) DO UPDATE SET
			savings_cpu_millicores_freed = EXCLUDED.savings_cpu_millicores_freed,
			savings_memory_bytes_freed = EXCLUDED.savings_memory_bytes_freed,
			savings_storage_bytes_freed = EXCLUDED.savings_storage_bytes_freed,
			savings_pods_freed = EXCLUDED.savings_pods_freed`,
		orgID, clusterUUID, crqName, cpuMillicores, memBytes, storageBytes, pods)
	require.NoError(t, err)
}

func getClusterQuotaList(t *testing.T, e *echo.Echo, path string) ClusterQuotaRecommendationListResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp ClusterQuotaRecommendationListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

// TestClusterQuotaCapacityFreed_ServesStoredMillicores pins #1224 at the list and
// grouped surfaces: the response carries the persisted millicore count, so a
// 1,201 mC saving is 1,201 — not 1 core with a fifth of the saving dropped — and
// a sub-core 999 mC saving is not 0.
//
// It also pins the presence rule: a recommendation that frees nothing must not
// answer a capacity_freed object whose every member is zero, which is a claim of
// a saving followed by its denial. Both quota families now share one helper for
// that rule, so the container surface's behaviour is the cluster surface's.
func TestClusterQuotaCapacityFreed_ServesStoredMillicores(t *testing.T) {
	orgID := "org-crq-units-" + uuid.New().String()[:8]
	e := setupClusterQuotaRecommendationsHandler(t, orgID)

	clusterSubCore := uuid.New().String()
	clusterExact := uuid.New().String()
	clusterZero := uuid.New().String()

	// 999 mC and nothing else: pre-fix this served capacity_freed with
	// cpu_cores_freed 0, i.e. an object claiming a saving of nothing.
	insertClusterQuotaCapacityFreed(t, orgID, clusterSubCore, "crq-subcore", 999, 0, 0, 0)
	// 1,201 mC: pre-fix 1 core, losing 201 mC to integer division.
	insertClusterQuotaCapacityFreed(t, orgID, clusterExact, "crq-exact", 1201, 1024, 2048, 2)
	// Nothing freed at all.
	insertClusterQuotaCapacityFreed(t, orgID, clusterZero, "crq-zero", 0, 0, 0, 0)

	list := getClusterQuotaList(t, e, "/api/cost-management/v1/recommendations/openshift/cluster-quota")
	byCluster := map[string]ClusterQuotaRecommendationListItem{}
	for _, item := range list.Data {
		byCluster[item.ClusterUUID] = item
	}

	require.Contains(t, byCluster, clusterSubCore)
	require.NotNil(t, byCluster[clusterSubCore].CapacityFreed,
		"a sub-core saving is still a saving: the object must be served")
	assert.Equal(t, int64(999), byCluster[clusterSubCore].CapacityFreed.CPUMillicores,
		"the stored millicore count must survive: 999 mC is not 0 cores")

	require.Contains(t, byCluster, clusterExact)
	require.NotNil(t, byCluster[clusterExact].CapacityFreed)
	assert.Equal(t, int64(1201), byCluster[clusterExact].CapacityFreed.CPUMillicores)
	assert.Equal(t, int64(1024), byCluster[clusterExact].CapacityFreed.MemoryBytes)
	assert.Equal(t, int64(2048), byCluster[clusterExact].CapacityFreed.StorageRequestBytes)
	assert.Equal(t, int64(2), byCluster[clusterExact].CapacityFreed.PodsFreed)

	require.Contains(t, byCluster, clusterZero)
	assert.Nil(t, byCluster[clusterZero].CapacityFreed,
		"a recommendation that frees nothing must not answer an all-zero capacity_freed")

	grouped := getClusterQuotaList(t, e,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?group_by[cluster]=true")
	byGroup := map[string]ClusterQuotaRecommendationListItem{}
	for _, item := range grouped.Data {
		byGroup[item.ClusterUUID] = item
	}
	require.Contains(t, byGroup, clusterSubCore)
	require.NotNil(t, byGroup[clusterSubCore].CapacityFreed)
	assert.Equal(t, int64(999), byGroup[clusterSubCore].CapacityFreed.CPUMillicores,
		"the grouped branch sums millicores; it must not divide them either")
}

// TestClusterQuotaCapacityFreed_CSVServesMillicores pins the export side of
// #1224: the CSV column is the container export's spelling and unit, so a
// downstream spreadsheet gets 1,201 rather than 1.
func TestClusterQuotaCapacityFreed_CSVServesMillicores(t *testing.T) {
	orgID := "org-crq-csv-units-" + uuid.New().String()[:8]
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	clusterUUID := uuid.New().String()
	insertClusterQuotaCapacityFreed(t, orgID, clusterUUID, "csv-units-crq", 1201, 1024, 2048, 2)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?format=csv&limit=100", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(rows), 2)

	cpuIdx, clusterIdx := -1, -1
	for i, name := range rows[0] {
		switch name {
		case "capacity_freed_cpu_millicores":
			cpuIdx = i
		case "capacity_freed_cpu_cores":
			t.Fatalf("the truncated column must be gone, found %q", name)
		case "cluster_uuid":
			clusterIdx = i
		}
	}
	require.NotEqual(t, -1, cpuIdx, "header must carry capacity_freed_cpu_millicores: %v", rows[0])
	require.NotEqual(t, -1, clusterIdx)

	// Header order is a contract for positional consumers: compare the whole
	// header against the formatter's own declaration rather than a prefix.
	assert.Equal(t, clusterQuotaRecCSVHeader, rows[0])

	for _, row := range rows[1:] {
		if row[clusterIdx] != clusterUUID {
			continue
		}
		assert.Equal(t, "1201", row[cpuIdx],
			"the export must carry the stored millicores, not cores")
		return
	}
	t.Fatalf("no CSV row for cluster %s", clusterUUID)
}

// TestClusterQuotaCapacityFreed_DetailServesMillicores covers the detail route,
// the third of the four sites that divided. It uses a sub-core value on purpose:
// the pre-fix scan divided 400 mC to 0 cores and served capacity_freed anyway.
func TestClusterQuotaCapacityFreed_DetailServesMillicores(t *testing.T) {
	orgID := "org-crq-detail-units-" + uuid.New().String()[:8]
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	clusterUUID := uuid.New().String()
	crqName := "detail-units-crq"
	insertClusterQuotaCapacityFreed(t, orgID, clusterUUID, crqName, 400, 0, 0, 0)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+
			clusterUUID+"&cluster_quota_name="+crqName, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var detail ClusterQuotaRecommendationDetailResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.NotNil(t, detail.CapacityFreed, "400 mC is a saving; the object must be served")
	assert.Equal(t, int64(400), detail.CapacityFreed.CPUMillicores)
}

// TestQuotaCapacityFreedFromEngine_ServesMillicores covers the fourth site, the
// engine-recomputed projection, which divided the engine's millicores too.
func TestQuotaCapacityFreedFromEngine_ServesMillicores(t *testing.T) {
	freed := quotaCapacityFreedFromEngine(engine.QuotaCapacityFreed{
		CPUMillicores: 1201,
		MemoryBytes:   1024,
		StorageBytes:  2048,
		PodsFreed:     3,
	}, true, nil)
	require.NotNil(t, freed)
	assert.Equal(t, int64(1201), freed.CPUMillicores)
	assert.Equal(t, int64(1024), freed.MemoryBytes)
	assert.Equal(t, int64(2048), freed.StorageRequestBytes)
	assert.Equal(t, int64(3), freed.PodsFreed)

	// D7: incomplete public inputs suppress the whole object even if a stale
	// non-zero tuple is supplied.
	assert.Nil(t, quotaCapacityFreedFromEngine(engine.QuotaCapacityFreed{
		CPUMillicores: 1201,
	}, false, nil))

	assert.Nil(t, quotaCapacityFreedFromEngine(engine.QuotaCapacityFreed{}, false, nil),
		"an engine that frees nothing must not produce an all-zero object")
}
