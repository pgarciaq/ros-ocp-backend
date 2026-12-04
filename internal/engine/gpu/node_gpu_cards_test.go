package gpu

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1002: QueryNodeGPUCards supplies the card inventory that bounds node-level
// time-slicing savings. Its failure mode is monetary, not cosmetic — an empty
// result silently drops every node to the one-card fallback and cuts every
// total on the cluster — so this test pins the map semantics rather than just
// "it returns something".

const (
	nodeCardsOrgA     = "org-node-cards-a"
	nodeCardsOrgB     = "org-node-cards-b"
	nodeCardsClusterA = "aaaaaaaa-0000-4000-8000-00000000000a"
	nodeCardsClusterB = "bbbbbbbb-0000-4000-8000-00000000000b"
)

// ensureNodeCardsPartitions creates the monthly partitions daily_node_digests
// inserts need (RANGE-partitioned on bucket_date), the sibling GPU integration
// tests' pattern.
func ensureNodeCardsPartitions(t *testing.T, pool *pgxpool.Pool, start, end time.Time) {
	t.Helper()
	ctx := context.Background()
	firstMonth := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	lastMonth := time.Date(end.Year(), end.Month(), 1, 0, 0, 0, 0, time.UTC)
	for m := firstMonth; !m.After(lastMonth); m = m.AddDate(0, 1, 0) {
		monthEnd := m.AddDate(0, 1, 0)
		partName := fmt.Sprintf("daily_node_digests_%s", m.Format("200601"))
		_, err := pool.Exec(ctx, fmt.Sprintf(
			`CREATE TABLE IF NOT EXISTS %s PARTITION OF daily_node_digests FOR VALUES FROM ('%s') TO ('%s')`,
			partName, m.Format("2006-01-02"), monthEnd.Format("2006-01-02")))
		require.NoError(t, err, "create partition %s", partName)
	}
}

type nodeCardsDigest struct {
	orgID     string
	cluster   string
	node      string
	day       int
	schedule  string
	cards     *int // node_gpu_count: the operator's advertised allocatable count
	physCards *int // node_gpu_cards: physical cards from distinct gpu_uuid (#1094)
	sampleCnt int
}

