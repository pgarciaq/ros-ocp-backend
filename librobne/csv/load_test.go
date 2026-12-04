package csv

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_TarGzStripsDotSlash(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "pkg.tar.gz")
	writeGzipTar(t, tarPath, map[string]string{
		"./ocp_ros_usage.csv": niseHeader() + "\n" +
			niseRow("app", "api", "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "0.1", "0.05") + "\n",
		"./ocp_pod_usage.csv": "report_period_start,namespace\n2026-08-01,app\n",
	})
	got, err := Load(tarPath)
	require.NoError(t, err)
	require.Len(t, got.Rows, 1)
	assert.Equal(t, []string{"ocp_ros_usage.csv"}, got.Files)
	assert.Equal(t, []string{"ocp_pod_usage.csv"}, got.CostOnlySkipped)
}

func TestLoad_CostOnlyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_pod_usage.csv")
	require.NoError(t, os.WriteFile(path, []byte("interval_start,namespace\n"), 0o600))
	_, err := Load(path)
	var cost *ErrCostOnlyInput
	require.ErrorAs(t, err, &cost)
}

func TestLoad_DirectorySkipsCostOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_pod_usage.csv"), []byte("x\n"), 0o600))
	body := niseHeader() + "\n" +
		niseRow("app", "api", "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "0.1", "0.05") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_usage.csv"), []byte(body), 0o600))
	got, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, got.Rows, 1)
}

func TestLoad_DirectoryBrokenContainerCSVFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_usage.csv"), []byte("interval_start,namespace\n2026-08-01,app\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_namespace_usage.csv"), []byte(namespaceCSV()), 0o600))
	_, err := Load(dir)
	require.Error(t, err)
	var miss *MissingROSColumnsError
	require.ErrorAs(t, err, &miss)
}

func TestLoad_TarGzBrokenContainerCSVFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "pkg.tar.gz")
	writeGzipTar(t, tarPath, map[string]string{
		"./ocp_ros_usage.csv":           "interval_start,namespace\n2026-08-01,app\n",
		"./ocp_ros_namespace_usage.csv": namespaceCSV(),
	})
	_, err := Load(tarPath)
	require.Error(t, err)
	var miss *MissingROSColumnsError
	require.ErrorAs(t, err, &miss)
}

func TestLoad_DirectoryUnknownCSVStillLoadsROS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := niseHeader() + "\n" +
		niseRow("app", "api", "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "0.1", "0.05") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_usage.csv"), []byte(body), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_vm_usage.csv"), []byte("interval_start,vm_name\n"), 0o600))
	got, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, got.Rows, 1)
}

func TestLoad_NamespaceOnlyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(path, []byte(namespaceCSV()), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	require.Len(t, got.NamespaceRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_ros_namespace_usage.csv"}, got.Files)
	assert.Equal(t, "kube-system", got.NamespaceRows[0].Namespace)
}

func TestLoad_DirectoryLoadsNamespaceAndContainer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := niseHeader() + "\n" +
		niseRow("app", "api", "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "0.1", "0.05") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_usage.csv"), []byte(body), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_namespace_usage.csv"), []byte(namespaceCSV()), 0o600))
	got, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, got.Rows, 1)
	require.Len(t, got.NamespaceRows, 1)
	assert.ElementsMatch(t, []string{"ocp_ros_usage.csv", "ocp_ros_namespace_usage.csv"}, got.Files)
}

func TestLoad_TarGzNamespace(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "pkg.tar.gz")
	writeGzipTar(t, tarPath, map[string]string{
		"./ocp_ros_namespace_usage.csv": namespaceCSV(),
		"./ocp_pod_usage.csv":           "report_period_start,namespace\n2026-08-01,app\n",
	})
	got, err := Load(tarPath)
	require.NoError(t, err)
	require.Len(t, got.NamespaceRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_ros_namespace_usage.csv"}, got.Files)
	assert.Equal(t, []string{"ocp_pod_usage.csv"}, got.CostOnlySkipped)
}

