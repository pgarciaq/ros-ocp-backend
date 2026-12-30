package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	modeltypes "github.com/redhatinsights/ros-ocp-backend/internal/model/types"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/advisory"
	"github.com/redhatinsights/ros-ocp-backend/librobne/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/namespace"
	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pvc"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
	"github.com/redhatinsights/ros-ocp-backend/librobne/vm"
)

func TestEmbeddedHeadPositive(t *testing.T) {
	t.Parallel()
	head, err := embeddedHead()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, head, uint(185))
}

func TestEnsureAccountCluster_RejectsEmptyOrgID(t *testing.T) {
	err := pgrec.EnsureAccountCluster(context.Background(), nil, "", "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", time.Time{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "org_id is required")
}

func TestEnsureAccountCluster_StampsOrgID(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-ensure-cluster-a"
	clusterUUID := "cccccccc-cccc-cccc-cccc-cccccccccccc"
	require.NoError(t, pgrec.EnsureAccountCluster(ctx, pool, orgID, clusterUUID, time.Date(2026, 8, 7, 2, 0, 0, 0, time.UTC)))

	var got string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT org_id FROM clusters WHERE cluster_uuid = $1::uuid AND source_id = $2`,
		clusterUUID, pgrec.SourceID).Scan(&got))
	assert.Equal(t, orgID, got)
}

func TestNativeContainerIDMatchesModel(t *testing.T) {
	t.Parallel()
	got := pgrec.NativeContainerID(testutil.TestClusterUUID, "ns", "wl", "deployment", "main")
	want := modeltypes.NativeContainerID(testutil.TestClusterUUID, "ns", "wl", "deployment", "main")
	assert.Equal(t, want, got)
}

func TestNativeEntityIDsMatchModel(t *testing.T) {
	t.Parallel()
	c := testutil.TestClusterUUID
	assert.Equal(t, modeltypes.NativeNamespaceID(c, "ns"), pgrec.NativeNamespaceID(c, "ns"))
	assert.Equal(t, modeltypes.NativeNodeID(c, "worker"), pgrec.NativeNodeID(c, "worker"))
	assert.Equal(t, modeltypes.NativePvcID(c, "ns", "data"), pgrec.NativePvcID(c, "ns", "data"))
	assert.Equal(t, modeltypes.NativeQuotaID(c, "ns", "compute"), pgrec.NativeQuotaID(c, "ns", "compute"))
	assert.Equal(t, modeltypes.NativeClusterQuotaID(c, "team"), pgrec.NativeClusterQuotaID(c, "team"))
	assert.Equal(t, modeltypes.NativeVMID(c, "ns", "vm-1"), pgrec.NativeVMID(c, "ns", "vm-1"))
}

func TestExecuteRecommend_PathBUsesStoredHistory(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)

	var hist []types.KeyedDigest
	for i := 1; i <= 6; i++ {
		d := sampleDigest()
		d.Row.BucketDate = time.Date(2026, 8, i, 0, 0, 0, 0, time.UTC)
		hist = append(hist, d)
	}
	_, wErr := pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster, hist)
	require.NoError(t, wErr)

	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(dayCSV("app", "api", cluster, time.Date(2026, 8, 7, 0, 0, 0, 0, time.UTC))), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{csvPath},
		output:       poolDSN(t, pool, ""),
		noUserConfig: true,
		now:          "2026-08-07T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	var medium *types.ContainerRec
	for i := range result.Recs {
		if result.Recs[i].Term == "medium" && result.Recs[i].Engine == "cost" {
			medium = &result.Recs[i]
			break
		}
	}
	require.NotNil(t, medium, "expected medium/cost rec")
	assert.GreaterOrEqual(t, medium.DataDays, 7, "path B must SELECT stored days plus today, not CSV-only")
}

func TestExecuteRecommend_PathARecompute(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	var hist []types.KeyedDigest
	for i := 1; i <= 7; i++ {
		d := sampleDigest()
		d.Row.BucketDate = time.Date(2026, 8, i, 0, 0, 0, 0, time.UTC)
		hist = append(hist, d)
	}
	_, wErr := pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster, hist)
	require.NoError(t, wErr)
	require.NoError(t, pgrec.EnsureAccountCluster(ctx, pool, orgID, cluster, time.Date(2026, 8, 7, 2, 0, 0, 0, time.UTC)))

	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	dsn := poolDSN(t, pool, "")
	result, err := executeRecommend(commonFlags{
		inputs:       []string{dsn},
		noUserConfig: true,
		now:          "2026-08-07T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	var medium *types.ContainerRec
	for i := range result.Recs {
		if result.Recs[i].Term == "medium" && result.Recs[i].Engine == "cost" {
			medium = &result.Recs[i]
			break
		}
	}
	require.NotNil(t, medium)
	assert.GreaterOrEqual(t, medium.DataDays, 7)
}

func pathAEnv(t *testing.T) {
	t.Helper()
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)
}

func TestExecuteRecommend_PathANamespaceRecompute(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceQuotaTwoDayCSV("app", "compute")), 0o600))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := executeRecommend(commonFlags{
		inputs:       []string{csvPath},
		output:       poolDSN(t, pool, ""),
		plugins:      "namespace",
		noUserConfig: true,
		now:          "2026-08-02T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{poolDSN(t, pool, "")},
		plugins:      "namespace",
		noUserConfig: true,
		now:          "2026-08-02T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.NamespaceRecs)
	assert.Empty(t, result.Recs)
}

func TestExecuteRecommend_PathANamespaceEmptySelectErrors(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	pathAEnv(t)
	_, err := executeRecommend(commonFlags{
		inputs:       []string{poolDSN(t, pool, "")},
		plugins:      "namespace",
		noUserConfig: true,
		now:          "2026-08-07T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "namespace digest")
}

func TestExecuteRecommend_PathAMixedContainerNamespace(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", cluster)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayCSV("compute")), 0o600))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := executeRecommend(commonFlags{
		inputs:       []string{cwd},
		output:       poolDSN(t, pool, ""),
		plugins:      "container,namespace",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{poolDSN(t, pool, "")},
		plugins:      "container,namespace",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.NamespaceRecs)
}

func TestExecuteRecommend_PathAQuotaNestedNoContainerPlugin(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", cluster)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayCSV("compute")), 0o600))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := executeRecommend(commonFlags{
		inputs:       []string{cwd},
		output:       poolDSN(t, pool, ""),
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{poolDSN(t, pool, "")},
		output:       poolDSN(t, pool, ""),
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.QuotaRecs)

	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2`, orgID, cluster).Scan(&n))
	assert.Equal(t, 1, n)
}

func TestExecuteRecommend_PathAClusterQuotaWithoutQuotaDays(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
		OrgID:     orgID,
		ClusterID: cluster,
		Now:       day,
		ClusterQuotaDigests: []quota.ClusterQuotaSnapshot{{
			ClusterQuotaName: "team-a", CPURequestHardMC: 10000, CPURequestUsedMC: quota.KnownUsed(1000), LastObservedAt: day,
		}},
	}))
	pathAEnv(t)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{poolDSN(t, pool, "")},
		plugins:      "cluster-quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.ClusterQuotaRecs)
	assert.Empty(t, result.QuotaRecs)
	assert.Empty(t, result.Recs)
}

