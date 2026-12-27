package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	libtypes "github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// task7UseEffectiveRates enables on-the-fly savings and serves a $1/core-hour
// supplementary CPU rate. Only CPU participates in the savings fixtures below,
// so memory/storage rates stay zero.
func task7UseEffectiveRates(t *testing.T, clusterUUID string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"cluster_id":  clusterUUID,
			"money_scale": "microcents",
			"currency":    "USD",
			"configured_rates": map[string]any{
				"cpu_core_usage_per_hour": map[string]int64{
					"infrastructure": 0,
					"supplementary":  100_000_000,
				},
			},
			"namespace_aggregates": map[string]any{},
		})
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(config.ResetForTest)
	t.Setenv("KOKU_MASU_URL", srv.URL)
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	config.ResetForTest()
	costdata.ClearCostDataCacheForTest()
	t.Cleanup(costdata.ClearCostDataCacheForTest)
}

func task7ExpectedCPUSavings(freedMC int64) (int64, string) {
	now := time.Now().UTC()
	hours := libtypes.HoursInMonth(now.Year(), now.Month())
	microCents := freedMC * 100_000 * hours
	cents := libtypes.MicroCentsToCents(microCents)
	return cents, money.FormatCentsToAmount(cents, money.DefaultCurrency).Value
}

// List/detail reprojection must keep the authoritative digest's presence
// semantics. Reconstructing a snapshot from the derived list DTO turns NULL
// used into a known zero and changes the verdict and explanation factors.
func TestQuotaDetailReprojectionExplanationUsesAuthoritativeUsedPresence(t *testing.T) {
	orgID := "org-task7-detail-ns-" + uuid.New().String()[:8]
	e := setupQuotaRecommendationsHandler(t, orgID)
	clusterUUID, _ := seedClusterQuotaReprojectionData(t, orgID)
	ctx := context.Background()

	_, err := database.Pool.Exec(ctx, `
		UPDATE daily_namespace_quota_digests
		SET cpu_request_used = NULL
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-alpha'`,
		orgID, clusterUUID)
	require.NoError(t, err)

	insertQuotaRecommendation(t, orgID, clusterUUID, "ns-alpha")
	_, err = database.Pool.Exec(ctx, `
		UPDATE quota_recommendation_sets
		SET cpu_request_hard_millicores = 50000,
			cpu_limit_hard_millicores = 60000,
			memory_request_hard_bytes = 536870912,
			memory_limit_hard_bytes = 1073741824,
			storage_request_hard_bytes = 10737418240,
			storage_request_used_bytes = 1073741824,
			pods_hard = 20,
			pods_used = 5,
			cpu_request_used_millicores = NULL,
			cpu_limit_used_millicores = 12000,
			memory_request_used_bytes = 107374182,
			memory_limit_used_bytes = 214748365
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-alpha'`,
		orgID, clusterUUID)
	require.NoError(t, err)

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?filter[term]=short_term&limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	var list QuotaRecommendationListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &list))
	var listItem *QuotaRecommendationListItem
	for i := range list.Data {
		if list.Data[i].Namespace == "ns-alpha" {
			listItem = &list.Data[i]
			break
		}
	}
	require.NotNil(t, listItem)
	assert.Equal(t, libquota.QuotaRecTypeUnknown, listItem.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, listItem.RiskLevel)

	v1 := e.Group("/api/cost-management/v1")
	v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+clusterUUID+
			"&namespace=ns-alpha&filter[term]=short_term&include=explanation", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var detail QuotaRecommendationDetailResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.NotNil(t, detail.Explanation)
	require.NotNil(t, detail.Explanation.RecommendationReason)
	assert.Equal(t, libquota.QuotaReasonUsedUnknown, *detail.Explanation.RecommendationReason)
	assert.Nil(t, detail.Explanation.SignalCCPUUsedMC,
		"unknown authoritative CPU used must not be resurrected from the derived row")
	assert.Equal(t, libquota.QuotaRecTypeUnknown, detail.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, detail.RiskLevel)
}

