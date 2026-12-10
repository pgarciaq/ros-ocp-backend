package bhschedule

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OrgClusterSentinelUUID is the cluster_uuid value for org-wide default rows.
const OrgClusterSentinelUUID = "00000000-0000-0000-0000-000000000000"

// Cache holds schedules for one ingestion batch (org + cluster).
type Cache struct {
	orgID       string
	clusterUUID string
	namespace   map[string]Schedule
	cluster     *Schedule
	org         *Schedule
}

// LoadSchedules loads all schedule rows for orgID and clusterUUID (including org default).
func LoadSchedules(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) (*Cache, error) {
	rows, err := pool.Query(ctx, `
		SELECT cluster_uuid::text, namespace, timezone, days,
			to_char(start_time, 'HH24:MI') AS start_time,
			to_char(end_time, 'HH24:MI') AS end_time,
			off_hours_weight, enabled, reship_marker
		FROM business_hours_schedules
		WHERE org_id = $1
		  AND (cluster_uuid = $2::uuid OR cluster_uuid = $3::uuid)`,
		orgID, clusterUUID, OrgClusterSentinelUUID,
	)
	if err != nil {
		return nil, fmt.Errorf("loading business hours schedules: %w", err)
	}
	defer rows.Close()

	cache := &Cache{
		orgID:       orgID,
		clusterUUID: clusterUUID,
		namespace:   make(map[string]Schedule),
	}

	for rows.Next() {
		var (
			rowClusterUUID string
			namespace      string
			timezone       string
			days           []string
			startTime      string
			endTime        string
			offHoursWeight float32
			enabled        bool
			reshipMarker   bool
		)
		if err := rows.Scan(
			&rowClusterUUID, &namespace, &timezone, &days,
			&startTime, &endTime, &offHoursWeight, &enabled, &reshipMarker,
		); err != nil {
			return nil, fmt.Errorf("scanning business hours schedule: %w", err)
		}

		// A reship-marker row is system state, never a customer schedule: it is
		// skipped at every scope, whether its pending flag is set or the reship
		// already completed (#1161). Real overrides re-armed by a reship keep
		// their marker bit false and still win (#1068).
		if reshipMarker {
			continue
		}

		sched := Schedule{
			OrgID:          orgID,
			ClusterUUID:    rowClusterUUID,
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

		switch {
		case rowClusterUUID == OrgClusterSentinelUUID && namespace == "":
			s := sched
			cache.org = &s
		case rowClusterUUID == clusterUUID && namespace == "":
			s := sched
			cache.cluster = &s
		case rowClusterUUID == clusterUUID && namespace != "":
			cache.namespace[namespace] = sched
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating business hours schedules: %w", err)
	}

	return cache, nil
}

// LoadSchedulesForClusters loads schedules for multiple clusters in one query.
// Returns a map keyed by cluster UUID; clusters with no applicable rows still get a Cache with org defaults.
func LoadSchedulesForClusters(ctx context.Context, pool *pgxpool.Pool, orgID string, clusterUUIDs []string) (map[string]*Cache, error) {
	if len(clusterUUIDs) == 0 {
		return map[string]*Cache{}, nil
	}

	rows, err := pool.Query(ctx, `
		SELECT cluster_uuid::text, namespace, timezone, days,
			to_char(start_time, 'HH24:MI') AS start_time,
			to_char(end_time, 'HH24:MI') AS end_time,
			off_hours_weight, enabled, reship_marker
		FROM business_hours_schedules
		WHERE org_id = $1
		  AND (cluster_uuid = ANY($2::uuid[]) OR cluster_uuid = $3::uuid)`,
		orgID, clusterUUIDs, OrgClusterSentinelUUID,
	)
	if err != nil {
		return nil, fmt.Errorf("loading business hours schedules for clusters: %w", err)
	}
	defer rows.Close()

	var orgDefault *Schedule
	byClusterNS := make(map[string]map[string]Schedule)
	clusterLevel := make(map[string]*Schedule)

	for rows.Next() {
		var (
			rowClusterUUID string
			namespace      string
			timezone       string
			days           []string
			startTime      string
			endTime        string
			offHoursWeight float32
			enabled        bool
			reshipMarker   bool
		)
		if err := rows.Scan(
			&rowClusterUUID, &namespace, &timezone, &days,
			&startTime, &endTime, &offHoursWeight, &enabled, &reshipMarker,
		); err != nil {
			return nil, fmt.Errorf("scanning business hours schedule: %w", err)
		}

		// System marker rows are skipped at every scope (#1161); see LoadSchedules.
		if reshipMarker {
			continue
		}

		sched := Schedule{
			OrgID:          orgID,
			ClusterUUID:    rowClusterUUID,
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

		switch {
		case rowClusterUUID == OrgClusterSentinelUUID && namespace == "":
			s := sched
			orgDefault = &s
		case namespace == "":
			s := sched
			clusterLevel[rowClusterUUID] = &s
		default:
			if byClusterNS[rowClusterUUID] == nil {
				byClusterNS[rowClusterUUID] = make(map[string]Schedule)
			}
			byClusterNS[rowClusterUUID][namespace] = sched
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating business hours schedules: %w", err)
	}

	out := make(map[string]*Cache, len(clusterUUIDs))
	for _, clusterUUID := range clusterUUIDs {
		cache := &Cache{
			orgID:       orgID,
			clusterUUID: clusterUUID,
			namespace:   make(map[string]Schedule),
		}
		if orgDefault != nil {
			s := *orgDefault
			cache.org = &s
		}
		if cl := clusterLevel[clusterUUID]; cl != nil {
			s := *cl
			cache.cluster = &s
		}
		for ns, sched := range byClusterNS[clusterUUID] {
			cache.namespace[ns] = sched
		}
		out[clusterUUID] = cache
	}
	return out, nil
}

// HasAnyEnabled reports whether any org, cluster, or namespace schedule row is enabled.
func (c *Cache) HasAnyEnabled() bool {
	if c == nil {
		return false
	}
	if c.org != nil && c.org.Enabled {
		return true
	}
	if c.cluster != nil && c.cluster.Enabled {
		return true
	}
	for _, row := range c.namespace {
		if row.Enabled {
			return true
		}
	}
	return false
}

// ProducesBusinessHoursDigests reports whether this cluster should retain business_hours digests.
// Org defaults apply only when no cluster override exists; a disabled cluster override blocks org inheritance.
func (c *Cache) ProducesBusinessHoursDigests() bool {
	if c == nil {
		return false
	}
	for _, row := range c.namespace {
		if row.Enabled {
			return true
		}
	}
	if c.cluster != nil {
		return c.cluster.Enabled
	}
	if c.org != nil {
		return c.org.Enabled
	}
	return false
}

// ProducesNodeBusinessHoursDigests reports whether node ingest should write a
// business_hours daily_node_digests stream. Nodes use org ⊕ cluster only;
// namespace rows are ignored. A disabled cluster override blocks org inheritance.
func (c *Cache) ProducesNodeBusinessHoursDigests() bool {
	if c == nil {
		return false
	}
	if c.cluster != nil {
		return c.cluster.Enabled
	}
	if c.org != nil {
		return c.org.Enabled
	}
	return false
}

// ResolveCluster returns the org ⊕ cluster schedule used for node business hours.
// Namespace rows are ignored.
func (c *Cache) ResolveCluster() Schedule {
	if c == nil {
		return AllHoursSchedule()
	}
	if c.cluster != nil {
		return *c.cluster
	}
	if c.org != nil {
		return *c.org
	}
	return AllHoursSchedule()
}

// Resolve returns the effective schedule for namespace using inheritance.
func (c *Cache) Resolve(namespace string) Schedule {
	sched, _ := c.ResolveWithSource(namespace)
	return sched
}

// ResolveWithSource returns the effective schedule and which scope supplied it
// (namespace, cluster, org, or none when no row exists in the inheritance chain).
func (c *Cache) ResolveWithSource(namespace string) (Schedule, string) {
	if c == nil {
		return AllHoursSchedule(), "none"
	}
	if namespace != "" {
		if row, ok := c.namespace[namespace]; ok {
			return row, "namespace"
		}
	}
	if c.cluster != nil {
		return *c.cluster, "cluster"
	}
	if c.org != nil {
		return *c.org, "org"
	}
	return AllHoursSchedule(), "none"
}
