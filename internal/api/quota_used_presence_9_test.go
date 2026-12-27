package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

const task9GiB = int64(1024 * 1024 * 1024)

type task9NamespaceUsedRow struct {
	namespace string
	quotaName string
	marker    int16
	mask      libquota.UsedInputMask

	cpuHard, cpuUsed, cpuRec *int64
	cpuLimHard, cpuLimUsed   *int64
	memHard, memUsed         *int64
	memLimHard, memLimUsed   *int64
	storageHard, storageUsed *int64
	podsHard, podsUsed       *int64
	objectHard, objectUsed   *int64
}

func task9Arg(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func task9InsertNamespaceUsedRow(t *testing.T, orgID, clusterUUID string, row task9NamespaceUsedRow) {
	t.Helper()
	if row.quotaName == "" {
		row.quotaName = "budget"
	}
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO quota_recommendation_sets (
					org_id, cluster_uuid, namespace, quota_name,
					cpu_request_hard_millicores, cpu_request_used_millicores, cpu_request_recommended_millicores,
					cpu_limit_hard_millicores, cpu_limit_used_millicores,
					memory_request_hard_bytes, memory_request_used_bytes,
					memory_limit_hard_bytes, memory_limit_used_bytes,
					storage_request_hard_bytes, storage_request_used_bytes, storage_request_recommended_bytes,
					pods_hard, pods_used,
					recommendation_type, risk_level,
					used_semantics, used_input_mask,
					object_count_hard, object_count_used
				) VALUES (
					$1, $2::uuid, $3, $4,
					$5, $6, $7,
					$8, $9,
					$10, $11,
					$12, $13,
					$14, $15, $16,
					$17, $18,
					'unknown', 'unknown',
					$19, $20,
					$21, $22
				)`,
				orgID, clusterUUID, row.namespace, row.quotaName,
				task9Arg(row.cpuHard), task9Arg(row.cpuUsed), task9Arg(row.cpuRec),
				task9Arg(row.cpuLimHard), task9Arg(row.cpuLimUsed),
				task9Arg(row.memHard), task9Arg(row.memUsed),
				task9Arg(row.memLimHard), task9Arg(row.memLimUsed),
				task9Arg(row.storageHard), task9Arg(row.storageUsed), task9Arg(row.cpuRec),
				task9Arg(row.podsHard), task9Arg(row.podsUsed),
				row.marker, row.mask.Int16(),
				task9Arg(row.objectHard), task9Arg(row.objectUsed),
			)
			return err
		}))
}

type task9ClusterUsedRow struct {
	name   string
	marker int16
	mask   libquota.UsedInputMask

	cpuHard, cpuUsed, cpuRec *int64
	cpuLimHard, cpuLimUsed   *int64
	memHard, memUsed         *int64
	memLimHard, memLimUsed   *int64
	storageHard, storageUsed *int64
	podsHard, podsUsed       *int64
	objectHard, objectUsed   *int64
}

func task9InsertClusterUsedRow(t *testing.T, orgID, clusterUUID string, row task9ClusterUsedRow) {
	t.Helper()
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO cluster_quota_recommendation_sets (
					org_id, cluster_uuid, cluster_quota_name,
					cpu_request_hard, cpu_request_used, cpu_request_recommended,
					cpu_limit_hard, cpu_limit_used,
					memory_request_hard, memory_request_used,
					memory_limit_hard, memory_limit_used,
					storage_request_hard, storage_request_used,
					pods_hard, pods_used,
					recommendation_type, risk_level,
					used_semantics, used_input_mask,
					object_count_hard, object_count_used,
					notification_codes, namespaces
				) VALUES (
					$1, $2::uuid, $3,
					$4, $5, $6,
					$7, $8,
					$9, $10,
					$11, $12,
					$13, $14,
					$15, $16,
					'unknown', 'unknown',
					$17, $18,
					$19, $20,
					'{}', ''
				)`,
				orgID, clusterUUID, row.name,
				task9Arg(row.cpuHard), task9Arg(row.cpuUsed), task9Arg(row.cpuRec),
				task9Arg(row.cpuLimHard), task9Arg(row.cpuLimUsed),
				task9Arg(row.memHard), task9Arg(row.memUsed),
				task9Arg(row.memLimHard), task9Arg(row.memLimUsed),
				task9Arg(row.storageHard), task9Arg(row.storageUsed),
				task9Arg(row.podsHard), task9Arg(row.podsUsed),
				row.marker, row.mask.Int16(),
				task9Arg(row.objectHard), task9Arg(row.objectUsed),
			)
			return err
		}))
}

