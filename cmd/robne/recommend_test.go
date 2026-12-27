package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/librobne/advisory"
	"github.com/redhatinsights/ros-ocp-backend/librobne/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/librobne/csv"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecommend_ShortTermExists(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	var shortCost *int
	for i, r := range result.Recs {
		assert.Equal(t, "app", r.Namespace)
		assert.Equal(t, "api", r.Workload)
		if r.Term == "short" && r.Engine == "cost" {
			shortCost = &i
		}
	}
	require.NotNil(t, shortCost, "expected a short/cost recommendation from one day of data")
	assert.Greater(t, result.Recs[*shortCost].RecCPURequestMC, int64(0))
	assert.Greater(t, result.Recs[*shortCost].RecMemRequestKiB, int64(0))
}

func TestRecommend_GoldenShortTerm(t *testing.T) {
	const pinnedNow = "2026-08-01T02:00:00Z"
	wantRaw, err := os.ReadFile("testdata/golden_short_cost.json")
	require.NoError(t, err)
	var want struct {
		Term             string `json:"term"`
		Engine           string `json:"engine"`
		RecCPURequestMC  int64  `json:"rec_cpu_request_mc"`
		RecMemRequestKiB int64  `json:"rec_mem_request_kib"`
	}
	require.NoError(t, json.Unmarshal(wantRaw, &want))

	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "container",
		noUserConfig: true,
		now:          pinnedNow,
		format:       "json",
	})
	require.NoError(t, err)
	assert.Equal(t, "cluster-a", result.ClusterID)
	assert.Equal(t, 0, result.SkippedRows)
	assert.Equal(t, pinnedNow, result.Now.UTC().Format(time.RFC3339))

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersion, env.Version)
	assert.Equal(t, pinnedNow, env.Now)

	var got *containerOut
	for i := range env.Recommendations {
		row := &env.Recommendations[i]
		if row.Term == want.Term && row.Engine == want.Engine {
			got = row
			break
		}
	}
	require.NotNil(t, got, "expected %s/%s row in JSON envelope", want.Term, want.Engine)
	assert.Equal(t, want.RecCPURequestMC, got.RecCPURequestMC)
	assert.Equal(t, want.RecMemRequestKiB, got.RecMemRequestKiB)
	assert.Nil(t, got.EstimatedSavingsCents)
}

func TestRecommend_ClusterUUIDMismatch(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "robne.yaml"), []byte("cluster_uuid: cluster-b\n"), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disagrees")
}

func oneDayCSV(ns, wl, cluster string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, cluster)
	}
	return b.String()
}

func oneDayNodeCSV() string {
	const cluster = "cluster-a" // all fixtures share one cluster
	const nodeName = "worker-1" // all fixtures share one node
	const wl = "api"            // all fixtures share one workload
	const ns = "app"            // all fixtures share one namespace
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,node,cluster_id,node_capacity_cpu_cores,node_capacity_memory_bytes,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,%s,4,8589934592,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, nodeName, cluster)
	}
	return b.String()
}

func oneDayGPUCSV(ns, wl, cluster string) string {
	const nodeName = "gpu-1" // all fixtures share one node
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,node,cluster_id,accelerator_model_name,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,%s,NVIDIA A100-SXM4-80GB,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, nodeName, cluster)
	}
	return b.String()
}

func namespaceOneDayCSV() string {
	const ns = "kube-system" // all fixtures share one namespace
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,%s,0.500,0.250,1073741824,536870912\n", start, end, ns)
	}
	return b.String()
}

func TestRecommend_NamespacePluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceOneDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "namespace",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.NamespaceRecs)
	var shortCost *int
	for i, r := range result.NamespaceRecs {
		assert.Equal(t, "kube-system", r.Namespace)
		if r.Term == "short" && r.Engine == "cost" {
			shortCost = &i
		}
	}
	require.NotNil(t, shortCost, "expected a short/cost namespace recommendation")
	assert.Greater(t, result.NamespaceRecs[*shortCost].RecCPURequestMC, int64(0))

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 2, env.Version)
	require.NotNil(t, env.NamespaceRecommendations)
	assert.NotEmpty(t, *env.NamespaceRecommendations)
}

func TestRecommend_DefaultPluginsRunsNamespaceFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceOneDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.NamespaceRecs)
}

func TestRecommend_NodePluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayNodeCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "node",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.NodeRecs)
	assert.Equal(t, "worker-1", result.NodeRecs[0].Node)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 3, env.Version)
	require.NotNil(t, env.NodeRecommendations)
	assert.NotEmpty(t, *env.NodeRecommendations)
	assert.Nil(t, env.GPURecommendations)
}

func TestRecommend_GPUPluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayGPUCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "gpu",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.GPURecs)
	assert.Equal(t, "app", result.GPURecs[0].Namespace)
	assert.Equal(t, "NVIDIA A100-SXM4-80GB", result.GPURecs[0].Rec.GPUModelName)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 4, env.Version)
	require.NotNil(t, env.GPURecommendations)
	assert.NotEmpty(t, *env.GPURecommendations)
	require.NotNil(t, env.GPUTimeslicingRecommendations)
}

func TestRecommend_GPUOnlyLoadsNodeCardInventory(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(gpuNodeInventoryCSV("app", "api", "cluster-a", "gpu-1")), 0o600))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	fl, err := loadFiles(commonFlags{
		inputs: []string{csvPath}, plugins: "gpu", noUserConfig: true,
		now: "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, fl.nodeDigests, "GPU-only file load must read node inventory")
	assert.Equal(t, 2, fl.gpuNodeCards["gpu-1"])

	result, err := computeRecommendations(commonFlags{
		inputs: []string{csvPath}, plugins: "gpu", noUserConfig: true,
		now: "2026-08-01T02:00:00Z", format: "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.NodeRecs, "loading inventory must not enable node output")
	assert.NotEmpty(t, result.GPURecs)
}

func TestRecommend_DefaultPluginsRunsNodeSkipsGPUWithoutModel(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayNodeCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.NodeRecs)
	assert.Empty(t, result.GPURecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	assert.Contains(t, buf.String(), "node_recommendations")
	assert.NotContains(t, buf.String(), "gpu_recommendations")
}

func TestRecommend_NodeWithoutContainerCSVError(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceOneDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "node",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "container ROS")
}

func TestRecommend_DefaultPluginsRunsNamespaceOnly(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceOneDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.NamespaceRecs)
}

func TestRecommend_PathAApplySchemaRejected(t *testing.T) {
	_, err := executeRecommend(commonFlags{
		inputs:       []string{"postgres://localhost/robne"},
		plugins:      "namespace",
		applySchema:  true,
		noUserConfig: true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "recompute")
}

func storageTwoDayCSV() string {
	const pvcName = "data-pvc" // all fixtures share one PVC
	const ns = "production"    // all fixtures share one namespace
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,pod,persistentvolumeclaim,persistentvolume,storageclass,persistentvolumeclaim_capacity_bytes,persistentvolumeclaim_usage_byte_seconds\n")
	for day := 1; day <= 2; day++ {
		for h := 0; h < 24; h++ {
			start := fmt.Sprintf("2026-05-%02d %02d:00:00+00:00", day, h)
			endH := h + 1
			endDay := day
			if h == 23 {
				endH = 0
				endDay = day + 1
			}
			end := fmt.Sprintf("2026-05-%02d %02d:00:00+00:00", endDay, endH)
			fmt.Fprintf(&b, "%s,%s,%s,app-pod-1,%s,pv-data,gp3,10737418240,360000000000\n",
				start, end, ns, pvcName)
		}
	}
	return b.String()
}

func TestRecommend_PVCPluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_storage_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(storageTwoDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "pvc",
		noUserConfig: true,
		now:          "2026-05-03T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.PVCRecs)
	assert.Equal(t, "production", result.PVCRecs[0].Namespace)
	assert.Equal(t, "data-pvc", result.PVCRecs[0].PVC)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 5, env.Version)
	require.NotNil(t, env.PVCRecommendations)
	assert.NotEmpty(t, *env.PVCRecommendations)
}

func TestRecommend_PVCWithoutStorageCSVError(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "pvc",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "storage")
}

