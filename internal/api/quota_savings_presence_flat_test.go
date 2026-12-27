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
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func flatSavingsRawRows(t *testing.T, body []byte) map[string]map[string]json.RawMessage {
	t.Helper()
	var resp struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp), "body: %s", body)
	out := make(map[string]map[string]json.RawMessage, len(resp.Data))
	for _, row := range resp.Data {
		var namespace, quotaName string
		_ = json.Unmarshal(row["namespace"], &namespace)
		_ = json.Unmarshal(row["cluster_quota_name"], &quotaName)
		key := namespace
		if _, isClusterRow := row["cluster_quota_name"]; isClusterRow {
			key = quotaName
		}
		out[key] = row
	}
	return out
}

func flatAssertSavingsJSON(t *testing.T, row map[string]json.RawMessage, priced bool) {
	t.Helper()
	raw, present := row["estimated_savings"]
	require.Equal(t, priced, present, "estimated_savings presence in %s", row)
	if !priced {
		return
	}
	var savings struct {
		Value string `json:"value"`
		Units string `json:"units"`
	}
	require.NoError(t, json.Unmarshal(raw, &savings))
	assert.Equal(t, "0.00", savings.Value)
	assert.Equal(t, money.DefaultCurrency, savings.Units)
}

func flatCSVRows(t *testing.T, body string) ([]string, map[string][]string) {
	t.Helper()
	records, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(records), 2)
	idx := make(map[string]int, len(records[0]))
	for i, name := range records[0] {
		idx[name] = i
	}
	_, clusterRows := idx["cluster_quota_name"]
	out := make(map[string][]string, len(records)-1)
	for _, row := range records[1:] {
		key := row[idx["namespace"]]
		if clusterRows {
			key = row[idx["cluster_quota_name"]]
		}
		out[key] = row
	}
	return records[0], out
}

func TestQuotaFlatSavingsPricedZeroVersusUnpriced(t *testing.T) {
	orgID := "org-flat-savings-ns-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-4466554407c1"
	e := setupQuotaRecommendationsHandler(t, orgID)
	v1 := e.Group("/api/cost-management/v1")
	v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
	insertQuotaRecommendation(t, orgID, clusterUUID, "priced-zero")
	insertQuotaRecommendation(t, orgID, clusterUUID, "unpriced")
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				UPDATE quota_recommendation_sets
				SET used_semantics = 1, used_input_mask = 1, capacity_complete = TRUE,
					estimated_savings_cents = CASE WHEN namespace = 'priced-zero' THEN 0 ELSE NULL END
				WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
			return err
		}))

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	rows := flatSavingsRawRows(t, listRec.Body.Bytes())
	require.Len(t, rows, 2)
	flatAssertSavingsJSON(t, rows["priced-zero"], true)
	flatAssertSavingsJSON(t, rows["unpriced"], false)

	for _, tc := range []struct {
		namespace string
		priced    bool
	}{
		{namespace: "priced-zero", priced: true},
		{namespace: "unpriced", priced: false},
	} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+clusterUUID+
				"&namespace="+tc.namespace, nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var detail map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
		flatAssertSavingsJSON(t, detail, tc.priced)
	}

	csvReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?format=csv&limit=100", nil)
	csvRec := httptest.NewRecorder()
	e.ServeHTTP(csvRec, csvReq)
	require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
	_, csvRows := flatCSVRows(t, csvRec.Body.String())
	require.Len(t, csvRows, 2)
	header, _ := flatCSVRows(t, csvRec.Body.String())
	valueIdx := -1
	unitsIdx := -1
	for i, name := range header {
		switch name {
		case "estimated_savings_value":
			valueIdx = i
		case "estimated_savings_units":
			unitsIdx = i
		}
	}
	require.NotEqual(t, -1, valueIdx)
	require.NotEqual(t, -1, unitsIdx)
	assert.Equal(t, "0.00", csvRows["priced-zero"][valueIdx])
	assert.Equal(t, money.DefaultCurrency, csvRows["priced-zero"][unitsIdx])
	assert.Equal(t, "", csvRows["unpriced"][valueIdx])
	assert.Equal(t, "", csvRows["unpriced"][unitsIdx])
}

