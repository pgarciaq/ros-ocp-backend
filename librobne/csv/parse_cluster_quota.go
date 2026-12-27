package csv

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// ClusterQuotaRow is one interval from a ClusterResourceQuota ROS CSV.
type ClusterQuotaRow struct {
	IntervalStart           time.Time
	IntervalEnd             time.Time
	ClusterQuotaName        string
	CPURequestHardMC        int64
	CPURequestUsedMC        quota.UsedValue
	CPULimitHardMC          int64
	CPULimitUsedMC          quota.UsedValue
	MemoryRequestHardBytes  int64
	MemoryRequestUsedBytes  quota.UsedValue
	MemoryLimitHardBytes    int64
	MemoryLimitUsedBytes    quota.UsedValue
	StorageRequestHardBytes int64
	StorageRequestUsedBytes quota.UsedValue
	PodsHard                int64
	PodsUsed                quota.UsedValue
	ObjectCountHard         int64
	ObjectCountUsed         quota.UsedValue
	UsedInput               quota.UsedInputMask
	Namespaces              string
}

// HasQuotaUsedInput reports whether any used column was present in the source
// CSV, independently of whether any particular value was observed.
func (r ClusterQuotaRow) HasQuotaUsedInput() bool {
	return r.UsedInput.Any()
}

// MissingClusterQuotaColumnsError lists required cluster-quota headers that were absent.
type MissingClusterQuotaColumnsError struct {
	Columns []string
}

func (e *MissingClusterQuotaColumnsError) Error() string {
	return fmt.Sprintf("not a cluster-quota CSV (missing columns: %s)", strings.Join(e.Columns, ", "))
}

type clusterQuotaColumnIndex struct {
	intervalStart, intervalEnd int
	clusterQuotaName           int
	cpuRequestHard             int
	cpuRequestUsed             int
	cpuLimitHard               int
	cpuLimitUsed               int
	memRequestHard             int
	memRequestUsed             int
	memLimitHard               int
	memLimitUsed               int
	storageRequestHard         int
	storageRequestUsed         int
	podsHard                   int
	podsUsed                   int
	objectCountHard            int
	objectCountUsed            int
	namespaces                 int
	usedInput                  quota.UsedInputMask
}

func newClusterQuotaColumnIndex() clusterQuotaColumnIndex {
	return clusterQuotaColumnIndex{
		intervalStart: -1, intervalEnd: -1, clusterQuotaName: -1,
		cpuRequestHard: -1, cpuRequestUsed: -1,
		cpuLimitHard: -1, cpuLimitUsed: -1,
		memRequestHard: -1, memRequestUsed: -1,
		memLimitHard: -1, memLimitUsed: -1,
		storageRequestHard: -1, storageRequestUsed: -1,
		podsHard: -1, podsUsed: -1,
		objectCountHard: -1, objectCountUsed: -1,
		namespaces: -1,
	}
}

func buildClusterQuotaColumnIndex(header []string) (clusterQuotaColumnIndex, error) {
	idx := newClusterQuotaColumnIndex()
	for i, col := range header {
		switch strings.TrimSpace(strings.ToLower(col)) {
		case "interval_start":
			idx.intervalStart = i
		case "interval_end":
			idx.intervalEnd = i
		case "cluster_quota_name", "cluster_resource_quota":
			idx.clusterQuotaName = i
		case "cpu_request_hard", "cpu_request_cluster_sum":
			idx.cpuRequestHard = i
		case "cpu_request_used", "cpu_request_cluster_used":
			idx.cpuRequestUsed = i
		case "cpu_limit_hard", "cpu_limit_cluster_sum":
			idx.cpuLimitHard = i
		case "cpu_limit_used", "cpu_limit_cluster_used":
			idx.cpuLimitUsed = i
		case "memory_request_hard", "memory_request_cluster_sum":
			idx.memRequestHard = i
		case "memory_request_used", "memory_request_cluster_used":
			idx.memRequestUsed = i
		case "memory_limit_hard", "memory_limit_cluster_sum":
			idx.memLimitHard = i
		case "memory_limit_used", "memory_limit_cluster_used":
			idx.memLimitUsed = i
		case "storage_request_hard":
			idx.storageRequestHard = i
		case "storage_request_used":
			idx.storageRequestUsed = i
		case "pods_hard":
			idx.podsHard = i
		case "pods_used":
			idx.podsUsed = i
		case "object_count_hard":
			idx.objectCountHard = i
		case "object_count_used":
			idx.objectCountUsed = i
		case "namespaces":
			idx.namespaces = i
		}
	}
	var missing []string
	if idx.intervalStart < 0 {
		missing = append(missing, "interval_start")
	}
	if idx.intervalEnd < 0 {
		missing = append(missing, "interval_end")
	}
	if idx.clusterQuotaName < 0 {
		missing = append(missing, "cluster_quota_name")
	}
	if len(missing) > 0 {
		return idx, &MissingClusterQuotaColumnsError{Columns: missing}
	}
	idx.usedInput = clusterUsedInputMask(idx)
	return idx, nil
}

// clusterUsedInputMask records used-column presence per resource, independent
// of whether the cell was empty or observed.
func clusterUsedInputMask(idx clusterQuotaColumnIndex) quota.UsedInputMask {
	var mask quota.UsedInputMask
	if idx.cpuRequestUsed >= 0 {
		mask = mask.With(quota.UsedInputCPURequest)
	}
	if idx.cpuLimitUsed >= 0 {
		mask = mask.With(quota.UsedInputCPULimit)
	}
	if idx.memRequestUsed >= 0 {
		mask = mask.With(quota.UsedInputMemoryRequest)
	}
	if idx.memLimitUsed >= 0 {
		mask = mask.With(quota.UsedInputMemoryLimit)
	}
	if idx.storageRequestUsed >= 0 {
		mask = mask.With(quota.UsedInputStorageRequest)
	}
	if idx.podsUsed >= 0 {
		mask = mask.With(quota.UsedInputPods)
	}
	if idx.objectCountUsed >= 0 {
		mask = mask.With(quota.UsedInputObjectCount)
	}
	return mask
}