func TestLoad_StorageOnlyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_storage_usage.csv")
	require.NoError(t, os.WriteFile(path, []byte(storageCSV()), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	require.Len(t, got.PVCRows, 1)
	assert.Empty(t, got.Rows)
	assert.Empty(t, got.NamespaceRows)
	assert.Equal(t, []string{"ocp_storage_usage.csv"}, got.Files)
	assert.Equal(t, "data-pvc", got.PVCRows[0].PersistentVolumeClaim)
}

func TestLoad_DirectoryLoadsStorageAndContainer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := niseHeader() + "\n" +
		niseRow("app", "api", "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "0.1", "0.05") + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_usage.csv"), []byte(body), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_storage_usage.csv"), []byte(storageCSV()), 0o600))
	got, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, got.Rows, 1)
	require.Len(t, got.PVCRows, 1)
}

func TestLoad_CmOpenShiftStorageIsNotCostOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cm-openshift-storage-usage-202606.4.csv")
	require.NoError(t, os.WriteFile(path, []byte(storageCSV()), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	require.Len(t, got.PVCRows, 1)
}

func TestLoad_NamespaceAllRowsUnparseable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := strings.Join([]string{
		"interval_start,interval_end,namespace,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg",
		"bad-date,2026-03-20 01:00:00 +0000 UTC,ns1,0.500,0.250,1073741824,536870912",
	}, "\n")
	path := filepath.Join(dir, "ocp_ros_namespace_usage.csv")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	_, err := Load(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unparseable")
}

func TestLoad_VMUsageOnlyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_ros_vm_usage.csv")
	body := vmUsageHeader() + "\n" +
		"2026-05-01T12:00:00Z,2026-05-01T12:15:00Z,web-vm,production,worker-1,linux,1500,2000,4000,1048576,2097152,,107374182400,,,,,,\n"
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	require.Len(t, got.VMRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_ros_vm_usage.csv"}, got.Files)
	assert.Equal(t, "web-vm", got.VMRows[0].VMName)
}

func TestLoad_DirectoryLoadsVMAndCompanions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	usage := vmUsageHeader() + "\n" +
		"2026-05-01T12:00:00Z,2026-05-01T12:15:00Z,web-vm,production,worker-1,linux,1500,2000,4000,1048576,2097152,,107374182400,,,,,,\n"
	pvcBody := "interval_start,vm_name,namespace,pvc_name,disk_capacity_bytes,volume_mode\n" +
		"2026-05-01T12:00:00Z,web-vm,production,data-pvc,10737418240,Filesystem\n"
	gpuBody := "interval_start,namespace,vm_name,gpu_uuid,gpu_model,utilization_avg,utilization_max,fb_used_avg_mib,fb_used_max_mib,sm_active_avg,tensor_active_avg,dram_active_avg,mig_profile,max_slices\n" +
		"2026-05-01T12:00:00Z,production,web-vm,GPU-1,A100,0.4,0.8,1000,2000,0.3,0.2,0.1,,7\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_vm_usage.csv"), []byte(usage), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_vm_pvc.csv"), []byte(pvcBody), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_vm_gpu_device.csv"), []byte(gpuBody), 0o600))
	got, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, got.VMRows, 1)
	require.Len(t, got.VMPVCRows, 1)
	require.Len(t, got.VMGPURows, 1)
}

func TestLoad_MalformedCompanionSkipped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	usage := vmUsageHeader() + "\n" +
		"2026-05-01T12:00:00Z,2026-05-01T12:15:00Z,web-vm,production,worker-1,linux,1500,2000,4000,1048576,2097152,,107374182400,,,,,,\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_vm_usage.csv"), []byte(usage), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ocp_ros_vm_pvc.csv"), []byte("interval_start,vm_name\n"), 0o600))
	got, err := Load(dir)
	require.NoError(t, err)
	require.Len(t, got.VMRows, 1)
	assert.Empty(t, got.VMPVCRows)
}