func insertNodeCardsDigest(t *testing.T, pool *pgxpool.Pool, start time.Time, d nodeCardsDigest) {
	t.Helper()
	ctx := context.Background()
	schedule := d.schedule
	if schedule == "" {
		schedule = "all_hours"
	}
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_node_digests (
			bucket_date, org_id, cluster_uuid, node, schedule_type,
			sample_count, node_gpu_count, node_gpu_cards
		) VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8)
		ON CONFLICT (org_id, cluster_uuid, node, bucket_date, schedule_type) DO UPDATE
		SET sample_count = EXCLUDED.sample_count,
		    node_gpu_count = EXCLUDED.node_gpu_count,
		    node_gpu_cards = EXCLUDED.node_gpu_cards`,
		start.AddDate(0, 0, d.day), d.orgID, d.cluster, d.node, schedule, d.sampleCnt, d.cards, d.physCards)
	require.NoError(t, err, "insert digest for %s", d.node)
}

func intPtr(v int) *int { return &v }

// TestQueryNodeGPUCards_InventorySemantics pins every clause of the inventory
// query with distinct numbers, so a wrong aggregation or a dropped filter
// cannot pass by coincidence:
//
//   - two nodes report different counts (2 and 8) → exact values;
//   - a node reporting 0 and a node reporting NULL are absent;
//   - a business_hours-only row does not contribute (schedule filter);
//   - MAX wins over a lower count on another day (3 / 5 / 1 → 5), which also
//     rules out MIN and "latest day";
//   - a row outside the window, a row for another org_id, and a row for another
//     cluster_uuid are excluded.
func TestQueryNodeGPUCards_InventorySemantics(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 6)
	ensureNodeCardsPartitions(t, pool, start.AddDate(0, 0, -40), end)

	digests := []nodeCardsDigest{
		// The exact values under test.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-2", day: 0, cards: intPtr(2), sampleCnt: 11},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-8", day: 0, cards: intPtr(8), sampleCnt: 13},

		// No inventory reported: zero and NULL must both stay out of the map
		// (the one-card fallback applies, never "0 cards").
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-zero", day: 0, cards: intPtr(0), sampleCnt: 19},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-null", day: 0, cards: nil, sampleCnt: 23},

		// Business-hours-only node: the schedule filter must exclude it even
		// though it reports a count.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-bh-only", day: 0, schedule: "business_hours", cards: intPtr(6), sampleCnt: 29},

		// Same node, several days: MAX(5) wins over both the earlier 3 and the
		// later 1, so MIN and "latest day" both fail here.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-max", day: 0, cards: intPtr(3), sampleCnt: 31},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-max", day: 1, cards: intPtr(5), sampleCnt: 37},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-max", day: 5, cards: intPtr(1), sampleCnt: 41},

		// Outside the window: must not raise gpu-window-node into the map.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-window-node", day: -20, cards: intPtr(12), sampleCnt: 43},

		// Another tenant on the same cluster: must not raise gpu-node-2 above 2.
		{orgID: nodeCardsOrgB, cluster: nodeCardsClusterA, node: "gpu-node-2", day: 0, cards: intPtr(9), sampleCnt: 47},

		// Same tenant, another cluster: must not raise gpu-node-8 above 8.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterB, node: "gpu-node-8", day: 0, cards: intPtr(7), sampleCnt: 53},
	}
	for _, d := range digests {
		insertNodeCardsDigest(t, pool, start, d)
	}

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{
		"gpu-node-2":   2,
		"gpu-node-8":   8,
		"gpu-node-max": 5,
	}, cards, "exact inventory: zero/NULL/business_hours/out-of-window/other-tenant/other-cluster rows excluded, MAX per node")

	// Every excluded row has a distinct count; name them so a regression reads
	// as "the filter stopped filtering" instead of a bare map diff.
	assert.NotContains(t, cards, "gpu-node-zero", "node_gpu_count = 0 is unknown, not zero cards")
	assert.NotContains(t, cards, "gpu-node-null", "NULL inventory is unknown, not zero cards")
	assert.NotContains(t, cards, "gpu-node-bh-only", "business_hours rows must not feed the all-hours inventory")
	assert.NotContains(t, cards, "gpu-window-node", "rows outside the window must not contribute")

	// Scoping is proven positively on both axes: the excluded rows are only
	// excluded relative to (org A, cluster A).
	otherOrg, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgB, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-node-2": 9}, otherOrg, "same cluster, different tenant")

	otherCluster, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterB, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-node-8": 7}, otherCluster, "same tenant, different cluster")

	// A cluster with no digests yields an empty map and no error; callers then
	// bound every node to one card rather than failing the whole payload.
	empty, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, "cccccccc-0000-4000-8000-00000000000c", start, end)
	require.NoError(t, err)
	assert.Empty(t, empty)
}

// TestQueryNodeGPUCards_PrefersPhysicalCards pins the #1094 precedence: the
// physical card count from distinct gpu_uuid wins, and the operator's
// advertised allocatable count (cards × time-slicing replicas) is only the
// fallback for payloads that carry no UUIDs. The fixture keeps the two numbers
// apart (2 cards / 8 slots) so a regression to slots cannot pass by accident.
func TestQueryNodeGPUCards_PrefersPhysicalCards(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 2)
	ensureNodeCardsPartitions(t, pool, start.AddDate(0, 0, -40), end)

	digests := []nodeCardsDigest{
		// Time-sliced node: 8 advertised slots, 2 physical cards observed.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-sliced", day: 0, cards: intPtr(8), physCards: intPtr(2), sampleCnt: 24},
		// Payload without UUID evidence: physical count unknown, fall back.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-no-uuid", day: 0, cards: intPtr(4), sampleCnt: 24},
		// Same node over two days, physical count only on the first: the
		// physical observation still wins over the advertised slots.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-mixed", day: 0, cards: intPtr(8), physCards: intPtr(2), sampleCnt: 24},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-mixed", day: 1, cards: intPtr(8), sampleCnt: 24},
	}
	for _, d := range digests {
		insertNodeCardsDigest(t, pool, start, d)
	}

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{
		"gpu-sliced":  2, // 2 physical cards, not the 8 advertised slots
		"gpu-no-uuid": 4, // fallback: no UUIDs, allocatable count is all we know
		"gpu-mixed":   2, // physical observation wins over a later no-UUID day
	}, cards, "physical card count from distinct gpu_uuid outranks advertised slots")
}

// TestQueryNodeGPUCards_PhysicalCountWithoutSlots is the case where only UUID
// evidence exists (no allocatable count reported at all): the physical count
// must still surface, and its absence from the fallback expression would be a
// NULL scan rather than a wrong number.
func TestQueryNodeGPUCards_PhysicalCountWithoutSlots(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	start := testutil.RecentStart()
	end := start
	ensureNodeCardsPartitions(t, pool, start.AddDate(0, 0, -40), end)

	insertNodeCardsDigest(t, pool, start, nodeCardsDigest{
		orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-cards-only",
		day: 0, physCards: intPtr(3), sampleCnt: 24,
	})

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-cards-only": 3}, cards,
		"a physical count with no advertised slot count still enters the inventory")
}