func TestQuotaReprojectionObjectCountUnknownRetainsPublicSavings(t *testing.T) {
	orgID := "org-task7-savings-ns-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-4466554407b1"
	task7UseEffectiveRates(t, clusterUUID)
	e := setupQuotaRecommendationsHandler(t, orgID)
	ctx := context.Background()

	_, err := database.Pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, term, engine, stale, notification_codes,
			rec_cpu_request_millicores, updated_at
		) VALUES ($1, $2::uuid, 'ns-savings', 'deploy-a', 'Deployment', 'app',
			'short', 'cost', false, '{}', 100, now())
		ON CONFLICT DO NOTHING`,
		orgID, clusterUUID)
	require.NoError(t, err)
	testutil.SeedNamespaceQuotaDigest(t, database.Pool, testutil.NamespaceQuotaDigestRow{
		ReportDate:      time.Now().UTC(),
		OrgID:           orgID,
		ClusterUUID:     clusterUUID,
		Namespace:       "ns-savings",
		CPURequestHard:  ptr64(1000),
		CPURequestUsed:  ptr64(100),
		ObjectCountHard: ptr64(50),
		ObjectCountUsed: nil,
	})
	insertQuotaRecommendation(t, orgID, clusterUUID, "ns-savings")

	expectedCents, expectedValue := task7ExpectedCPUSavings(890)
	require.NotZero(t, expectedCents)

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?filter[term]=short_term&limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	var list QuotaRecommendationListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &list))
	var listItem *QuotaRecommendationListItem
	for i := range list.Data {
		if list.Data[i].Namespace == "ns-savings" {
			listItem = &list.Data[i]
			break
		}
	}
	require.NotNil(t, listItem)
	assert.Equal(t, libquota.QuotaRecTypeUnknown, listItem.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, listItem.RiskLevel)
	require.NotNil(t, listItem.CapacityFreed)
	assert.Equal(t, int64(890), listItem.CapacityFreed.CPUMillicores)
	require.NotNil(t, listItem.EstimatedSavings,
		"object-count-only unknown must retain public savings")
	assert.Equal(t, expectedValue, listItem.EstimatedSavings.Value)
	assert.Equal(t, money.DefaultCurrency, listItem.EstimatedSavings.Units)

	v1 := e.Group("/api/cost-management/v1")
	v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+clusterUUID+
			"&namespace=ns-savings&filter[term]=short_term&include=explanation", nil)
	detailRec := httptest.NewRecorder()
	e.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())
	var detail QuotaRecommendationDetailResponse
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	assert.Equal(t, libquota.QuotaRecTypeUnknown, detail.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, detail.RiskLevel)
	require.NotNil(t, detail.CapacityFreed)
	assert.Equal(t, int64(890), detail.CapacityFreed.CPUMillicores)
	require.NotNil(t, detail.EstimatedSavings,
		"object-count-only unknown must retain public savings")
	assert.Equal(t, expectedValue, detail.EstimatedSavings.Value)
	require.NotNil(t, detail.Explanation)
	require.NotNil(t, detail.Explanation.RecommendationReason)
	assert.Equal(t, libquota.QuotaReasonObjectCountUsedUnknown,
		*detail.Explanation.RecommendationReason)
}

func TestClusterQuotaReprojectionObjectCountUnknownRetainsPublicSavings(t *testing.T) {
	orgID := "org-task7-savings-crq-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-4466554407b2"
	task7UseEffectiveRates(t, clusterUUID)
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	ctx := context.Background()

	_, err := database.Pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, term, engine, stale, notification_codes,
			rec_cpu_request_millicores, updated_at
		) VALUES ($1, $2::uuid, 'ns-alpha', 'deploy-a', 'Deployment', 'app',
			'short', 'cost', false, '{}', 100, now())
		ON CONFLICT DO NOTHING`,
		orgID, clusterUUID)
	require.NoError(t, err)
	testutil.SeedNamespaceQuotaDigest(t, database.Pool, testutil.NamespaceQuotaDigestRow{
		ReportDate:     time.Now().UTC(),
		OrgID:          orgID,
		ClusterUUID:    clusterUUID,
		Namespace:      "ns-alpha",
		CPURequestHard: ptr64(1000),
		CPURequestUsed: ptr64(100),
	})
	_, err = database.Pool.Exec(ctx, `
		INSERT INTO daily_cluster_quota_digests (
			org_id, cluster_uuid, cluster_quota_name, report_date, namespaces,
			cpu_request_hard, cpu_request_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask
		) VALUES ($1, $2::uuid, 'team-crq', CURRENT_DATE, 'ns-alpha',
			1000, 100, 50, NULL, 0, 0)
		ON CONFLICT (org_id, cluster_uuid, cluster_quota_name, report_date) DO UPDATE SET
			namespaces = EXCLUDED.namespaces,
			cpu_request_hard = EXCLUDED.cpu_request_hard,
			cpu_request_used = EXCLUDED.cpu_request_used,
			object_count_hard = EXCLUDED.object_count_hard,
			object_count_used = EXCLUDED.object_count_used`,
		orgID, clusterUUID)
	require.NoError(t, err)
	insertClusterQuotaRecommendationWithOpts(t, orgID, clusterUUID, "team-crq",
		clusterQuotaRecOpts{namespaces: "ns-alpha"})

	// Namespace reprojection yields 110 mc; the cluster recommendation applies
	// 110% headroom to that aggregate and frees 1000-121 = 879 mc.
	expectedCents, expectedValue := task7ExpectedCPUSavings(879)
	require.NotZero(t, expectedCents)

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?filter[term]=short_term&limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	var list ClusterQuotaRecommendationListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &list))
	var listItem *ClusterQuotaRecommendationListItem
	for i := range list.Data {
		if list.Data[i].ClusterQuotaName == "team-crq" {
			listItem = &list.Data[i]
			break
		}
	}
	require.NotNil(t, listItem)
	assert.Equal(t, libquota.QuotaRecTypeUnknown, listItem.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, listItem.RiskLevel)
	require.NotNil(t, listItem.CapacityFreed)
	assert.Equal(t, int64(879), listItem.CapacityFreed.CPUMillicores)
	require.NotNil(t, listItem.EstimatedSavings,
		"object-count-only unknown must retain public savings")
	assert.Equal(t, expectedValue, listItem.EstimatedSavings.Value)
	assert.Equal(t, money.DefaultCurrency, listItem.EstimatedSavings.Units)

	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+clusterUUID+
			"&cluster_quota_name=team-crq&filter[term]=short_term&include=explanation", nil)
	detailRec := httptest.NewRecorder()
	e.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())
	var detail ClusterQuotaRecommendationDetailResponse
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	assert.Equal(t, libquota.QuotaRecTypeUnknown, detail.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, detail.RiskLevel)
	require.NotNil(t, detail.CapacityFreed)
	assert.Equal(t, int64(879), detail.CapacityFreed.CPUMillicores)
	require.NotNil(t, detail.EstimatedSavings,
		"object-count-only unknown must retain public savings")
	assert.Equal(t, expectedValue, detail.EstimatedSavings.Value)
	require.NotNil(t, detail.Explanation)
	require.NotNil(t, detail.Explanation.RecommendationReason)
	assert.Equal(t, libquota.QuotaReasonObjectCountUsedUnknown,
		*detail.Explanation.RecommendationReason)
}

