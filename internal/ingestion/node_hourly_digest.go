package ingestion

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
)

var knownNodePartitions sync.Map

// NodeHourlyDigestKey identifies a single node-hour digest group.
type NodeHourlyDigestKey struct {
	NodeName   string
	BucketDate time.Time
	Hour       int
}

// NodeHourlyDigestResult is an hourly aggregated node digest ready for database upsert.
type NodeHourlyDigestResult struct {
	NodeName       string
	BucketDate     time.Time
	Hour           int
	CPUUsageP95MC  int64
	MemUsageP95KiB int64
	SampleCount    int32
	MaxPodCount    int32
}

// BuildHourlyNodeDigests extracts hourly-level data from the already-aggregated
// NodeDayAccumulator map. Each accumulator groups its rows by
// (hour, interval_start), so the value written here is the mean of the hour's
// interval totals — the hour's average load — not the sum of its intervals.
// Summing them would multiply the node's usage by the producer's resolution
// (4x for a 15-minute CSV), which is the defect #889 fixed.
func BuildHourlyNodeDigests(accumulators map[NodeDayKey]*NodeDayAccumulator) map[NodeHourlyDigestKey]NodeHourlyDigestResult {
	out := make(map[NodeHourlyDigestKey]NodeHourlyDigestResult)

	for key, acc := range accumulators {
		for h := 0; h < nodeDayHours; h++ {
			if !acc.intervals.Seen(h) {
				continue
			}

			hKey := NodeHourlyDigestKey{
				NodeName:   key.Node,
				BucketDate: key.BucketDate,
				Hour:       h,
			}

			podCount := int32(0)
			if acc.intervalPodsDistinct[h] != nil {
				podCount = int32(len(acc.intervalPodsDistinct[h])) //nolint:gosec // G115: per-interval distinct pod count, small by construction
			}

			cpuUse, memUse := acc.intervals.HourUsage(h)

			out[hKey] = NodeHourlyDigestResult{
				NodeName:       key.Node,
				BucketDate:     key.BucketDate,
				Hour:           h,
				CPUUsageP95MC:  cpuUse,
				MemUsageP95KiB: memUse,
				SampleCount:    1,
				MaxPodCount:    podCount,
			}
		}
	}
	return out
}

// EnsureHourlyNodeDigestPartitions creates monthly partitions for hourly_node_digests.
func EnsureHourlyNodeDigestPartitions(ctx context.Context, pool *pgxpool.Pool, digests map[NodeHourlyDigestKey]NodeHourlyDigestResult) {
	months := map[time.Time]struct{}{}
	for k := range digests {
		monthStart := time.Date(k.BucketDate.Year(), k.BucketDate.Month(), 1, 0, 0, 0, 0, time.UTC)
		months[monthStart] = struct{}{}
	}
	for monthStart := range months {
		partName := fmt.Sprintf("hourly_node_digests_%s", monthStart.Format("200601"))
		if _, loaded := knownNodePartitions.LoadOrStore(partName, struct{}{}); loaded {
			continue
		}
		monthEnd := monthStart.AddDate(0, 1, 0)
		ddl := fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s PARTITION OF hourly_node_digests FOR VALUES FROM ('%s') TO ('%s')`,
			partName,
			monthStart.Format("2006-01-02"),
			monthEnd.Format("2006-01-02"),
		)
		if _, err := pool.Exec(ctx, ddl); err != nil {
			knownNodePartitions.Delete(partName)
			logging.GetLogger().Warnf("EnsureHourlyNodeDigestPartitions: %s: %v (non-fatal)", partName, err)
			continue
		}
		relopts := fmt.Sprintf(
			`ALTER TABLE %s SET (autovacuum_vacuum_scale_factor = 0.05, autovacuum_analyze_scale_factor = 0.02, fillfactor = 85)`,
			partName,
		)
		if _, err := pool.Exec(ctx, relopts); err != nil {
			logging.GetLogger().Warnf("EnsureHourlyNodeDigestPartitions: reloptions %s: %v (non-fatal)", partName, err)
		}
	}
}

// sortedNodeHourlyDigestKeys returns the digests' keys in a deterministic
// order matching the hourly_node_digests unique index
// (org_id, cluster_uuid, node_name, report_date, hour).
//
// #1074: the batch used to range over the map, so two transactions upserting
// overlapping rows acquired locks in Go's random iteration order and could
// deadlock (40P01). Deterministic order is the primary prevention; the retry
// below is defense-in-depth.
func sortedNodeHourlyDigestKeys(digests map[NodeHourlyDigestKey]NodeHourlyDigestResult) []NodeHourlyDigestKey {
	keys := make([]NodeHourlyDigestKey, 0, len(digests))
	for k := range digests {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b NodeHourlyDigestKey) int {
		if c := cmpStr(a.NodeName, b.NodeName); c != 0 {
			return c
		}
		if a.BucketDate.Before(b.BucketDate) {
			return -1
		}
		if a.BucketDate.After(b.BucketDate) {
			return 1
		}
		if a.Hour < b.Hour {
			return -1
		}
		if a.Hour > b.Hour {
			return 1
		}
		return 0
	})
	return keys
}

// UpsertHourlyNodeDigests writes hourly node digests using pgx.Batch.
func UpsertHourlyNodeDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, digests map[NodeHourlyDigestKey]NodeHourlyDigestResult) error {
	if len(digests) == 0 {
		return nil
	}

	EnsureHourlyNodeDigestPartitions(ctx, pool, digests)
	keys := sortedNodeHourlyDigestKeys(digests)

	return WithDeadlockRetry("upsert hourly node digests", func() error {
		batch := &pgx.Batch{}
		for _, key := range keys {
			d := digests[key]
			batch.Queue(`
				INSERT INTO hourly_node_digests (
					org_id, cluster_uuid, node_name, report_date, hour,
					cpu_usage_p95_mc, mem_usage_p95_kib, sample_count,
					max_pod_count, updated_at
				) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NOW())
				ON CONFLICT (org_id, cluster_uuid, node_name, report_date, hour)
				DO UPDATE SET
					cpu_usage_p95_mc = EXCLUDED.cpu_usage_p95_mc,
					mem_usage_p95_kib = EXCLUDED.mem_usage_p95_kib,
					sample_count = EXCLUDED.sample_count,
					max_pod_count = EXCLUDED.max_pod_count,
					updated_at = NOW()`,
				orgID, clusterUUID, d.NodeName,
				d.BucketDate.Format("2006-01-02"), d.Hour,
				d.CPUUsageP95MC, d.MemUsageP95KiB, d.SampleCount,
				d.MaxPodCount,
			)
		}

		br := pool.SendBatch(ctx, batch)
		defer func() { _ = br.Close() }()
		for range keys {
			if _, err := br.Exec(); err != nil {
				return fmt.Errorf("upsert hourly node digest: %w", err)
			}
		}
		return nil
	})
}
