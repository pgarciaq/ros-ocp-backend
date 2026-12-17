package api

import (
	"context"
	"encoding/csv"
	"io"
	"strconv"

	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
)

// Grouped list exports (#1222).
//
// A grouped branch answers one row per group, so its columns are the group's,
// not the flat list's: the aggregate carries `count`, which no flat row has, and
// a cluster savings total written into a per-node column (total_node_savings_*)
// would label a cluster sum as a node value. The four routes that already
// stream CSV reuse their flat writer because their grouped rows *are* the flat
// row type; these are the branches whose row type is group-shaped.
//
// Every branch that today ends in c.JSON on a grouped result calls
// streamGroupedCSV, including its early empty returns: an empty grouped result
// is a header-only CSV, never a JSON body with the wrong content type.

// streamGroupedCSV answers a grouped CSV request with one row per group.
func streamGroupedCSV[T any](c echo.Context, filename string, rows []T, gen func(context.Context, io.Writer, []T) error) error {
	return streamCSV(c, csvFilename(filename), func(ctx context.Context, w io.Writer) error {
		return gen(ctx, w, rows)
	})
}

// moneyParts renders an optional amount as the CSV value/units pair the list
// exports use; an absent amount is two empty cells, not a zero.
func moneyParts(amount *money.MoneyAmount) (string, string) {
	if amount == nil {
		return "", ""
	}
	return amount.Value, amount.Units
}

var gpuTSGroupedCSVHeader = []string{
	"cluster_uuid", "count",
	"estimated_monthly_savings_value", "estimated_monthly_savings_units",
}

func generateGPUTSGroupedCSV(_ context.Context, w io.Writer, data []gpuTSGroupedRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(gpuTSGroupedCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		savingsVal, savingsUnits := moneyParts(r.EstimatedMonthlySavings)
		if err := writer.Write(sanitizeCSVRow([]string{
			r.ClusterUUID, strconv.Itoa(r.Count), savingsVal, savingsUnits,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

// gpuMIGGroupedCSVHeader carries both group columns: a request groups by one of
// cluster or namespace/project, and the unfilled column stays empty, the way the
// PVC and snapshot grouped exports carry cluster_uuid and namespace together.
var gpuMIGGroupedCSVHeader = []string{"cluster_uuid", "namespace", "count"}

func generateGPUMIGGroupedCSV(_ context.Context, w io.Writer, data []gpuMIGGroupedRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(gpuMIGGroupedCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		if err := writer.Write(sanitizeCSVRow([]string{
			r.ClusterUUID, r.Namespace, strconv.Itoa(r.Count),
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

var nodeUtilGroupedCSVHeader = []string{
	"cluster_uuid", "count",
	"estimated_monthly_savings_value", "estimated_monthly_savings_units",
}

func generateNodeUtilGroupedCSV(_ context.Context, w io.Writer, data []nodeUtilGroupedRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(nodeUtilGroupedCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		savingsVal, savingsUnits := moneyParts(r.EstimatedMonthlySavings)
		if err := writer.Write(sanitizeCSVRow([]string{
			r.ClusterUUID, strconv.Itoa(r.Count), savingsVal, savingsUnits,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

var vmGroupedCSVHeader = []string{
	"cluster_uuid", "cluster_alias", "namespace", "count",
	"estimated_monthly_savings_value", "estimated_monthly_savings_units",
}

func generateVMGroupedCSV(_ context.Context, w io.Writer, data []vmGroupedRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(vmGroupedCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		savingsVal, savingsUnits := moneyParts(r.EstimatedMonthlySavings)
		if err := writer.Write(sanitizeCSVRow([]string{
			r.ClusterUUID, r.ClusterAlias, r.Namespace, strconv.Itoa(r.Count),
			savingsVal, savingsUnits,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

var hcpGroupedCSVHeader = []string{
	"hosted_cluster_id", "count",
	"estimated_savings_value", "estimated_savings_units",
}

func generateHCPGroupedCSV(_ context.Context, w io.Writer, data []model.HCPGroupedRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(hcpGroupedCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		savingsVal, savingsUnits := moneyParts(r.EstimatedSavings)
		if err := writer.Write(sanitizeCSVRow([]string{
			r.HostedClusterID, strconv.FormatInt(r.Count, 10), savingsVal, savingsUnits,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

var hcpNamespaceGroupedCSVHeader = []string{
	"namespace", "count",
	"estimated_savings_value", "estimated_savings_units",
}

func generateHCPNamespaceGroupedCSV(_ context.Context, w io.Writer, data []model.HCPNamespaceGroupedRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(hcpNamespaceGroupedCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		savingsVal, savingsUnits := moneyParts(r.EstimatedSavings)
		if err := writer.Write(sanitizeCSVRow([]string{
			r.Namespace, strconv.FormatInt(r.Count, 10), savingsVal, savingsUnits,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

var fleetIdleStateCSVHeader = []string{
	"idle_state", "estimated_monthly_waste_value", "estimated_monthly_waste_units",
	"container_count",
}

func generateFleetIdleStateCSV(_ context.Context, w io.Writer, data []FleetIdleStateSavingsRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(fleetIdleStateCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		if err := writer.Write(sanitizeCSVRow([]string{
			r.IdleState, r.EstimatedMonthlyWaste.Value, r.EstimatedMonthlyWaste.Units,
			strconv.Itoa(r.ContainerCount),
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

var fleetTagCSVHeader = []string{
	"tag_value", "estimated_monthly_savings_value", "estimated_monthly_savings_units",
}

func generateFleetTagCSV(_ context.Context, w io.Writer, data []FleetTagSavingsRow) error {
	writer := csv.NewWriter(w)
	if err := writer.Write(fleetTagCSVHeader); err != nil {
		return err
	}
	for _, r := range data {
		tagValue := ""
		if r.TagValue != nil {
			tagValue = *r.TagValue
		}
		if err := writer.Write(sanitizeCSVRow([]string{
			tagValue, r.EstimatedMonthlySavings.Value, r.EstimatedMonthlySavings.Units,
		})); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}
