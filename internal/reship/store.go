package reship

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
)

// PendingCluster identifies a cluster with a pending masu reship.
type PendingCluster struct {
	OrgID        string
	ClusterUUID  uuid.UUID
	PendingSince time.Time
}

// MarkReshipPending sets reship_pending_since for the cluster-level row (namespace=”).
// When no override row exists yet, inserts a pending-marker stub that every
// reader ignores (reship_marker = true) so DELETE still falls back to org
// defaults.
//
// The marker bit is written only by the INSERT branch: on conflict the row
// already exists, and either it is a real override being re-armed (keeping its
// own identity, #1068) or it is a marker being re-armed (keeping its). Clearing
// it here would convert a system row into a customer one on the second reship.
func MarkReshipPending(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO business_hours_schedules (
			org_id, cluster_uuid, namespace, timezone, days, start_time, end_time,
			off_hours_weight, enabled, reship_pending_since, reship_marker, updated_at
		) VALUES (
			$1, $2::uuid, '', $3, $4, $5::time, $6::time,
			0.0, false, NOW(), true, NOW()
		)
		ON CONFLICT (org_id, cluster_uuid, namespace)
		DO UPDATE SET
			reship_pending_since = NOW(),
			reship_forward_only_since = NULL,
			updated_at = NOW()`,
		orgID, clusterUUID.String(),
		bhschedule.PendingMarkerTimezone, bhschedule.PendingMarkerDays, bhschedule.PendingMarkerStart, bhschedule.PendingMarkerEnd,
	)
	if err != nil {
		return fmt.Errorf("mark reship pending: %w", err)
	}
	return nil
}

// ClearReshipPending clears reship_pending_since and reship_forward_only_since
// for the cluster scope. Marker rows are deleted rather than cleared: their only
// reason to exist was the pending state, and a cleared marker would survive as a
// disabled cluster override that shadows the org schedule (#1161).
func ClearReshipPending(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("clear reship pending: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		DELETE FROM business_hours_schedules
		WHERE org_id = $1
		  AND cluster_uuid = $2::uuid
		  AND reship_marker`,
		orgID, clusterUUID.String(),
	); err != nil {
		return fmt.Errorf("clear reship pending: delete marker rows: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE business_hours_schedules
		SET reship_pending_since = NULL,
		    reship_forward_only_since = NULL
		WHERE org_id = $1
		  AND (
		    cluster_uuid = $2::uuid
		    OR cluster_uuid = $3::uuid
		  )
		  AND NOT reship_marker`,
		orgID, clusterUUID.String(), bhschedule.OrgClusterSentinelUUID,
	); err != nil {
		return fmt.Errorf("clear reship pending: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("clear reship pending: commit: %w", err)
	}
	return nil
}

// MarkReshipForwardOnly clears reship_pending_since and records forward-only fallback time.
// A marker row keeps its marker bit: the status surface still reports
// forward_only for the cluster, while every schedule reader ignores the row and
// the cluster keeps inheriting the org default.
func MarkReshipForwardOnly(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) error {
	_, err := pool.Exec(ctx, `
		UPDATE business_hours_schedules
		SET reship_pending_since = NULL,
		    reship_forward_only_since = NOW()
		WHERE org_id = $1
		  AND (
		    cluster_uuid = $2::uuid
		    OR cluster_uuid = $3::uuid
		  )`,
		orgID, clusterUUID.String(), bhschedule.OrgClusterSentinelUUID,
	)
	if err != nil {
		return fmt.Errorf("mark reship forward-only: %w", err)
	}
	return nil
}

// ListPendingClusters returns distinct clusters with a non-null reship_pending_since.
func ListPendingClusters(ctx context.Context, pool *pgxpool.Pool) ([]PendingCluster, error) {
	rows, err := pool.Query(ctx, `
		SELECT org_id, cluster_uuid, MIN(reship_pending_since)
		FROM business_hours_schedules
		WHERE reship_pending_since IS NOT NULL
		  AND cluster_uuid <> $1::uuid
		GROUP BY org_id, cluster_uuid
		ORDER BY MIN(reship_pending_since)`,
		bhschedule.OrgClusterSentinelUUID,
	)
	if err != nil {
		return nil, fmt.Errorf("list pending reships: %w", err)
	}
	defer rows.Close()

	var out []PendingCluster
	for rows.Next() {
		var pc PendingCluster
		if err := rows.Scan(&pc.OrgID, &pc.ClusterUUID, &pc.PendingSince); err != nil {
			return nil, fmt.Errorf("scan pending reship: %w", err)
		}
		out = append(out, pc)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// MaxScheduleUpdatedAt returns the latest updated_at for schedule rows at cluster scope.
func MaxScheduleUpdatedAt(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) (time.Time, error) {
	var ts time.Time
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(updated_at), 'epoch'::timestamptz)
		FROM business_hours_schedules
		WHERE org_id = $1
		  AND (cluster_uuid = $2::uuid OR cluster_uuid = $3::uuid)`,
		orgID, clusterUUID.String(), bhschedule.OrgClusterSentinelUUID,
	).Scan(&ts)
	if err != nil {
		if errorsIsNoRows(err) {
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("max schedule updated_at: %w", err)
	}
	return ts.UTC(), nil
}

// ReshipForwardOnlySince returns when the cluster transitioned to forward-only
// BH recommendations after reship retries were exhausted (nil when never).
func ReshipForwardOnlySince(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) (*time.Time, error) {
	var ts *time.Time
	err := pool.QueryRow(ctx, `
		SELECT reship_forward_only_since
		FROM business_hours_schedules
		WHERE org_id = $1
		  AND cluster_uuid = $2::uuid
		  AND reship_forward_only_since IS NOT NULL
		LIMIT 1`,
		orgID, clusterUUID.String(),
	).Scan(&ts)
	if err != nil {
		if errorsIsNoRows(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reship forward-only since: %w", err)
	}
	return ts, nil
}

// ReshipPendingSince returns whether pending is set for the cluster.
func ReshipPendingSince(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) (*time.Time, error) {
	var ts *time.Time
	err := pool.QueryRow(ctx, `
		SELECT reship_pending_since
		FROM business_hours_schedules
		WHERE org_id = $1
		  AND cluster_uuid = $2::uuid
		  AND reship_pending_since IS NOT NULL
		LIMIT 1`,
		orgID, clusterUUID.String(),
	).Scan(&ts)
	if err != nil {
		if errorsIsNoRows(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reship pending since: %w", err)
	}
	return ts, nil
}

const (
	ReshipStatusComplete    = "complete"
	ReshipStatusPending     = "pending"
	ReshipStatusForwardOnly = "forward_only"
)

// ClusterReshipStatus summarizes masu reship state for a cluster.
type ClusterReshipStatus struct {
	Status string
	Since  *time.Time
}

// GetClusterReshipStatus returns reship_status and reship_status_since for a cluster.
func GetClusterReshipStatus(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUID uuid.UUID) (ClusterReshipStatus, error) {
	var forwardOnly, pending *time.Time
	err := pool.QueryRow(ctx, `
		SELECT MAX(reship_forward_only_since), MAX(reship_pending_since)
		FROM business_hours_schedules
		WHERE org_id = $1
		  AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID.String(),
	).Scan(&forwardOnly, &pending)
	if err != nil {
		if errorsIsNoRows(err) {
			return ClusterReshipStatus{Status: ReshipStatusComplete}, nil
		}
		return ClusterReshipStatus{}, fmt.Errorf("cluster reship status: %w", err)
	}

	switch {
	case forwardOnly != nil:
		ts := forwardOnly.UTC()
		return ClusterReshipStatus{Status: ReshipStatusForwardOnly, Since: &ts}, nil
	case pending != nil:
		ts := pending.UTC()
		return ClusterReshipStatus{Status: ReshipStatusPending, Since: &ts}, nil
	default:
		return ClusterReshipStatus{Status: ReshipStatusComplete}, nil
	}
}

func errorsIsNoRows(err error) bool {
	return err == pgx.ErrNoRows
}