func TestValidate_PVCStorageOnly(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_storage_usage.csv"), []byte(storageTwoDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	require.NoError(t, runValidate(commonFlags{
		inputs:       []string{cwd},
		plugins:      "pvc",
		noUserConfig: true,
	}))
}

func TestRecommend_DefaultPluginsRunsPVCFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_storage_usage.csv"), []byte(storageTwoDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.PVCRecs)
}

func vmUsageHeader() string {
	return "interval_start,interval_end,vm_name,namespace,node_name,guest_os,cpu_usage_mc,cpu_request_mc,cpu_limit_mc,memory_usage_kib,memory_request_kib,memory_available_kib,disk_allocated_bytes,filesystem_used_bytes,filesystem_capacity_bytes,disk_read_iops,disk_write_iops,disk_read_bytes_per_sec,disk_write_bytes_per_sec"
}

func vmUsageCSV(start time.Time, days int) string {
	const name = "web-vm"   // all fixtures share one VM
	const ns = "production" // all fixtures share one namespace
	var b strings.Builder
	b.WriteString(vmUsageHeader())
	b.WriteByte('\n')
	// 4 days by default: clears the documented VM short_term minimum (3 days)
	// under the per-plugin term tables (#705); the old 2-day fixture only
	// cleared the buggy container-table minimum of 1.
	for day := 0; day < days; day++ {
		d := start.AddDate(0, 0, day)
		for h := 0; h < 24; h++ {
			s := d.Add(time.Duration(h) * time.Hour)
			e := s.Add(time.Hour)
			fmt.Fprintf(&b, "%s,%s,%s,%s,worker-1,linux,1500,2000,4000,1048576,2097152,,10737418240,,,,,,\n",
				s.Format("2006-01-02T15:04:05Z"), e.Format("2006-01-02T15:04:05Z"), name, ns)
		}
	}
	return b.String()
}

func vmTwoDayCSV() string {
	return vmUsageCSV(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), 4)
}

func TestRecommend_VMPluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_vm_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(vmTwoDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "vm",
		noUserConfig: true,
		now:          "2026-05-03T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.VMRecs)
	assert.Equal(t, "production", result.VMRecs[0].Namespace)
	assert.Equal(t, "web-vm", result.VMRecs[0].VMName)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 6, env.Version)
	require.NotNil(t, env.VMRecommendations)
	assert.NotEmpty(t, *env.VMRecommendations)
}

func TestRecommend_VMWithoutUsageCSVError(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "vm",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "VM usage")
}

func TestValidate_VMUsageOnly(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_vm_usage.csv"), []byte(vmTwoDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	require.NoError(t, runValidate(commonFlags{
		inputs:       []string{cwd},
		plugins:      "vm",
		noUserConfig: true,
	}))
}

func namespaceQuotaOneDayCSV(quotaName string) string {
	const ns = "app" // all fixtures share one namespace
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg,cpu_request_namespace_used\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,2.000,0.250,1073741824,536870912,0.500\n", start, end, ns, quotaName)
	}
	return b.String()
}

func namespaceQuotaTwoDayCSV(ns, quotaName string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg,cpu_request_namespace_used\n")
	for day := 1; day <= 2; day++ {
		start := fmt.Sprintf("2026-08-%02d 00:00:00 +0000 UTC", day)
		end := fmt.Sprintf("2026-08-%02d 01:00:00 +0000 UTC", day)
		fmt.Fprintf(&b, "%s,%s,%s,%s,%.3f,0.250,1073741824,536870912,0.500\n", start, end, ns, quotaName, float64(day))
	}
	return b.String()
}

func threeDayCSV() string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for day := 1; day <= 3; day++ {
		for h := 0; h < 24; h++ {
			start := fmt.Sprintf("2026-08-%02d %02d:00:00 +0000 UTC", day, h)
			endH := h + 1
			endDay := day
			if h == 23 {
				endH = 0
				endDay = day + 1
			}
			end := fmt.Sprintf("2026-08-%02d %02d:00:00 +0000 UTC", endDay, endH)
			fmt.Fprintf(&b, "%s,%s,app,api,deployment,api,api-0,cluster-a,0.2,0.05,104857600,52428800\n", start, end)
		}
	}
	return b.String()
}

func TestRecommend_QuotaPluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceQuotaOneDayCSV("compute-resources")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.NotEmpty(t, result.QuotaRecs)
	assert.Equal(t, "app", result.QuotaRecs[0].Namespace)
	assert.Equal(t, "compute-resources", result.QuotaRecs[0].QuotaName)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 7, env.Version)
	require.NotNil(t, env.QuotaRecommendations)
	assert.NotEmpty(t, *env.QuotaRecommendations)
	assert.Nil(t, (*env.QuotaRecommendations)[0].EstimatedSavingsCents)
}

func TestRecommend_QuotaNoQuotaNameEmptyRecs(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(namespaceOneDayCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.QuotaRecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	compact := strings.ReplaceAll(strings.ReplaceAll(buf.String(), " ", ""), "\n", "")
	assert.Contains(t, compact, `"version":7`)
	assert.Contains(t, compact, `"quota_recommendations":[]`)
	assert.NotContains(t, compact, `"quota_recommendations":null`)
}

func TestRecommend_QuotaWithoutNamespaceCSVError(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "namespace")
}

