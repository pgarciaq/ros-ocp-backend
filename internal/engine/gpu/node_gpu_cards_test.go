package gpu

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end,
		[]string{"gpu-node-2", "gpu-node-8", "gpu-node-latest", "gpu-node-zero", "gpu-node-null", "gpu-node-bh-only", "gpu-window-node"})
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
	otherOrg, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgB, nodeCardsClusterA, start, end, []string{"gpu-node-2", "gpu-node-8"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-node-2": 9}, otherOrg, "same cluster, different tenant")

	otherCluster, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterB, start, end, []string{"gpu-node-8"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-node-8": 7}, otherCluster, "same tenant, different cluster")

	// A cluster with no digests yields an empty map and no error; callers then
	// bound every node to one card rather than failing the whole payload.
	empty, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, "cccccccc-0000-4000-8000-00000000000c", start, end, []string{"gpu-node-2"})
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

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end,
		[]string{"gpu-sliced", "gpu-no-uuid", "gpu-legacy", "gpu-mixed"})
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

	cards, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end, []string{"gpu-cards-only"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-cards-only": 3}, cards,
		"a verified physical count with no advertised slot count still enters the inventory")
}

// TestQueryNodeGPUCards_NodeSetScopesTheRead pins the #1189 contract: the read
// answers for the nodes the caller names and for nothing else. The callers are
// pages that already hold their node set, so the signature has no
// "every node" mode — and an empty set must not fall back to one, or the read
// silently becomes the whole-cluster scan this change removes.
func TestQueryNodeGPUCards_NodeSetScopesTheRead(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	start := testutil.RecentStart()
	end := start.AddDate(0, 0, 2)
	ensureNodeCardsPartitions(t, pool, start.AddDate(0, 0, -40), end)

	digests := []nodeCardsDigest{
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-2", day: 0, physCards: intPtr(2), verified: true, sampleCnt: 11},
		{orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: "gpu-node-8", day: 0, physCards: intPtr(8), verified: true, sampleCnt: 13},
		// Named by the caller in the "missing" case below, never seeded.
	}
	for _, d := range digests {
		insertNodeCardsDigest(t, pool, start, d)
	}

	// A subset returns exactly the subset's entries of the full map.
	all, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end, []string{"gpu-node-2", "gpu-node-8"})
	require.NoError(t, err)
	require.Equal(t, map[string]int{"gpu-node-2": 2, "gpu-node-8": 8}, all)

	subset, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end, []string{"gpu-node-8"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-node-8": 8}, subset,
		"the read must answer only the nodes it was given")

	// Callers pass what they hold: a page repeats a node once per model and
	// term, and a container may name no node at all. Neither may change the
	// answer, and duplicates must not become duplicate probes — the plan test
	// pins the probe count.
	deduped, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end,
		[]string{"gpu-node-8", "", "gpu-node-2", "gpu-node-8", "gpu-node-2", ""})
	require.NoError(t, err)
	assert.Equal(t, all, deduped, "empty names and duplicates are dropped, not answered differently")

	// A node the caller names but the window has no evidence for stays absent —
	// the call site then bounds it to one card. Returning it as 0 would read as
	// "no GPUs" and the one-card floor is what keeps the saving bounded.
	missing, err := QueryNodeGPUCards(ctx, pool, nodeCardsOrgA, nodeCardsClusterA, start, end, []string{"gpu-node-2", "gpu-node-absent"})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"gpu-node-2": 2}, missing,
		"a named node with no rows in the window stays absent of the map")

	// An empty set issues no query: a canceled context would surface as an error
	// if one were sent.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	none, err := QueryNodeGPUCards(canceled, pool, nodeCardsOrgA, nodeCardsClusterA, start, end, nil)
	require.NoError(t, err, "an empty node set must not query — it short-circuits")
	assert.Empty(t, none)
	none, err = QueryNodeGPUCards(canceled, pool, nodeCardsOrgA, nodeCardsClusterA, start, end, []string{"", ""})
	require.NoError(t, err, "names that all filter out must not query either")
	assert.Empty(t, none)
}

