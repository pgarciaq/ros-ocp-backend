package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #974 acceptance: a directory of payloads must reach the same guards as a
// directory of CSVs — merged when they share a cluster, named when they do not.

const (
	testDirClusterA = "11111111-1111-1111-1111-111111111111"
	testDirClusterB = "22222222-2222-2222-2222-222222222222"

	testContainerHeader = "interval_start,interval_end,namespace,workload,workload_type,container_name,pod,cluster_id," +
		"cpu_request_container_avg,cpu_usage_container_avg,memory_request_container_avg,memory_usage_container_avg\n"
)

func testContainerRow(clusterID, workload string) string {
	return "2026-08-01 00:00:00 +0000 UTC,2026-08-01 01:00:00 +0000 UTC,app," + workload + ",deployment," +
		workload + "," + workload + "-0," + clusterID + ",0.1,0.05,104857600,52428800\n"
}

func testContainerCSV(clusterID string, workloads ...string) string {
	var b strings.Builder
	b.WriteString(testContainerHeader)
	for _, wl := range workloads {
		b.WriteString(testContainerRow(clusterID, wl))
	}
	return b.String()
}

func writePayload(t *testing.T, path, member, body string) {
	t.Helper()
	f, err := os.Create(path) //nolint:gosec // G304: test temp path
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	gz := gzip.NewWriter(f)
	defer func() { _ = gz.Close() }()
	tw := tar.NewWriter(gz)
	defer func() { _ = tw.Close() }()
	hdr := &tar.Header{Name: member, Mode: 0o600, Size: int64(len(body))}
	require.NoError(t, tw.WriteHeader(hdr))
	_, err = tw.Write([]byte(body))
	require.NoError(t, err)
}

// captureValidateOutput isolates user config and stdout exactly as the other
// validate tests do, since runValidate writes its report to os.Stdout.
func captureValidateOutput(t *testing.T, dir string) (string, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()+"/xdg-missing")
	t.Setenv("ROBNE_NO_USER_CONFIG", "1")
	var out bytes.Buffer
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	err := runValidate(commonFlags{inputs: []string{dir}, noUserConfig: true, plugins: "container"})
	_ = w.Close()
	os.Stdout = oldStdout
	_, _ = out.ReadFrom(r)
	return out.String(), err
}

func TestValidate_DirectoryOfPerMonthPayloadsMerges(t *testing.T) {
	dir := t.TempDir()
	writePayload(t, filepath.Join(dir, "202608.tar.gz"), "ros-openshift-container-202608.csv",
		testContainerCSV(testDirClusterA, "api"))
	writePayload(t, filepath.Join(dir, "202609.tgz"), "ros-openshift-container-202609.csv",
		testContainerCSV(testDirClusterA, "api", "web"))

	out, err := captureValidateOutput(t, dir)
	require.NoError(t, err, "per-month payloads of one cluster are one input")
	assert.Contains(t, out, "files: 2")
	assert.Contains(t, out, "rows: 3")
	assert.Contains(t, out, "ros-openshift-container-202608.csv")
	assert.Contains(t, out, "ros-openshift-container-202609.csv")
}

func TestValidate_DirectoryOfPerClusterPayloadsNamesBothClusters(t *testing.T) {
	dir := t.TempDir()
	writePayload(t, filepath.Join(dir, "cluster-a.tar.gz"), "ros-openshift-container-202608.csv",
		testContainerCSV(testDirClusterA, "api"))
	writePayload(t, filepath.Join(dir, "cluster-b.tar.gz"), "ros-openshift-container-202608.csv",
		testContainerCSV(testDirClusterB, "api"))

	out, err := captureValidateOutput(t, dir)
	require.Error(t, err, "two clusters in one directory must not load silently")
	assert.Contains(t, err.Error(), "phase 1 supports one cluster per input")
	assert.Contains(t, err.Error(), testDirClusterA)
	assert.Contains(t, err.Error(), testDirClusterB)
	assert.Empty(t, out, "a rejected input must not print a partial report")
}

func TestValidate_DirectoryPayloadPlusExtractedCSVIsRejected(t *testing.T) {
	dir := t.TempDir()
	writePayload(t, filepath.Join(dir, "payload.tar.gz"), "ros-openshift-container-202608.csv",
		testContainerCSV(testDirClusterA, "api"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ros-openshift-container-202608.csv"),
		[]byte(testContainerCSV(testDirClusterA, "api")), 0o600))

	_, err := captureValidateOutput(t, dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "payload.tar.gz")
	assert.Contains(t, err.Error(), "ros-openshift-container-202608.csv")
}