func TestValidate_QuotaNamespaceOnly(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayCSV("compute-resources")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	require.NoError(t, runValidate(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota",
		noUserConfig: true,
	}))
}

func TestRecommend_DefaultPluginsRunsQuotaFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayCSV("compute-resources")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.QuotaRecs)
}

func TestRecommend_QuotaUsesContainerAggregates(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(threeDayCSV()), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayCSV("compute-resources")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota",
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs, "quota-only must not emit container recs")
	require.NotEmpty(t, result.QuotaRecs)
	assert.Greater(t, result.QuotaRecs[0].Recommended.CPURequestMillicores, int64(0),
		"medium/cost container recs in the same namespace must feed quota aggregates")
}

func TestRecommend_DefaultPluginsRunsVMFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	// #1013: the VM term window ends on the run clock the flags resolve
	// (2026-08-01T02:00Z below), so the VM rows must sit inside it rather
	// than three months earlier as the old anchor-at-last-digest rule allowed.
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_vm_usage.csv"), []byte(vmUsageCSV(time.Date(2026, 7, 29, 0, 0, 0, 0, time.UTC), 4)), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.VMRecs)
}

func clusterQuotaOneDayCSV(namespaces, cpuUsed string) string {
	const cpuHard = "10.000" // all fixtures share one hard limit
	const name = "team-a"    // all fixtures share one quota name
	var b strings.Builder
	b.WriteString("interval_start,interval_end,cluster_quota_name,cpu_request_hard,cpu_request_used,memory_request_hard,namespaces\n")
	ns := namespaces
	if strings.Contains(ns, ",") {
		ns = `"` + ns + `"`
	}
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,%s,1073741824,%s\n", start, end, name, cpuHard, cpuUsed, ns)
	}
	return b.String()
}

func threeDayMultiNSCSV(cluster string, nss ...string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for _, ns := range nss {
		wl := ns + "-api"
		for day := 1; day <= 3; day++ {
			for h := 0; h < 24; h++ {
				start := fmt.Sprintf("2026-08-%02d %02d:00:00 +0000 UTC", day, h)
				endH := h + 1
				endDay := day
				if h == 23 {
					endH = 0
					endDay = day + 1
				}
				end := fmt.Sprintf("2026-08-%02d %02d:00:00 +0000 UTC", endDay, endH)
				fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,0.2,0.05,104857600,52428800\n",
					start, end, ns, wl, wl, wl, cluster)
			}
		}
	}
	return b.String()
}

func namespaceQuotaOneDayMultiCSV(pairs [][2]string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,quota_name,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg,cpu_request_namespace_used\n")
	for _, pair := range pairs {
		ns, quotaName := pair[0], pair[1]
		for h := 0; h < 24; h++ {
			start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
			end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
			if h == 23 {
				end = "2026-08-02 00:00:00 +0000 UTC"
			}
			fmt.Fprintf(&b, "%s,%s,%s,%s,2.000,0.250,1073741824,536870912,0.500\n", start, end, ns, quotaName)
		}
	}
	return b.String()
}

func sumQuotaCPURecommended(recs []quota.QuotaRec, namespaces ...string) int64 {
	filter := map[string]struct{}{}
	for _, ns := range namespaces {
		filter[ns] = struct{}{}
	}
	var sum int64
	for _, r := range recs {
		if len(filter) > 0 {
			if _, ok := filter[r.Namespace]; !ok {
				continue
			}
		}
		sum += r.Recommended.CPURequestMillicores
	}
	return sum
}

func TestRecommend_ClusterQuotaPluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_cluster_quota.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(clusterQuotaOneDayCSV("", "3.000")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "cluster-quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	assert.Empty(t, result.QuotaRecs, "cluster_quota-only must not emit quota siblings")
	require.NotEmpty(t, result.ClusterQuotaRecs)
	assert.Equal(t, "team-a", result.ClusterQuotaRecs[0].ClusterQuotaName)
	assert.Equal(t, int64(1073741824), result.ClusterQuotaRecs[0].Snapshot.MemoryRequestHardBytes, "CRQ memory stays bytes")

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, 8, env.Version)
	require.NotNil(t, env.ClusterQuotaRecommendations)
	assert.NotEmpty(t, *env.ClusterQuotaRecommendations)
	assert.Nil(t, (*env.ClusterQuotaRecommendations)[0].EstimatedSavingsCents)
	assert.Nil(t, env.QuotaRecommendations)
}

func TestRecommend_ClusterQuotaNoHardLimitsEmptyRecs(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_cluster_quota.csv")
	var b strings.Builder
	b.WriteString("interval_start,interval_end,cluster_quota_name,cpu_request_hard,cpu_request_used\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		fmt.Fprintf(&b, "%s,%s,team-a,0,0\n", start, end)
	}
	require.NoError(t, os.WriteFile(csvPath, []byte(b.String()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "cluster-quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.ClusterQuotaRecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	compact := strings.ReplaceAll(strings.ReplaceAll(buf.String(), " ", ""), "\n", "")
	assert.Contains(t, compact, `"version":8`)
	assert.Contains(t, compact, `"cluster_quota_recommendations":[]`)
	assert.NotContains(t, compact, `"cluster_quota_recommendations":null`)
}

func TestRecommend_ClusterQuotaWithoutCSVError(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "cluster-quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cluster-quota")
}

func TestValidate_ClusterQuotaOnly(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_cluster_quota.csv"), []byte(clusterQuotaOneDayCSV("", "3.000")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	require.NoError(t, runValidate(commonFlags{
		inputs:       []string{cwd},
		plugins:      "cluster-quota",
		noUserConfig: true,
	}))
}

func TestRecommend_DefaultPluginsRunsClusterQuotaFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_cluster_quota.csv"), []byte(clusterQuotaOneDayCSV("", "3.000")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.ClusterQuotaRecs)
}

func TestRecommend_ClusterQuotaWithoutNamespaceStillEmits(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_cluster_quota.csv"), []byte(clusterQuotaOneDayCSV("app", "3.000")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "cluster-quota",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.ClusterQuotaRecs)
	rec := result.ClusterQuotaRecs[0]
	assert.Nil(t, rec.Expl.NSQuotaCPUSumMC,
		"explicit roster member app has no authoritative namespace digest, so the aggregate is unknown")
	assert.False(t, rec.RecommendedKnown.Has(quota.UsedInputCPURequest))
	assert.False(t, rec.CapacityComplete)
	assert.Equal(t, quota.QuotaRecTypeUnknown, rec.RecommendationType)
	assert.Zero(t, rec.Recommended.CPURequestMillicores,
		"a missing explicit namespace cannot become an exact zero lower bound")
}

