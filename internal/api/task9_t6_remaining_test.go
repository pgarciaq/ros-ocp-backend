package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

func task9T6DisableSavings(t *testing.T) {
	t.Helper()
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "false")
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
}

func task9T6Request(t *testing.T, e http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "GET %s: %s", path, rec.Body.String())
	return rec
}

func task9T6RowBy(t *testing.T, body []byte, key, value string) map[string]json.RawMessage {
	t.Helper()
	var resp struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	for _, row := range resp.Data {
		var got string
		require.NoError(t, json.Unmarshal(row[key], &got))
		if got == value {
			return row
		}
	}
	t.Fatalf("no row with %s=%q in %s", key, value, body)
	return nil
}

func task9T6AssertSamePublicRow(t *testing.T, want, got map[string]json.RawMessage) {
	t.Helper()
	for _, key := range []string{
		"recommendation_type", "risk_level", "quota_hard", "quota_used",
		"quota_recommended", "utilization", "capacity_freed",
		"estimated_savings", "notifications", "last_observed_at",
	} {
		wantRaw, wantOK := want[key]
		gotRaw, gotOK := got[key]
		assert.Equal(t, wantOK, gotOK, "field %s presence\nwant row: %s\ngot row:  %s", key, want, got)
		if !wantOK || !gotOK {
			continue
		}
		assert.JSONEq(t, string(wantRaw), string(gotRaw), "field %s\nwant row: %s\ngot row:  %s", key, want, got)
	}
}

func task9T6AssertOmitted(t *testing.T, row map[string]json.RawMessage, key string) {
	t.Helper()
	_, ok := row[key]
	assert.False(t, ok, "%s must be omitted: %s", key, row)
}

func task9T6CSVRow(t *testing.T, body []byte, keyColumn, value string) []string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	keyIdx := -1
	for i, col := range rows[0] {
		if col == keyColumn {
			keyIdx = i
			break
		}
	}
	require.GreaterOrEqual(t, keyIdx, 0, "column %q missing from %v", keyColumn, rows[0])
	for _, row := range rows[1:] {
		if row[keyIdx] == value {
			return row
		}
	}
	t.Fatalf("no CSV row with %s=%q in %s", keyColumn, value, body)
	return nil
}

