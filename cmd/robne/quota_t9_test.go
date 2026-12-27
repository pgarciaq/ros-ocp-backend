package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTask7CLIClusterAggregationUsesAuthoritativeObservedSet(t *testing.T) {
	cfg := quota.DefaultQuotaRecConfig()
	hard := quota.NamespaceQuotaSnapshot{
		Namespace:        "hard-ns",
		QuotaName:        "compute",
		CPURequestHardMC: 10_000,
		CPURequestUsedMC: quota.KnownUsed(1_000),
		UsedSemantics:    quota.UsedSemanticsPresenceV1,
		UsedInput:        quota.UsedInputCPURequest,
	}
	noHard := quota.NamespaceQuotaSnapshot{
		Namespace:     "no-hard-ns",
		QuotaName:     "compute",
		UsedSemantics: quota.UsedSemanticsPresenceV1,
	}
	containerAggs := map[string]quota.ContainerQuotaAggregate{
		"hard-ns": {
			Initialized:     true,
			Known:           quota.UsedInputCPURequest,
			CPURequestSumMC: 2_000,
		},
		"container-only-ns": {
			Initialized:     true,
			Known:           quota.UsedInputCPURequest,
			CPURequestSumMC: 7_000,
		},
	}
	quotaRecs := quota.RecommendQuotas(
		[]quota.NamespaceQuotaSnapshot{hard, noHard},
		containerAggs,
		"org", "cluster", cfg,
	)
	require.Len(t, quotaRecs, 1, "only the hard-bearing namespace emits a quota recommendation")

	fl := fileLoad{
		orgID:          "org",
		clusterID:      "cluster",
		quotaSnapshots: []quota.NamespaceQuotaSnapshot{hard, noHard},
		clusterQuotaSnapshots: []quota.ClusterQuotaSnapshot{{
			ClusterQuotaName: "all-namespaces",
			Namespaces:       "",
			CPURequestHardMC: 20_000,
			CPURequestUsedMC: quota.KnownUsed(1_000),
			UsedSemantics:    quota.UsedSemanticsPresenceV1,
			UsedInput:        quota.UsedInputCPURequest,
		}},
	}

	recs := recommendClusterQuotas(fl, containerAggs)
	require.Len(t, recs, 1)

	// The all-roster is the union of authoritative snapshots and container
	// aggregates. The no-hard snapshot is observed-but-unusable and the
	// container-only namespace is not authoritative; both must clear the exact
	// CPU operand instead of silently leaving hard-ns's known 2000.
	assert.False(t, recs[0].RecommendedKnown.Has(quota.UsedInputCPURequest),
		"all-roster membership must come from snapshots plus container aggregates, not quotaRecs")
	assert.Equal(t, quota.QuotaRecTypeUnknown, recs[0].RecommendationType)
}

func TestTask7CLIContainerAggregatesKnownByConstruction(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(cwd, "ocp_ros_usage.csv"),
		[]byte(threeDayCSV()), 0o600,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(cwd, "ocp_ros_namespace_usage.csv"),
		[]byte(namespaceQuotaOneDayCSV("compute-resources")), 0o600,
	))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.QuotaRecs)
	assert.Empty(t, result.Recs, "quota-only must not emit container recommendations")

	// The quota-only path computes container recommendations without savings.
	// Every resource derived from those recommendations is exact by
	// construction; an uninitialized zero aggregate must not look like a known
	// zero or suppress the aggregate operand.
	known := result.QuotaRecs[0].RecommendedKnown
	for _, bit := range []quota.UsedInputMask{
		quota.UsedInputCPURequest,
		quota.UsedInputCPULimit,
		quota.UsedInputMemoryRequest,
		quota.UsedInputMemoryLimit,
	} {
		assert.True(t, known.Has(bit), "missing container-derived known bit %d", bit)
	}
	assert.Positive(t, result.QuotaRecs[0].Recommended.CPURequestMillicores)
}

