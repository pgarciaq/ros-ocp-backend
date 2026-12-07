package engine

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/bhschedule"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// statementTracer records the SQL of every statement issued through a pool.
// TraceQueryStart fires once per Query/Exec call, so the count is statements
// issued by the caller, not rows returned.
type statementTracer struct {
	mu   sync.Mutex
	sqls []string
}

func (t *statementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.mu.Lock()
	t.sqls = append(t.sqls, data.SQL)
	t.mu.Unlock()
	return ctx
}

func (t *statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *statementTracer) reset() {
	t.mu.Lock()
	t.sqls = nil
	t.mu.Unlock()
}

func (t *statementTracer) statements() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.sqls...)
}

func TestResolveSchedule_OrgDefaultOnly(t *testing.T) {
	cache := bhschedule.NewCacheForTest(ptrSchedule(BusinessHoursSchedule{
		ClusterUUID: OrgClusterSentinelUUID,
		Namespace:   "",
		Timezone:    "America/New_York",
		Days:        []string{"monday"},
		StartTime:   "08:00",
		EndTime:     "17:00",
		Enabled:     true,
	}), nil, nil)

	got := cache.Resolve("any-ns")
	assert.Equal(t, "America/New_York", got.Timezone)
	assert.True(t, got.Enabled)
}

func TestResolveSchedule_ClusterOverridesOrg(t *testing.T) {
	cache := bhschedule.NewCacheForTest(
		ptrSchedule(BusinessHoursSchedule{
			Timezone:  "America/New_York",
			StartTime: "08:00",
			EndTime:   "17:00",
			Enabled:   true,
		}),
		ptrSchedule(BusinessHoursSchedule{
			Timezone:  "America/Chicago",
			StartTime: "09:00",
			EndTime:   "18:00",
			Enabled:   true,
		}),
		nil,
	)

	got := cache.Resolve("team-a")
	assert.Equal(t, "America/Chicago", got.Timezone)
	assert.Equal(t, "09:00", got.StartTime)
}

func TestResolveSchedule_NamespaceOverridesCluster(t *testing.T) {
	cache := bhschedule.NewCacheForTest(
		nil,
		ptrSchedule(BusinessHoursSchedule{
			Timezone:  "America/Chicago",
			StartTime: "09:00",
			Enabled:   true,
		}),
		map[string]BusinessHoursSchedule{
			"team-a": {
				Timezone:  "America/Los_Angeles",
				StartTime: "07:00",
				EndTime:   "16:00",
				Enabled:   true,
			},
		},
	)

	got := cache.Resolve("team-a")
	assert.Equal(t, "America/Los_Angeles", got.Timezone)
	assert.Equal(t, "07:00", got.StartTime)
}

func TestResolveSchedule_NoRows_AllHoursOnly(t *testing.T) {
	cache := bhschedule.NewCacheForTest(nil, nil, nil)
	got := cache.Resolve("team-a")
	assert.False(t, got.Enabled)
}

func TestResolveSchedule_NamespaceDisabled(t *testing.T) {
	cache := bhschedule.NewCacheForTest(
		ptrSchedule(BusinessHoursSchedule{Enabled: true}),
		nil,
		map[string]BusinessHoursSchedule{
			"team-a": {Enabled: false},
		},
	)

	got := cache.Resolve("team-a")
	assert.False(t, got.Enabled)
}

func TestProducesBusinessHoursDigests_ClusterDisabledBlocksOrg(t *testing.T) {
	cache := bhschedule.NewCacheForTest(
		ptrSchedule(BusinessHoursSchedule{Enabled: true}),
		ptrSchedule(BusinessHoursSchedule{Enabled: false}),
		nil,
	)
	assert.False(t, cache.ProducesBusinessHoursDigests())
	assert.True(t, cache.HasAnyEnabled())
}

func TestProducesBusinessHoursDigests_EnabledNamespaceOverride(t *testing.T) {
	cache := bhschedule.NewCacheForTest(
		nil,
		ptrSchedule(BusinessHoursSchedule{Enabled: false}),
		map[string]BusinessHoursSchedule{
			"team-a": {Enabled: true},
		},
	)
	assert.True(t, cache.ProducesBusinessHoursDigests())
	assert.False(t, cache.ProducesNodeBusinessHoursDigests(),
		"namespace-only enablement must not dual-write node business_hours digests")
}

