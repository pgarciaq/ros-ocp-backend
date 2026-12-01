package ingestion

import (
	"context"
	"fmt"
	"io"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	libcsv "github.com/redhatinsights/ros-ocp-backend/librobne/csv"
)

// CanonicalVMUsageCSVHeader returns the comma-separated base column header for ros-openshift-vm-usage CSV.
// Optional columns (restart_count, GPU metrics, network metrics) may be appended by newer operators.
func CanonicalVMUsageCSVHeader() string {
	return libcsv.CanonicalVMUsageCSVHeader()
}

// forEachVMCSVRow parses VM usage CSV rows one at a time without retaining a full-slice copy.
// A file whose rows were all rejected is an error, not a silent no-op: the
// pre-#999 parser skipped every operator-formatted row and still completed the
// file, so VM recommendations were computed from nothing.
func forEachVMCSVRow(ctx context.Context, r io.Reader, fn func(VMRow) error) (int, error) {
	count := 0
	scan, err := libcsv.ScanVM(ctx, r, func(row libcsv.VMRow) error {
		if err := fn(row); err != nil {
			return err
		}
		count++
		return nil
	})
	if scan.Skipped > 0 {
		metrics.IncCSVRowsSkipped("vm", scan.Skipped)
		logging.GetLogger().Warnf("ParseVMCSVRows: skipped %d malformed or invalid rows", scan.Skipped)
	}
	if err != nil {
		return count, err
	}
	if count == 0 && scan.Skipped > 0 {
		return 0, fmt.Errorf("VM CSV parsed 0 rows: every one of %d row(s) was rejected (first rejection: %v)",
			scan.Skipped, scan.FirstSkip)
	}
	return count, nil
}

// ParseVMCSVRows parses ros-openshift-vm-usage CSV content into VMRow values.
// Processor ingest uses forEachVMCSVRow; this collector is for tests and callers
// that still want a slice.
func ParseVMCSVRows(r io.Reader) ([]VMRow, error) {
	var rows []VMRow
	_, err := forEachVMCSVRow(context.Background(), r, func(row VMRow) error {
		rows = append(rows, row)
		return nil
	})
	return rows, err
}
