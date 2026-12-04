package ingestion

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func vmGPUDeviceCSVHeader() string {
	return CanonicalVMGPUDeviceCSVHeader()
}

func TestParseVMGPUDeviceCSV_ValidRows(t *testing.T) {
	csv := vmGPUDeviceCSVHeader() + `
2026-05-01T12:00:00Z,ml-ns,train-vm,gpu-aaa,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7
`
	rows, err := ParseVMGPUDeviceCSVRows(strings.NewReader(csv))
	require.NoError(t, err)
	require.Len(t, rows, 1)

	row := rows[0]
	assert.Equal(t, "train-vm", row.VMName)
	assert.Equal(t, "ml-ns", row.Namespace)
	assert.Equal(t, "gpu-aaa", row.GPUUUID)
	assert.Equal(t, "A100", row.GPUModel)
	assert.InDelta(t, 0.10, row.UtilizationAvg, 0.001)
	assert.InDelta(t, 0.25, row.UtilizationMax, 0.001)
	assert.InDelta(t, 1024, row.FBUsedAvgMiB, 0.001)
	assert.Equal(t, "1g.5gb", row.MIGProfile)
	assert.Equal(t, int32(7), row.MaxSlices)
	assert.Equal(t, 2026, row.IntervalStart.Year())
}

func TestParseVMGPUDeviceCSV_EmptyFile(t *testing.T) {
	rows, err := ParseVMGPUDeviceCSVRows(strings.NewReader(""))
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestParseVMGPUDeviceCSV_HeaderOnly(t *testing.T) {
	csv := vmGPUDeviceCSVHeader() + "\n"
	rows, err := ParseVMGPUDeviceCSVRows(strings.NewReader(csv))
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestParseVMGPUDeviceCSV_MalformedRow(t *testing.T) {
	csv := vmGPUDeviceCSVHeader() + `
not-a-timestamp,ns,bad-vm,gpu-1,,bad-util,,,,,,,,
2026-05-01T12:00:00Z,prod,good-vm,gpu-2,H100,0.05,0.10,512,1024,,,,,
`
	rows, err := ParseVMGPUDeviceCSVRows(strings.NewReader(csv))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "good-vm", rows[0].VMName)
}

func TestParseVMGPUDeviceCSV_MissingColumns(t *testing.T) {
	csv := `interval_start,namespace,vm_name,gpu_uuid
2026-05-01T12:00:00Z,ns,vm1,gpu-1
`
	_, err := ParseVMGPUDeviceCSVRows(strings.NewReader(csv))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing columns")
}

func TestForEachVMGPUDeviceCSVRow_DoesNotMaterializeFullSlice(t *testing.T) {
	csv := vmGPUDeviceCSVHeader() + `
2026-05-01T12:00:00Z,ns,vm-a,gpu-1,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7
2026-05-01T12:15:00Z,ns,vm-a,gpu-1,A100,0.11,0.26,1024,2048,0.05,0.02,0.03,1g.5gb,7
`
	seen := 0
	count, err := forEachVMGPUDeviceCSVRow(context.Background(), strings.NewReader(csv), func(row VMGPUDeviceRow) error {
		seen++
		assert.Equal(t, "vm-a", row.VMName)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 2, count)
	assert.Equal(t, 2, seen)
}

// #1086: #999 made a VM usage CSV whose rows were all rejected an error, but
// the GPU-device companion still completed quietly. A format drift that makes
// every row unreadable discarded the file while the GPU digests were computed
// from nothing — an idle cluster and a discarded file looked the same.
func TestParseVMGPUDeviceCSV_AllRowsRejectedIsAnError(t *testing.T) {
	csv := vmGPUDeviceCSVHeader() + `
not-a-timestamp,ml-ns,train-vm,gpu-aaa,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7
2026-05-01T12:00:00Z,ml-ns,train-vm,,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7
`
	rows, err := ParseVMGPUDeviceCSVRows(strings.NewReader(csv))
	require.Error(t, err, "a companion file whose every row was rejected must fail, not report an empty result")
	assert.Empty(t, rows)
	assert.Contains(t, err.Error(), "parsed 0 rows")
	assert.Contains(t, err.Error(), "every one of 2 row(s) was rejected")
	// The detail must name the FIRST rejection (an unreadable timestamp on
	// line 2), not a later one (the missing gpu_uuid on line 3): it exists to
	// point at the producer's actual breakage in the file.
	assert.Contains(t, err.Error(), "line 2")
	assert.Contains(t, err.Error(), "unrecognized timestamp format")
	assert.NotContains(t, err.Error(), "gpu_uuid")
}

// The guard sits in the choke point every ingest path routes through
// (IngestVMGPUDeviceCSV and VMDigestBatch.AddFile), so a fully-rejected file
// fails there instead of buffering an empty companion that Flush then persists
// nothing from.
func TestVMDigestBatchAddFile_AllRejectedGPUCompanionFails(t *testing.T) {
	b := &VMDigestBatch{orgID: "1234567", clusterUUID: "test-cluster"}
	csv := vmGPUDeviceCSVHeader() + `
not-a-timestamp,ml-ns,train-vm,gpu-aaa,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7
not-a-timestamp-either,ml-ns,train-vm,gpu-bbb,A100,0.10,0.25,1024,2048,0.05,0.02,0.03,1g.5gb,7
`
	kind, companion, err := b.AddFile(context.Background(), strings.NewReader(csv))
	require.Error(t, err, "the file must fail, not be buffered as an empty companion")
	assert.Empty(t, kind)
	assert.Nil(t, companion)
	assert.Empty(t, b.companionFiles, "a fully-rejected companion must not be queued for Flush")
	assert.Contains(t, err.Error(), "parsed 0 rows")

	// A header-only companion is still a no-op, not an error (#999's rule).
	kind, companion, err = b.AddFile(context.Background(), strings.NewReader(vmGPUDeviceCSVHeader()+"\n"))
	require.NoError(t, err)
	assert.Equal(t, "vm-gpu", kind)
	assert.NotNil(t, companion)
}