func TestClusterQuotaDetailReprojectionExplanationUsesAuthoritativeUsedPresence(t *testing.T) {
	orgID := "org-task7-detail-crq-" + uuid.New().String()[:8]
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	clusterUUID, _ := seedClusterQuotaReprojectionData(t, orgID)
	ctx := context.Background()

	_, err := database.Pool.Exec(ctx, `
		UPDATE daily_cluster_quota_digests
		SET cpu_request_used = NULL
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = 'team-crq'`,
		orgID, clusterUUID)
	require.NoError(t, err)
	_, err = database.Pool.Exec(ctx, `
		UPDATE cluster_quota_recommendation_sets
		SET cpu_request_hard = 100000,
			cpu_request_used = 25000,
			memory_request_hard = 1073741824,
			memory_request_used = 268435456,
			storage_request_hard = 10737418240,
			storage_request_used = 1073741824,
			pods_hard = 100,
			pods_used = 10
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND cluster_quota_name = 'team-crq'`,
		orgID, clusterUUID)
	require.NoError(t, err)

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?filter[term]=short_term&limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	var list ClusterQuotaRecommendationListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &list))
	var listItem *ClusterQuotaRecommendationListItem
	for i := range list.Data {
		if list.Data[i].ClusterQuotaName == "team-crq" {
			listItem = &list.Data[i]
			break
		}
	}
	require.NotNil(t, listItem)
	assert.Equal(t, libquota.QuotaRecTypeUnknown, listItem.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, listItem.RiskLevel)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+clusterUUID+
			"&cluster_quota_name=team-crq&filter[term]=short_term&include=explanation", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var detail ClusterQuotaRecommendationDetailResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	require.NotNil(t, detail.Explanation)
	require.NotNil(t, detail.Explanation.RecommendationReason)
	assert.Equal(t, libquota.QuotaReasonUsedUnknown, *detail.Explanation.RecommendationReason)
	assert.Nil(t, detail.Explanation.BaseCPUMC,
		"unknown authoritative cluster CPU used must not become an exact lower bound")
	assert.Equal(t, libquota.QuotaRecTypeUnknown, detail.RecommendationType)
	assert.Equal(t, libquota.QuotaRiskUnknown, detail.RiskLevel)
}