func TestExecuteRecommend_PathANodeGPUPVCVM(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	alloc := int64(4000)
	require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
		OrgID:     orgID,
		ClusterID: cluster,
		Now:       day,
		NodeDigests: []node.DigestRow{{
			BucketDate: day, Node: "worker-1", CPUUsageP95MC: 200, CPUUsageMaxMC: 250, SampleCount: 24, MaxCPUAllocMC: &alloc,
		}},
		GPUDigests: map[gpu.GPUContainerKey][]gpu.GPUDigestRow{
			{Namespace: "ml", Workload: "train", ContainerName: "gpu-worker"}: {{
				IntervalStart: day, GPUModelName: "NVIDIA A100-SXM4-80GB", NodeName: "gpu-1",
				FBUsageMaxMiB: 12000, GPUCount: 1,
			}},
		},
		// 3 days of PVC rows: clears the documented PVC short minimum
		// (#705); one day only cleared the buggy container-table minimum.
		PVCDigests: map[pvc.PVCKey][]pvc.PVCDigestRow{
			{Namespace: "production", PVC: "data-pvc"}: func() []pvc.PVCDigestRow {
				var out []pvc.PVCDigestRow
				for i := 0; i < 3; i++ {
					out = append(out, pvc.PVCDigestRow{
						BucketDate: day.AddDate(0, 0, i-2), Namespace: "production", PVC: "data-pvc",
						CapacityBytes: 100 << 30, RequestBytes: 80 << 30, UsageBytesMin: 10, UsageBytesMax: 20 << 30, UsageBytesAvg: 15, SampleCount: 24,
					})
				}
				return out
			}(),
		},
		// 3 days: clears the documented VM short_term minimum (#705);
		// one day only cleared the buggy container-table minimum of 1.
		VMDigests: func() []vm.DailyVMDigest {
			var out []vm.DailyVMDigest
			for i := 0; i < 3; i++ {
				out = append(out, vm.DailyVMDigest{
					VMName: "web-vm", Namespace: "vms", BucketDate: day.AddDate(0, 0, i-2), NodeName: "worker-1",
					CPUUsageP95MC: 1500, CPURequestMC: 2000, SampleCount: 24,
					Devices: []vm.GPUDeviceDigest{{UUID: "GPU-aaa", Model: "A100", UtilAvgBP: 1000}},
				})
			}
			return out
		}(),
	}))
	pathAEnv(t)

	nodeOut, err := executeRecommend(commonFlags{
		inputs: []string{poolDSN(t, pool, "")}, plugins: "node", noUserConfig: true, now: "2026-08-01T02:00:00Z", format: "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, nodeOut.NodeRecs)

	gpuOut, err := executeRecommend(commonFlags{
		inputs: []string{poolDSN(t, pool, "")}, plugins: "gpu", noUserConfig: true, now: "2026-08-01T02:00:00Z", format: "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, gpuOut.GPURecs)

	pvcOut, err := executeRecommend(commonFlags{
		inputs: []string{poolDSN(t, pool, "")}, plugins: "pvc", noUserConfig: true, now: "2026-08-01T02:00:00Z", format: "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, pvcOut.PVCRecs)

	vmOut, err := executeRecommend(commonFlags{
		inputs: []string{poolDSN(t, pool, "")}, plugins: "vm", noUserConfig: true, now: "2026-08-01T02:00:00Z", format: "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, vmOut.VMRecs)
	assert.Equal(t, "web-vm", vmOut.VMRecs[0].VMName)
}

func TestExecuteRecommend_EmptySelectErrors(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := executeRecommend(commonFlags{
		inputs:       []string{poolDSN(t, pool, "")},
		noUserConfig: true,
		now:          "2026-08-07T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "digest")
}

func TestPersist_RefuseForeignSourceID(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (org_id) VALUES ($1) ON CONFLICT (org_id) DO NOTHING`, "1234567")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, source_id, cluster_uuid, cluster_alias, last_reported_at)
		SELECT id, 'sources-uuid', $1, 'helm', now() FROM rh_accounts WHERE org_id = $2`,
		testutil.TestClusterUUID, "1234567")
	require.NoError(t, err)

	err = persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, sampleResult())
	require.Error(t, err)
	assert.ErrorIs(t, err, pgrec.ErrForeignSourceID)
}

func TestPersist_UpsertContainerRec(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	result := sampleResult()
	err := persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, result)
	require.NoError(t, err)

	var n int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		result.OrgID, result.ClusterID, "app").Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	var sourceID string
	err = pool.QueryRow(ctx, `
		SELECT c.source_id FROM clusters c
		WHERE c.org_id = $1 AND c.cluster_uuid = $2`,
		result.OrgID, result.ClusterID).Scan(&sourceID)
	require.NoError(t, err)
	assert.Equal(t, pgrec.SourceID, sourceID)

	result.Recs[0].RecCPURequestMC = 99
	require.NoError(t, persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, result))
	var cpu int64
	err = pool.QueryRow(ctx, `
		SELECT rec_cpu_request_millicores FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		result.OrgID, result.ClusterID, "app").Scan(&cpu)
	require.NoError(t, err)
	assert.Equal(t, int64(99), cpu)
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		result.OrgID, result.ClusterID, "app").Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestExecuteRecommend_PathBPersistsNamespaceRecs(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceOneDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{csvPath},
		output:       poolDSN(t, pool, ""),
		plugins:      "namespace",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.NamespaceRecs)
	assert.Empty(t, result.Recs)

	var n int
	err = pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM namespace_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace_name = $3`,
		orgID, cluster, "kube-system").Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, len(result.NamespaceRecs), n)

	var digestN int
	err = pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND schedule_type = 'all_hours'`,
		orgID, cluster, "kube-system").Scan(&digestN)
	require.NoError(t, err)
	assert.Equal(t, 1, digestN)
}

func TestPersist_MixedEntityRecs(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	clusterUUID := uuid.MustParse(cluster)
	now := time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC)
	inst := "u1.xlarge"
	result := recommendResult{
		OrgID:      orgID,
		ClusterID:  cluster,
		Now:        now,
		plugins:    []string{"container", "namespace", "node", "gpu", "pvc", "vm", "quota", "cluster-quota"},
		ValidTerms: []string{"short", "medium", "long"},
		Recs: []types.ContainerRec{{
			OrgID: orgID, ClusterUUID: cluster, Namespace: "app", Workload: "api",
			WorkloadType: "deployment", ContainerName: "api", Term: "short", Engine: "cost",
			RecCPURequestMC: 50, RecCPULimitMC: 60, RecMemRequestKiB: 1024, RecMemLimitKiB: 2048,
		}},
		NamespaceRecs: []namespace.NamespaceRec{{
			OrgID: orgID, ClusterUUID: cluster, Namespace: "kube-system",
			Term: "short", Engine: "cost", RecCPURequestMC: 100, RecCPULimitMC: 200,
			RecMemRequestKiB: 4096, RecMemLimitKiB: 8192,
		}},
		NodeRecs: []node.Rec{{
			Node: "worker-1", Term: "short", Engine: "cost", Category: "underutilized",
			IdleState: types.IdleStateActive, RecommendedCPUMC: 1000, RecommendedMemKiB: 2048,
			NotificationCodes: []int16{},
		}},
		GPURecs: []gpuRecRow{{
			Namespace: "ml", Workload: "train", ContainerName: "gpu-worker", NodeName: "gpu-1",
			Rec: gpu.GPURec{
				Term: "short", GPUModelName: "NVIDIA A100-SXM4-80GB",
				RecommendedGPUProfile: "3g.40gb", CurrentGPUProfile: "full_gpu",
				Classification: gpu.GPUClassUnderutilized, Confidence: 0.8, FBUsageMaxMiB: 12000,
			},
		}},
		GPUTimeslicing: []gpu.TimeslicingRec{{
			NodeName: "gpu-1", ClusterUUID: cluster, GPUModel: "NVIDIA A100-SXM4-80GB",
			Term: "short", RecommendedReplicas: 2, Confidence: 0.7,
			NotificationCodes:   []int16{},
			CandidateContainers: []gpu.GPUContainerRef{{Namespace: "ml", Workload: "train", Container: "gpu-worker"}},
		}},
		PVCRecs: []pvc.PVCRec{{
			OrgID: orgID, ClusterUUID: cluster, Namespace: "production", PVC: "data-pvc",
			StorageClass: "gp3", CapacityBytes: 100 << 30, UsageBytesMax: 10 << 30,
			UsageRatio: 0.1, RecommendationType: pvc.PVCRecTypeOversized, DataDays: 2, Term: "short",
		}},
		VMRecs: []vm.VMRecommendation{{
			OrgID: orgID, ClusterUUID: clusterUUID, VMName: "web-vm", Namespace: "vms",
			Term: "short", Engine: "cost", RecommendedVCPU: 2, RecommendedMemoryGiB: 8,
			Confidence: "high", LastRecommendedAt: now, RecommendedInstanceType: &inst,
		}},
		QuotaRecs: []quota.QuotaRec{{
			OrgID: orgID, ClusterUUID: cluster, Namespace: "app", QuotaName: "compute-resources",
			HeadroomBP: 11000, RecommendationType: quota.QuotaRecTypeTighten, RiskLevel: quota.QuotaRiskLow,
			Currency: "USD", NotificationCodes: []int16{},
			Snapshot:    quota.NamespaceQuotaSnapshot{CPURequestHardMC: 100000, CPURequestUsedMC: quota.KnownUsed(25000), LastObservedAt: now},
			Recommended: quota.QuotaResourceBundle{CPURequestMillicores: 36000},
		}},
		ClusterQuotaRecs: []quota.ClusterQuotaRec{{
			OrgID: orgID, ClusterUUID: cluster, ClusterQuotaName: "team-a",
			RecommendationType: quota.QuotaRecTypeOptimal, RiskLevel: quota.QuotaRiskLow,
			NotificationCodes: []int16{},
			Snapshot:          quota.ClusterQuotaSnapshot{CPURequestHardMC: 10000},
			Recommended:       quota.QuotaResourceBundle{CPURequestMillicores: 3300},
		}},
	}
	require.NoError(t, persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, result))

	assertCount := func(sql string, want int) {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, sql, orgID, cluster).Scan(&n))
		assert.Equal(t, want, n, sql)
	}
	assertCount(`SELECT COUNT(*) FROM recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM namespace_recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM node_recommendations WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM gpu_mig_recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM node_gpu_timeslicing_recommendations WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM pvc_recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM vm_recommendations WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM quota_recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2`, 1)
	assertCount(`SELECT COUNT(*) FROM cluster_quota_recommendation_sets WHERE org_id = $1 AND cluster_uuid = $2`, 1)
}

func TestPersist_GPURecsWithoutProductQuery(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	result := recommendResult{
		OrgID:      orgID,
		ClusterID:  cluster,
		Now:        time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC),
		plugins:    []string{"gpu"},
		ValidTerms: []string{"short"},
		GPURecs: []gpuRecRow{{
			Namespace: "ml", Workload: "train", ContainerName: "gpu-worker", NodeName: "gpu-1",
			Rec: gpu.GPURec{
				Term: "short", GPUModelName: "NVIDIA A100-SXM4-80GB",
				RecommendedGPUProfile: "3g.40gb", Classification: gpu.GPUClassUnderutilized,
				Confidence: 0.9, FBUsageMaxMiB: 8000,
			},
		}},
	}
	require.NoError(t, persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, result))

	var profile, nodeName string
	err := pool.QueryRow(ctx, `
		SELECT recommended_gpu_profile, node_name FROM gpu_mig_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND workload = $4 AND container_name = $5 AND term = $6`,
		orgID, cluster, "ml", "train", "gpu-worker", "short",
	).Scan(&profile, &nodeName)
	require.NoError(t, err)
	assert.Equal(t, "3g.40gb", profile)
	assert.Equal(t, "gpu-1", nodeName)

	var tsCount int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM node_gpu_timeslicing_recommendations
		WHERE org_id = $1 AND cluster_uuid = $2`, orgID, cluster).Scan(&tsCount))
	assert.Equal(t, 0, tsCount)
}

func TestExecuteRecommend_PathBQuotaPersistsAllQuotaDays(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceQuotaTwoDayCSV("app", "compute")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{csvPath},
		output:       poolDSN(t, pool, ""),
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-02T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.QuotaRecs)
	assert.Empty(t, result.NamespaceRecs)

	var quotaDays, nsDays int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND quota_name = $4`,
		orgID, cluster, "app", "compute").Scan(&quotaDays))
	assert.Equal(t, 2, quotaDays)
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM daily_namespace_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		orgID, cluster, "app").Scan(&nsDays))
	assert.Equal(t, 2, nsDays)
}

func TestExecuteRecommend_PathBQuotaWithContainerCSVPersistsContainerDays(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", cluster)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayCSV("compute")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := executeRecommend(commonFlags{
		inputs:       []string{cwd},
		output:       poolDSN(t, pool, ""),
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.QuotaRecs)

	var containers, namespaces int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM daily_container_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		orgID, cluster).Scan(&containers))
	assert.Equal(t, 1, containers)
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM daily_namespace_digests WHERE org_id = $1 AND cluster_uuid = $2`,
		orgID, cluster).Scan(&namespaces))
	assert.Equal(t, 1, namespaces)
}