func task9ListData(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var resp struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	return resp.Data
}

func task9FindBy(t *testing.T, rows []map[string]json.RawMessage, key, want string) map[string]json.RawMessage {
	t.Helper()
	for _, row := range rows {
		var got string
		require.NoError(t, json.Unmarshal(row[key], &got))
		if got == want {
			return row
		}
	}
	t.Fatalf("no row with %s=%q in %s", key, want, rows)
	return nil
}

func task9UsedObject(t *testing.T, row map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	raw, ok := row["quota_used"]
	require.True(t, ok, "quota_used must be present: %s", row)
	var used map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &used))
	require.NotEmpty(t, used, "an owned quota_used must contain at least one applicable public resource: %s", raw)
	return used
}

func task9AssertUsedField(t *testing.T, used map[string]json.RawMessage, key string, want *int64) {
	t.Helper()
	raw, ok := used[key]
	require.True(t, ok, "missing quota_used.%s in %s", key, used)
	if want == nil {
		assert.Equal(t, "null", string(raw), "quota_used.%s must be explicit null", key)
		return
	}
	var got int64
	require.NoError(t, json.Unmarshal(raw, &got), "quota_used.%s raw=%s", key, raw)
	assert.Equal(t, *want, got, "quota_used.%s", key)
}

func task9AssertUsedFieldOmitted(t *testing.T, used map[string]json.RawMessage, key string) {
	t.Helper()
	_, ok := used[key]
	assert.False(t, ok, "non-applicable quota_used.%s must be omitted, got %s", key, used[key])
}

func task9AssertNoUsedObject(t *testing.T, row map[string]json.RawMessage) {
	t.Helper()
	_, ok := row["quota_used"]
	assert.False(t, ok, "quota_used must be omitted: %s", row)
}