func t9QuotaOutputRecs() []quota.QuotaRec {
	return []quota.QuotaRec{
		{
			Namespace: "ns-a", QuotaName: "quota-a",
			RecommendationType: quota.QuotaRecTypeUnknown,
			RiskLevel:          quota.QuotaRiskUnknown,
			Snapshot: quota.NamespaceQuotaSnapshot{
				CPURequestHardMC:        1000,
				CPURequestUsedMC:        quota.UnknownUsed(),
				MemoryRequestHardBytes:  0,
				MemoryRequestUsedBytes:  quota.KnownUsed(0),
				StorageRequestHardBytes: 0,
				StorageRequestUsedBytes: quota.UnknownUsed(),
				UsedInput:               quota.UsedInputStorageRequest,
			},
			CapacityComplete:         true,
			PublicRecommendationType: quota.QuotaRecTypeTighten,
			EstimatedSavingsCents:    0,
			SavingsPriced:            true,
		},
		{
			Namespace: "ns-b", QuotaName: "quota-b",
			RecommendationType: quota.QuotaRecTypeOptimal,
			RiskLevel:          quota.QuotaRiskLow,
			Snapshot: quota.NamespaceQuotaSnapshot{
				CPURequestUsedMC: quota.KnownUsed(0),
				CPULimitHardMC:   100,
				CPULimitUsedMC:   quota.KnownUsed(0),
			},
		},
		{
			Namespace: "ns-c", QuotaName: "quota-c",
			RecommendationType:    quota.QuotaRecTypeRaise,
			RiskLevel:             quota.QuotaRiskMedium,
			EstimatedSavingsCents: 123,
		},
	}
}

func t9ClusterOutputRecs() []quota.ClusterQuotaRec {
	return []quota.ClusterQuotaRec{{
		ClusterQuotaName: "crq-a", Namespaces: "ns-a",
		RecommendationType: quota.QuotaRecTypeUnknown,
		RiskLevel:          quota.QuotaRiskUnknown,
		Snapshot: quota.ClusterQuotaSnapshot{
			MemoryRequestHardBytes: 1 << 30,
			MemoryRequestUsedBytes: quota.UnknownUsed(),
			PodsUsed:               quota.KnownUsed(0),
			UsedInput:              quota.UsedInputCPURequest,
		},
		CapacityComplete:         true,
		PublicRecommendationType: quota.QuotaRecTypeTighten,
		SavingsPriced:            true,
	}}
}

func t9DecodeRows(t *testing.T, raw []byte, key string) []map[string]json.RawMessage {
	t.Helper()
	var env map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &env))
	body, ok := env[key]
	require.True(t, ok, "missing %s in %s", key, raw)
	var rows []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &rows))
	return rows
}

func t9AssertJSONField(t *testing.T, row map[string]json.RawMessage, field, want string, present bool) {
	t.Helper()
	raw, ok := row[field]
	require.Equal(t, present, ok, "field %s presence in %v", field, row)
	if present {
		assert.JSONEq(t, want, string(raw), "field %s", field)
	}
}

func TestQuotaCLIJSON_UsedTriStateAndUnknownTokens(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, recommendResult{
		ClusterID:        "cluster-a",
		Now:              time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC),
		plugins:          []string{"quota", "cluster-quota"},
		QuotaRecs:        t9QuotaOutputRecs(),
		ClusterQuotaRecs: t9ClusterOutputRecs(),
	}, "json"))

	rows := t9DecodeRows(t, buf.Bytes(), "quota_recommendations")
	require.Len(t, rows, 3)
	t9AssertJSONField(t, rows[0], "cpu_request_used_mc", "null", true)
	t9AssertJSONField(t, rows[0], "cpu_limit_used_mc", "", false)
	t9AssertJSONField(t, rows[0], "memory_request_used_bytes", "0", true)
	t9AssertJSONField(t, rows[0], "storage_request_used_bytes", "null", true)
	t9AssertJSONField(t, rows[0], "pods_used", "", false)
	t9AssertJSONField(t, rows[0], "recommendation_type", `"unknown"`, true)
	t9AssertJSONField(t, rows[0], "risk_level", `"unknown"`, true)
	t9AssertJSONField(t, rows[0], "estimated_savings_cents", "0", true)
	t9AssertJSONField(t, rows[1], "cpu_request_used_mc", "0", true)
	t9AssertJSONField(t, rows[1], "cpu_limit_used_mc", "0", true)
	t9AssertJSONField(t, rows[1], "estimated_savings_cents", "null", true)
	t9AssertJSONField(t, rows[2], "estimated_savings_cents", "123", true)
	for _, field := range []string{
		"cpu_request_used_mc", "cpu_limit_used_mc",
		"memory_request_used_bytes", "memory_limit_used_bytes",
		"storage_request_used_bytes", "pods_used", "object_count_used",
	} {
		t9AssertJSONField(t, rows[2], field, "", false)
	}

	clusterRows := t9DecodeRows(t, buf.Bytes(), "cluster_quota_recommendations")
	require.Len(t, clusterRows, 1)
	t9AssertJSONField(t, clusterRows[0], "cpu_request_used_mc", "null", true)
	t9AssertJSONField(t, clusterRows[0], "memory_request_used_bytes", "null", true)
	t9AssertJSONField(t, clusterRows[0], "pods_used", "0", true)
	t9AssertJSONField(t, clusterRows[0], "estimated_savings_cents", "0", true)
	t9AssertJSONField(t, clusterRows[0], "recommendation_type", `"unknown"`, true)
	t9AssertJSONField(t, clusterRows[0], "risk_level", `"unknown"`, true)
}