func TestExecuteRecommend_PathBGPUPersistsGPUDigests(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	cwd := t.TempDir()
	writeRobneYAML(t, cwd)
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayGPUCSV("ml", "train", cluster)), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := executeRecommend(commonFlags{
		inputs:       []string{csvPath},
		output:       poolDSN(t, pool, ""),
		plugins:      "gpu",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)

	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM gpu_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND workload = $4 AND container_name = $5`,
		orgID, cluster, "ml", "train", "train").Scan(&n))
	assert.Equal(t, 1, n)
}

func TestPersist_MixedEntityDigests(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)
	alloc := int64(4000)
	result := recommendResult{
		OrgID:     orgID,
		ClusterID: cluster,
		Now:       day,
		NamespaceDigests: map[namespace.NamespaceKey][]types.DigestRow{
			{Namespace: "app"}: {{BucketDate: day, CPUUsageP95MC: 100, SampleCount: 24}},
		},
		NodeDigests: []node.DigestRow{{
			BucketDate: day, Node: "worker-1", CPUUsageP95MC: 200, CPUUsageMaxMC: 250, SampleCount: 24, MaxCPUAllocMC: &alloc,
		}},
		GPUDigests: map[gpu.GPUContainerKey][]gpu.GPUDigestRow{
			{Namespace: "ml", Workload: "train", ContainerName: "gpu-worker"}: {{
				IntervalStart: day, GPUModelName: "NVIDIA A100-SXM4-80GB", NodeName: "gpu-1",
				FBUsageMaxMiB: 12000, GPUCount: 1,
			}},
		},
		PVCDigests: map[pvc.PVCKey][]pvc.PVCDigestRow{
			{Namespace: "production", PVC: "data-pvc"}: {{
				BucketDate: day, Namespace: "production", PVC: "data-pvc",
				CapacityBytes: 100, RequestBytes: 80, UsageBytesMin: 10, UsageBytesMax: 20, UsageBytesAvg: 15, SampleCount: 24,
			}},
		},
		VMDigests: []vm.DailyVMDigest{{
			VMName: "web-vm", Namespace: "vms", BucketDate: day, NodeName: "worker-1",
			CPUUsageP95MC: 1500, SampleCount: 24, HasGPU: true, GPUCount: 1, GPUModel: "A100",
			Devices: []vm.GPUDeviceDigest{{UUID: "GPU-aaa", Model: "A100", UtilAvgBP: 1000}},
		}},
		QuotaDigests: []quota.NamespaceQuotaSnapshot{{
			Namespace: "app", QuotaName: "compute", CPURequestHardMC: 2000, LastObservedAt: day,
		}},
		ClusterQuotaDigests: []quota.ClusterQuotaSnapshot{{
			ClusterQuotaName: "team-a", CPURequestHardMC: 10000, Namespaces: "app", LastObservedAt: day,
		}},
	}
	require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, result))

	assertCount := func(sql string, args []any, want int) {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, sql, args...).Scan(&n))
		assert.Equal(t, want, n, sql)
	}
	assertCount(`SELECT COUNT(*) FROM daily_namespace_digests WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_node_digests WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM gpu_container_digests WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_pvc_digests WHERE cluster_uuid = $1`, []any{cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_vm_digests WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM vm_gpu_device_digests WHERE gpu_uuid = $1`, []any{"GPU-aaa"}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_cluster_quota_digests WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 1)

	assert.True(t, relExists(t, pool, "daily_namespace_digests_202401"))
	assert.True(t, relExists(t, pool, "daily_node_digests_202401"))
	assert.True(t, relExists(t, pool, "gpu_container_digests_202401"))
	assert.True(t, relExists(t, pool, "daily_pvc_digests_202401"))
	assert.False(t, relExists(t, pool, "daily_namespace_quota_digests_202401"))
	assert.False(t, relExists(t, pool, "daily_cluster_quota_digests_202401"))
	assert.False(t, relExists(t, pool, "daily_vm_digests_202401"))
}

