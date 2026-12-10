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
	physCards *int // node_gpu_cards: the physical count from distinct gpu_uuid (#1094)
	// verified is node_gpu_cards_physical (#1163): true only when the writer
	// counted distinct gpu_uuid and no MIG slice was present. A row written
	// before the marker existed has false and reads unknown, however large its
	// physCards value looks.
	verified  bool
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
			sample_count, node_gpu_count, node_gpu_cards, node_gpu_cards_physical
		) VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (org_id, cluster_uuid, node, bucket_date, schedule_type) DO UPDATE
		SET sample_count = EXCLUDED.sample_count,
		    node_gpu_count = EXCLUDED.node_gpu_count,
		    node_gpu_cards = EXCLUDED.node_gpu_cards,
		    node_gpu_cards_physical = EXCLUDED.node_gpu_cards_physical`,
		start.AddDate(0, 0, d.day), d.orgID, d.cluster, d.node, schedule, d.sampleCnt, d.cards, d.physCards, d.verified)
	require.NoError(t, err, "insert digest for %s", d.node)
}

func intPtr(v int) *int { return &v }

// TestQueryNodeGPUCards_InventorySemantics pins every clause of the inventory
// read with distinct numbers, so a wrong rule cannot pass by coincidence:
//
//   - two nodes report different verified counts (2 and 8) → exact values;
//   - a node with no GPU evidence, and a node reporting 0, are absent;
//   - a business_hours-only row does not contribute (schedule filter);
//   - the LATEST verified day wins over a larger earlier one (5 / 2 / 1 → 1).
//     This is the P1 rule (V21-LEG5-SVC-A-01-S10): the older 5 is larger, so a
//     window MAX cannot pass here;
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
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-2", day: 0, physCards: intPtr(2), verified: true, sampleCnt: 11},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-8", day: 0, physCards: intPtr(8), verified: true, sampleCnt: 13},

		// No GPU evidence at all: zero and NULL must both stay out of the map
		// (the one-card fallback applies, never "0 cards").
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-zero", day: 0, cards: intPtr(0), sampleCnt: 19},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-null", day: 0, cards: nil, sampleCnt: 23},

		// Business-hours-only node: the schedule filter must exclude it even
		// though it reports a verified count.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-bh-only", day: 0, schedule: "business_hours", physCards: intPtr(6), verified: true, sampleCnt: 29},

		// Same node, several verified days, largest first: 5 on day 0, 2 on
		// day 3, 1 on day 5. The latest day is the smallest one, so "latest
		// wins" and a window MAX give different answers (1 vs 5).
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-latest", day: 0, physCards: intPtr(5), verified: true, sampleCnt: 31},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-latest", day: 3, physCards: intPtr(2), verified: true, sampleCnt: 37},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-latest", day: 5, physCards: intPtr(1), verified: true, sampleCnt: 41},

		// Outside the window: must not raise gpu-window-node into the map.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-window-node", day: -20, physCards: intPtr(12), verified: true, sampleCnt: 43},

		// Another tenant on the same cluster: must not raise gpu-node-2 above 2.
		{orgID: nodeCardsOrgB, cluster: nodeCardsClusterA, node: "gpu-node-2", day: 0, physCards: intPtr(9), verified: true, sampleCnt: 47},

		// Same tenant, another cluster: must not raise gpu-node-8 above 8.
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterB, node: "gpu-node-8", day: 0, physCards: intPtr(7), verified: true, sampleCnt: 53},
	}
	for _, d := range digests {
		insertNodeCardsDigest(t, pool, start, d)
	}

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{
		"gpu-node-2":      2,
		"gpu-node-8":      8,
		"gpu-node-latest": 1,
	}, cards, "exact inventory: zero/NULL/business_hours/out-of-window/other-tenant/other-cluster rows excluded, latest day per node")

	// Every excluded row has a distinct count; name them so a regression reads
	// as "the filter stopped filtering" instead of a bare map diff.
	assert.NotContains(t, cards, "gpu-node-zero", "no GPU evidence is absent, not zero cards")
	assert.NotContains(t, cards, "gpu-node-null", "no GPU evidence is absent, not zero cards")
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

// TestQueryNodeGPUCards_VerifiedCountsOnly pins the marker (#1163). Every row
// below carries a number large enough that honouring it would be visible, and
// only the verified one is a card count:
//
//   - gpu-sliced reports 8 slots and 2 verified cards → 2;
//   - gpu-no-uuid reports 4 slots and no card count → 1 (unknown), where the
//     pre-#1163 fallback returned the slot count;
//   - gpu-legacy carries 4 in node_gpu_cards but was written before the marker
//     existed → 1 (unknown), not 4;
//   - gpu-mixed is verified with 2 cards on day 0 and unverified with 8 slots
//     on day 1 → 1, because the latest day cannot be trusted and falling back
//     to the older verified day would reintroduce the staleness the latest-day
//     rule removes.
func TestQueryNodeGPUCards_VerifiedCountsOnly(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 2)
	ensureNodeCardsPartitions(t, pool, start.AddDate(0, 0, -40), end)

	digests := []nodeCardsDigest{
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-sliced", day: 0, cards: intPtr(8), physCards: intPtr(2), verified: true, sampleCnt: 24},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-no-uuid", day: 0, cards: intPtr(4), sampleCnt: 24},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-legacy", day: 0, physCards: intPtr(4), sampleCnt: 24},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-mixed", day: 0, physCards: intPtr(2), verified: true, sampleCnt: 24},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-mixed", day: 1, cards: intPtr(8), sampleCnt: 24},
	}
	for _, d := range digests {
		insertNodeCardsDigest(t, pool, start, d)
	}

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{
		"gpu-sliced":  2,
		"gpu-no-uuid": 1,
		"gpu-legacy":  1,
		"gpu-mixed":   1,
	}, cards, "only a verified physical count is a card count; everything else bounds to one card")
}

// TestQueryNodeGPUCards_PhysicalCountWithoutSlots is the case where only UUID
// evidence exists (no allocatable count reported at all): the verified count
// must still surface rather than being dropped by the scan.
func TestQueryNodeGPUCards_PhysicalCountWithoutSlots(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	start := testutil.RecentStart()
	end := start
	ensureNodeCardsPartitions(t, pool, start.AddDate(0, 0, -40), end)

	insertNodeCardsDigest(t, pool, start, nodeCardsDigest{
		orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-cards-only",
		day: 0, physCards: intPtr(3), verified: true, sampleCnt: 24,
	})

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-cards-only": 3}, cards,
		"a verified physical count with no advertised slot count still enters the inventory")
}