func TestLoad_ClusterQuotaOnlyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_ros_cluster_quota.csv")
	require.NoError(t, os.WriteFile(path, []byte(clusterQuotaCSV()), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	require.Len(t, got.ClusterQuotaRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_ros_cluster_quota.csv"}, got.Files)
	assert.Equal(t, "team-a", got.ClusterQuotaRows[0].ClusterQuotaName)
}

func TestLoad_TarGzClusterQuota(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "pkg.tar.gz")
	writeGzipTar(t, tarPath, map[string]string{
		"./ocp_ros_cluster_quota.csv": clusterQuotaCSV(),
		"./ocp_pod_usage.csv":         "report_period_start,namespace\n2026-08-01,app\n",
	})
	got, err := Load(tarPath)
	require.NoError(t, err)
	require.Len(t, got.ClusterQuotaRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_ros_cluster_quota.csv"}, got.Files)
	assert.Equal(t, []string{"ocp_pod_usage.csv"}, got.CostOnlySkipped)
}

func TestLoad_SnapshotHeaderOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_snapshot_inventory.csv")
	require.NoError(t, os.WriteFile(path, []byte("namespace,snapshot_name,creation_timestamp\n"), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	assert.Empty(t, got.SnapshotRows)
	assert.Equal(t, []string{"ocp_snapshot_inventory.csv"}, got.Files)
}

func TestLoad_SnapshotOnlyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_snapshot_inventory.csv")
	require.NoError(t, os.WriteFile(path, []byte(snapshotInventoryCSV()), 0o600))
	got, err := Load(path)
	require.NoError(t, err)
	require.Len(t, got.SnapshotRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_snapshot_inventory.csv"}, got.Files)
	assert.Equal(t, "snap-a", got.SnapshotRows[0].SnapshotName)
}

func TestLoad_TarGzSnapshot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tarPath := filepath.Join(dir, "pkg.tar.gz")
	writeGzipTar(t, tarPath, map[string]string{
		"./ocp_snapshot_inventory.csv": snapshotInventoryCSV(),
		"./ocp_pod_usage.csv":          "report_period_start,namespace\n2026-08-01,app\n",
	})
	got, err := Load(tarPath)
	require.NoError(t, err)
	require.Len(t, got.SnapshotRows, 1)
	assert.Empty(t, got.Rows)
	assert.Equal(t, []string{"ocp_snapshot_inventory.csv"}, got.Files)
}

func TestLoad_CostOCPVMUsageIsNotROS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ocp_vm_usage.csv")
	require.NoError(t, os.WriteFile(path, []byte("interval_start,vm_name\n"), 0o600))
	_, err := Load(path)
	require.Error(t, err)
	assert.NotErrorIs(t, err, nil)
	var miss *MissingROSColumnsError
	require.ErrorAs(t, err, &miss)
}

func TestLoad_AllRowsUnparseable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := niseHeader() + "\n" +
		niseRow("app", "api", "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "not-a-number", "0.05") + "\n"
	path := filepath.Join(dir, "ocp_ros_usage.csv")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	_, err := Load(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unparseable")
}

func writeGzipTar(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path) //nolint:gosec // G304: test temp path
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	gz := gzip.NewWriter(f)
	defer func() { _ = gz.Close() }()
	tw := tar.NewWriter(gz)
	defer func() { _ = tw.Close() }()
	for name, body := range files {
		hdr := &tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))}
		require.NoError(t, tw.WriteHeader(hdr))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
}

func namespaceCSV() string {
	return strings.Join([]string{
		"interval_start,interval_end,namespace,cpu_request_namespace_sum,cpu_usage_namespace_avg,memory_request_namespace_sum,memory_usage_namespace_avg",
		"2026-03-20 00:00:00 +0000 UTC,2026-03-20 01:00:00 +0000 UTC,kube-system,0.500,0.250,1073741824,536870912",
	}, "\n")
}

func clusterQuotaCSV() string {
	return strings.Join([]string{
		"report_period_start,report_period_end,interval_start,interval_end,cluster_quota_name,cpu_request_hard,cpu_request_used,cpu_limit_hard,cpu_limit_used,memory_request_hard,memory_request_used,memory_limit_hard,memory_limit_used,storage_request_hard,storage_request_used,pods_hard,pods_used,object_count_hard,object_count_used,namespaces",
		"2020-11-01 00:00:00 +0000 UTC,2020-12-01 00:00:00 +0000 UTC,2026-08-01 18:00:00 +0000 UTC,2026-08-01 18:59:59 +0000 UTC,team-a,10.000000,3.000000,20.000000,5.000000,1073741824.000000,536870912.000000,2147483648.000000,1073741824.000000,,,,,,,",
	}, "\n")
}