func TestRecommend_ClusterQuotaEmptyNamespacesSumsAll(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(threeDayMultiNSCSV("cluster-a", "app", "prod")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayMultiCSV([][2]string{{"app", "compute-a"}, {"prod", "compute-b"}})), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_cluster_quota.csv"), []byte(clusterQuotaOneDayCSV("", "0.100")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota,cluster-quota",
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.Len(t, result.QuotaRecs, 2)
	require.NotEmpty(t, result.ClusterQuotaRecs)
	want := sumQuotaCPURecommended(result.QuotaRecs)
	require.NotNil(t, result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
	assert.Equal(t, want, *result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
	assert.Greater(t, want, int64(0))
}

func TestRecommend_ClusterQuotaNamespacesFilterMembership(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(threeDayMultiNSCSV("cluster-a", "app", "prod")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayMultiCSV([][2]string{{"app", "compute-a"}, {"prod", "compute-b"}})), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_cluster_quota.csv"), []byte(clusterQuotaOneDayCSV("app", "0.100")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota,cluster-quota",
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
	})
	require.NoError(t, err)
	require.Len(t, result.QuotaRecs, 2)
	require.NotEmpty(t, result.ClusterQuotaRecs)
	appOnly := sumQuotaCPURecommended(result.QuotaRecs, "app")
	all := sumQuotaCPURecommended(result.QuotaRecs)
	require.NotNil(t, result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
	assert.Equal(t, appOnly, *result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
	assert.Greater(t, all, appOnly)
}

func TestRecommend_ClusterQuotaTwoQuotasInOneNamespaceBothCount(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(threeDayCSV()), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"), []byte(namespaceQuotaOneDayMultiCSV([][2]string{{"app", "compute-a"}, {"app", "compute-b"}})), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_cluster_quota.csv"), []byte(clusterQuotaOneDayCSV("app", "0.100")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "quota,cluster-quota",
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
	})
	require.NoError(t, err)
	require.Len(t, result.QuotaRecs, 2)
	require.NotEmpty(t, result.ClusterQuotaRecs)
	require.NotNil(t, result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
	assert.Equal(t, sumQuotaCPURecommended(result.QuotaRecs), *result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
	assert.Equal(t, result.QuotaRecs[0].Recommended.CPURequestMillicores*2, *result.ClusterQuotaRecs[0].Expl.NSQuotaCPUSumMC)
}

func snapshotInventoryCSV() string {
	return strings.Join([]string{
		"namespace,snapshot_name,creation_timestamp,source_pvc_name,restore_size_bytes,source_pvc_exists,restored_pvc_count",
		"app,snap-a,2026-07-01T00:00:00Z,data-pvc,1073741824,true,0",
	}, "\n")
}

func snapshotHourlyCSV() string {
	return strings.Join([]string{
		"namespace,snapshot_name,creation_timestamp,source_pvc_name,restore_size_bytes,source_pvc_exists,interval_start,interval_end",
		"app,snap-a,2026-07-01T00:00:00Z,data-pvc,100,true,2026-08-01T00:00:00Z,2026-08-01T01:00:00Z",
		"app,snap-a,2026-07-01T00:00:00Z,data-pvc,200,false,2026-08-01T01:00:00Z,2026-08-01T02:00:00Z",
	}, "\n")
}

func TestRecommend_SnapshotPluginStdout(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_snapshot_inventory.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(snapshotInventoryCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "snapshot",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.Recs)
	require.Len(t, result.SnapshotRecs, 1)
	assert.Equal(t, "app", result.SnapshotRecs[0].Namespace)
	assert.Equal(t, "snap-a", result.SnapshotRecs[0].SnapshotName)
	require.NotNil(t, result.SnapshotRecs[0].NotificationCodes)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithSnapshot, env.Version)
	require.NotNil(t, env.SnapshotRecommendations)
	require.Len(t, *env.SnapshotRecommendations, 1)
	require.NotNil(t, (*env.SnapshotRecommendations)[0].NotificationCodes)
	compact := strings.ReplaceAll(strings.ReplaceAll(buf.String(), " ", ""), "\n", "")
	assert.NotContains(t, compact, `"notification_codes":null`)
}

func TestRecommend_SnapshotWithoutCSVError(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	_, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		plugins:      "snapshot",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "snapshot")
}

func TestRecommend_DefaultPluginsSkipsMissingSnapshot(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	assert.Empty(t, result.SnapshotRecs)
	assert.False(t, pluginEnabled(result.plugins, "snapshot"))

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	assert.NotContains(t, buf.String(), "snapshot_recommendations")
}

func TestRecommend_DefaultPluginsRunsSnapshotFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_snapshot_inventory.csv"), []byte(snapshotInventoryCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.SnapshotRecs)
}

func TestRecommend_SnapshotHourlyCollapseOneRec(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_snapshot_inventory.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(snapshotHourlyCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "snapshot",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.Len(t, result.SnapshotRecs, 1)
	assert.Equal(t, int64(200), result.SnapshotRecs[0].RestoreSizeBytes)
	assert.False(t, result.SnapshotRecs[0].SourcePVCExists)
}

func TestRecommend_SnapshotEmptyInventoryEmptySibling(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_snapshot_inventory.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte("namespace,snapshot_name,creation_timestamp\n"), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "snapshot",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.Empty(t, result.SnapshotRecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	compact := strings.ReplaceAll(strings.ReplaceAll(buf.String(), " ", ""), "\n", "")
	assert.Contains(t, compact, `"version":9`)
	assert.Contains(t, compact, `"snapshot_recommendations":[]`)
	assert.NotContains(t, compact, `"snapshot_recommendations":null`)
}

func TestValidate_SnapshotOnly(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_snapshot_inventory.csv"), []byte(snapshotInventoryCSV()), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	require.NoError(t, runValidate(commonFlags{
		inputs:       []string{cwd},
		plugins:      "snapshot",
		noUserConfig: true,
	}))
}

func TestRecommend_DefaultPluginsCSVNeedsSingleEntity(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	err = writeRecs(bytes.NewBuffer(nil), result, "csv")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "json")
}

func weekdayCSV(ns, wl, cluster string, day time.Time) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	day = day.UTC()
	next := day.Add(24 * time.Hour).Format("2006-01-02")
	date := day.Format("2006-01-02")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("%s %02d:00:00 +0000 UTC", date, h)
		end := fmt.Sprintf("%s %02d:00:00 +0000 UTC", date, h+1)
		if h == 23 {
			end = fmt.Sprintf("%s 00:00:00 +0000 UTC", next)
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, cluster)
	}
	return b.String()
}