func TestPersist_BusinessHoursPluginDigests(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)
	alloc := int64(4000)
	nodeRow := node.DigestRow{
		BucketDate: day, Node: "worker-1", CPUUsageP95MC: 200, CPUUsageMaxMC: 250, SampleCount: 24, MaxCPUAllocMC: &alloc,
	}
	gpuKey := gpu.GPUContainerKey{Namespace: "ml", Workload: "train", ContainerName: "gpu-worker"}
	gpuRow := gpu.GPUDigestRow{
		IntervalStart: day, GPUModelName: "NVIDIA A100-SXM4-80GB", NodeName: "gpu-1",
		FBUsageMaxMiB: 12000, GPUCount: 1,
	}
	vmRow := vm.DailyVMDigest{
		VMName: "web-vm", Namespace: "vms", BucketDate: day, NodeName: "worker-1",
		CPUUsageP95MC: 1500, SampleCount: 24,
	}
	require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
		OrgID:       orgID,
		ClusterID:   cluster,
		Now:         day,
		NodeDigests: []node.DigestRow{nodeRow},
		GPUDigests: map[gpu.GPUContainerKey][]gpu.GPUDigestRow{
			gpuKey: {gpuRow},
		},
		VMDigests:     []vm.DailyVMDigest{vmRow},
		BHNodeDigests: []node.DigestRow{nodeRow},
		BHGPUDigests: map[gpu.GPUContainerKey][]gpu.GPUDigestRow{
			gpuKey: {gpuRow},
		},
		BHVMDigests: []vm.DailyVMDigest{vmRow},
		BHNodeRecs: []node.Rec{{
			Node: "worker-1", Term: "short", Engine: "cost", Category: "underutilized",
		}},
	}))

	assertCount := func(sql string, args []any, want int) {
		t.Helper()
		var n int
		require.NoError(t, pool.QueryRow(ctx, sql, args...).Scan(&n))
		assert.Equal(t, want, n, sql)
	}
	assertCount(`SELECT COUNT(*) FROM daily_node_digests WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = 'all_hours'`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_node_digests WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = 'business_hours'`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM gpu_container_digests WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = 'all_hours'`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM gpu_container_digests WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = 'business_hours'`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_vm_digests WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = 'all_hours'`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM daily_vm_digests WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = 'business_hours'`, []any{orgID, cluster}, 1)
	assertCount(`SELECT COUNT(*) FROM node_recommendations WHERE org_id = $1 AND cluster_uuid = $2`, []any{orgID, cluster}, 0)
}

// Pins #1166 (V21-LEG5-DATA-05) on the CLI path: a second --output for the same
// PVC day REPLACES it, matching ingest — sample_count, the mean and the extrema
// are the later delivery's, not a merge of both writes. Also pins #508: a write
// carrying a different org_id does not rewrite the existing tenant (the unique
// key has no org_id), and an empty last_seen_pod keeps the stored one.
func TestPersist_PVCWriteReplacesDay(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	write := func(org, pod string, minBytes, maxBytes, avgBytes int64, samples int, capBytes int64) {
		t.Helper()
		require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
			OrgID:     org,
			ClusterID: cluster,
			Now:       day,
			PVCDigests: map[pvc.PVCKey][]pvc.PVCDigestRow{
				{Namespace: "production", PVC: "data-pvc"}: {{
					BucketDate: day, Namespace: "production", PVC: "data-pvc",
					CapacityBytes: capBytes, RequestBytes: 80,
					UsageBytesMin: minBytes, UsageBytesMax: maxBytes, UsageBytesAvg: avgBytes,
					SampleCount: samples, LastSeenPod: pod,
				}},
			},
		}))
	}
	write(orgID, "pod-a", 10, 50, 30, 2, 100)
	// A second delivery of the same day, with different observations: a higher
	// minimum and a lower maximum, so every extrema assertion distinguishes a
	// replace from a LEAST/GREATEST merge (a fixture where both agree would pass
	// under either rule).
	write(orgID, "", 20, 30, 24, 2, 90)
	var n int
	var gotOrg, gotPod string
	var gotMin, gotMax, gotCap, gotCount, gotAvg int64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*), MIN(org_id), MIN(last_seen_pod),
			MIN(usage_bytes_min), MAX(usage_bytes_max), MAX(capacity_bytes),
			MAX(sample_count), MAX(usage_bytes_avg)
		FROM daily_pvc_digests
		WHERE cluster_uuid = $1 AND namespace = $2 AND persistentvolumeclaim = $3`,
		cluster, "production", "data-pvc").Scan(&n, &gotOrg, &gotPod, &gotMin, &gotMax, &gotCap, &gotCount, &gotAvg))
	assert.Equal(t, 1, n)
	assert.Equal(t, orgID, gotOrg)
	assert.Equal(t, "pod-a", gotPod, "an empty last_seen_pod keeps the stored one")
	assert.Equal(t, int64(20), gotMin, "the later delivery's minimum, not LEAST of both (10)")
	assert.Equal(t, int64(30), gotMax, "the later delivery's maximum, not GREATEST of both (50)")
	assert.Equal(t, int64(90), gotCap, "the later delivery's capacity, not GREATEST of both (100)")
	assert.Equal(t, int64(2), gotCount, "replaced, not sample_count += (which doubled to 4)")
	assert.Equal(t, int64(24), gotAvg, "the delivery's mean, not the weighted blend (which was 27)")

	write("9999999", "pod-b", 1, 10, 10, 2, 90)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT org_id, last_seen_pod FROM daily_pvc_digests
		WHERE cluster_uuid = $1 AND namespace = $2 AND persistentvolumeclaim = $3`,
		cluster, "production", "data-pvc").Scan(&gotOrg, &gotPod))
	assert.Equal(t, orgID, gotOrg, "the conflict must not rewrite the existing tenant (#508)")
	assert.Equal(t, "pod-b", gotPod)
}

func TestPersist_QuotaMergeKeepsGreatestUsed(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	write := func(used, hard int64, nsList string) {
		t.Helper()
		require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
			OrgID:     orgID,
			ClusterID: cluster,
			Now:       day,
			QuotaDigests: []quota.NamespaceQuotaSnapshot{{
				Namespace: "app", QuotaName: "compute",
				CPURequestUsedMC: quota.KnownUsed(used), CPURequestHardMC: hard, LastObservedAt: day,
			}},
			ClusterQuotaDigests: []quota.ClusterQuotaSnapshot{{
				ClusterQuotaName: "team-a", CPURequestUsedMC: quota.KnownUsed(used), CPURequestHardMC: hard,
				Namespaces: nsList, LastObservedAt: day,
			}},
		}))
	}
	write(100, 2000, "app")
	write(50, 3000, "")
	var nsUsed, nsHard, crqUsed, crqHard int64
	var crqNS string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_request_hard FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND quota_name = $4`,
		orgID, cluster, "app", "compute").Scan(&nsUsed, &nsHard))
	assert.Equal(t, int64(100), nsUsed)
	assert.Equal(t, int64(3000), nsHard)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT cpu_request_used, cpu_request_hard, namespaces FROM daily_cluster_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND cluster_quota_name = $3`,
		orgID, cluster, "team-a").Scan(&crqUsed, &crqHard, &crqNS))
	assert.Equal(t, int64(100), crqUsed)
	assert.Equal(t, int64(3000), crqHard)
	assert.Equal(t, "app", crqNS)
}

func TestPersist_GPUDigestsWithoutProductQuery(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
		OrgID:     orgID,
		ClusterID: cluster,
		Now:       day,
		GPUDigests: map[gpu.GPUContainerKey][]gpu.GPUDigestRow{
			{Namespace: "ml", Workload: "train", ContainerName: "gpu-worker"}: {{
				IntervalStart: day, GPUModelName: "NVIDIA A100-SXM4-80GB", NodeName: "gpu-1",
				FBUsageAvgMiB: 8000, GPUCount: 2,
			}},
		},
	}))
	var fb float64
	var count int
	err := pool.QueryRow(ctx, `
		SELECT fb_usage_avg_mib, gpu_count FROM gpu_container_digests
		WHERE cluster_uuid = $1 AND namespace = $2 AND workload = $3 AND container_name = $4`,
		cluster, "ml", "train", "gpu-worker").Scan(&fb, &count)
	require.NoError(t, err)
	assert.Equal(t, float64(8000), fb)
	assert.Equal(t, 2, count)
}

func relExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM pg_class WHERE relname = $1`, name).Scan(&n))
	return n > 0
}

func TestOpenPostgres_EmptyRequiresApplySchema(t *testing.T) {
	admin := testutil.SetupTestDB(t)
	dsn := createEmptyDatabase(t, admin)
	_, err := openPostgres(context.Background(), dsn, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--apply-schema")
	assert.Contains(t, err.Error(), "empty")
}

func TestOpenPostgres_EmptyWithApplySchema(t *testing.T) {
	admin := testutil.SetupTestDB(t)
	dsn := createEmptyDatabase(t, admin)
	pool, err := openPostgres(context.Background(), dsn, true)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	var n int
	err = pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM recommendation_sets`).Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

func TestOpenPostgres_BehindRequiresApplySchema(t *testing.T) {
	admin := testutil.SetupTestDB(t)
	dsn := createEmptyDatabase(t, admin)
	m, err := newEmbeddedMigrate(dsn)
	require.NoError(t, err)
	require.NoError(t, m.Migrate(1))
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)

	_, err = openPostgres(context.Background(), dsn, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--apply-schema")
	assert.Contains(t, err.Error(), "1")

	upgraded, err := openPostgres(context.Background(), dsn, true)
	require.NoError(t, err)
	t.Cleanup(upgraded.Close)
	var n int
	err = upgraded.QueryRow(context.Background(), `SELECT COUNT(*) FROM recommendation_sets`).Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 0, n)
}

func TestOpenPostgres_Dirty(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	_, err := pool.Exec(context.Background(), `UPDATE schema_migrations SET dirty = true`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `UPDATE schema_migrations SET dirty = false`)
	})
	_, err = openPostgres(context.Background(), poolDSN(t, pool, ""), false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dirty")
}

func TestOpenPostgres_NewerThanBinary(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	_, err := pool.Exec(context.Background(), `UPDATE schema_migrations SET version = 999999`)
	require.NoError(t, err)
	t.Cleanup(func() {
		head, herr := embeddedHead()
		require.NoError(t, herr)
		_, _ = pool.Exec(context.Background(), `UPDATE schema_migrations SET version = $1`, head)
	})
	_, err = openPostgres(context.Background(), poolDSN(t, pool, ""), false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "newer")
}

func TestPersist_WritesDigestsThenRecs(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	result := sampleResult()
	result.OrgID = "robne-pgdigest-cli"
	result.Digests = []types.KeyedDigest{sampleDigest()}
	result.Recs[0].OrgID = result.OrgID

	err := persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, result)
	require.NoError(t, err)

	var n int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND schedule_type = $3::digest_schedule_type`,
		result.OrgID, result.ClusterID, pgdigest.ScheduleAllHours).Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		result.OrgID, result.ClusterID, "app").Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	result.Digests[0].Row.SampleCount = 99
	result.Recs[0].RecCPURequestMC = 77
	require.NoError(t, persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, result))

	var samples, cpu int64
	err = pool.QueryRow(ctx, `
		SELECT sample_count FROM daily_container_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		result.OrgID, result.ClusterID, "app").Scan(&samples)
	require.NoError(t, err)
	assert.Equal(t, int64(99), samples)
	err = pool.QueryRow(ctx, `
		SELECT rec_cpu_request_millicores FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3`,
		result.OrgID, result.ClusterID, "app").Scan(&cpu)
	require.NoError(t, err)
	assert.Equal(t, int64(77), cpu)
}

func TestPgdigest_ReadRoundTrip(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "robne-pgdigest-read"
	in := sampleDigest()
	cv := int64(1200)
	in.Row.CPUUsageCVBP = &cv
	in.Row.CPURequestP50MC = 50
	_, wErr := pgdigest.WriteContainerDigests(ctx, pool, orgID, testutil.TestClusterUUID, []types.KeyedDigest{in})
	require.NoError(t, wErr)

	bh := sampleDigest()
	bh.Row.BucketDate = in.Row.BucketDate
	_, wErr = pgdigest.WriteRows(ctx, pool, []pgdigest.Row{{
		OrgID:        orgID,
		ClusterUUID:  testutil.TestClusterUUID,
		ScheduleType: "business_hours",
		Digest:       bh,
	}})
	require.NoError(t, wErr)

	other := sampleDigest()
	_, wErr = pgdigest.WriteContainerDigests(ctx, pool, "other-org", testutil.TestClusterUUID, []types.KeyedDigest{other})
	require.NoError(t, wErr)

	old := sampleDigest()
	old.Row.BucketDate = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	_, wErr = pgdigest.WriteContainerDigests(ctx, pool, orgID, testutil.TestClusterUUID, []types.KeyedDigest{old})
	require.NoError(t, wErr)

	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 16, 0, 0, 0, 0, time.UTC)
	got, err := pgdigest.ReadContainerDigests(ctx, pool, orgID, testutil.TestClusterUUID, start, end)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, in.Key, got[0].Key)
	assert.Equal(t, in.Row.BucketDate.UTC().Format("2006-01-02"), got[0].Row.BucketDate.UTC().Format("2006-01-02"))
	assert.Equal(t, int64(50), got[0].Row.CPURequestP50MC)
	require.NotNil(t, got[0].Row.CPUUsageCVBP)
	assert.Equal(t, cv, *got[0].Row.CPUUsageCVBP)
}

func TestPgdigest_CreatesHistoricalPartition(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "robne-pgdigest-hist"
	d := sampleDigest()
	d.Row.BucketDate = time.Date(2020, 1, 15, 0, 0, 0, 0, time.UTC)
	_, err := pgdigest.WriteContainerDigests(ctx, pool, orgID, testutil.TestClusterUUID, []types.KeyedDigest{d})
	require.NoError(t, err)

	var n int
	err = pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM daily_container_digests
		WHERE org_id = $1 AND bucket_date = $2`,
		orgID, d.Row.BucketDate).Scan(&n)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
}

