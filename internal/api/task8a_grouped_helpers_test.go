package api

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const task8aGiB = int64(1024 * 1024 * 1024)

type task8aNamespaceGroupRow struct {
	namespace  string
	quotaName  string
	usedMarker int16

	cpuHard, cpuUsed, cpuRec          *int64
	memHard, memUsed, memRec          *int64
	storageHard, storageUsed, storRec *int64
	podsHard, podsUsed, podsRec       *int64
	cpuUtil, cpuLimUtil               *int64
	memUtil, memLimUtil               *int64
	storageUtil, podsUtil             *int64
	explCPUSum, explMemSum            *int64

	capacityComplete bool
	recType          string
	risk             string
	reason           string
	savingsCents     *int64
	savedCPU         *int64
	savedMem         *int64
	savedStorage     *int64
	savedPods        *int64
	objectHard       *int64
	objectUsed       *int64
}

func task8aArg(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func task8aInsertNamespaceGroupRow(t *testing.T, orgID, cluster string, row task8aNamespaceGroupRow) {
	t.Helper()
	if row.quotaName == "" {
		row.quotaName = "budget"
	}
	if row.recType == "" {
		row.recType = "tighten"
	}
	if row.risk == "" {
		row.risk = "low"
	}
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO quota_recommendation_sets (
					org_id, cluster_uuid, namespace, quota_name, quota_id,
					cpu_request_hard_millicores, cpu_request_used_millicores, cpu_request_recommended_millicores,
					memory_request_hard_bytes, memory_request_used_bytes, memory_request_recommended_bytes,
					storage_request_hard_bytes, storage_request_used_bytes, storage_request_recommended_bytes,
					pods_hard, pods_used, pods_recommended,
					estimated_savings_cents, currency,
					recommendation_type, risk_level,
					used_semantics, used_input_mask,
					object_count_hard, object_count_used, capacity_complete,
					cpu_freed_millicores, memory_freed_bytes,
					storage_freed_bytes, pods_freed,
					expl_container_cpu_sum_mc, expl_container_mem_sum_bytes,
					expl_recommendation_reason,
				cpu_request_utilization_bp, cpu_limit_utilization_bp,
				memory_request_utilization_bp, memory_limit_utilization_bp,
				utilization_storage_request_bp, utilization_pods_bp,
				last_observed_at
				) VALUES (
					$1, $2::uuid, $3, $4, $5,
					$6, $7, $8,
					$9, $10, $11,
					$12, $13, $14,
					$15, $16, $17,
					$18, 'USD',
					$19, $20,
					$21, 0,
					$22, $23, $24,
					$25, $26, $27, $28,
					$29, $30,
					$31,
				$32, $33, $34, $35, $36, $37,
				NOW()
				)`,
				orgID, cluster, row.namespace, row.quotaName,
				model.NativeQuotaID(cluster, row.namespace, row.quotaName),
				task8aArg(row.cpuHard), task8aArg(row.cpuUsed), task8aArg(row.cpuRec),
				task8aArg(row.memHard), task8aArg(row.memUsed), task8aArg(row.memRec),
				task8aArg(row.storageHard), task8aArg(row.storageUsed), task8aArg(row.storRec),
				task8aArg(row.podsHard), task8aArg(row.podsUsed), task8aArg(row.podsRec),
				task8aArg(row.savingsCents), row.recType, row.risk,
				row.usedMarker,
				task8aArg(row.objectHard), task8aArg(row.objectUsed), row.capacityComplete,
				task8aArg(row.savedCPU), task8aArg(row.savedMem),
				task8aArg(row.savedStorage), task8aArg(row.savedPods),
				task8aArg(row.explCPUSum), task8aArg(row.explMemSum),
				row.reason,
				task8aArg(row.cpuUtil), task8aArg(row.cpuLimUtil),
				task8aArg(row.memUtil), task8aArg(row.memLimUtil),
				task8aArg(row.storageUtil), task8aArg(row.podsUtil),
			)
			return err
		}))
}

type task8aClusterGroupRow struct {
	name       string
	usedMarker int16

	cpuHard, cpuUsed, cpuRec          *int64
	memHard, memUsed, memRec          *int64
	storageHard, storageUsed, storRec *int64
	podsHard, podsUsed, podsRec       *int64
	cpuUtil, memUtil                  *int64
	storageUtil, podsUtil             *int64
	explBaseCPU, explNSMem            *int64

	capacityComplete bool
	recType          string
	risk             string
	reason           string
	savingsCents     *int64
	savedCPU         *int64
	savedMem         *int64
	savedStorage     *int64
	savedPods        *int64
	objectHard       *int64
	objectUsed       *int64
}

func task8aInsertClusterGroupRow(t *testing.T, orgID, cluster string, row task8aClusterGroupRow) {
	t.Helper()
	if row.recType == "" {
		row.recType = "tighten"
	}
	if row.risk == "" {
		row.risk = "low"
	}
	require.NoError(t, testutil.WithAttestedQuotaUsedWriteTx(t, database.Pool,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO cluster_quota_recommendation_sets (
					org_id, cluster_uuid, cluster_quota_name, namespaces,
					cpu_request_hard, cpu_request_used, cpu_request_recommended,
					memory_request_hard, memory_request_used, memory_request_recommended,
					storage_request_hard, storage_request_used, storage_request_recommended,
					pods_hard, pods_used, pods_recommended,
					estimated_savings_cents,
					recommendation_type, risk_level,
					used_semantics, used_input_mask,
					object_count_hard, object_count_used, capacity_complete,
					savings_cpu_millicores_freed, savings_memory_bytes_freed,
					savings_storage_bytes_freed, savings_pods_freed,
					expl_base_cpu_mc, expl_ns_quota_mem_sum_bytes,
					expl_recommendation_reason,
					utilization_cpu_request_percent, utilization_memory_request_percent,
					utilization_storage_request_percent, utilization_pods_percent
				) VALUES (
					$1, $2::uuid, $3, 'ns-a',
					$4, $5, $6,
					$7, $8, $9,
					$10, $11, $12,
					$13, $14, $15,
					$16,
					$17, $18,
					$19, 0,
					$20, $21, $22,
					$23, $24, $25, $26,
					$27, $28,
					$29,
					$30, $31, $32, $33
				)`,
				orgID, cluster, row.name,
				task8aArg(row.cpuHard), task8aArg(row.cpuUsed), task8aArg(row.cpuRec),
				task8aArg(row.memHard), task8aArg(row.memUsed), task8aArg(row.memRec),
				task8aArg(row.storageHard), task8aArg(row.storageUsed), task8aArg(row.storRec),
				task8aArg(row.podsHard), task8aArg(row.podsUsed), task8aArg(row.podsRec),
				task8aArg(row.savingsCents),
				row.recType, row.risk,
				row.usedMarker,
				task8aArg(row.objectHard), task8aArg(row.objectUsed), row.capacityComplete,
				task8aArg(row.savedCPU), task8aArg(row.savedMem),
				task8aArg(row.savedStorage), task8aArg(row.savedPods),
				task8aArg(row.explBaseCPU), task8aArg(row.explNSMem),
				row.reason,
				task8aArg(row.cpuUtil), task8aArg(row.memUtil),
				task8aArg(row.storageUtil), task8aArg(row.podsUtil),
			)
			return err
		}))
}