// ForEachClusterQuota parses a ClusterResourceQuota CSV one record at a time
// without retaining the full file. Empty cluster quota names are dropped (not
// counted in skipped). Bad timestamps/numbers are skipped (counted in skipped).
// Structural CSV errors still fail. ctx is checked every 10_000 successfully
// parsed rows (same cadence as ForEachRow). A nil ctx is treated as Background.
//
// The operator must not import this package (ADR-0305).
func ForEachClusterQuota(ctx context.Context, r io.Reader, fn func(ClusterQuotaRow) error) (skipped int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reader := csv.NewReader(r)
	reader.ReuseRecord = true
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, nil
		}
		return 0, fmt.Errorf("reading header: %w", err)
	}
	idx, err := buildClusterQuotaColumnIndex(header)
	if err != nil {
		return 0, err
	}
	accepted := 0
	lineNum := 1
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return skipped, nil
		}
		if err != nil {
			return skipped, fmt.Errorf("reading line %d: %w", lineNum+1, err)
		}
		lineNum++
		row, parseErr := parseClusterQuotaRecord(record, idx)
		if parseErr != nil {
			skipped++
			continue
		}
		if row.ClusterQuotaName == "" {
			continue
		}
		if err := fn(row); err != nil {
			return skipped, err
		}
		accepted++
		if accepted%10000 == 0 {
			if err := ctx.Err(); err != nil {
				return skipped, err
			}
		}
	}
}

// ParseClusterQuotaRows reads a ClusterResourceQuota CSV. Empty names and
// unparseable numbers/timestamps are skipped (counted in skipped). CLI batch
// load uses this; processor ingest uses ForEachClusterQuota.
func ParseClusterQuotaRows(r io.Reader) (rows []ClusterQuotaRow, skipped int, err error) {
	rows = make([]ClusterQuotaRow, 0, 64)
	skipped, err = ForEachClusterQuota(context.Background(), r, func(row ClusterQuotaRow) error {
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	if len(rows) == 0 {
		return nil, skipped, nil
	}
	return rows, skipped, nil
}

func parseClusterQuotaRecord(record []string, idx clusterQuotaColumnIndex) (ClusterQuotaRow, error) {
	var row ClusterQuotaRow
	var err error
	row.IntervalStart, err = parseFlexibleTimestamp(cell(record, idx.intervalStart))
	if err != nil {
		return row, err
	}
	row.IntervalEnd, err = parseFlexibleTimestamp(cell(record, idx.intervalEnd))
	if err != nil {
		return row, err
	}
	row.ClusterQuotaName = cell(record, idx.clusterQuotaName)
	row.UsedInput = idx.usedInput
	if row.CPURequestHardMC, err = optionalCoreToMCErr(record, idx.cpuRequestHard); err != nil {
		return row, err
	}
	if row.CPURequestUsedMC, err = parseUsedCell(cell(record, idx.cpuRequestUsed), coreToMillicores); err != nil {
		return row, err
	}
	if row.CPULimitHardMC, err = optionalCoreToMCErr(record, idx.cpuLimitHard); err != nil {
		return row, err
	}
	if row.CPULimitUsedMC, err = parseUsedCell(cell(record, idx.cpuLimitUsed), coreToMillicores); err != nil {
		return row, err
	}
	if row.MemoryRequestHardBytes, err = optionalInt64Err(record, idx.memRequestHard); err != nil {
		return row, err
	}
	if row.MemoryRequestUsedBytes, err = parseUsedCell(cell(record, idx.memRequestUsed), parseInt64Field); err != nil {
		return row, err
	}
	if row.MemoryLimitHardBytes, err = optionalInt64Err(record, idx.memLimitHard); err != nil {
		return row, err
	}
	if row.MemoryLimitUsedBytes, err = parseUsedCell(cell(record, idx.memLimitUsed), parseInt64Field); err != nil {
		return row, err
	}
	if row.StorageRequestHardBytes, err = optionalInt64Err(record, idx.storageRequestHard); err != nil {
		return row, err
	}
	if row.StorageRequestUsedBytes, err = parseUsedCell(cell(record, idx.storageRequestUsed), parseInt64Field); err != nil {
		return row, err
	}
	if row.PodsHard, err = optionalInt64Err(record, idx.podsHard); err != nil {
		return row, err
	}
	if row.PodsUsed, err = parseUsedCell(cell(record, idx.podsUsed), parseInt64Field); err != nil {
		return row, err
	}
	if row.ObjectCountHard, err = optionalInt64Err(record, idx.objectCountHard); err != nil {
		return row, err
	}
	if row.ObjectCountUsed, err = parseUsedCell(cell(record, idx.objectCountUsed), parseInt64Field); err != nil {
		return row, err
	}
	row.Namespaces = cell(record, idx.namespaces)
	return row, nil
}

func optionalCoreToMCErr(record []string, i int) (int64, error) {
	s := cell(record, i)
	if s == "" {
		return 0, nil
	}
	return coreToMillicores(s)
}

func optionalInt64Err(record []string, i int) (int64, error) {
	s := cell(record, i)
	if s == "" {
		return 0, nil
	}
	return parseInt64Field(s)
}