func TestPersist_NonUUIDCluster(t *testing.T) {
	t.Parallel()
	err := persistRecommendations(context.Background(), commonFlags{output: "postgres://localhost/robne"}, recommendResult{
		OrgID:     "1234567",
		ClusterID: "local-cluster",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UUID")
}

func sampleResult() recommendResult {
	return recommendResult{
		OrgID:     "1234567",
		ClusterID: testutil.TestClusterUUID,
		Now:       time.Date(2026, 8, 1, 2, 0, 0, 0, time.UTC),
		Recs: []types.ContainerRec{{
			OrgID:            "1234567",
			ClusterUUID:      testutil.TestClusterUUID,
			Namespace:        "app",
			Workload:         "api",
			WorkloadType:     "deployment",
			ContainerName:    "api",
			Term:             "short",
			Engine:           "cost",
			RecCPURequestMC:  58,
			RecCPULimitMC:    61,
			RecMemRequestKiB: 58880,
			RecMemLimitKiB:   61824,
		}},
	}
}

func sampleDigest() types.KeyedDigest {
	return types.KeyedDigest{
		Key: types.ContainerKey{
			Namespace:     "app",
			Workload:      "api",
			WorkloadType:  "deployment",
			ContainerName: "api",
		},
		Row: types.DigestRow{
			BucketDate:     time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC),
			CPUUsageP95MC:  100,
			SampleCount:    24,
			MemUsageP95KiB: 1024,
		},
	}
}

func writeRobneYAML(t *testing.T, dir string) {
	t.Helper()
	body := fmt.Sprintf("org_id: %q\ncluster_uuid: %q\n", "1234567", testutil.TestClusterUUID)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "robne.yaml"), []byte(body), 0o600))
}

func dayCSV(ns, wl, cluster string, day time.Time) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for h := 0; h < 24; h++ {
		start := time.Date(day.Year(), day.Month(), day.Day(), h, 0, 0, 0, time.UTC)
		end := start.Add(time.Hour)
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,0.2,0.05,104857600,52428800\n",
			start.Format("2006-01-02 15:04:05 +0000 UTC"),
			end.Format("2006-01-02 15:04:05 +0000 UTC"),
			ns, wl, wl, wl, cluster)
	}
	return b.String()
}

func poolDSN(t *testing.T, pool *pgxpool.Pool, dbname string) string {
	t.Helper()
	c := pool.Config().ConnConfig
	if dbname == "" {
		dbname = c.Database
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.User, c.Password),
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port))),
		Path:     "/" + dbname,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}

func createEmptyDatabase(t *testing.T, admin *pgxpool.Pool) string {
	t.Helper()
	name := "robne_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err := admin.Exec(context.Background(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return poolDSN(t, admin, name)
}