func task8aRawGroupData(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var resp struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &resp))
	return resp.Data
}

func task8aHasJSONKey(obj map[string]json.RawMessage, key string) bool {
	_, ok := obj[key]
	return ok
}

func task8aJSONInt(t *testing.T, obj map[string]json.RawMessage, key string) int64 {
	t.Helper()
	raw, ok := obj[key]
	require.True(t, ok, "missing JSON key %q in %s", key, obj)
	var v int64
	require.NoError(t, json.Unmarshal(raw, &v))
	return v
}

func task8aFreedObject(t *testing.T, obj map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	raw, ok := obj["capacity_freed"]
	require.True(t, ok, "missing capacity_freed in %s", obj)
	var freed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &freed))
	return freed
}

func task8aCSVRow(t *testing.T, body []byte) map[string]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(string(body))).ReadAll()
	require.NoError(t, err)
	require.Len(t, rows, 2, "header plus one grouped row: %s", body)
	out := make(map[string]string, len(rows[0]))
	for i, column := range rows[0] {
		out[column] = rows[1][i]
	}
	return out
}

// TestTask8ANamespaceGroupedTotalsPreserveCompleteDimensions proves D7 grouped
// behavior: an unknown member suppresses only the dimensions whose formula is
// incomplete, while independent CPU/storage/pod sums stay visible. Monetary
// savings is omitted because a priced (memory) dimension is incomplete.