func snapshotInventoryCSV() string {
	return strings.Join([]string{
		"namespace,snapshot_name,creation_timestamp,source_pvc_name,restore_size_bytes,source_pvc_exists,restored_pvc_count",
		"app,snap-a,2026-07-01T00:00:00Z,data-pvc,1073741824,true,0",
	}, "\n")
}

func storageCSV() string {
	return strings.Join([]string{
		"interval_start,interval_end,namespace,pod,persistentvolumeclaim,persistentvolume,storageclass,persistentvolumeclaim_capacity_bytes,persistentvolumeclaim_usage_byte_seconds",
		"2026-05-01 00:00:00+00:00,2026-05-01 01:00:00+00:00,production,app-pod-1,data-pvc,pv-data,gp3,10737418240,18000000000000",
	}, "\n")
}

// #974: a directory of payloads is one input, not an empty one.
const (
	loadTestClusterA = "11111111-1111-1111-1111-111111111111"
	loadTestClusterB = "22222222-2222-2222-2222-222222222222"
)

func clusterContainerCSV(clusterID string, workloads ...string) string {
	var b strings.Builder
	b.WriteString(niseHeader())
	b.WriteString(",cluster_id\n")
	for _, wl := range workloads {
		b.WriteString(niseRow("app", wl, "2026-08-01 00:00:00 +0000 UTC", "2026-08-01 01:00:00 +0000 UTC", "0.1", "0.05"))
		b.WriteByte(',')
		b.WriteString(clusterID)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestLoad_DirectoryMergesTarballPayloads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeGzipTar(t, filepath.Join(dir, "202608.tar.gz"), map[string]string{
		"ros-openshift-container-202608.csv": clusterContainerCSV(loadTestClusterA, "api"),
	})
	writeGzipTar(t, filepath.Join(dir, "202609.tgz"), map[string]string{
		"ros-openshift-container-202609.csv": clusterContainerCSV(loadTestClusterA, "api", "web"),
	})

	got, err := Load(dir)
	require.NoError(t, err, "per-month payloads are a legitimate directory; they must load, not read as no ROS CSV")
	assert.Len(t, got.Rows, 3)
	assert.Equal(t, []string{loadTestClusterA}, UniqueClusterIDs(got.Rows))
	assert.ElementsMatch(t,
		[]string{"ros-openshift-container-202608.csv", "ros-openshift-container-202609.csv"}, got.Files)
}

func TestLoad_DirectoryPayloadAndExtractedCSVIsAmbiguous(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeGzipTar(t, filepath.Join(dir, "payload.tar.gz"), map[string]string{
		"ros-openshift-container-202608.csv": clusterContainerCSV(loadTestClusterB, "api"),
	})
	// The same rows, already extracted. Loading both counts them twice.
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ros-openshift-container-202608.csv"),
		[]byte(clusterContainerCSV(loadTestClusterA, "api")), 0o600))

	_, err := Load(dir)
	var amb *ErrAmbiguousInput
	require.ErrorAs(t, err, &amb)
	assert.Equal(t, []string{"payload.tar.gz"}, amb.Payloads)
	assert.Equal(t, []string{"ros-openshift-container-202608.csv"}, amb.CSVs)
	assert.Contains(t, err.Error(), "payload.tar.gz")
	assert.Contains(t, err.Error(), "ros-openshift-container-202608.csv")
	assert.Contains(t, err.Error(), "twice", "the message must say why the directory cannot be read")
}

func TestLoad_DirectoryPayloadWithCostOnlyCSVIsNotAmbiguous(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeGzipTar(t, filepath.Join(dir, "payload.tar.gz"), map[string]string{
		"ros-openshift-container-202608.csv": clusterContainerCSV(loadTestClusterA, "api"),
	})
	// Cost-only CSVs never load ROS rows, so they cannot double anything.
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ocp_pod_usage.csv"), []byte("interval_start,namespace\n"), 0o600))

	got, err := Load(dir)
	require.NoError(t, err)
	assert.Len(t, got.Rows, 1)
	assert.Equal(t, []string{"ocp_pod_usage.csv"}, got.CostOnlySkipped)
}