func weekdayNodeCSV(ns, wl, cluster, nodeName string, day time.Time) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,node,cluster_id,node_capacity_cpu_cores,node_capacity_memory_bytes,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	day = day.UTC()
	next := day.Add(24 * time.Hour).Format("2006-01-02")
	date := day.Format("2006-01-02")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("%s %02d:00:00 +0000 UTC", date, h)
		end := fmt.Sprintf("%s %02d:00:00 +0000 UTC", date, h+1)
		if h == 23 {
			end = fmt.Sprintf("%s 00:00:00 +0000 UTC", next)
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,%s,4,8589934592,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, nodeName, cluster)
	}
	return b.String()
}

func weekdayGPUCSV(ns, wl, cluster, nodeName string, day time.Time) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,node,cluster_id,accelerator_model_name,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	day = day.UTC()
	next := day.Add(24 * time.Hour).Format("2006-01-02")
	date := day.Format("2006-01-02")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("%s %02d:00:00 +0000 UTC", date, h)
		end := fmt.Sprintf("%s %02d:00:00 +0000 UTC", date, h+1)
		if h == 23 {
			end = fmt.Sprintf("%s 00:00:00 +0000 UTC", next)
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,%s,NVIDIA A100-SXM4-80GB,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, nodeName, cluster)
	}
	return b.String()
}

// gpuNodeInventoryCSV renders 24 hourly GPU rows for one node. 23 rows use
// GPU-aaa and the last uses GPU-bbb while the advertised allocatable count
// is 8, so a regression to slot count cannot pass: physical cards = 2.
func gpuNodeInventoryCSV(ns, wl, cluster, nodeName string) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,node,cluster_id,accelerator_model_name,gpu_uuid,node_allocatable_gpu_count,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n")
	for h := 0; h < 24; h++ {
		start := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h)
		end := fmt.Sprintf("2026-08-01 %02d:00:00 +0000 UTC", h+1)
		if h == 23 {
			end = "2026-08-02 00:00:00 +0000 UTC"
		}
		uuid := "GPU-aaa"
		if h == 23 {
			uuid = "GPU-bbb"
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,%s,NVIDIA A100-SXM4-80GB,%s,8,0.2,0.05,104857600,52428800\n",
			start, end, ns, wl, wl, wl, nodeName, cluster, uuid)
	}
	return b.String()
}

func weekdayVMCSV(ns, name string, day time.Time) string {
	var b strings.Builder
	b.WriteString(vmUsageHeader())
	b.WriteByte('\n')
	day = day.UTC()
	// 4 weekdays: clears the documented VM short_term minimum (3 days,
	// #705); the old 2-day fixture only cleared the buggy minimum of 1.
	for d := 0; d < 4; d++ {
		cur := day.AddDate(0, 0, d)
		next := cur.Add(24 * time.Hour)
		date := cur.Format("2006-01-02")
		nextDate := next.Format("2006-01-02")
		for h := 0; h < 24; h++ {
			start := fmt.Sprintf("%sT%02d:00:00Z", date, h)
			end := fmt.Sprintf("%sT%02d:00:00Z", date, h+1)
			if h == 23 {
				end = fmt.Sprintf("%sT00:00:00Z", nextDate)
			}
			fmt.Fprintf(&b, "%s,%s,%s,%s,worker-1,linux,1500,2000,4000,1048576,2097152,,10737418240,,,,,,\n",
				start, end, name, ns)
		}
	}
	return b.String()
}

