package pgdigest

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/librobne/pvc"
)

type pvcWrite struct {
	Row pvc.PVCDigestRow
}

// WritePVCDigests upserts already-computed PVC days, REPLACING each
// (cluster_uuid, namespace, persistentvolumeclaim, bucket_date) row the same way
// ingest does (internal/ingestion/pvc.go, #1166). Empty grouped is a no-op. Does
// not rewrite org_id on conflict — YAML org_id must match existing PVC rows for
// that cluster_uuid (#508). A day's split parts are merged by the caller before
// the write (grouped holds every row of the day), so a second write of the same
// day replaces it instead of doubling sample_count.
//
// #1231: the replacement is guarded — a delivery holding FEWER samples than the
// stored day leaves the stored row untouched and counts in the returned skip
// value; equal or larger counts still replace. The predicate mirrors the
// processor writer's (internal/ingestion UpsertPVCDigests), keeping CLI and
// processor semantics identical. The robne CLI logs the count (grain "pvc");
// librobne has no metrics dependency.
func WritePVCDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, grouped map[pvc.PVCKey][]pvc.PVCDigestRow) (int, error) {
	rows := flattenPVCWrites(grouped)
	if len(rows) == 0 {
		return 0, nil
	}
	if err := requireOrgCluster(orgID, clusterUUID); err != nil {
		return 0, err
	}
	months := make([]time.Time, len(rows))
	for i, r := range rows {
		months[i] = r.Row.BucketDate
	}
	if err := ensureRangePartitions(ctx, pool, "daily_pvc_digests", months); err != nil {
		return 0, err
	}
	return withWriteTxCountSkips(ctx, pool, func(tx pgx.Tx) (int, error) {
		skips, err := flushQueuedCountSkips(ctx, tx, len(rows), func(batch *pgx.Batch, i int) {
			queuePVCInsert(batch, orgID, clusterUUID, rows[i].Row)
		})
		if err != nil {
			return 0, fmt.Errorf("upsert PVC digest: %w", err)
		}
		return skips, nil
	})
}

func flattenPVCWrites(grouped map[pvc.PVCKey][]pvc.PVCDigestRow) []pvcWrite {
	var out []pvcWrite
	for _, days := range grouped {
		for _, row := range days {
			out = append(out, pvcWrite{Row: row})
		}
	}
	slices.SortFunc(out, func(a, b pvcWrite) int {
		if c := cmp.Compare(a.Row.Namespace, b.Row.Namespace); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Row.PVC, b.Row.PVC); c != 0 {
			return c
		}
		return a.Row.BucketDate.Compare(b.Row.BucketDate)
	})
	return out
}

func queuePVCInsert(batch *pgx.Batch, orgID, clusterUUID string, d pvc.PVCDigestRow) {
	batch.Queue(`
			INSERT INTO daily_pvc_digests (
				bucket_date, org_id, cluster_uuid, namespace,
				persistentvolumeclaim, persistentvolume, storageclass,
				capacity_bytes, request_bytes,
				usage_bytes_min, usage_bytes_max, usage_bytes_avg,
				sample_count, last_seen_pod, vm_name
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			ON CONFLICT (cluster_uuid, namespace, persistentvolumeclaim, bucket_date)
			DO UPDATE SET
				persistentvolume = EXCLUDED.persistentvolume,
				storageclass = EXCLUDED.storageclass,
				last_seen_pod = CASE
					WHEN EXCLUDED.last_seen_pod != '' THEN EXCLUDED.last_seen_pod
					ELSE daily_pvc_digests.last_seen_pod
				END,
				vm_name = CASE
					WHEN EXCLUDED.vm_name != '' THEN EXCLUDED.vm_name
					ELSE daily_pvc_digests.vm_name
				END,
				capacity_bytes = EXCLUDED.capacity_bytes,
				request_bytes = EXCLUDED.request_bytes,
				usage_bytes_min = EXCLUDED.usage_bytes_min,
				usage_bytes_max = EXCLUDED.usage_bytes_max,
				usage_bytes_avg = EXCLUDED.usage_bytes_avg,
				sample_count = EXCLUDED.sample_count
			-- #1231 shrink guard: a delivery holding FEWER samples than the
			-- stored day leaves the stored row untouched (RowsAffected == 0,
			-- the skip signal flushQueuedCountSkips counts); equal or larger
			-- counts still replace, keeping month-to-date and full-day
			-- re-delivery semantics intact. Mirrors the processor writer's
			-- predicate (internal/ingestion UpsertPVCDigests).
			WHERE daily_pvc_digests.sample_count <= EXCLUDED.sample_count`,
		d.BucketDate, orgID, clusterUUID, d.Namespace,
		d.PVC, d.PV, d.StorageClass,
		d.CapacityBytes, d.RequestBytes,
		d.UsageBytesMin, d.UsageBytesMax, d.UsageBytesAvg,
		d.SampleCount, d.LastSeenPod, d.VMName,
	)
}