// TestWriteReadSleepEvidenceHoursRoundTrip (#827 review F1/F2): the CLI's
// DB mode writes and reads back its own evidence — the observed hours must
// ride the same upsert as the values (a write without hours left NULL
// coverage that the read treated as absent, bypassing the offline gate),
// replacement upserts must REPLACE the hours (not retain stale ones), and
// pre-#827 rows with NULL hours must read as 0 observed hours — the same
// COALESCE the server's loader applies — never as "no information".
func TestWriteReadSleepEvidenceHoursRoundTrip(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := "pgdigest-827-roundtrip"
	cluster := "dddddddd-1111-1111-1111-111111111111"
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	mk := func(p50, p95 int64) []types.KeyedDigest {
		return []types.KeyedDigest{{
			Key: types.ContainerKey{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0"},
			Row: types.DigestRow{BucketDate: day, CPUUsageP50MC: p50, CPUUsageP95MC: p95},
		}}
	}
	hoursFor := func(bh, off int16) []pgdigest.EvidenceHours {
		return []pgdigest.EvidenceHours{{
			Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0",
			Day: day, BHHours: bh, OffHours: off,
		}}
	}

	// First write: full coverage, attested to schedule fingerprint A.
	const fpA = "fp-schedule-a"
	const fpB = "fp-schedule-b"
	readRows5 := func(fp string) (bh, off, legacy []types.KeyedDigest, hours []pgdigest.EvidenceHours) {
		t.Helper()
		var readErr error
		bh, off, legacy, hours, readErr = pgdigest.ReadSleepEvidence(ctx, pool, org, cluster,
			day.AddDate(0, 0, -1), day.AddDate(0, 0, 1), fp)
		require.NoError(t, readErr)
		return
	}
	// #847: attestation is per-row on EvidenceHours — the round-trip
	// asserts it per row rather than a window-wide boolean.
	readRows := func(fp string) []pgdigest.EvidenceHours {
		t.Helper()
		_, _, _, hours, readErr := pgdigest.ReadSleepEvidence(ctx, pool, org, cluster,
			day.AddDate(0, 0, -1), day.AddDate(0, 0, 1), fp)
		require.NoError(t, readErr)
		return hours
	}
	require.NoError(t, pgdigest.WriteSleepEvidence(ctx, pool, org, cluster, mk(300, 0), mk(0, 0), hoursFor(8, 16), fpA))
	for _, h := range readRows(fpA) {
		if !h.Attested {
			t.Errorf("rows written under fingerprint A must read attested against A (#831 review F1): %+v", h)
		}
	}
	for _, h := range readRows(fpB) {
		if h.Attested {
			t.Errorf("rows written under fingerprint A must read UNattested against B (#831 review F1): %+v", h)
		}
	}
	// A pre-#827 legacy sibling row: p50s only — no p95, no hours.
	_, err := pool.Exec(ctx, `
		INSERT INTO hcp_sleep_evidence (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, bucket_date, bh_cpu_p50_mc, off_cpu_p50_mc
		) VALUES ($1,$2::uuid,$3,$4,'Deployment','c1',$5,$6,$7)`,
		org, cluster, "demo-app", "web", day, int64(50), int64(2000))
	require.NoError(t, err)

	// The legacy sibling row (inserted below without a fingerprint)
	// shares the window — its rows read alongside the written ones.
	_, _, legacy, hoursRows := readRows5("some-fingerprint")
	hours := hoursRows
	require.Len(t, hours, 2)
	byContainer := map[string]pgdigest.EvidenceHours{}
	for _, h := range hours {
		byContainer[h.ContainerName] = h
	}
	assert.Equal(t, int16(8), byContainer["c0"].BHHours)
	assert.Equal(t, int16(16), byContainer["c0"].OffHours,
		"the written hours must round-trip through the DB mode's own read")
	assert.Equal(t, int16(0), byContainer["c1"].BHHours,
		"a pre-#827 row with NULL hours reads 0 observed hours — never absent (F2)")
	assert.Equal(t, int16(0), byContainer["c1"].OffHours)
	require.Len(t, legacy, 1,
		"the legacy row (p95 NULL) still routes to the legacy slice for the #761 gate")
	// The NULL-fingerprint legacy sibling reads unattested on its own
	// rows — workload-grain, so only the (demo-app, web) workload-day is
	// affected once collapsed (#847).
	for _, h := range readRows(fpA) {
		if h.ContainerName == "c1" && h.Attested {
			t.Error("a NULL-fingerprint row must read unattested (#831)")
		}
	}
	assert.Equal(t, "c1", legacy[0].Key.ContainerName)
	// The workload-grain collapse: the sparse legacy sibling makes the
	// workload-day read 0 coverage — the gate bites in DB mode.
	// #847: the workload-day AND-collapse — read against fpA so the two
	// rows DIFFER (c0 attested, the NULL-fingerprint c1 not): the AND must
	// read false — an attested sibling must not mask a stale row (the
	// server's NOT bool_or shape).
	covA := coverageFromHoursRows(readRows(fpA))
	assert.Equal(t, advisory.LegCoverage{BHHours: 0, OffHours: 0, Attested: false},
		covA[day.Format("2006-01-02")][advisory.DayKey{NS: "demo-app", WL: "web"}])
	_ = hours

	// Replacement write with sparse coverage must REPLACE the hours AND
	// the fingerprint — a stale fingerprint on replaced evidence would
	// falsely attest it to the old window (#831 review F1).
	require.NoError(t, pgdigest.WriteSleepEvidence(ctx, pool, org, cluster, mk(300, 0), mk(0, 0), hoursFor(2, 2), fpB))
	_, _, _, hoursRows2 := readRows5("some-fingerprint")
	hours = hoursRows2
	byContainer = map[string]pgdigest.EvidenceHours{}
	for _, h := range hours {
		byContainer[h.ContainerName] = h
	}
	assert.Equal(t, int16(2), byContainer["c0"].BHHours,
		"a replacement upsert must replace the hours, not retain stale full coverage (F1)")
	assert.Equal(t, int16(2), byContainer["c0"].OffHours)
}

// TestSleepEvidenceHourP75_ReadRouting is #835's cold-start contract at the
// CLI read: a row with the p95 but no hour statistic predates #835 and must
// route to the legacy slice (present but UNMEASURED) so the workload-day
// cannot be advised from evidence that never carried the statistic; a row
// with both carries the hour value into the digest the advisory sums.
func TestSleepEvidenceHourP75_ReadRouting(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := "pgdigest-835-routing"
	cluster := "dddddddd-2222-2222-2222-222222222222"
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	const fp = "fp-835"

	// c0: measured under #835 (p95 quiet, one busy off hour).
	_, err := pool.Exec(ctx, `
		INSERT INTO hcp_sleep_evidence (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, bucket_date, bh_cpu_p50_mc, off_cpu_p50_mc, off_cpu_p95_mc,
			off_hour_p75_max_mc, schedule_fingerprint
		) VALUES ($1,$2::uuid,$3,$4,'Deployment','c0',$5,$6,$7,$8,$9,$10)`,
		org, cluster, "demo-app", "web", day, int64(300), int64(0), int64(0), int64(2000), fp)
	require.NoError(t, err)
	// c1: the pre-#835 shape — p95 present, hour NULL.
	_, err = pool.Exec(ctx, `
		INSERT INTO hcp_sleep_evidence (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, bucket_date, bh_cpu_p50_mc, off_cpu_p50_mc, off_cpu_p95_mc,
			schedule_fingerprint
		) VALUES ($1,$2::uuid,$3,$4,'Deployment','c1',$5,$6,$7,$8,$9)`,
		org, cluster, "demo-app", "web", day, int64(300), int64(0), int64(0), fp)
	require.NoError(t, err)

	_, off, legacy, _, err := pgdigest.ReadSleepEvidence(ctx, pool, org, cluster,
		day.AddDate(0, 0, -1), day.AddDate(0, 0, 1), fp)
	require.NoError(t, err)
	require.Len(t, off, 1, "only the row carrying the hour statistic is measured")
	assert.Equal(t, "c0", off[0].Key.ContainerName)
	assert.Equal(t, int64(2000), off[0].Row.CPUUsageHourP75MaxMC,
		"the hour statistic must ride the off leg into the advisory")
	require.Len(t, legacy, 1, "a p95 without the hour statistic is present-but-unmeasured")
	assert.Equal(t, "c1", legacy[0].Key.ContainerName)

	// Workload grain: the legacy sibling makes the workload-day
	// unmeasured, so the busy hour on c0 cannot be summed over a day the
	// evidence cannot vouch for.
	sums := advisory.SleepSumsAll(nil, off, legacy)
	d := sums[day.Format("2006-01-02")][advisory.DayKey{NS: "demo-app", WL: "web"}]
	assert.False(t, d.OffMeasured, "a legacy sibling keeps the workload-day's off leg unmeasured")
}

// TestWriteReadSleepEvidenceHourP75RoundTrip pins the CLI DB-mode write
// (#835): the hour statistic must ride the same upsert as the p95, because
// a write without it would leave NULL evidence the read treats as
// unmeasured — the advisory would go silent for the CLI's own fresh data.
func TestWriteReadSleepEvidenceHourP75RoundTrip(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := "pgdigest-835-write"
	cluster := "dddddddd-3333-3333-3333-333333333333"
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	mk := func(hourP75 int64) []types.KeyedDigest {
		return []types.KeyedDigest{{
			Key: types.ContainerKey{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0"},
			Row: types.DigestRow{BucketDate: day, CPUUsageP50MC: 0, CPUUsageP95MC: 0, CPUUsageHourP75MaxMC: hourP75},
		}}
	}
	require.NoError(t, pgdigest.WriteSleepEvidence(ctx, pool, org, cluster, nil, mk(3500), nil, "fp-835w"))
	_, off, legacy, _, err := pgdigest.ReadSleepEvidence(ctx, pool, org, cluster,
		day.AddDate(0, 0, -1), day.AddDate(0, 0, 1), "fp-835w")
	require.NoError(t, err)
	assert.Empty(t, legacy, "the CLI write must not produce a legacy row")
	require.Len(t, off, 1)
	assert.Equal(t, int64(3500), off[0].Row.CPUUsageHourP75MaxMC,
		"the hour statistic must round-trip through the DB mode's own write and read")
}

// TestSleepAttestationParity_StalePlatformRow is #847's RED (the close
// criterion): user workload evidence complete and attested to the
// current schedule, one platform-namespace row stale — the offline
// advisory must FIRE (the server excludes platform workloads before
// the attestation gate). Baseline: the reader's window-wide boolean
// reads false over the stale platform row and the advisory is silent.
func TestSleepAttestationParity_StalePlatformRow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := "robne-847-parity"
	cluster := "dddddddd-2222-2222-2222-222222222222"

	sched := bhschedule.Schedule{
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "09:00", EndTime: "17:00", Enabled: true,
	}
	const fpCurrent = "fp-847-current"
	const fpStale = "fp-847-stale"

	// #847 review P4: ONE timestamp for seeding and evaluation — separate
	// time.Now() calls can cross UTC midnight and shift the window.
	now := time.Now()
	end := now.UTC().Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -14)

	mkLegs := func(ns, wl, cn string, bh, off int64) (bhL, offL []types.KeyedDigest, hours []pgdigest.EvidenceHours) {
		for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
			key := types.ContainerKey{Namespace: ns, Workload: wl, WorkloadType: "Deployment", ContainerName: cn}
			bhL = append(bhL, types.KeyedDigest{Key: key, Row: types.DigestRow{BucketDate: d, CPUUsageP50MC: bh, CPUUsageP95MC: bh}})
			offL = append(offL, types.KeyedDigest{Key: key, Row: types.DigestRow{BucketDate: d, CPUUsageP50MC: off, CPUUsageP95MC: off}})
			hours = append(hours, pgdigest.EvidenceHours{
				Namespace: ns, Workload: wl, WorkloadType: "Deployment", ContainerName: cn,
				Day: d, BHHours: 8, OffHours: 16,
			})
		}
		return bhL, offL, hours
	}

	// The user workload: busy in hours, idle outside — fully attested.
	userBH, userOff, userHours := mkLegs("demo-app", "web", "c0", 300, 0)
	require.NoError(t, pgdigest.WriteSleepEvidence(ctx, pool, org, cluster, userBH, userOff, userHours, fpCurrent))
	// Platform liveness rows: also attested.
	platBH, platOff, platHours := mkLegs("kube-system", "coredns", "c0", 2000, 100)
	require.NoError(t, pgdigest.WriteSleepEvidence(ctx, pool, org, cluster, platBH, platOff, platHours, fpCurrent))

	// One stale platform row: re-ingested under an OLD schedule — full
	// legs and hours, wrong fingerprint.
	staleDay := start.AddDate(0, 0, 7)
	_, err := pool.Exec(ctx, `
		INSERT INTO hcp_sleep_evidence (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, bucket_date, bh_cpu_p50_mc, off_cpu_p50_mc, off_cpu_p95_mc,
			bh_observed_hours, off_observed_hours, schedule_fingerprint
		) VALUES ($1,$2::uuid,'kube-system','old-sync','Deployment','c9',$3,500,50,50,8,16,$4)`,
		org, cluster, staleDay, fpStale)
	require.NoError(t, err)

	bh, off, offLegacy, hoursRows, err := pgdigest.ReadSleepEvidence(ctx, pool, org, cluster, start, end, fpCurrent)
	require.NoError(t, err)
	cov := coverageFromHoursRows(hoursRows)
	// The collapse must attest the USER workload-days and unattest the
	// stale platform row's workload-day — the gate scopes to users.
	userAttested := cov[staleDay.Format("2006-01-02")][advisory.DayKey{NS: "demo-app", WL: "web"}].Attested
	staleAttested := cov[staleDay.Format("2006-01-02")][advisory.DayKey{NS: "kube-system", WL: "old-sync"}].Attested
	assert.True(t, userAttested, "the user workload-day must read attested")
	assert.False(t, staleAttested, "the stale platform row must read unattested (its own workload-day)")
	sums := advisory.SleepSumsAll(bh, off, offLegacy)
	got := advisory.SleepCandidateWithCoverage("hc-847", advisory.TierNonProd, sums, cov, sched,
		advisory.DefaultSleepPolicy(), 2, nil, nil, now)
	require.NotNil(t, got,
		"a stale PLATFORM row must not silence the offline advisory — the server excludes platform workloads before the attestation gate (#847)")
	assert.Equal(t, advisory.SleepVerdict, got.Verdict)
}