func task9T6SeedClusterDigestPresenceV1(
	t *testing.T, orgID, clusterUUID, name string, namespaces string,
	cpuHard, cpuUsed *int64,
) {
	t.Helper()
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO daily_cluster_quota_digests (
					org_id, cluster_uuid, cluster_quota_name, report_date, namespaces,
					cpu_request_hard, cpu_request_used, used_semantics, used_input_mask
				) VALUES ($1, $2::uuid, $3, CURRENT_DATE, $4, $5, $6, 1, $7)
				ON CONFLICT (org_id, cluster_uuid, cluster_quota_name, report_date) DO UPDATE SET
					namespaces = EXCLUDED.namespaces,
					cpu_request_hard = EXCLUDED.cpu_request_hard,
					cpu_request_used = EXCLUDED.cpu_request_used,
					used_semantics = 1,
					used_input_mask = EXCLUDED.used_input_mask`,
				orgID, clusterUUID, name, namespaces, task9Arg(cpuHard), task9Arg(cpuUsed),
				libquota.UsedInputCPURequest.Int16())
			return err
		}))
}

func TestTask9QuotaListDetailProjectionPresenceParity(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-parity-ns-" + uuid.NewString()[:8]
		e := setupQuotaRecommendationsHandler(t, orgID)
		v1 := e.Group("/api/cost-management/v1")
		v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
		clusterUUID := uuid.NewString()
		ctx := context.Background()

		testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool)
		task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
			namespace: "ns-missing", quotaName: "budget",
			marker: 1, mask: libquota.UsedInputCPURequest | libquota.UsedInputMemoryRequest,
			cpuHard: ptr64(900), cpuUsed: ptr64(90),
			memHard: ptr64(9000), memUsed: ptr64(900),
		})
		task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
			namespace: "ns-nohard", quotaName: "budget",
			marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(800), cpuUsed: ptr64(80),
		})
		testutil.SeedNamespaceQuotaDigestPresenceV1(t, database.Pool, testutil.NamespaceQuotaDigestRow{
			ReportDate: time.Now().UTC(), OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: "ns-nohard", QuotaName: "budget",
		})
		require.NoError(t, engine.RunQuotaRecommendations(ctx, database.Pool, orgID, clusterUUID))

		const base = "/api/cost-management/v1/recommendations/openshift/quota"
		for _, tc := range []struct {
			namespace, hard, used string
		}{
			{"ns-missing", `"cpu_request_millicores":900`, `"cpu_request_millicores":null`},
			{"ns-nohard", ``, ``},
		} {
			defaultList := task9T6RowBy(t, task9T6Request(t, e, base+"?limit=100").Body.Bytes(), "namespace", tc.namespace)
			reprojectedList := task9T6RowBy(t, task9T6Request(t, e,
				base+"?limit=100&filter[term]=short_term&filter[engine]=cost").Body.Bytes(), "namespace", tc.namespace)
			task9T6AssertSamePublicRow(t, defaultList, reprojectedList)
			assert.Equal(t, libquota.QuotaRecTypeUnknown, string(reprojectedList["recommendation_type"][1:len(reprojectedList["recommendation_type"])-1]))
			assert.Equal(t, libquota.QuotaRiskUnknown, string(reprojectedList["risk_level"][1:len(reprojectedList["risk_level"])-1]))
			if tc.hard != "" {
				assert.Contains(t, string(reprojectedList["quota_hard"]), tc.hard)
				assert.Contains(t, string(reprojectedList["quota_used"]), tc.used)
			} else {
				task9T6AssertOmitted(t, reprojectedList, "quota_hard")
				task9T6AssertOmitted(t, reprojectedList, "quota_used")
				task9T6AssertOmitted(t, reprojectedList, "quota_recommended")
			}

			defaultDetailBody := task9T6Request(t, e, base+"/detail?cluster_uuid="+clusterUUID+
				"&namespace="+tc.namespace+"&quota_name=budget&include=explanation").Body.Bytes()
			reprojectedDetailBody := task9T6Request(t, e, base+"/detail?cluster_uuid="+clusterUUID+
				"&namespace="+tc.namespace+"&quota_name=budget&include=explanation&filter[term]=short_term&filter[engine]=cost").Body.Bytes()
			var defaultDetail, reprojectedDetail map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(defaultDetailBody, &defaultDetail))
			require.NoError(t, json.Unmarshal(reprojectedDetailBody, &reprojectedDetail))
			task9T6AssertSamePublicRow(t, defaultDetail, reprojectedDetail)
			assert.JSONEq(t, string(defaultDetail["explanation"]), string(reprojectedDetail["explanation"]))

			defaultCSV := task9T6CSVRow(t, task9T6Request(t, e, base+"?format=csv").Body.Bytes(), "namespace", tc.namespace)
			reprojectedCSV := task9T6CSVRow(t, task9T6Request(t, e,
				base+"?format=csv&filter[term]=short_term&filter[engine]=cost").Body.Bytes(), "namespace", tc.namespace)
			assert.Equal(t, defaultCSV, reprojectedCSV)
		}

		defaultGrouped := task9T6Request(t, e, base+"?group_by[cluster]=*").Body.Bytes()
		reprojectedGrouped := task9T6Request(t, e,
			base+"?group_by[cluster]=*&filter[term]=short_term&filter[engine]=cost").Body.Bytes()
		var defaultGroupedBody, reprojectedGroupedBody map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(defaultGrouped, &defaultGroupedBody))
		require.NoError(t, json.Unmarshal(reprojectedGrouped, &reprojectedGroupedBody))
		assert.JSONEq(t, string(defaultGroupedBody["data"]), string(reprojectedGroupedBody["data"]))
	})

	t.Run("cluster", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-parity-crq-" + uuid.NewString()[:8]
		e := setupClusterQuotaRecommendationsHandler(t, orgID)
		clusterUUID := uuid.NewString()
		ctx := context.Background()

		testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool)
		task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
			name: "crq-missing", marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(900), cpuUsed: ptr64(90),
		})
		task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
			name: "crq-nohard", marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(800), cpuUsed: ptr64(80),
		})
		task9T6SeedClusterDigestPresenceV1(t, orgID, clusterUUID, "crq-nohard", "", nil, nil)
		require.NoError(t, engine.RunClusterQuotaRecommendations(ctx, database.Pool, orgID, clusterUUID))

		const base = "/api/cost-management/v1/recommendations/openshift/cluster-quota"
		for _, name := range []string{"crq-missing", "crq-nohard"} {
			defaultList := task9T6RowBy(t, task9T6Request(t, e, base+"?limit=100").Body.Bytes(), "cluster_quota_name", name)
			reprojectedList := task9T6RowBy(t, task9T6Request(t, e,
				base+"?limit=100&filter[term]=short_term&filter[engine]=cost").Body.Bytes(), "cluster_quota_name", name)
			task9T6AssertSamePublicRow(t, defaultList, reprojectedList)
			assert.Equal(t, libquota.QuotaRecTypeUnknown, string(reprojectedList["recommendation_type"][1:len(reprojectedList["recommendation_type"])-1]))
			assert.Equal(t, libquota.QuotaRiskUnknown, string(reprojectedList["risk_level"][1:len(reprojectedList["risk_level"])-1]))
			if name == "crq-missing" {
				assert.Contains(t, string(reprojectedList["quota_hard"]), `"cpu_request_millicores":900`)
				assert.Contains(t, string(reprojectedList["quota_used"]), `"cpu_request_millicores":null`)
			} else {
				task9T6AssertOmitted(t, reprojectedList, "quota_hard")
				task9T6AssertOmitted(t, reprojectedList, "quota_used")
				task9T6AssertOmitted(t, reprojectedList, "quota_recommended")
			}

			defaultDetailBody := task9T6Request(t, e, base+"/detail?cluster_uuid="+clusterUUID+
				"&cluster_quota_name="+name+"&include=explanation").Body.Bytes()
			reprojectedDetailBody := task9T6Request(t, e, base+"/detail?cluster_uuid="+clusterUUID+
				"&cluster_quota_name="+name+"&include=explanation&filter[term]=short_term&filter[engine]=cost").Body.Bytes()
			var defaultDetail, reprojectedDetail map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(defaultDetailBody, &defaultDetail))
			require.NoError(t, json.Unmarshal(reprojectedDetailBody, &reprojectedDetail))
			task9T6AssertSamePublicRow(t, defaultDetail, reprojectedDetail)
			assert.JSONEq(t, string(defaultDetail["explanation"]), string(reprojectedDetail["explanation"]))

			defaultCSV := task9T6CSVRow(t, task9T6Request(t, e, base+"?format=csv").Body.Bytes(), "cluster_quota_name", name)
			reprojectedCSV := task9T6CSVRow(t, task9T6Request(t, e,
				base+"?format=csv&filter[term]=short_term&filter[engine]=cost").Body.Bytes(), "cluster_quota_name", name)
			assert.Equal(t, defaultCSV, reprojectedCSV)
		}

		defaultGrouped := task9T6Request(t, e, base+"?group_by[cluster]=*").Body.Bytes()
		reprojectedGrouped := task9T6Request(t, e,
			base+"?group_by[cluster]=*&filter[term]=short_term&filter[engine]=cost").Body.Bytes()
		var defaultGroupedBody, reprojectedGroupedBody map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(defaultGrouped, &defaultGroupedBody))
		require.NoError(t, json.Unmarshal(reprojectedGrouped, &reprojectedGroupedBody))
		assert.JSONEq(t, string(defaultGroupedBody["data"]), string(reprojectedGroupedBody["data"]))
	})
}

type task9T6QueryRecorder struct {
	queries atomic.Int64
}

func (r *task9T6QueryRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.Contains(data.SQL, "daily_namespace_quota_digests"),
		strings.Contains(data.SQL, "FROM recommendation_sets"):
		r.queries.Add(1)
	}
	return ctx
}
func (r *task9T6QueryRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTask9ClusterReprojectionMissingDigestSkipsRosterQueries(t *testing.T) {
	var costDataCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Currency preference is request metadata, not cost data. Only the
		// effective-rates endpoint can price a recommendation.
		if strings.Contains(r.URL.Path, "effective_rates") {
			costDataCalls.Add(1)
		}
		t.Logf("cost request: %s", r.URL.String())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"cluster_id": "unused", "money_scale": "microcents", "currency": "USD",
			"configured_rates": map[string]any{}, "namespace_aggregates": map[string]any{},
		})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KOKU_MASU_URL", srv.URL)
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	config.ResetForTest()
	costdata.ClearCostDataCacheForTest()
	t.Cleanup(costdata.ClearCostDataCacheForTest)

	orgID := "org-task9-missing-crq-queries-" + uuid.NewString()[:8]
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	clusterUUID := uuid.NewString()
	testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool)
	task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
		name: "crq-missing", marker: 1, mask: libquota.UsedInputCPURequest,
		cpuHard: ptr64(900), cpuUsed: ptr64(90),
	})

	basePool := database.GetPool()
	cfg, err := pgxpool.ParseConfig(basePool.Config().ConnString())
	require.NoError(t, err)
	recorder := &task9T6QueryRecorder{}
	cfg.ConnConfig.Tracer = recorder
	cfg.MaxConns = 1
	traced, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(traced.Close)
	database.SetForceTestPool(traced)
	t.Cleanup(func() { database.SetForceTestPool(basePool) })

	const base = "/api/cost-management/v1/recommendations/openshift/cluster-quota"
	recorder.queries.Store(0)
	costDataCalls.Store(0)
	list := task9T6RowBy(t, task9T6Request(t, e,
		base+"?limit=100&filter[term]=short_term&filter[engine]=cost").Body.Bytes(),
		"cluster_quota_name", "crq-missing")
	assert.Contains(t, string(list["quota_hard"]), `"cpu_request_millicores":900`,
		"missing authority must repair the stored hard value, not a zero snapshot")
	assert.Contains(t, string(list["quota_used"]), `"cpu_request_millicores":null`,
		"stored applicability must survive repair; a zero-state fallback would omit quota_used")
	assert.Zero(t, recorder.queries.Load(), "missing CRQ digest must not query namespace digests or container aggregates")
	assert.Zero(t, costDataCalls.Load(), "missing CRQ digest must not fetch cost data")

	recorder.queries.Store(0)
	costDataCalls.Store(0)
	detail := task9T6Request(t, e, base+"/detail?cluster_uuid="+clusterUUID+
		"&cluster_quota_name=crq-missing&filter[term]=short_term&filter[engine]=cost")
	assert.Contains(t, detail.Body.String(), `"cpu_request_millicores":900`)
	assert.Zero(t, recorder.queries.Load(), "missing CRQ detail must not query namespace digests or container aggregates")
	assert.Zero(t, costDataCalls.Load(), "missing CRQ detail must not fetch cost data")
}

func TestClusterQuotaReprojectionUsesClusterSettings(t *testing.T) {
	task9T6DisableSavings(t)
	orgID := "org-task9-crq-settings-" + uuid.NewString()[:8]
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	clusterUUID, _ := seedClusterQuotaReprojectionData(t, orgID)
	ctx := context.Background()

	// The namespace resolver would see 90/70. With the cluster resolver's
	// 30/20, the exact namespace-derived base (36.3%) is high/raise instead
	// of low/tighten, so a wrong resolver cannot pass this test.
	require.NoError(t, engine.UpdateQuotaSettings(ctx, database.Pool, orgID, json.RawMessage(
		`{"headroom_percent":10,"high_risk_threshold_percent":90,"medium_risk_threshold_percent":70}`)))
	require.NoError(t, engine.UpdateClusterQuotaSettings(ctx, database.Pool, orgID, json.RawMessage(
		`{"headroom_percent":10,"high_risk_threshold_percent":30,"medium_risk_threshold_percent":20}`)))

	const base = "/api/cost-management/v1/recommendations/openshift/cluster-quota"
	reprojectedList := task9T6RowBy(t, task9T6Request(t, e,
		base+"?limit=100&filter[term]=short_term&filter[engine]=cost").Body.Bytes(),
		"cluster_quota_name", "team-crq")
	assert.Contains(t, string(reprojectedList["recommendation_type"]), libquota.QuotaRecTypeRaise)
	assert.Contains(t, string(reprojectedList["risk_level"]), libquota.QuotaRiskHigh)

	reprojectedDetail := task9T6Request(t, e, base+"/detail?cluster_uuid="+clusterUUID+
		"&cluster_quota_name=team-crq&include=explanation&filter[term]=short_term&filter[engine]=cost").Body.Bytes()
	var reprojectedBody map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(reprojectedDetail, &reprojectedBody))
	assert.Contains(t, string(reprojectedBody["recommendation_type"]), libquota.QuotaRecTypeRaise)
	assert.Contains(t, string(reprojectedBody["risk_level"]), libquota.QuotaRiskHigh)

	// The same query must follow a settings update; no process-cached config
	// may keep the old verdict.
	require.NoError(t, engine.UpdateClusterQuotaSettings(ctx, database.Pool, orgID, json.RawMessage(
		`{"headroom_percent":10,"high_risk_threshold_percent":95,"medium_risk_threshold_percent":90}`)))
	updated := task9T6RowBy(t, task9T6Request(t, e,
		base+"?limit=100&filter[term]=short_term&filter[engine]=cost").Body.Bytes(),
		"cluster_quota_name", "team-crq")
	assert.Contains(t, string(updated["recommendation_type"]), libquota.QuotaRecTypeTighten)
	assert.Contains(t, string(updated["risk_level"]), libquota.QuotaRiskLow)
}

func TestQuotaExplanationFactorsUnknownNotZero(t *testing.T) {
	t.Run("namespace used unknown", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-expl-ns-" + uuid.NewString()[:8]
		e := setupQuotaRecommendationsHandler(t, orgID)
		v1 := e.Group("/api/cost-management/v1")
		v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
		clusterUUID, _ := seedClusterQuotaReprojectionData(t, orgID)
		_, err := database.Pool.Exec(context.Background(), `
			UPDATE daily_namespace_quota_digests SET cpu_request_used = NULL
			WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = 'ns-alpha'`,
			orgID, clusterUUID)
		require.NoError(t, err)
		insertQuotaRecommendation(t, orgID, clusterUUID, "ns-alpha")

		body := task9T6Request(t, e, "/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+
			clusterUUID+"&namespace=ns-alpha&filter[term]=short_term&include=explanation").Body.Bytes()
		var detail QuotaRecommendationDetailResponse
		require.NoError(t, json.Unmarshal(body, &detail))
		require.NotNil(t, detail.Explanation)
		require.NotNil(t, detail.Explanation.RecommendationReason)
		assert.Equal(t, libquota.QuotaReasonUsedUnknown, *detail.Explanation.RecommendationReason)
		assert.Nil(t, detail.Explanation.SignalCCPUUsedMC)
		assert.Nil(t, detail.Explanation.MaxUtilizationBP)
	})

	t.Run("namespace object count unknown", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-expl-ns-obj-" + uuid.NewString()[:8]
		e := setupQuotaRecommendationsHandler(t, orgID)
		v1 := e.Group("/api/cost-management/v1")
		v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
		clusterUUID := uuid.NewString()
		_, err := database.Pool.Exec(context.Background(), `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, term, engine, stale, notification_codes,
				rec_cpu_request_millicores, updated_at
			) VALUES ($1, $2::uuid, 'ns-obj', 'deploy-a', 'Deployment', 'app',
				'short', 'cost', false, '{}', 100, now())`, orgID, clusterUUID)
		require.NoError(t, err)
		testutil.SeedNamespaceQuotaDigest(t, database.Pool, testutil.NamespaceQuotaDigestRow{
			ReportDate: time.Now().UTC(), OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: "ns-obj", CPURequestHard: ptr64(1000), CPURequestUsed: ptr64(100),
			ObjectCountHard: ptr64(50), ObjectCountUsed: nil,
		})
		insertQuotaRecommendation(t, orgID, clusterUUID, "ns-obj")

		body := task9T6Request(t, e, "/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+
			clusterUUID+"&namespace=ns-obj&filter[term]=short_term&include=explanation").Body.Bytes()
		var detail QuotaRecommendationDetailResponse
		require.NoError(t, json.Unmarshal(body, &detail))
		require.NotNil(t, detail.Explanation)
		require.NotNil(t, detail.Explanation.RecommendationReason)
		assert.Equal(t, libquota.QuotaReasonObjectCountUsedUnknown, *detail.Explanation.RecommendationReason)
		require.NotNil(t, detail.Explanation.SignalCCPUUsedMC)
		assert.NotZero(t, *detail.Explanation.SignalCCPUUsedMC)
	})

	t.Run("cluster object count unknown", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-expl-crq-obj-" + uuid.NewString()[:8]
		e := setupClusterQuotaRecommendationsHandler(t, orgID)
		clusterUUID := uuid.NewString()
		_, err := database.Pool.Exec(context.Background(), `
			INSERT INTO recommendation_sets (
				org_id, cluster_uuid, namespace, workload, workload_type,
				container_name, term, engine, stale, notification_codes,
				rec_cpu_request_millicores, updated_at
			) VALUES ($1, $2::uuid, 'ns-obj', 'deploy-a', 'Deployment', 'app',
				'short', 'cost', false, '{}', 100, now())`, orgID, clusterUUID)
		require.NoError(t, err)
		testutil.SeedNamespaceQuotaDigest(t, database.Pool, testutil.NamespaceQuotaDigestRow{
			ReportDate: time.Now().UTC(), OrgID: orgID, ClusterUUID: clusterUUID,
			Namespace: "ns-obj", CPURequestHard: ptr64(1000), CPURequestUsed: ptr64(100),
		})
		_, err = database.Pool.Exec(context.Background(), `
			INSERT INTO daily_cluster_quota_digests (
				org_id, cluster_uuid, cluster_quota_name, report_date, namespaces,
				cpu_request_hard, cpu_request_used, object_count_hard, object_count_used
			) VALUES ($1, $2::uuid, 'crq-obj', CURRENT_DATE, 'ns-obj', 1000, 100, 50, NULL)`,
			orgID, clusterUUID)
		require.NoError(t, err)
		insertClusterQuotaRecommendationWithOpts(t, orgID, clusterUUID, "crq-obj",
			clusterQuotaRecOpts{namespaces: "ns-obj"})

		body := task9T6Request(t, e, "/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+
			clusterUUID+"&cluster_quota_name=crq-obj&filter[term]=short_term&include=explanation").Body.Bytes()
		var detail ClusterQuotaRecommendationDetailResponse
		require.NoError(t, json.Unmarshal(body, &detail))
		require.NotNil(t, detail.Explanation)
		require.NotNil(t, detail.Explanation.RecommendationReason)
		assert.Equal(t, libquota.QuotaReasonObjectCountUsedUnknown, *detail.Explanation.RecommendationReason)
		require.NotNil(t, detail.Explanation.BaseCPUMC)
		assert.NotZero(t, *detail.Explanation.BaseCPUMC)
	})
}

func TestTask9UnknownRecommendationAndRiskFilters(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-unknown-filter-ns-" + uuid.NewString()[:8]
		clusterUUID := uuid.NewString()
		e := setupQuotaRecommendationsHandler(t, orgID)
		testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool)
		task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
			namespace: "ns-unknown", marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(100), cpuUsed: nil,
		})
		task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
			namespace: "ns-known", marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(100), cpuUsed: ptr64(10),
		})
		require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `
					UPDATE quota_recommendation_sets SET recommendation_type='tighten', risk_level='low'
					WHERE org_id=$1 AND cluster_uuid=$2::uuid AND namespace='ns-known'`, orgID, clusterUUID)
				return err
			}))
		body := task9T6Request(t, e,
			"/api/cost-management/v1/recommendations/openshift/quota?limit=100&filter[recommendation_type]=unknown&filter[risk_level]=unknown").Body.Bytes()
		var resp QuotaRecommendationListResponse
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Data, 1)
		assert.Equal(t, "ns-unknown", resp.Data[0].Namespace)
		assert.Equal(t, libquota.QuotaRecTypeUnknown, resp.Data[0].RecommendationType)
		assert.Equal(t, libquota.QuotaRiskUnknown, resp.Data[0].RiskLevel)
	})

	t.Run("cluster", func(t *testing.T) {
		task9T6DisableSavings(t)
		orgID := "org-task9-unknown-filter-crq-" + uuid.NewString()[:8]
		clusterUUID := uuid.NewString()
		e := setupClusterQuotaRecommendationsHandler(t, orgID)
		testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool)
		task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
			name: "crq-unknown", marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(100), cpuUsed: nil,
		})
		task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
			name: "crq-known", marker: 1, mask: libquota.UsedInputCPURequest,
			cpuHard: ptr64(100), cpuUsed: ptr64(10),
		})
		require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
			func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `
					UPDATE cluster_quota_recommendation_sets SET recommendation_type='tighten', risk_level='low'
					WHERE org_id=$1 AND cluster_uuid=$2::uuid AND cluster_quota_name='crq-known'`, orgID, clusterUUID)
				return err
			}))
		body := task9T6Request(t, e,
			"/api/cost-management/v1/recommendations/openshift/cluster-quota?limit=100&filter[recommendation_type]=unknown&filter[risk_level]=unknown").Body.Bytes()
		var resp ClusterQuotaRecommendationListResponse
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Data, 1)
		assert.Equal(t, "crq-unknown", resp.Data[0].ClusterQuotaName)
		assert.Equal(t, libquota.QuotaRecTypeUnknown, resp.Data[0].RecommendationType)
		assert.Equal(t, libquota.QuotaRiskUnknown, resp.Data[0].RiskLevel)
	})
}