// explainPlanNode is the subset of a PostgreSQL JSON plan this test reads. The
// acceptance for #1189 is about shape and rows touched, not duration: a timing
// assertion would pass or fail on the host's load, while the plan says whether
// the read is one key probe per node.
type explainPlanNode struct {
	NodeType      string            `json:"Node Type"`
	RelationName  string            `json:"Relation Name"`
	IndexName     string            `json:"Index Name"`
	ScanDirection string            `json:"Scan Direction"`
	ActualRows    float64           `json:"Actual Rows"`
	ActualLoops   float64           `json:"Actual Loops"`
	Plans         []explainPlanNode `json:"Plans"`
}

type explainPlan struct {
	Plan explainPlanNode `json:"Plan"`
}

// walkExplainPlan visits every node of the plan tree.
func walkExplainPlan(n explainPlanNode, fn func(explainPlanNode)) {
	fn(n)
	for _, child := range n.Plans {
		walkExplainPlan(child, fn)
	}
}

// explainNodeGPUCards runs the shipped statement under EXPLAIN (ANALYZE, FORMAT
// JSON) and returns the plan tree. It reduces the node set through the same
// helper the function uses, so a duplicated name in the caller's set is visible
// here as the one probe it costs.
func explainNodeGPUCards(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID string, start, end time.Time, nodes []string) explainPlanNode {
	t.Helper()
	var raw []byte
	err := pool.QueryRow(context.Background(),
		"EXPLAIN (ANALYZE, FORMAT JSON) "+nodeGPUCardsSQL,
		nodeGPUCardsArgs(orgID, clusterUUID, start, end, nodeGPUCardsNames(nodes))...,
	).Scan(&raw)
	require.NoError(t, err, "explain the node card-inventory read")
	var plans []explainPlan
	require.NoError(t, json.Unmarshal(raw, &plans), "parse the JSON plan")
	require.Len(t, plans, 1)
	return plans[0].Plan
}