// TestSleepAttestationParity_CoverageOnlyUserRowIsUnknown is #847
// review P3's regression: a USER workload row with ALL value legs NULL
// (coverage only) defines its workload-day — the server's loader groups
// by (day, ns, wl) with COUNT(*), so such a row reads unknown for user
// workloads. The offline reader must preserve the workload-day in sums
// (via the presence-only offLegacy route), never drop it from the
// gates. Baseline: the row vanished from the sums and the advisory
// fired over an unattested, unmeasured user workload-day.
func TestSleepAttestationParity_CoverageOnlyUserRowIsUnknown(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	org := "robne-847-coverage-only"
	cluster := "dddddddd-3333-3333-3333-333333333333"

	sched := bhschedule.Schedule{
		Timezone: "UTC", Days: []string{"monday", "tuesday", "wednesday", "thursday", "friday"},
		StartTime: "09:00", EndTime: "17:00", Enabled: true,
	}
	const fpCurrent = "fp-847-cov-current"

	now := time.Now()
	end := now.UTC().Truncate(24 * time.Hour)
	start := end.AddDate(0, 0, -14)

	mkLegs := func(ns, wl, cn string, bh, off int64) (bhL, offL []types.KeyedDigest, hours []pgdigest.EvidenceHours) {
		for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
			key := types.ContainerKey{Namespace: ns, Workload: wl, WorkloadType: "Deployment", ContainerName: cn}
			bhL = append(bhL, types.KeyedDigest{Key: key, Row: types.DigestRow{BucketDate: d, CPUUsageP50MC: bh, CPUUsageP95MC: bh}})
			offL = append(offL, types.KeyedDigest{Key: key, Row: types.DigestRow{BucketDate: d, CPUUsageP50MC: off, CPUUsageP95MC: off}})
			hours = append(hours, pgdigest.EvidenceHours{
				Namespace: ns, Workload: wl, WorkloadType: "Deployment", ContainerName: cn,
				Day: d, BHHours: 8, OffHours: 16,
			})
		}
		return bhL, offL, hours
	}

	// Qualifying, attested user evidence.
	userBH, userOff, userHours := mkLegs("demo-app", "web", "c0", 300, 0)
	require.NoError(t, pgdigest.WriteSleepEvidence(ctx, pool, org, cluster, userBH, userOff, userHours, fpCurrent))

	// A coverage-only USER row: all value legs NULL, hours present, stale
	// fingerprint — the shape WriteSleepEvidence can produce from an
	// hours-only entry.
	ghostDay := start.AddDate(0, 0, 3)
	_, err := pool.Exec(ctx, `
		INSERT INTO hcp_sleep_evidence (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, bucket_date, bh_observed_hours, off_observed_hours, schedule_fingerprint
		) VALUES ($1,$2::uuid,'demo-app','ghost','Deployment','c0',$3,2,2,'fp-847-stale')`,
		org, cluster, ghostDay)
	require.NoError(t, err)

	bh, off, offLegacy, hoursRows, err := pgdigest.ReadSleepEvidence(ctx, pool, org, cluster, start, end, fpCurrent)
	require.NoError(t, err)
	cov := coverageFromHoursRows(hoursRows)
	sums := advisory.SleepSumsAll(bh, off, offLegacy)
	// The ghost workload-day must be PRESENT in the sums (the server's
	// COUNT(*) grouping) — presence-only, unmeasured.
	_, ghostPresent := sums[ghostDay.Format("2006-01-02")][advisory.DayKey{NS: "demo-app", WL: "ghost"}]
	require.True(t, ghostPresent, "a coverage-only row must preserve its workload-day in the sums (#847 review P3)")
	got := advisory.SleepCandidateWithCoverage("hc-847-cov", advisory.TierNonProd, sums, cov, sched,
		advisory.DefaultSleepPolicy(), 2, nil, nil, now)
	assert.Nil(t, got,
		"a coverage-only USER workload-day reads unknown — the server never advises over it (#847 review P3)")
}

// TestPersist_NodeGPUCardsRoundTrip pins the card-inventory contract across the
// CLI boundary (#1094, then #1163): the physical card count and its marker must
// survive persist → read, and nodeGPUCards must answer with the same inventory
// the server reads.
//
// The fixture separates every rule of the definition, so no two of them can be
// satisfied by one number:
//
//   - gpu-sliced advertises 8 slots for 2 physical cards → 2, never the slots;
//   - gpu-slots-only advertises 8 slots and carries no card count → 1 (unknown),
//     where the pre-#1163 fallback answered 8 (decision Q4);
//   - gpu-dropped has 4 cards on day 0 and 1 on day 3 → 1, because the latest
//     day wins and a window MAX (or a per-row preference) answers 4
//     (V21-LEG5-SVC-A-01-S10);
//   - gpu-legacy carries 4 in node_gpu_cards with no marker (a pre-upgrade row)
//     → 1 (unknown), because a stored count without provenance may be an
//     allocatable or MIG-slice count.
//
// The server side of the same fixture is pinned in
// internal/engine/gpu/node_gpu_cards_test.go (TestQueryNodeGPUCards_*): the two
// suites share the expected numbers, which is how the CLI and server agreement
// (V21-LEG3-S16-04) is checked without the CLI test importing the engine.
func TestPersist_NodeGPUCardsRoundTrip(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2024, 2, 15, 0, 0, 0, 0, time.UTC)
	later := day.AddDate(0, 0, 3)

	slots := int64(8)
	two := int64(2)
	four := int64(4)
	one := int64(1)
	sliced := node.DigestRow{
		BucketDate: day, Node: "gpu-sliced", SampleCount: 24,
		NodeGPUCount: &slots, NodeGPUCards: &two, NodeGPUCardsPhysical: true,
	}
	slotsOnly := node.DigestRow{
		BucketDate: day, Node: "gpu-slots-only", SampleCount: 24, NodeGPUCount: &slots,
	}
	droppedBefore := node.DigestRow{
		BucketDate: day, Node: "gpu-dropped", SampleCount: 24,
		NodeGPUCount: &slots, NodeGPUCards: &four, NodeGPUCardsPhysical: true,
	}
	droppedAfter := node.DigestRow{
		BucketDate: later, Node: "gpu-dropped", SampleCount: 24,
		NodeGPUCount: &slots, NodeGPUCards: &one, NodeGPUCardsPhysical: true,
	}
	legacy := node.DigestRow{
		BucketDate: day, Node: "gpu-legacy", SampleCount: 24,
		NodeGPUCount: &slots, NodeGPUCards: &four,
	}
	digests := []node.DigestRow{sliced, slotsOnly, droppedBefore, droppedAfter, legacy}
	require.NoError(t, persistRecommendations(ctx, commonFlags{output: poolDSN(t, pool, "")}, recommendResult{
		OrgID:         orgID,
		ClusterID:     cluster,
		Now:           later,
		NodeDigests:   digests,
		BHNodeDigests: digests,
	}))

	got, err := pgdigest.ReadNodeDigests(ctx, pool, orgID, cluster, day, later)
	require.NoError(t, err)
	require.Len(t, got, 5, "five node-days over two dates")

	byNodeDay := map[string]node.DigestRow{}
	for _, d := range got {
		byNodeDay[d.Node+"/"+d.BucketDate.Format("2006-01-02")] = d
	}

	roundTrip := byNodeDay["gpu-sliced/"+day.Format("2006-01-02")]
	require.NotNil(t, roundTrip.NodeGPUCards, "the physical card count must round-trip")
	assert.Equal(t, int64(2), *roundTrip.NodeGPUCards)
	require.NotNil(t, roundTrip.NodeGPUCount)
	assert.Equal(t, int64(8), *roundTrip.NodeGPUCount, "the slot count stays as reported")
	assert.True(t, roundTrip.NodeGPUCardsPhysical, "the physical marker must round-trip, or the count reads unknown")
	assert.Nil(t, byNodeDay["gpu-slots-only/"+day.Format("2006-01-02")].NodeGPUCards,
		"no UUID evidence leaves the card count unknown")
	assert.False(t, byNodeDay["gpu-legacy/"+day.Format("2006-01-02")].NodeGPUCardsPhysical,
		"a digest built without the marker reads as unverified")

	assert.Equal(t, map[string]int{
		"gpu-sliced":     2, // physical cards win over the 8 advertised slots
		"gpu-slots-only": 1, // no card evidence: unknown, never the slot count
		"gpu-dropped":    1, // latest day (1), not the window maximum (4)
		"gpu-legacy":     1, // a count without provenance is not a card count
	}, nodeGPUCards(got), "the CLI time-slicing inventory is the server's inventory")
}