func TestLoad_DirectoryNoROSInputNamesSkippedCompanion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A VM-PVC companion with unusable headers is skippable by contract; the
	// resulting "no ROS CSV found" must not read as if nothing was considered.
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "ocp_ros_vm_pvc_usage.csv"), []byte("interval_start,vm_name\n"), 0o600))

	_, err := Load(dir)
	require.ErrorIs(t, err, ErrNoROSFiles)
	assert.Contains(t, err.Error(), "ocp_ros_vm_pvc_usage.csv")
	assert.Contains(t, err.Error(), "skipped")
}

func TestLoad_DirectoryNoROSInputNamesEmptyPayload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeGzipTar(t, filepath.Join(dir, "empty.tar.gz"), map[string]string{
		"README.txt": "no csv here\n",
	})

	_, err := Load(dir)
	require.ErrorIs(t, err, ErrNoROSFiles)
	assert.Contains(t, err.Error(), "empty.tar.gz")
}

func TestLoad_DirectoryNamesCorruptPayload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// A payload that is not gzip must be named; with several payloads the
	// failure otherwise cannot be traced to a file.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "broken.tar.gz"), []byte("not a gzip stream"), 0o600))

	_, err := Load(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "broken.tar.gz")
	assert.Contains(t, err.Error(), "gzip")
}

func TestLoad_DirectoryNamesSkippedSubdirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// The loader is one level deep: data inside a subdirectory is not read.
	// Saying so beats "no ROS CSV found" when everything sits in extracted/.
	sub := filepath.Join(dir, "extracted")
	require.NoError(t, os.MkdirAll(sub, 0o700))
	require.NoError(t, os.WriteFile(
		filepath.Join(sub, "ocp_ros_usage.csv"),
		[]byte(clusterContainerCSV(loadTestClusterA, "api")), 0o600))

	_, err := Load(dir)
	require.ErrorIs(t, err, ErrNoROSFiles)
	assert.Contains(t, err.Error(), "extracted (subdirectory; pass it directly)")
}

// #1086: the CLI's all-rows-unparseable guard covered usage, namespace,
// storage, cluster-quota, snapshot and friends but skipped the two VM
// companions, so a fully-rejected gpu-device or pvc file loaded as zero rows
// and the run continued against nothing. Same rule as the other kinds now.
func TestLoad_VMPVCAllRowsUnparseable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := "interval_start,vm_name,namespace,pvc_name,disk_capacity_bytes,volume_mode\n" +
		"bad-date,db-vm-01,vm-ns,data-pvc,107374182400,Filesystem\n" +
		"also-bad,db-vm-01,vm-ns,logs-pvc,53687091200,Filesystem\n"
	path := filepath.Join(dir, "ros-openshift-vm-pvc-20260501.csv")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	_, err := Load(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "all 2 data rows were unparseable")
}

func TestLoad_VMGPUAllRowsUnparseable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := CanonicalVMGPUDeviceCSVHeader() + "\n" +
		"bad-date,ml-ns,train-vm,gpu-aaa,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7\n"
	path := filepath.Join(dir, "ros-openshift-vm-gpu-device-20260501.csv")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	_, err := Load(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "all 1 data rows were unparseable")
}

// A header-only companion is still a no-op, not the unparseable error.
func TestLoad_VMCompanionHeaderOnlyIsNotAnError(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"ros-openshift-vm-pvc-20260501.csv":        CanonicalVMPVCCSVHeader() + "\n",
		"ros-openshift-vm-gpu-device-20260501.csv": CanonicalVMGPUDeviceCSVHeader() + "\n",
	} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		got, err := Load(path)
		require.NoError(t, err, name)
		assert.Empty(t, got.VMPVCRows, name)
		assert.Empty(t, got.VMGPURows, name)
	}
}