func TestClusterQuotaFlatSavingsPricedZeroVersusUnpriced(t *testing.T) {
	orgID := "org-flat-savings-crq-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-4466554407c2"
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	insertClusterQuotaRecommendationWithOpts(t, orgID, clusterUUID, "priced-zero", clusterQuotaRecOpts{})
	insertClusterQuotaRecommendationWithOpts(t, orgID, clusterUUID, "unpriced", clusterQuotaRecOpts{})
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				UPDATE cluster_quota_recommendation_sets
				SET used_semantics = 1, used_input_mask = 1, capacity_complete = TRUE,
					estimated_savings_cents = CASE WHEN cluster_quota_name = 'priced-zero' THEN 0 ELSE NULL END
				WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, clusterUUID)
			return err
		}))

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	rows := flatSavingsRawRows(t, listRec.Body.Bytes())
	require.Len(t, rows, 2)
	flatAssertSavingsJSON(t, rows["priced-zero"], true)
	flatAssertSavingsJSON(t, rows["unpriced"], false)

	for _, tc := range []struct {
		name   string
		priced bool
	}{
		{name: "priced-zero", priced: true},
		{name: "unpriced", priced: false},
	} {
		req := httptest.NewRequest(http.MethodGet,
			"/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+clusterUUID+
				"&cluster_quota_name="+tc.name, nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var detail map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
		flatAssertSavingsJSON(t, detail, tc.priced)
	}

	csvReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?format=csv&limit=100", nil)
	csvRec := httptest.NewRecorder()
	e.ServeHTTP(csvRec, csvReq)
	require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
	header, csvRows := flatCSVRows(t, csvRec.Body.String())
	require.Len(t, csvRows, 2)
	valueIdx, unitsIdx := -1, -1
	for i, name := range header {
		switch name {
		case "estimated_savings_value":
			valueIdx = i
		case "estimated_savings_units":
			unitsIdx = i
		}
	}
	require.NotEqual(t, -1, valueIdx)
	require.NotEqual(t, -1, unitsIdx)
	assert.Equal(t, "0.00", csvRows["priced-zero"][valueIdx])
	assert.Equal(t, money.DefaultCurrency, csvRows["priced-zero"][unitsIdx])
	assert.Equal(t, "", csvRows["unpriced"][valueIdx])
	assert.Equal(t, "", csvRows["unpriced"][unitsIdx])
}

// The reprojection path builds the list/detail DTO from a freshly computed
// recommendation. It must preserve the same priced-zero/unpriced distinction
// as the stored flat rows above.
func TestQuotaReprojectionSavingsPricedZeroVersusUnpriced(t *testing.T) {
	pricedZero := libquota.QuotaRec{
		EstimatedSavingsCents: 0,
		SavingsPriced:         true,
		Currency:              money.DefaultCurrency,
	}
	unpriced := libquota.QuotaRec{
		EstimatedSavingsCents: 0,
		SavingsPriced:         false,
		Currency:              money.DefaultCurrency,
	}
	assert.NotNil(t, quotaListItemFromRec(QuotaRecommendationListItem{}, pricedZero).EstimatedSavings)
	assert.Nil(t, quotaListItemFromRec(QuotaRecommendationListItem{}, unpriced).EstimatedSavings)
	assert.NotNil(t, clusterQuotaListItemFromRec(ClusterQuotaRecommendationListItem{}, libquota.ClusterQuotaRec{
		EstimatedSavingsCents: 0,
		SavingsPriced:         true,
	}, money.DefaultCurrency).EstimatedSavings)
	assert.Nil(t, clusterQuotaListItemFromRec(ClusterQuotaRecommendationListItem{}, libquota.ClusterQuotaRec{
		EstimatedSavingsCents: 0,
		SavingsPriced:         false,
	}, money.DefaultCurrency).EstimatedSavings)
}