func writeBusinessHoursYAML(t *testing.T, dir string) {
	t.Helper()
	body := `business_hours:
  enabled: true
  timezone: UTC
  days: [monday, tuesday, wednesday, thursday, friday]
  start_time: "09:00"
  end_time: "17:00"
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "robne.yaml"), []byte(body), 0o600))
}

func TestRecommend_BusinessHoursWeekendEmptySiblings(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "container",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs, "all_hours recs still emit on a Saturday")
	assert.True(t, result.businessHours)
	assert.Empty(t, result.BHRecs, "weekend samples drop from the business_hours stream")
	assert.Empty(t, result.BHDigests)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithBusinessHours, env.Version)
	require.NotNil(t, env.BusinessHoursRecommendations)
	assert.Empty(t, *env.BusinessHoursRecommendations)
	require.NotNil(t, env.BusinessHoursNamespaceRecommendations)
	assert.Empty(t, *env.BusinessHoursNamespaceRecommendations)
}

func TestRecommend_BusinessHoursWeekdayFiltersSamples(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	monday := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.WriteFile(csvPath, []byte(weekdayCSV("app", "api", "cluster-a", monday)), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "container",
		noUserConfig: true,
		now:          "2026-08-04T00:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.Recs)
	require.NotEmpty(t, result.BHRecs)
	require.Len(t, result.Digests, 1)
	require.Len(t, result.BHDigests, 1)
	assert.Equal(t, int64(24), result.Digests[0].Row.SampleCount)
	assert.Equal(t, int64(8), result.BHDigests[0].Row.SampleCount, "09:00–17:00 keeps hours 9–16")
}

func TestRecommend_BusinessHoursCSVError(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "container",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	err = writeRecs(bytes.NewBuffer(nil), result, "csv")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "json")
	assert.Contains(t, err.Error(), "schedule")
	err = writeRecs(bytes.NewBuffer(nil), result, "table")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "json")
}

func TestRequirePathABusinessHoursDigests(t *testing.T) {
	err := requirePathABusinessHoursDigests(fileLoad{
		bhEnabled: true,
		plugins:   []string{"container"},
		orgID:     "1234567",
		clusterID: "cluster-a",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "business_hours digest")

	err = requirePathABusinessHoursDigests(fileLoad{
		bhEnabled: true,
		plugins:   []string{"namespace"},
		orgID:     "1234567",
		clusterID: "cluster-a",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "namespace digest")

	require.NoError(t, requirePathABusinessHoursDigests(fileLoad{
		bhEnabled: true,
		plugins:   []string{"node"},
	}))
	require.NoError(t, requirePathABusinessHoursDigests(fileLoad{
		bhEnabled: false,
		plugins:   []string{"container"},
	}))

	err = requirePathABusinessHoursDigests(fileLoad{
		bhEnabled:       true,
		pluginsExplicit: true,
		plugins:         []string{"node"},
		orgID:           "1234567",
		clusterID:       "cluster-a",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "node digest")

	err = requirePathABusinessHoursDigests(fileLoad{
		bhEnabled:       true,
		pluginsExplicit: true,
		plugins:         []string{"gpu"},
		clusterID:       "cluster-a",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "GPU digest")

	err = requirePathABusinessHoursDigests(fileLoad{
		bhEnabled:       true,
		pluginsExplicit: true,
		plugins:         []string{"vm"},
		orgID:           "1234567",
		clusterID:       "cluster-a",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "VM digest")
}

func TestRecommend_BusinessHoursYAMLPluginsNodeSucceeds(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayNodeCSV()), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "node",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.NodeRecs)
	assert.True(t, result.businessHours)
	assert.Empty(t, result.BHNodeRecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, env.Version)
	require.NotNil(t, env.BusinessHoursNodeRecommendations)
	assert.Empty(t, *env.BusinessHoursNodeRecommendations)
	assert.Nil(t, env.BusinessHoursGPURecommendations)
	require.NotNil(t, env.NodeRecommendations)
	for _, row := range *env.NodeRecommendations {
		assert.Empty(t, row.NotificationCodes)
	}
	compact := strings.ReplaceAll(strings.ReplaceAll(buf.String(), " ", ""), "\n", "")
	assert.NotContains(t, compact, `"notification_codes"`)
}

func TestRecommend_BusinessHoursDefaultAllJSONVersion11(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayCSV("app", "api", "cluster-a")), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	assert.True(t, pluginEnabled(result.plugins, "node"))

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, env.Version)
	require.NotNil(t, env.BusinessHoursNodeRecommendations)
	assert.Empty(t, *env.BusinessHoursNodeRecommendations)
}

func TestRecommend_BusinessHoursNodeWeekdaySiblings(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	monday := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.WriteFile(csvPath, []byte(weekdayNodeCSV("app", "api", "cluster-a", "worker-1", monday)), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "node",
		noUserConfig: true,
		now:          "2026-08-04T00:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.NodeRecs)
	require.NotEmpty(t, result.BHNodeRecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, env.Version)
	require.NotNil(t, env.BusinessHoursNodeRecommendations)
	assert.NotEmpty(t, *env.BusinessHoursNodeRecommendations)
	for _, row := range *env.BusinessHoursNodeRecommendations {
		assert.Equal(t, []int16{types.NotifNodeBHNotPeakSafe}, row.NotificationCodes)
	}
	require.NotNil(t, env.NodeRecommendations)
	for _, row := range *env.NodeRecommendations {
		assert.Empty(t, row.NotificationCodes)
	}
}

func TestRecommend_BusinessHoursGPUWeekdaySiblings(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	monday := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.WriteFile(csvPath, []byte(weekdayGPUCSV("app", "api", "cluster-a", "gpu-1", monday)), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "gpu",
		noUserConfig: true,
		now:          "2026-08-04T00:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.BHGPUDigestKinds)
	require.NotEmpty(t, result.BHGPURecs)
	for _, row := range result.BHGPURecs {
		assert.Equal(t, "deployment", row.WorkloadType,
			"file-path BH GPU rows must carry the kind from DailyGPUDigestsWeighted")
	}

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, env.Version)
	require.NotNil(t, env.BusinessHoursGPURecommendations)
	require.NotNil(t, env.BusinessHoursGPUTimeslicingRecommendations)
	for _, row := range *env.BusinessHoursGPURecommendations {
		assert.Equal(t, []int16{types.NotifGPUBHOfficeWindow}, row.NotificationCodes)
	}
	for _, row := range *env.BusinessHoursGPUTimeslicingRecommendations {
		assert.Equal(t, []int16{types.NotifGPUTSBHClusterWindow}, row.NotificationCodes)
	}
	if env.GPURecommendations != nil {
		for _, row := range *env.GPURecommendations {
			assert.Empty(t, row.NotificationCodes)
		}
	}
	if env.GPUTimeslicingRecommendations != nil {
		for _, row := range *env.GPUTimeslicingRecommendations {
			assert.Empty(t, row.NotificationCodes)
		}
	}
}

func TestRecommend_BusinessHoursVMWeekdaySiblings(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_vm_usage.csv")
	monday := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	require.NoError(t, os.WriteFile(csvPath, []byte(weekdayVMCSV("production", "web-vm", monday)), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "vm",
		noUserConfig: true,
		now:          "2026-08-05T00:00:00Z",
		format:       "json",
	})
	require.NoError(t, err)
	require.NotEmpty(t, result.VMRecs)

	var buf bytes.Buffer
	require.NoError(t, writeRecs(&buf, result, "json"))
	var env recommendJSON
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Equal(t, recommendJSONVersionWithBusinessHoursPlugins, env.Version)
	require.NotNil(t, env.BusinessHoursVMRecommendations)
	for _, row := range *env.BusinessHoursVMRecommendations {
		assert.Equal(t, []int16{types.NotifVMBHOfficeWindow}, row.NotificationCodes)
	}
	if env.VMRecommendations != nil {
		for _, row := range *env.VMRecommendations {
			assert.Empty(t, row.NotificationCodes)
		}
	}
}

func TestRecommend_BusinessHoursNodeCSVError(t *testing.T) {
	cwd := t.TempDir()
	csvPath := filepath.Join(cwd, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(csvPath, []byte(oneDayNodeCSV()), 0o600))
	writeBusinessHoursYAML(t, cwd)

	t.Setenv("HOME", t.TempDir())
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	result, err := computeRecommendations(commonFlags{
		inputs:       []string{csvPath},
		plugins:      "node",
		noUserConfig: true,
		now:          "2026-08-01T02:00:00Z",
	})
	require.NoError(t, err)
	err = writeRecs(bytes.NewBuffer(nil), result, "csv")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "json")
}

// mkCoverageRow builds one raw CSV row for the #827 coverage-assembler
// tests.
func mkCoverageRow(day time.Time, h, m int, ns, wl, wt, cn string) csv.Row {
	ts := day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
	return csv.Row{
		IntervalStart: ts, IntervalEnd: ts.Add(15 * time.Minute),
		Namespace: ns, WorkloadName: wl, WorkloadType: wt, ContainerName: cn,
	}
}

// TestCsvContainerHours (#827 review F6/F7): the per-container hours
// assembler must key by the FULL container identity — two workloads
// sharing a name across types (Deployment web + StatefulSet web) are
// distinct rows, never merged samples — and a container absent from one
// leg's window reads 0 for that leg.
func TestCsvContainerHours(t *testing.T) {
	sched := bhschedule.Schedule{
		Timezone:  "UTC",
		Days:      []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"},
		StartTime: "09:00", EndTime: "17:00", Enabled: true,
	}
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC) // a Thursday
	var rows []csv.Row
	// Deployment web/c0: fully observed — 8 BH hours, 16 off hours.
	for h := 0; h < 24; h++ {
		rows = append(rows, mkCoverageRow(day, h, 0, "demo-app", "web", "Deployment", "c0"))
	}
	// StatefulSet web/c0 (same workload and container names, different
	// type): sparse — only the 2 BH hours 09:00 and 10:00.
	for _, h := range []int{9, 10} {
		rows = append(rows, mkCoverageRow(day, h, 0, "demo-app", "web", "StatefulSet", "c0"))
	}
	// Container c1 of the Deployment: observed only off-window (the
	// night-only shape) — BH leg absent → 0 BH hours.
	for h := 18; h < 24; h++ {
		rows = append(rows, mkCoverageRow(day, h, 0, "demo-app", "web", "Deployment", "c1"))
	}
	got := csvContainerHours(rows, sched)
	byKey := map[pgdigest.EvidenceHours]struct{}{}
	for _, r := range got {
		byKey[r] = struct{}{}
	}
	requireLen := func(ns, wl, wt, cn string, bhH, offH int16) {
		t.Helper()
		// #847: the CSV path is inherently attested (split and
		// evaluation share the current schedule).
		want := pgdigest.EvidenceHours{Namespace: ns, Workload: wl, WorkloadType: wt, ContainerName: cn, Day: day, BHHours: bhH, OffHours: offH, Attested: true}
		if _, ok := byKey[want]; !ok {
			t.Fatalf("missing %+v in %v", want, got)
		}
	}
	requireLen("demo-app", "web", "Deployment", "c0", 8, 16)
	requireLen("demo-app", "web", "StatefulSet", "c0", 2, 0)
	requireLen("demo-app", "web", "Deployment", "c1", 0, 6)
	if len(got) != 3 {
		t.Fatalf("expected 3 container-day rows, got %d: %+v", len(got), got)
	}
}

// TestCoverageFromHoursRows (#827 review F7): the workload-grain collapse
// is a per-day MIN over containers — a fully-observed sibling must not
// mask a sparse one, a real 0 must survive (never read as "unset"), and
// distinct days must stay distinct.
func TestCoverageFromHoursRows(t *testing.T) {
	d1 := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 11, 6, 0, 0, 0, 0, time.UTC)
	rows := []pgdigest.EvidenceHours{
		{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0", Day: d1, BHHours: 8, OffHours: 16},
		{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c1", Day: d1, BHHours: 2, OffHours: 16},
		// A second workload, same day: unaffected by the MIN above.
		{Namespace: "other", Workload: "api", WorkloadType: "Deployment", ContainerName: "c0", Day: d1, BHHours: 4, OffHours: 4},
		// The same workload the next day: distinct day key.
		{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0", Day: d2, BHHours: 8, OffHours: 3},
	}
	got := coverageFromHoursRows(rows)
	d1s, d2s := d1.Format("2006-01-02"), d2.Format("2006-01-02")
	assert.Equal(t, advisory.LegCoverage{BHHours: 2, OffHours: 16}, got[d1s][advisory.DayKey{NS: "demo-app", WL: "web"}],
		"the workload-day coverage is the MIN over its containers (2 < 8)")
	assert.Equal(t, advisory.LegCoverage{BHHours: 4, OffHours: 4}, got[d1s][advisory.DayKey{NS: "other", WL: "api"}])
	assert.Equal(t, advisory.LegCoverage{BHHours: 8, OffHours: 3}, got[d2s][advisory.DayKey{NS: "demo-app", WL: "web"}],
		"coverage is per day — day 2 must not inherit day 1's counts")
	// A real 0 (night-only container: no BH samples) must survive the MIN.
	zeroRows := []pgdigest.EvidenceHours{
		{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c0", Day: d1, BHHours: 8, OffHours: 16},
		{Namespace: "demo-app", Workload: "web", WorkloadType: "Deployment", ContainerName: "c1", Day: d1, BHHours: 0, OffHours: 16},
	}
	got = coverageFromHoursRows(zeroRows)
	assert.Equal(t, advisory.LegCoverage{BHHours: 0, OffHours: 16}, got[d1s][advisory.DayKey{NS: "demo-app", WL: "web"}],
		"a container with no BH samples reads 0 observed BH hours — never masked by its sibling")
}

// oomContainerCSV writes one container's 24 hourly rows for day, with an
// optional OOM count on one hour. The caller can add other workloads' rows to
// exercise container/day retention independently of namespace/day retention.
func oomContainerCSV(ns, wl, cluster string, day time.Time, oomHour int, oomCount int64) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg,oom_count\n")
	day = day.UTC()
	for h := 0; h < 24; h++ {
		start := time.Date(day.Year(), day.Month(), day.Day(), h, 0, 0, 0, time.UTC)
		end := start.Add(time.Hour)
		oom := int64(0)
		if h == oomHour {
			oom = oomCount
		}
		fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,0.2,0.05,104857600,52428800,%d\n",
			start.Format("2006-01-02 15:04:05 +0000 UTC"),
			end.Format("2006-01-02 15:04:05 +0000 UTC"),
			ns, wl, wl, wl, cluster, oom)
	}
	return b.String()
}

// oomSingleHourContainerCSV writes one sample for a container/day. With an
// all-hours run it is retained; under a business-hours schedule outside that
// hour the whole container/day has no positive weight and must be omitted.
func oomSingleHourContainerCSV(ns, wl, cluster string, day time.Time, hour int, oomCount int64) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id,cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg,oom_count\n")
	day = day.UTC()
	start := time.Date(day.Year(), day.Month(), day.Day(), hour, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	fmt.Fprintf(&b, "%s,%s,%s,%s,deployment,%s,%s-0,%s,0.2,0.05,104857600,52428800,%d\n",
		start.Format("2006-01-02 15:04:05 +0000 UTC"),
		end.Format("2006-01-02 15:04:05 +0000 UTC"),
		ns, wl, wl, wl, cluster, oomCount)
	return b.String()
}

func namespaceCSVForDay(ns string, day time.Time) string {
	var b strings.Builder
	b.WriteString("interval_start,interval_end,namespace,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg\n")
	day = day.UTC()
	for h := 0; h < 24; h++ {
		start := time.Date(day.Year(), day.Month(), day.Day(), h, 0, 0, 0, time.UTC)
		end := start.Add(time.Hour)
		fmt.Fprintf(&b, "%s,%s,%s,0.500,0.250,1073741824,536870912\n",
			start.Format("2006-01-02 15:04:05 +0000 UTC"),
			end.Format("2006-01-02 15:04:05 +0000 UTC"), ns)
	}
	return b.String()
}

func TestRecommend_NamespaceOnlyMatchesContainerPlusNamespace_OOM(t *testing.T) {
	cwd := t.TempDir()
	const ns = "kube-system"
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC) // Monday
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"),
		[]byte(oomContainerCSV(ns, "api", "cluster-a", day, 10, 1)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"),
		[]byte(namespaceCSVForDay(ns, day)), 0o600))

	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	t.Setenv("ROS_OOM_BASE_BUMP", "0.50")
	t.Setenv("ROS_OOM_MAX_BUMP", "2.0")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	base := commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
		format:       "json",
	}
	nsOnlyFlags := base
	nsOnlyFlags.plugins = "namespace"
	bothFlags := base
	bothFlags.plugins = "container,namespace"

	nsOnly, err := computeRecommendations(nsOnlyFlags)
	require.NoError(t, err)
	both, err := computeRecommendations(bothFlags)
	require.NoError(t, err)

	require.NotEmpty(t, nsOnly.NamespaceRecs)
	assert.Equal(t, both.NamespaceRecs, nsOnly.NamespaceRecs,
		"namespace-only must see the same OOM evidence as container-plus-namespace")
	for _, rec := range nsOnly.NamespaceRecs {
		assert.Equal(t, int64(1), rec.Expl.OOMCountSum)
		assert.True(t, rec.Expl.OOMBumpApplied,
			"0.50 base with one OOM must bump the namespace memory recommendation")
	}
}

// TestRecommend_NamespaceOnlyMatchesContainerPlusNamespace_DefaultClockOOM
// pins the no --now/YAML-now path. The container payload ends later than the
// namespace payload; plugin selection must not change the resolved clock.
func TestRecommend_NamespaceOnlyMatchesContainerPlusNamespace_DefaultClockOOM(t *testing.T) {
	cwd := t.TempDir()
	const ns = "kube-system"
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC) // Monday
	laterDay := day.AddDate(0, 0, 1)

	// The OOM-bearing container/day is covered by the namespace digest row.
	// A later container sample has no matching namespace/day, so it must move
	// only the clock and must not create namespace OOM evidence.
	laterCSV := oomSingleHourContainerCSV(ns, "api", "cluster-a", laterDay, 12, 0)
	containerCSV := oomContainerCSV(ns, "api", "cluster-a", day, 10, 1) +
		strings.SplitN(laterCSV, "\n", 2)[1]
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(containerCSV), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"),
		[]byte(namespaceCSVForDay(ns, day)), 0o600))

	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	t.Setenv("ROS_OOM_BASE_BUMP", "0.50")
	t.Setenv("ROS_OOM_MAX_BUMP", "2.0")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	base := commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		format:       "json",
	}
	nsOnlyFlags := base
	nsOnlyFlags.plugins = "namespace"
	bothFlags := base
	bothFlags.plugins = "container,namespace"

	nsOnly, err := computeRecommendations(nsOnlyFlags)
	require.NoError(t, err)
	both, err := computeRecommendations(bothFlags)
	require.NoError(t, err)
	require.NotEmpty(t, nsOnly.NamespaceRecs)
	require.NotEmpty(t, both.NamespaceRecs)

	// 12:00-13:00 on the later container day is the newest interval_end in
	// either payload and must become the default engine clock in both runs.
	wantNow := time.Date(2026, 8, 4, 13, 0, 0, 0, time.UTC)
	assert.Equal(t, wantNow, nsOnly.Now, "namespace-only default clock")
	assert.Equal(t, wantNow, both.Now, "container-plus-namespace default clock")
	for _, rec := range nsOnly.NamespaceRecs {
		assert.Equal(t, wantNow, rec.MonitoringEndTime,
			"MonitoringEndTime must not depend on container plugin selection")
		assert.Equal(t, int64(1), rec.Expl.OOMCountSum)
		assert.True(t, rec.Expl.OOMBumpApplied)
	}
	assert.Equal(t, both.NamespaceRecs, nsOnly.NamespaceRecs,
		"namespace-only must equal container-plus-namespace output with default clock resolution")
}

func TestRecommend_NamespaceOnlyBusinessHoursOOM(t *testing.T) {
	cwd := t.TempDir()
	const ns = "kube-system"
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC) // Monday
	// api is present all day, so its container/day is retained under the
	// 09:00-17:00 schedule, but its OOM sample is at 20:00 with weight zero
	// and must not contribute. worker has only a zero-weight 20:00 sample, so
	// its whole container/day (including its OOM) must drop from BH.
	// Both helpers emit a header; keep only the first so the worker rows do
	// not surface as an unparseable mid-file header line.
	workerCSV := oomSingleHourContainerCSV(ns, "worker", "cluster-a", day, 20, 10)
	containerCSV := oomContainerCSV(ns, "api", "cluster-a", day, 20, 1) +
		strings.SplitN(workerCSV, "\n", 2)[1]
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_usage.csv"), []byte(containerCSV), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "ocp_ros_namespace_usage.csv"),
		[]byte(namespaceCSVForDay(ns, day)), 0o600))
	writeBusinessHoursYAML(t, cwd)

	config.ResetForTest()
	t.Cleanup(config.ResetForTest)
	t.Setenv("ROS_OOM_BASE_BUMP", "0.50")
	t.Setenv("ROS_OOM_MAX_BUMP", "2.0")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	t.Chdir(cwd)

	base := commonFlags{
		inputs:       []string{cwd},
		noUserConfig: true,
		now:          "2026-08-04T02:00:00Z",
		format:       "json",
	}
	nsOnlyFlags := base
	nsOnlyFlags.plugins = "namespace"
	bothFlags := base
	bothFlags.plugins = "container,namespace"

	nsOnly, err := computeRecommendations(nsOnlyFlags)
	require.NoError(t, err)
	both, err := computeRecommendations(bothFlags)
	require.NoError(t, err)

	require.NotEmpty(t, nsOnly.NamespaceRecs)
	require.NotEmpty(t, nsOnly.BHNamespaceRecs)
	assert.Equal(t, both.NamespaceRecs, nsOnly.NamespaceRecs)
	assert.Equal(t, both.BHNamespaceRecs, nsOnly.BHNamespaceRecs,
		"BH namespace-only must see the same OOM evidence as container-plus-namespace")

	allOOM := make(map[string]int64, len(both.Digests))
	for _, kd := range both.Digests {
		allOOM[kd.Key.Workload] = kd.Row.OOMCountSum
	}
	assert.Equal(t, map[string]int64{"api": 1, "worker": 10}, allOOM,
		"all-hours keeps both container/days and all their OOM samples")
	for _, rec := range nsOnly.NamespaceRecs {
		assert.Equal(t, int64(11), rec.Expl.OOMCountSum, "all-hours keeps both container/days")
	}

	// The container-plus-namespace run persists BH container digests. api is
	// retained by its in-hours samples but its 20:00 OOM has weight zero.
	require.Len(t, both.BHDigests, 1)
	assert.Equal(t, "api", both.BHDigests[0].Key.Workload)
	assert.Equal(t, int64(0), both.BHDigests[0].Row.OOMCountSum,
		"zero-weight off-hours OOM must be absent from the persisted BH digest")
	for _, rec := range nsOnly.BHNamespaceRecs {
		assert.Equal(t, int64(0), rec.Expl.OOMCountSum,
			"BH drops worker and excludes api's zero-weight off-hours OOM")
		assert.False(t, rec.Expl.OOMBumpApplied)
	}
}
