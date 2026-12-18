// Business-hours schedule resolution loads rows from business_hours_schedules
// and resolves org → cluster → namespace inheritance.
package engine

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
)

// OrgClusterSentinelUUID is the cluster_uuid value for org-wide default rows.
const OrgClusterSentinelUUID = bhschedule.OrgClusterSentinelUUID

// AllHoursSchedule returns a disabled placeholder (all-hours-only behavior).
func AllHoursSchedule() BusinessHoursSchedule {
	return bhschedule.AllHoursSchedule()
}

// ScheduleCache holds schedules for one ingestion batch (org + cluster).
type ScheduleCache = bhschedule.Cache

// LoadSchedules loads all schedule rows for orgID and clusterUUID (including org default).
func LoadSchedules(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (*ScheduleCache, error) {
	caches, err := LoadSchedulesForClusters(ctx, pool, orgID, []string{clusterUUID})
	if err != nil {
		return nil, err
	}
	return caches[clusterUUID], nil
}

// LoadSchedulesForClusters loads schedules for multiple clusters in one query.
func LoadSchedulesForClusters(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string) (map[string]*ScheduleCache, error) {
	return bhschedule.LoadSchedulesForClusters(ctx, pool, orgID, clusterUUIDs)
}

// UpsertBusinessHoursSchedule inserts or updates a schedule row at the given scope.
func UpsertBusinessHoursSchedule(ctx context.Context, pool *pgxpool.Pool, sched BusinessHoursSchedule) error {
	return bhschedule.UpsertSchedule(ctx, pool, sched)
}

// UpsertBusinessHoursScheduleRequested inserts or updates a schedule row,
// leaving a stored `enabled` alone when the caller omitted it. See
// bhschedule.UpsertScheduleRequested for why the decision lives in the
// statement (#1173, V21-LEG5-API-B-05).
func UpsertBusinessHoursScheduleRequested(ctx context.Context, pool *pgxpool.Pool, sched BusinessHoursSchedule, requestedEnabled *bool) (bool, error) {
	return bhschedule.UpsertScheduleRequested(ctx, pool, sched, requestedEnabled)
}

// LoadBusinessHoursScheduleAtScope returns the row stored at exactly this
// scope, or nil when the scope inherits (or has no row yet).
func LoadBusinessHoursScheduleAtScope(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace string) (*BusinessHoursSchedule, error) {
	return bhschedule.LoadScheduleAtScope(ctx, pool, orgID, clusterUUID, namespace)
}

// DeleteBusinessHoursSchedule removes a schedule row at the given scope.
func DeleteBusinessHoursSchedule(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace string) error {
	return bhschedule.DeleteSchedule(ctx, pool, orgID, clusterUUID, namespace)
}

// PruneClusterBusinessHoursDigests removes all business_hours digest rows for a cluster.
func PruneClusterBusinessHoursDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	return bhschedule.PruneClusterBusinessHoursDigests(ctx, pool, orgID, clusterUUID)
}

// PruneOrgBusinessHoursDigests removes all business_hours digest rows for an org.
func PruneOrgBusinessHoursDigests(ctx context.Context, pool *pgxpool.Pool, orgID string) error {
	return bhschedule.PruneOrgBusinessHoursDigests(ctx, pool, orgID)
}

// PruneNamespaceBusinessHoursDigests removes business_hours digest rows for one namespace.
func PruneNamespaceBusinessHoursDigests(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, namespace string) error {
	return bhschedule.PruneNamespaceBusinessHoursDigests(ctx, pool, orgID, clusterUUID, namespace)
}

// Re-export pgx.ErrNoRows for callers that compare delete outcomes.
var ErrNoRows = pgx.ErrNoRows