func TestProducesNodeBusinessHoursDigests_OrgAndCluster(t *testing.T) {
	orgOn := bhschedule.NewCacheForTest(
		ptrSchedule(BusinessHoursSchedule{Enabled: true}),
		nil,
		nil,
	)
	assert.True(t, orgOn.ProducesNodeBusinessHoursDigests())
	assert.True(t, orgOn.ResolveCluster().Enabled)

	clusterOff := bhschedule.NewCacheForTest(
		ptrSchedule(BusinessHoursSchedule{Enabled: true}),
		ptrSchedule(BusinessHoursSchedule{Enabled: false}),
		map[string]BusinessHoursSchedule{"ns-a": {Enabled: true}},
	)
	assert.False(t, clusterOff.ProducesNodeBusinessHoursDigests())
	assert.False(t, clusterOff.ResolveCluster().Enabled)

	clusterOn := bhschedule.NewCacheForTest(
		ptrSchedule(BusinessHoursSchedule{Enabled: false}),
		ptrSchedule(BusinessHoursSchedule{Enabled: true}),
		nil,
	)
	assert.True(t, clusterOn.ProducesNodeBusinessHoursDigests())
}

func TestLoadSchedules_CacheSingleQuery(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-cache-" + t.Name()
	cluster := testutil.TestClusterUUID

	require.NoError(t, UpsertBusinessHoursSchedule(ctx, pool, BusinessHoursSchedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID, Namespace: "",
		Timezone: "UTC", Days: []string{"monday"}, StartTime: "08:00", EndTime: "17:00",
		Enabled: true,
	}))
	require.NoError(t, UpsertBusinessHoursSchedule(ctx, pool, BusinessHoursSchedule{
		OrgID: orgID, ClusterUUID: cluster, Namespace: "ns-a",
		Timezone: "UTC", Days: []string{"tuesday"}, StartTime: "09:00", EndTime: "18:00",
		Enabled: true,
	}))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	// A dedicated pool carries the tracer, so only this test's statements are
	// counted and the shared pool stays untouched (#1061). One connection keeps
	// connection setup out of the measurement.
	poolCfg, err := pgxpool.ParseConfig(pool.Config().ConnString())
	require.NoError(t, err)
	tracer := &statementTracer{}
	poolCfg.ConnConfig.Tracer = tracer
	poolCfg.MaxConns = 1
	tracedPool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	require.NoError(t, err)
	t.Cleanup(tracedPool.Close)
	require.NoError(t, tracedPool.Ping(ctx), "warm the connection before measuring")
	tracer.reset()

	cache, err := LoadSchedules(ctx, tracedPool, orgID, cluster)
	require.NoError(t, err)

	afterLoad := tracer.statements()
	require.Len(t, afterLoad, 1, "LoadSchedules must issue exactly one query, got %d: %v", len(afterLoad), afterLoad)
	assert.Contains(t, afterLoad[0], "FROM business_hours_schedules",
		"the one query must be the schedule load")

	assert.Equal(t, "monday", cache.Resolve("other-ns").Days[0])
	assert.Equal(t, "tuesday", cache.Resolve("ns-a").Days[0])

	// Resolving is in-memory: 100 resolves must not reach the database. The
	// previous version counted nothing, so a per-resolve query stayed green.
	for i := 0; i < 100; i++ {
		_ = cache.Resolve("ns-a")
		_ = cache.Resolve("other-ns")
		_ = cache.ResolveCluster()
	}
	after := tracer.statements()
	require.Len(t, after, 1,
		"resolving schedules must stay in memory, but 300 resolves issued %d extra statements: %s",
		len(after)-1, strings.Join(after[1:], " | "))
}

func TestResolveSchedule_OrgRowSentinelNulls(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-bh-sentinel-" + t.Name()
	cluster := testutil.TestClusterUUID

	require.NoError(t, UpsertBusinessHoursSchedule(ctx, pool, BusinessHoursSchedule{
		OrgID: orgID, ClusterUUID: OrgClusterSentinelUUID, Namespace: "",
		Timezone: "America/New_York", Days: []string{"monday"}, StartTime: "08:00", EndTime: "17:00",
		Enabled: true,
	}))
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM business_hours_schedules WHERE org_id = $1`, orgID)
	})

	cache, err := LoadSchedules(ctx, pool, orgID, cluster)
	require.NoError(t, err)
	got := cache.Resolve("any-ns")
	assert.True(t, got.Enabled)
	assert.Equal(t, OrgClusterSentinelUUID, got.ClusterUUID)
}

func ptrSchedule(s BusinessHoursSchedule) *BusinessHoursSchedule {
	return &s
}
