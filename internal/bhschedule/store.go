package bhschedule

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// UpsertSchedule inserts or updates a schedule row at the given scope.
// A write at a scope is a customer decision, so it clears reship_marker: when
// the row was a reship placeholder, the same row becomes the customer's
// override (#1161).
func UpsertSchedule(ctx context.Context, pool *pgxpool.Pool, sched Schedule) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO business_hours_schedules (
			org_id, cluster_uuid, namespace, timezone, days, start_time, end_time,
			off_hours_weight, enabled, updated_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6::time, $7::time, $8, $9, NOW())
		ON CONFLICT (org_id, cluster_uuid, namespace)
		DO UPDATE SET
			timezone = EXCLUDED.timezone,
			days = EXCLUDED.days,
			start_time = EXCLUDED.start_time,
			end_time = EXCLUDED.end_time,
			off_hours_weight = EXCLUDED.off_hours_weight,
			enabled = EXCLUDED.enabled,
			reship_marker = false,
			updated_at = NOW()`,
		sched.OrgID, sched.ClusterUUID, sched.Namespace, sched.Timezone, sched.Days,
		sched.StartTime, sched.EndTime, sched.OffHoursWeight, sched.Enabled,
	)
	if err != nil {
		return fmt.Errorf("upserting business hours schedule: %w", err)
	}
	return nil
}

// LoadScheduleAtScope returns the row stored at exactly this scope, or nil when
// the scope has no row. Callers that need the effective (inherited) schedule use
// LoadSchedules; this one answers "what is stored here", which is what a write
// needs to leave an omitted field alone.
//
// Reship marker rows are not stored settings: they are system state at cluster
// scope, so a scope that only carries a marker reads as "no row here" (#1161).
func LoadScheduleAtScope(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace string) (*Schedule, error) {
	var (
		timezone       string
		days           []string
		startTime      string
		endTime        string
		offHoursWeight float32
		enabled        bool
	)
	err := pool.QueryRow(ctx, `
		SELECT timezone, days,
			to_char(start_time, 'HH24:MI'),
			to_char(end_time, 'HH24:MI'),
			off_hours_weight, enabled
		FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
		  AND NOT reship_marker`,
		orgID, clusterUUID, namespace,
	).Scan(&timezone, &days, &startTime, &endTime, &offHoursWeight, &enabled)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loading business hours schedule at scope: %w", err)
	}
	sched := Schedule{
		OrgID:          orgID,
		ClusterUUID:    clusterUUID,
		Namespace:      namespace,
		Timezone:       timezone,
		Days:           normalizeDays(days),
		StartTime:      startTime,
		EndTime:        endTime,
		OffHoursWeight: float64(offHoursWeight),
		Enabled:        enabled,
	}
	if err := sched.InitLocation(); err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", timezone, err)
	}
	return &sched, nil
}

// DeleteSchedule removes a schedule row at the given scope.
// Marker rows are not overrides, so deleting a scope that only carries one is a
// not-found rather than a successful delete of system state (#1161).
func DeleteSchedule(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace string) error {
	tag, err := pool.Exec(ctx, `
		DELETE FROM business_hours_schedules
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND namespace = $3
		  AND NOT reship_marker`,
		orgID, clusterUUID, namespace,
	)
	if err != nil {
		return fmt.Errorf("deleting business hours schedule: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func normalizeDays(days []string) []string {
	out := make([]string, len(days))
	for i, d := range days {
		out[i] = strings.ToLower(strings.TrimSpace(d))
	}
	return out
}
