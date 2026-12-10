package gpu

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
)

// ClusterGPUCountMonths returns the cluster's GPU inventory over the window
// in GPU-count-months (#942): Σ verified card-days across the daily node
// digests (all_hours schedule) ÷ 30.
//
// Only a node-day whose writer marked its count physical contributes (#1163):
// node_gpu_count is the operator's allocatable count, which on a time-sliced
// node is cards × replicas (#1094), and a MIG day's UUIDs are slices (Q2) — so
// neither can stand in for a card here. Days that cannot contribute are simply
// absent, and a window with no verified day returns 0, which
// DeriveTierBGPURate treats as "no rate" rather than as a zero-rate. The
// direction is deliberate: the rate disappears until digests are re-verified,
// instead of being divided by an inventory that is too large.
func ClusterGPUCountMonths(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, start, end time.Time) (float64, error) {
	var gpuDays int64
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(node_gpu_cards), 0)
		FROM daily_node_digests
		WHERE org_id = $1
		  AND cluster_uuid = $2
		  AND bucket_date >= $3 AND bucket_date <= $4
		  AND schedule_type = 'all_hours'
		  AND node_gpu_cards_physical
		  AND node_gpu_cards > 0`,
		orgID, clusterUUID, start.Format("2006-01-02"), end.Format("2006-01-02"),
	).Scan(&gpuDays)
	if err != nil {
		return 0, fmt.Errorf("cluster gpu count months: %w", err)
	}
	return float64(gpuDays) / 30.0, nil
}

// EnsureTierBGPURate derives and deposits the cluster Tier-B GPU rate on
// costData (#942). Called where costData is built with the same window the
// effective_rates fetch used. It is a no-op when costData is nil, when the
// cluster has no GPU inventory or no GPU spend (no rate — current behavior),
// and it never overrides a configured gpu_cost_per_month (GPUMonthlyRate
// reads this field only as the Tier-A fallback).
func EnsureTierBGPURate(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, start, end time.Time, costData *costdata.ClusterCostData) error {
	if costData == nil {
		return nil
	}
	months, err := ClusterGPUCountMonths(ctx, pool, orgID, clusterUUID, start, end)
	if err != nil {
		// The rate is an enhancement, not a gate: a query failure leaves
		// the current behavior (no Tier-B GPU rate) in place.
		return fmt.Errorf("tier-b gpu rate: %w", err)
	}
	costData.DeriveTierBGPURate(months)
	return nil
}