func TestQuotaUsedMarshalJSONPerFieldPresence(t *testing.T) {
	tests := []struct {
		name   string
		mask   libquota.UsedInputMask
		fields [6]quotaUsedField
		want   string
	}{
		{
			name: "no applicable public resource omits the object",
			mask: libquota.UsedInputObjectCount,
			fields: [6]quotaUsedField{
				{input: libquota.UsedInputCPURequest},
				{input: libquota.UsedInputCPULimit},
				{input: libquota.UsedInputMemoryRequest},
				{input: libquota.UsedInputMemoryLimit},
				{input: libquota.UsedInputStorageRequest},
				{input: libquota.UsedInputPods},
			},
			want: "",
		},
		{
			name: "applicable unknown is null and non-applicable is omitted",
			fields: [6]quotaUsedField{
				{hard: 1000, input: libquota.UsedInputCPURequest},
				{input: libquota.UsedInputCPULimit},
				{input: libquota.UsedInputMemoryRequest},
				{input: libquota.UsedInputMemoryLimit},
				{input: libquota.UsedInputStorageRequest},
				{input: libquota.UsedInputPods},
			},
			want: `{"cpu_request_millicores":null}`,
		},
		{
			name: "observed zero is numeric and input mask owns applicability",
			mask: libquota.UsedInputMemoryRequest,
			fields: [6]quotaUsedField{
				{used: ptr64(0), input: libquota.UsedInputCPURequest},
				{input: libquota.UsedInputCPULimit},
				{input: libquota.UsedInputMemoryRequest},
				{input: libquota.UsedInputMemoryLimit},
				{input: libquota.UsedInputStorageRequest},
				{input: libquota.UsedInputPods},
			},
			want: `{"cpu_request_millicores":0,"memory_request_bytes":null}`,
		},
		{
			name: "all applicable fields retain independent null and zero states",
			mask: libquota.UsedInputCPURequest | libquota.UsedInputCPULimit |
				libquota.UsedInputMemoryRequest | libquota.UsedInputMemoryLimit |
				libquota.UsedInputStorageRequest | libquota.UsedInputPods,
			fields: [6]quotaUsedField{
				{used: ptr64(1), input: libquota.UsedInputCPURequest},
				{used: ptr64(0), input: libquota.UsedInputCPULimit},
				{input: libquota.UsedInputMemoryRequest},
				{hard: 1, input: libquota.UsedInputMemoryLimit},
				{used: ptr64(3), input: libquota.UsedInputStorageRequest},
				{used: ptr64(0), input: libquota.UsedInputPods},
			},
			want: `{"cpu_request_millicores":1,"cpu_limit_millicores":0,"memory_request_bytes":null,"memory_limit_bytes":null,"storage_request_bytes":3,"pods":0}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			used := quotaUsedFromFields(tt.mask, tt.fields)
			if tt.want == "" {
				assert.Nil(t, used)
				return
			}
			require.NotNil(t, used)
			raw, err := json.Marshal(used)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(raw))
		})
	}
}

func TestTask9NamespaceQuotaUsedWirePresence(t *testing.T) {
	orgID := "org-task9-ns-wire-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-446655440901"
	e := setupQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	cpuRec := int64(900)
	task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
		namespace: "ns-mixed", quotaName: "budget", marker: 1,
		mask: libquota.UsedInputCPURequest | libquota.UsedInputCPULimit |
			libquota.UsedInputStorageRequest | libquota.UsedInputObjectCount,
		cpuHard: ptr64(1000), cpuUsed: ptr64(0), cpuRec: &cpuRec,
		cpuLimHard: ptr64(2000), cpuLimUsed: nil,
		memHard: ptr64(0), memUsed: nil,
		memLimHard: ptr64(4 * task9GiB), memLimUsed: nil,
		storageHard: ptr64(0), storageUsed: ptr64(500),
		podsHard: ptr64(0), podsUsed: nil,
		objectHard: ptr64(50), objectUsed: ptr64(7),
	})
	// Declared public hard with every public used input absent still owns a
	// quota_used object. Object count cannot be the reason it exists.
	task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
		namespace: "ns-all-unknown", quotaName: "budget", marker: 1,
		mask:       libquota.UsedInputObjectCount,
		cpuHard:    ptr64(1500),
		objectHard: ptr64(50), objectUsed: nil,
	})
	// Object-count-only knowledge is internal and must not create the public
	// quota_used object.
	task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
		namespace: "ns-object-only", quotaName: "budget", marker: 1,
		mask:       libquota.UsedInputObjectCount,
		objectHard: ptr64(50), objectUsed: ptr64(3),
	})
	// Legacy marker-0 zero is ambiguous, not an observed zero.
	task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
		namespace: "ns-legacy-zero", quotaName: "budget", marker: 0,
		cpuHard: ptr64(1200), cpuUsed: ptr64(0),
	})

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?limit=100", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	rows := task9ListData(t, rec.Body.Bytes())
	require.Len(t, rows, 4)

	mixed := task9UsedObject(t, task9FindBy(t, rows, "namespace", "ns-mixed"))
	task9AssertUsedField(t, mixed, "cpu_request_millicores", ptr64(0))
	task9AssertUsedField(t, mixed, "cpu_limit_millicores", nil)
	task9AssertUsedFieldOmitted(t, mixed, "memory_request_bytes")
	task9AssertUsedField(t, mixed, "memory_limit_bytes", nil)
	task9AssertUsedField(t, mixed, "storage_request_bytes", ptr64(500))
	task9AssertUsedFieldOmitted(t, mixed, "pods")
	// Used DTO must not replace hard/recommended conversion.
	hard := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(task9FindBy(t, rows, "namespace", "ns-mixed")["quota_hard"], &hard))
	assert.Equal(t, int64(1000), task9JSONInt(t, hard, "cpu_request_millicores"))
	recommended := map[string]json.RawMessage{}
	require.NoError(t, json.Unmarshal(task9FindBy(t, rows, "namespace", "ns-mixed")["quota_recommended"], &recommended))
	assert.Equal(t, int64(900), task9JSONInt(t, recommended, "cpu_request_millicores"))

	allUnknown := task9UsedObject(t, task9FindBy(t, rows, "namespace", "ns-all-unknown"))
	task9AssertUsedField(t, allUnknown, "cpu_request_millicores", nil)
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, allUnknown, key)
	}
	task9AssertNoUsedObject(t, task9FindBy(t, rows, "namespace", "ns-object-only"))
	legacy := task9UsedObject(t, task9FindBy(t, rows, "namespace", "ns-legacy-zero"))
	task9AssertUsedField(t, legacy, "cpu_request_millicores", nil)
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, legacy, key)
	}

	detailV1 := e.Group("/api/cost-management/v1")
	detailV1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)
	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+
			clusterUUID+"&namespace=ns-mixed&quota_name=budget", nil)
	detailRec := httptest.NewRecorder()
	e.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())
	var detail map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	assert.Equal(t, mixed, task9UsedObject(t, detail), "list and detail must share the same per-field presence shape")

	// CSV uses the same presence: literal 0 for observed zero, empty for
	// unknown and not-applicable. Legacy ambiguous zero is empty.
	csvReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?format=csv&limit=100", nil)
	csvRec := httptest.NewRecorder()
	e.ServeHTTP(csvRec, csvReq)
	require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
	rawCSV, err := csv.NewReader(strings.NewReader(csvRec.Body.String())).ReadAll()
	require.NoError(t, err)
	byNamespace := map[string]map[string]string{}
	for _, record := range rawCSV[1:] {
		m := make(map[string]string, len(rawCSV[0]))
		for i, column := range rawCSV[0] {
			m[column] = record[i]
		}
		byNamespace[m["namespace"]] = m
	}
	require.Contains(t, byNamespace, "ns-mixed")
	assert.Equal(t, "0", byNamespace["ns-mixed"]["quota_used_cpu_request_millicores"])
	assert.Equal(t, "500", byNamespace["ns-mixed"]["quota_used_storage_request_bytes"])
	assert.Empty(t, byNamespace["ns-mixed"]["quota_used_cpu_limit_millicores"])
	assert.Empty(t, byNamespace["ns-legacy-zero"]["quota_used_cpu_request_millicores"])
	assert.Empty(t, byNamespace["ns-all-unknown"]["quota_used_cpu_request_millicores"])
}

func TestTask9ClusterQuotaUsedWirePresenceAndDetail(t *testing.T) {
	orgID := "org-task9-crq-wire-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-446655440902"
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
		name: "crq-mixed", marker: 1,
		mask:    libquota.UsedInputCPURequest | libquota.UsedInputMemoryRequest | libquota.UsedInputObjectCount,
		cpuHard: ptr64(3000), cpuUsed: ptr64(0), cpuRec: ptr64(2000),
		memHard: ptr64(8 * task9GiB), memUsed: nil,
		objectHard: ptr64(50), objectUsed: ptr64(4),
	})
	task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
		name: "crq-all-unknown", marker: 1,
		mask:       libquota.UsedInputObjectCount,
		cpuHard:    ptr64(4000),
		objectHard: ptr64(50),
	})
	task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
		name: "crq-object-only", marker: 1,
		mask:       libquota.UsedInputObjectCount,
		objectHard: ptr64(10), objectUsed: ptr64(3),
	})
	task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
		name: "crq-legacy-zero", marker: 0,
		cpuHard: ptr64(5000), cpuUsed: ptr64(0),
	})

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?limit=100", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	rows := task9ListData(t, rec.Body.Bytes())
	require.Len(t, rows, 4)

	mixedRow := task9FindBy(t, rows, "cluster_quota_name", "crq-mixed")
	mixed := task9UsedObject(t, mixedRow)
	task9AssertUsedField(t, mixed, "cpu_request_millicores", ptr64(0))
	task9AssertUsedField(t, mixed, "memory_request_bytes", nil)
	for _, key := range []string{
		"cpu_limit_millicores", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, mixed, key)
	}

	allUnknown := task9UsedObject(t, task9FindBy(t, rows, "cluster_quota_name", "crq-all-unknown"))
	task9AssertUsedField(t, allUnknown, "cpu_request_millicores", nil)
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, allUnknown, key)
	}
	task9AssertNoUsedObject(t, task9FindBy(t, rows, "cluster_quota_name", "crq-object-only"))
	legacy := task9UsedObject(t, task9FindBy(t, rows, "cluster_quota_name", "crq-legacy-zero"))
	task9AssertUsedField(t, legacy, "cpu_request_millicores", nil)
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, legacy, key)
	}

	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+
			clusterUUID+"&cluster_quota_name=crq-mixed", nil)
	detailRec := httptest.NewRecorder()
	e.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())
	var detail map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	detailUsed := task9UsedObject(t, detail)
	assert.Equal(t, mixed, detailUsed, "list and detail must share the same per-field presence shape")

	csvReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?format=csv&limit=100", nil)
	csvRec := httptest.NewRecorder()
	e.ServeHTTP(csvRec, csvReq)
	require.Equal(t, http.StatusOK, csvRec.Code, "body: %s", csvRec.Body.String())
	rawCSV, err := csv.NewReader(strings.NewReader(csvRec.Body.String())).ReadAll()
	require.NoError(t, err)
	byName := map[string]map[string]string{}
	for _, record := range rawCSV[1:] {
		m := make(map[string]string, len(rawCSV[0]))
		for i, column := range rawCSV[0] {
			m[column] = record[i]
		}
		byName[m["cluster_quota_name"]] = m
	}
	require.Contains(t, byName, "crq-mixed")
	assert.Equal(t, "0", byName["crq-mixed"]["quota_used_cpu_request_millicores"])
	assert.Empty(t, byName["crq-mixed"]["quota_used_memory_request_bytes"])
	assert.Empty(t, byName["crq-all-unknown"]["quota_used_cpu_request_millicores"])
	assert.Empty(t, byName["crq-legacy-zero"]["quota_used_cpu_request_millicores"])
}

func TestTask9NamespaceReprojectionUsesDigestUsedPresence(t *testing.T) {
	orgID := "org-task9-ns-reproj-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-446655440903"
	e := setupQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	testutil.SeedNamespaceQuotaDigestPresenceV1(t, database.Pool, testutil.NamespaceQuotaDigestRow{
		ReportDate:     time.Now().UTC(),
		OrgID:          orgID,
		ClusterUUID:    clusterUUID,
		Namespace:      "ns-reproj",
		QuotaName:      "budget",
		CPURequestHard: ptr64(5000),
		CPURequestUsed: ptr64(0),
		UsedInputMask:  int16(libquota.UsedInputCPURequest),
	})
	task9InsertNamespaceUsedRow(t, orgID, clusterUUID, task9NamespaceUsedRow{
		namespace: "ns-reproj", quotaName: "budget", marker: 1,
		mask:    libquota.UsedInputCPURequest,
		cpuHard: ptr64(5000), cpuUsed: ptr64(4321), cpuRec: ptr64(4000),
	})
	v1 := e.Group("/api/cost-management/v1")
	v1.GET("/recommendations/openshift/quota/detail", GetQuotaRecommendationDetail)

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota?filter[term]=short_term&limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	rows := task9ListData(t, listRec.Body.Bytes())
	require.Len(t, rows, 1)
	listUsed := task9UsedObject(t, rows[0])
	task9AssertUsedField(t, listUsed, "cpu_request_millicores", ptr64(0))
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, listUsed, key)
	}
	assert.Equal(t, int64(5000), task9JSONInt(t, task9MustObject(t, rows[0], "quota_hard"), "cpu_request_millicores"))

	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/quota/detail?cluster_uuid="+clusterUUID+
			"&namespace=ns-reproj&quota_name=budget&filter[term]=short_term", nil)
	detailRec := httptest.NewRecorder()
	e.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())
	var detail map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	detailUsed := task9UsedObject(t, detail)
	assert.Equal(t, listUsed, detailUsed)
	task9AssertUsedField(t, detailUsed, "cpu_request_millicores", ptr64(0))
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, detailUsed, key)
	}
}

func TestTask9ClusterReprojectionUsesDigestUsedPresence(t *testing.T) {
	orgID := "org-task9-crq-reproj-" + uuid.New().String()[:8]
	clusterUUID := "550e8400-e29b-41d4-a716-446655440904"
	e := setupClusterQuotaRecommendationsHandler(t, orgID)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO daily_cluster_quota_digests (
					org_id, cluster_uuid, cluster_quota_name, report_date, namespaces,
					cpu_request_hard, cpu_request_used,
					used_semantics, used_input_mask
				) VALUES ($1, $2::uuid, 'crq-reproj', CURRENT_DATE, '',
					6000, 0, 1, $3)`,
				orgID, clusterUUID, int16(libquota.UsedInputCPURequest))
			return err
		}))
	task9InsertClusterUsedRow(t, orgID, clusterUUID, task9ClusterUsedRow{
		name: "crq-reproj", marker: 1,
		mask:    libquota.UsedInputCPURequest,
		cpuHard: ptr64(6000), cpuUsed: ptr64(4321), cpuRec: ptr64(5000),
	})

	listReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota?filter[term]=short_term&limit=100", nil)
	listRec := httptest.NewRecorder()
	e.ServeHTTP(listRec, listReq)
	require.Equal(t, http.StatusOK, listRec.Code, "body: %s", listRec.Body.String())
	rows := task9ListData(t, listRec.Body.Bytes())
	require.Len(t, rows, 1)
	listUsed := task9UsedObject(t, rows[0])
	task9AssertUsedField(t, listUsed, "cpu_request_millicores", ptr64(0))
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, listUsed, key)
	}

	detailReq := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota/detail?cluster_uuid="+clusterUUID+
			"&cluster_quota_name=crq-reproj&filter[term]=short_term", nil)
	detailRec := httptest.NewRecorder()
	e.ServeHTTP(detailRec, detailReq)
	require.Equal(t, http.StatusOK, detailRec.Code, "body: %s", detailRec.Body.String())
	var detail map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(detailRec.Body.Bytes(), &detail))
	detailUsed := task9UsedObject(t, detail)
	assert.Equal(t, listUsed, detailUsed)
	task9AssertUsedField(t, detailUsed, "cpu_request_millicores", ptr64(0))
	for _, key := range []string{
		"cpu_limit_millicores", "memory_request_bytes", "memory_limit_bytes",
		"storage_request_bytes", "pods",
	} {
		task9AssertUsedFieldOmitted(t, detailUsed, key)
	}
}

func task9MustObject(t *testing.T, row map[string]json.RawMessage, key string) map[string]json.RawMessage {
	t.Helper()
	raw, ok := row[key]
	require.True(t, ok, "missing %s in %s", key, row)
	var obj map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &obj))
	return obj
}

func task9JSONInt(t *testing.T, obj map[string]json.RawMessage, key string) int64 {
	t.Helper()
	raw, ok := obj[key]
	require.True(t, ok, "missing %s in %s", key, obj)
	var value int64
	require.NoError(t, json.Unmarshal(raw, &value))
	return value
}