// TestGPUKind_FromDigestToPersistedRow is #1129 acceptance 4 on the CLI leg:
// the digest carries the workload kind, the reader surfaces it, the
// recommendation row picks it up, and the persisted MIG row holds it — so a
// robne-written row's id resolves exactly like a server-written one.
func TestGPUKind_FromDigestToPersistedRow(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := testutil.TestOrgID
	cluster := testutil.TestClusterUUID
	start := testutil.RecentStart()

	seed := func(ns, wl, ctr, kind string, day int) {
		t.Helper()
		testutil.SeedGPUDigest(t, pool, testutil.GPUDigestRow{
			OrgID:               orgID,
			IntervalStart:       start.AddDate(0, 0, day),
			ClusterUUID:         cluster,
			Namespace:           ns,
			Workload:            wl,
			WorkloadType:        kind,
			ContainerName:       ctr,
			GPUModelName:        "NVIDIA A100-SXM4-40GB",
			NodeName:            "gpu-node-cli",
			FBUsageMinMiB:       400,
			FBUsageMaxMiB:       1200,
			FBUsageAvgMiB:       800,
			TensorPipeActiveMin: 0.02,
			TensorPipeActiveMax: 0.12,
			TensorPipeActiveAvg: 0.08,
			DRAMActiveMin:       0.05,
			DRAMActiveMax:       0.20,
			DRAMActiveAvg:       0.12,
			SMActiveMin:         0.08,
			SMActiveMax:         0.18,
			SMActiveAvg:         0.12,
		})
	}

	for day := 0; day < 7; day++ {
		seed("ml-kind", "train-kind", "gpu-worker", "statefulset", day)
		// A later row with no recorded kind must not erase the known one.
		seed("ml-kind", "train-empty", "gpu-worker-empty", "daemonset", day)
	}
	seed("ml-kind", "train-empty", "gpu-worker-empty", "", 7)

	grouped, kinds, err := pgdigest.ReadGPUContainerDigestsWithKinds(
		ctx, pool, orgID, cluster, start, start.AddDate(0, 0, 7), pgdigest.ScheduleAllHours)
	require.NoError(t, err)
	require.Equal(t, "statefulset", kinds[gpu.GPUContainerKey{
		Namespace: "ml-kind", Workload: "train-kind", ContainerName: "gpu-worker",
	}])
	require.Equal(t, "daemonset", kinds[gpu.GPUContainerKey{
		Namespace: "ml-kind", Workload: "train-empty", ContainerName: "gpu-worker-empty",
	}], "a later empty kind must not erase the kind recorded before it")

	rows, _ := recommendGPUsFrom(fileLoad{}, grouped, nil, nil, kinds)
	require.NotEmpty(t, rows, "underutilized A100 digest should yield a MIG recommendation")
	kindsByWorkload := map[string]string{}
	for _, row := range rows {
		kindsByWorkload[row.Workload] = row.WorkloadType
	}
	assert.Equal(t, "statefulset", kindsByWorkload["train-kind"],
		"the recommendation row must carry the digest's workload kind")

	require.NoError(t, persistRecommendations(ctx, commonFlags{
		output:      poolDSN(t, pool, ""),
		applySchema: false,
	}, recommendResult{
		OrgID:      orgID,
		ClusterID:  cluster,
		Now:        time.Date(2026, 8, 2, 2, 0, 0, 0, time.UTC),
		plugins:    []string{"gpu"},
		ValidTerms: []string{"short"},
		GPURecs:    rows,
	}))

	persisted := map[string]string{}
	rs, err := pool.Query(ctx, `
		SELECT workload, workload_type FROM gpu_mig_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`, orgID, cluster)
	require.NoError(t, err)
	defer rs.Close()
	for rs.Next() {
		var wl, kind string
		require.NoError(t, rs.Scan(&wl, &kind))
		persisted[wl] = kind
	}
	require.NoError(t, rs.Err())
	assert.Equal(t, "statefulset", persisted["train-kind"],
		"the CLI persist path must write the workload kind")
}

func TestLoadPathADigests_GPUOnlyLoadsNodeInventory(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	cards := int64(2)
	require.NoError(t, pgdigest.WriteNodeDigests(ctx, pool, orgID, cluster, []node.DigestRow{{
		BucketDate: day, Node: "gpu-1", SampleCount: 24,
		NodeGPUCards: &cards, NodeGPUCardsPhysical: true,
	}}))

	fl := fileLoad{plugins: []string{"gpu"}, orgID: orgID, clusterID: cluster}
	require.NoError(t, loadPathADigests(ctx, pool, &fl, day, day))
	require.NotEmpty(t, fl.nodeDigests)
	assert.Equal(t, 2, fl.gpuNodeCards["gpu-1"])
}

// TestExecuteRecommend_PathANamespaceOOMParity pins #1234 Path A: namespace
// recommendations read OOM evidence from the container digest stream even
// when the container plugin is not selected, and namespace-only output must
// equal container-plus-namespace output.
func TestExecuteRecommend_PathANamespaceOOMParity(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "1234567"
	cluster := testutil.TestClusterUUID
	const ns = "app"
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	nsKey := namespace.NamespaceKey{Namespace: ns}
	grouped := map[namespace.NamespaceKey][]types.DigestRow{}
	var containerDigests []types.KeyedDigest
	for i := 0; i < 3; i++ {
		day := start.AddDate(0, 0, i)
		grouped[nsKey] = append(grouped[nsKey], types.DigestRow{
			BucketDate:       day,
			CPURequestP50MC:  500,
			CPURequestP95MC:  500,
			CPUUsageP50MC:    250,
			CPUUsageP95MC:    250,
			CPUUsageMeanMC:   250,
			MemRequestP50KiB: 100000,
			MemRequestP95KiB: 100000,
			MemUsageP50KiB:   100000,
			MemUsageP95KiB:   100000,
			MemUsageP98KiB:   100000,
			MemUsageP99KiB:   100000,
			MemUsageMaxKiB:   100000,
			MemUsageMeanKiB:  100000,
			SampleCount:      24,
		})
		containerDigests = append(containerDigests, types.KeyedDigest{
			Key: types.ContainerKey{
				Namespace: ns, Workload: "api", WorkloadType: "deployment", ContainerName: "api",
			},
			Row: types.DigestRow{BucketDate: day, OOMCountSum: 2, SampleCount: 24},
		})
	}
	require.NoError(t, pgrec.EnsureAccountCluster(ctx, pool, orgID, cluster, start))
	_, wErr := pgdigest.WriteNamespaceDigests(ctx, pool, orgID, cluster, grouped)
	require.NoError(t, wErr)
	_, wErr = pgdigest.WriteContainerDigests(ctx, pool, orgID, cluster, containerDigests)
	require.NoError(t, wErr)

	// BH is a separate stored stream: give it a different per-day OOM count
	// so a namespace BH read that accidentally uses all-hours evidence, or
	// skips the BH container aggregate, fails here.
	var bhContainerDigests []types.KeyedDigest
	for i := 0; i < 3; i++ {
		day := start.AddDate(0, 0, i)
		bhContainerDigests = append(bhContainerDigests, types.KeyedDigest{
			Key: types.ContainerKey{
				Namespace: ns, Workload: "api", WorkloadType: "deployment", ContainerName: "api",
			},
			Row: types.DigestRow{BucketDate: day, OOMCountSum: 1, SampleCount: 9},
		})
	}
	_, wErr = pgdigest.WriteNamespaceDigestsWithSchedule(
		ctx, pool, orgID, cluster, pgdigest.ScheduleBusinessHours, grouped)
	require.NoError(t, wErr)
	_, wErr = pgdigest.WriteContainerDigestsWithSchedule(
		ctx, pool, orgID, cluster, pgdigest.ScheduleBusinessHours, bhContainerDigests)
	require.NoError(t, wErr)
	pathAEnv(t)
	cwd, err := os.Getwd()
	require.NoError(t, err)
	bhYAML := fmt.Sprintf(`org_id: %q
cluster_uuid: %q
business_hours:
  enabled: true
  timezone: UTC
  days: [monday, tuesday, wednesday, thursday, friday]
  start_time: "09:00"
  end_time: "17:00"
`, orgID, cluster)
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "robne.yaml"), []byte(bhYAML), 0o600))
	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	t.Setenv("ROS_OOM_BASE_BUMP", "0.50")
	t.Setenv("ROS_OOM_MAX_BUMP", "2.0")

	dsn := poolDSN(t, pool, "")
	base := commonFlags{
		inputs:       []string{dsn},
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
		format:       "json",
	}
	nsOnlyFlags := base
	nsOnlyFlags.plugins = "namespace"
	bothFlags := base
	bothFlags.plugins = "container,namespace"

	nsOnly, err := executeRecommend(nsOnlyFlags)
	require.NoError(t, err)
	both, err := executeRecommend(bothFlags)
	require.NoError(t, err)

	require.NotEmpty(t, nsOnly.NamespaceRecs)
	require.NotEmpty(t, nsOnly.BHNamespaceRecs)
	assert.Equal(t, both.NamespaceRecs, nsOnly.NamespaceRecs)
	assert.Equal(t, both.BHNamespaceRecs, nsOnly.BHNamespaceRecs,
		"BH namespace-only must read the BH container OOM aggregate without the container plugin")
	wantOOM := map[string]int64{"short": 2, "medium": 6, "long": 6}
	for _, rec := range nsOnly.NamespaceRecs {
		assert.Equal(t, wantOOM[rec.Term], rec.Expl.OOMCountSum, "term=%s", rec.Term)
		assert.True(t, rec.Expl.OOMBumpApplied, "term=%s engine=%s", rec.Term, rec.Engine)
	}
	wantBHOOM := map[string]int64{"short": 1, "medium": 3, "long": 3}
	for _, rec := range nsOnly.BHNamespaceRecs {
		assert.Equal(t, wantBHOOM[rec.Term], rec.Expl.OOMCountSum, "BH term=%s", rec.Term)
		assert.True(t, rec.Expl.OOMBumpApplied, "BH term=%s engine=%s", rec.Term, rec.Engine)
	}
}
