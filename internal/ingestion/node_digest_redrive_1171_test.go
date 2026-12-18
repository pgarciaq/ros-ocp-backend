package ingestion

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgdigest"
)

func int64Ptr(v int64) *int64 { return &v }

// #1171 (V21-LEG5-DATA-10): both node writers assigned node_gpu_cards and
// node_gpu_cards_physical straight from EXCLUDED, so a re-drive whose payload
// carried no gpu_uuid erased a card count an earlier drive had captured — the
// inventory silently dropped to "unknown" and the Tier-B/time-slicing savings
// with it. The server writer keeps the stored count (COALESCE) and only clears
// the physical marker when an incoming row supplies its own count.
func TestFlushNodeDigests_RedriveWithoutUUIDsKeepsGPUCards(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-node-redrive-server"
	clusterUUID := testutil.TestClusterUUID
	start := testutil.RecentStart()
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)

	withUUIDs := []MetricRow{
		{IntervalStart: day, Node: "gpu-redrive", GPUUUID: "GPU-111", NodeAllocatableGPUCount: 8, CPUUsageMC: 100, MemUsageKiB: 500},
		{IntervalStart: day.Add(time.Hour), Node: "gpu-redrive", GPUUUID: "GPU-222", NodeAllocatableGPUCount: 8, CPUUsageMC: 90, MemUsageKiB: 500},
	}
	acc := AggregateNodeDigests(withUUIDs)
	require.Len(t, acc, 1)
	require.NoError(t, FlushNodeDigests(ctx, pool, acc, orgID, clusterUUID, 0.93))

	read := func() (*int64, bool) {
		t.Helper()
		var cards *int64
		var physical bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT node_gpu_cards, node_gpu_cards_physical FROM daily_node_digests
			WHERE org_id = $1 AND cluster_uuid = $2 AND node = 'gpu-redrive'
			  AND bucket_date = $3 AND schedule_type = 'all_hours'`,
			orgID, clusterUUID, day.Format("2006-01-02")).Scan(&cards, &physical))
		return cards, physical
	}

	cards, physical := read()
	require.NotNil(t, cards, "the first drive carries two distinct UUIDs")
	assert.Equal(t, int64(2), *cards)
	assert.True(t, physical)

	// Re-drive the SAME node-day with a payload whose rows carry no gpu_uuid.
	withoutUUIDs := []MetricRow{
		{IntervalStart: day, Node: "gpu-redrive", NodeAllocatableGPUCount: 8, CPUUsageMC: 110, MemUsageKiB: 520},
		{IntervalStart: day.Add(time.Hour), Node: "gpu-redrive", NodeAllocatableGPUCount: 8, CPUUsageMC: 95, MemUsageKiB: 510},
	}
	redrive := AggregateNodeDigests(withoutUUIDs)
	require.Len(t, redrive, 1)
	require.NoError(t, FlushNodeDigests(ctx, pool, redrive, orgID, clusterUUID, 0.93))

	cards, physical = read()
	require.NotNil(t, cards,
		"a re-drive without UUIDs must keep the stored card count, not erase captured evidence (#1171 S17-03)")
	assert.Equal(t, int64(2), *cards)
	assert.True(t, physical,
		"the physical marker must survive too: the stored count is still the UUID-derived one")

	// An incoming row that DOES carry a count replaces it (the rule is
	// freshness-keeping, not write-once).
	withOneCard := []MetricRow{
		{IntervalStart: day, Node: "gpu-redrive", GPUUUID: "GPU-333", NodeAllocatableGPUCount: 8, CPUUsageMC: 120, MemUsageKiB: 530},
	}
	require.NoError(t, FlushNodeDigests(ctx, pool, AggregateNodeDigests(withOneCard), orgID, clusterUUID, 0.93))

	cards, physical = read()
	require.NotNil(t, cards)
	assert.Equal(t, int64(1), *cards, "a drive that does carry UUIDs must update the count")
	assert.True(t, physical)
}

// #1171 (S17-03), CLI twin: librobne/pgdigest has its own node upsert, which
// carried the same unconditional assignment. Fixing only the server writer
// would leave `robne ingest` erasing the same evidence.
func TestPgdigestWriteNodeDigests_RedriveWithoutCardsKeepsGPUCards(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-node-redrive-cli"
	clusterUUID := testutil.TestClusterUUID
	start := testutil.RecentStart()
	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)

	base := node.DigestRow{
		BucketDate:     day,
		Node:           "gpu-redrive-cli",
		SampleCount:    2,
		NodeGPUCount:   int64Ptr(8),
		MaxCPUAllocMC:  int64Ptr(4000),
		MaxMemAllocKiB: int64Ptr(8 << 20),
	}
	first := base
	first.NodeGPUCards = int64Ptr(2)
	first.NodeGPUCardsPhysical = true
	require.NoError(t, pgdigest.WriteNodeDigests(ctx, pool, orgID, clusterUUID, []node.DigestRow{first}))

	read := func() (*int64, bool) {
		t.Helper()
		var cards *int64
		var physical bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT node_gpu_cards, node_gpu_cards_physical FROM daily_node_digests
			WHERE org_id = $1 AND cluster_uuid = $2 AND node = 'gpu-redrive-cli'
			  AND bucket_date = $3 AND schedule_type = 'all_hours'`,
			orgID, clusterUUID, day.Format("2006-01-02")).Scan(&cards, &physical))
		return cards, physical
	}

	cards, physical := read()
	require.NotNil(t, cards)
	assert.Equal(t, int64(2), *cards)
	assert.True(t, physical)

	// The CLI re-drive: no UUID evidence in this pass, so NodeGPUCards is nil.
	second := base
	second.SampleCount = 4
	require.NoError(t, pgdigest.WriteNodeDigests(ctx, pool, orgID, clusterUUID, []node.DigestRow{second}))

	cards, physical = read()
	require.NotNil(t, cards,
		"the CLI writer must keep a card count a previous pass captured (#1171 S17-03)")
	assert.Equal(t, int64(2), *cards)
	assert.True(t, physical)
}