// TestQueryNodeGPUCards_ReadIsOneProbePerNode is the #1189 regression test. The
// defect was not a wrong number but a wrong shape: the read scanned every
// node-day in the window (30 per node here) to keep one row per node, so its
// cost grew with the window rather than the node count.
//
// The assertion is on the plan and the rows touched, never on elapsed time:
//
//   - one backward index probe per node over a digest index, LIMIT 1 — the
//     backward scan is what serves `bucket_date DESC` without a Sort;
//   - no Sort and no sequential/bitmap scan of the digest table;
//   - rows touched on daily_node_digests equal the node count, not the window's
//     node-days — and identical for a 30-day and a 90-day window over the same
//     nodes, which is what "flat in window length" means. Pre-#1189 both windows
//     touched 120 rows here.
func TestQueryNodeGPUCards_ReadIsOneProbePerNode(t *testing.T) {
	pool := testutil.SetupTestDB(t)

	// 30 consecutive days per node: a whole-window read touches 4 x 30 rows,
	// while one probe per node touches 4. The gap is what makes this test fail
	// loudly if the read reverts to the window scan.
	start := testutil.RecentStart().AddDate(0, 0, -29)
	end := testutil.RecentStart()
	ensureNodeCardsPartitions(t, pool, start, end)

	nodes := []string{"probe-node-a", "probe-node-b", "probe-node-c", "probe-node-d"}
	for _, name := range nodes {
		for day := 0; day < 30; day++ {
			insertNodeCardsDigest(t, pool, start, nodeCardsDigest{
				orgID: nodeCardsOrgA, cluster: nodeCardsClusterA, node: name,
				day: day, physCards: intPtr(2), verified: true, sampleCnt: 24,
			})
		}
	}

	type shape struct {
		probes      float64 // index-scan loops: one per node
		rowsTouched float64 // rows read from daily_node_digests
	}
	// The caller's set is what a page holds: the same node once per model and
	// term, plus containers that named no node. Neither may become an extra
	// probe.
	probed := append(append([]string{}, nodes...), nodes[0], nodes[0], "")
	measure := func(from, to time.Time) shape {
		plan := explainNodeGPUCards(t, pool, nodeCardsOrgA, nodeCardsClusterA, from, to, probed)
		var out shape
		var backwardKeyProbes int
		walkExplainPlan(plan, func(n explainPlanNode) {
			if strings.HasPrefix(n.RelationName, "daily_node_digests") {
				out.rowsTouched += n.ActualRows * n.ActualLoops
			}
			switch n.NodeType {
			case "Sort":
				t.Errorf("the read sorts: %s in the plan — the primary key's descending scan should serve bucket_date DESC, so a Sort means the ordering stopped riding the index", n.NodeType)
			case "Seq Scan", "Bitmap Heap Scan", "Bitmap Index Scan":
				if strings.HasPrefix(n.RelationName, "daily_node_digests") {
					t.Errorf("%s on %s: the read scans the window's node-days instead of probing per node (#1189)", n.NodeType, n.RelationName)
				}
			case "Index Scan", "Index Only Scan":
				// Either digest index serves the probe: the primary key
				// (org, cluster, node, bucket_date, schedule_type) and the
				// 000186 index (org, cluster, schedule_type, bucket_date,
				// node) both order a single node's days by bucket_date, so a
				// backward scan of either reaches the latest day first. The
				// direction is the load-bearing part — a forward scan would
				// answer the oldest day in the window.
				if !strings.HasPrefix(n.IndexName, "daily_node_digests") {
					break
				}
				if n.ScanDirection != "Backward" {
					t.Errorf("digest probe scans %q forward: LIMIT 1 would answer the oldest day in the window, not the latest", n.IndexName)
					break
				}
				backwardKeyProbes++
				out.probes += n.ActualLoops
			}
		})
		require.NotZero(t, backwardKeyProbes,
			"the plan has no backward index probe on daily_node_digests — the read is not one index probe per node")
		return out
	}

	month := measure(start, end)
	// The same four nodes, a 90-day window: the probes and the rows touched must
	// not move, because neither depends on how many days the window spans.
	quarter := measure(start.AddDate(0, 0, -60), end)

	for label, got := range map[string]shape{"30-day window": month, "90-day window": quarter} {
		assert.Equal(t, float64(len(nodes)), got.probes, "%s: one index probe per node", label)
		assert.Equal(t, float64(len(nodes)), got.rowsTouched,
			"%s: rows touched must be one per node, not one per node-day (a whole-window read touches %d)",
			label, len(nodes)*30)
	}
	assert.Equal(t, month.rowsTouched, quarter.rowsTouched,
		"the rows touched must be flat in window length, not proportional to it")
}

// TestContainerNodes_DistinctSortedAndEmpty pins the node set the two map-holding
// callers hand to QueryNodeGPUCards (#1189). A container map repeats a node once
// per container — the same node with several workloads is one probe, not several
// — and a container whose digests name no node contributes nothing. The order is
// sorted so the statement's argument list is identical between runs, which is
// what makes the plan test's rows-touched number reproducible.
func TestContainerNodes_DistinctSortedAndEmpty(t *testing.T) {
	nodeMap := map[GPUContainerKey]string{
		{Namespace: "ns", Workload: "wl-1", ContainerName: "c-1"}: "node-b",
		{Namespace: "ns", Workload: "wl-1", ContainerName: "c-2"}: "node-a",
		{Namespace: "ns", Workload: "wl-2", ContainerName: "c-3"}: "node-b",
		{Namespace: "ns", Workload: "wl-2", ContainerName: "c-4"}: "",
	}
	assert.Equal(t, []string{"node-a", "node-b"}, ContainerNodes(nodeMap),
		"distinct node names, sorted, with the node-less container dropped")

	assert.Empty(t, ContainerNodes(nil), "an empty map yields no nodes")
	assert.Empty(t, ContainerNodes(map[GPUContainerKey]string{{ContainerName: "c"}: ""}),
		"a map of node-less containers yields no nodes")
}