func t9ReadCSV(t *testing.T, raw []byte) ([]string, [][]string) {
	t.Helper()
	records, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	require.NoError(t, err)
	require.NotEmpty(t, records)
	return records[0], records[1:]
}

func t9CSVIndex(header []string) map[string]int {
	idx := make(map[string]int, len(header))
	for i, name := range header {
		idx[name] = i
	}
	return idx
}

func TestQuotaCLICSV_UsedTriStateAndUnknownTokens(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, writeRecs(&buf, recommendResult{
			ClusterID: "cluster-a",
			Now:       time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC),
			plugins:   []string{"quota"},
			QuotaRecs: t9QuotaOutputRecs(),
		}, "csv"))
		header, rows := t9ReadCSV(t, buf.Bytes())
		assert.Equal(t, quotaOutCSVHeader, header)
		require.Len(t, rows, 3)
		idx := t9CSVIndex(header)
		assert.Equal(t, "", rows[0][idx["cpu_request_used_mc"]])
		assert.Equal(t, "", rows[0][idx["cpu_limit_used_mc"]])
		assert.Equal(t, "0", rows[0][idx["memory_request_used_bytes"]])
		assert.Equal(t, "", rows[0][idx["storage_request_used_bytes"]])
		assert.Equal(t, "", rows[0][idx["pods_used"]])
		assert.Equal(t, "unknown", rows[0][idx["recommendation_type"]])
		assert.Equal(t, "unknown", rows[0][idx["risk_level"]])
		assert.Equal(t, "0", rows[0][idx["estimated_savings_cents"]])
		assert.Equal(t, "0", rows[1][idx["cpu_request_used_mc"]])
		assert.Equal(t, "0", rows[1][idx["cpu_limit_used_mc"]])
		assert.Equal(t, "", rows[1][idx["estimated_savings_cents"]])
		assert.Equal(t, "123", rows[2][idx["estimated_savings_cents"]])
		_, hasObjectCount := idx["object_count_used"]
		assert.False(t, hasObjectCount)
	})

	t.Run("cluster", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, writeRecs(&buf, recommendResult{
			ClusterID:        "cluster-a",
			Now:              time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC),
			plugins:          []string{"cluster-quota"},
			ClusterQuotaRecs: t9ClusterOutputRecs(),
		}, "csv"))
		header, rows := t9ReadCSV(t, buf.Bytes())
		assert.Equal(t, clusterQuotaOutCSVHeader, header)
		require.Len(t, rows, 1)
		idx := t9CSVIndex(header)
		assert.Equal(t, "", rows[0][idx["cpu_request_used_mc"]])
		assert.Equal(t, "", rows[0][idx["memory_request_used_bytes"]])
		assert.Equal(t, "0", rows[0][idx["pods_used"]])
		assert.Equal(t, "0", rows[0][idx["estimated_savings_cents"]])
		assert.Equal(t, "unknown", rows[0][idx["recommendation_type"]])
		assert.Equal(t, "unknown", rows[0][idx["risk_level"]])
	})
}
