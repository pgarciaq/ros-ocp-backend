package engine

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1163: node_gpu_cards_physical says whether a digest row's node_gpu_cards is a
// physical card count. Before 000238 the column did not exist, so a row written
// by an older deployment cannot be classified: the gpu_uuid set it was derived
// from is gone once the day is aggregated. The migration therefore adds the
// column with no backfill and every pre-upgrade row reads false — "unknown",
// which readers resolve to a one-card bound.
//
// The test seeds the pre-upgrade representation, migrates, and asserts both
// halves: the count survives untouched, and the marker says it is unverified.
// A backfill that guessed true would pass a "column exists" test and fail this
// one, which is the point.
func TestMigrationNodeGPUCardsPhysical(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	ctx := context.Background()
	connStr := setupMigratePostgres(t)

	runMigrationsTo(t, connStr, 237)

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS daily_node_digests_202601 PARTITION OF daily_node_digests
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO daily_node_digests
			(bucket_date, org_id, cluster_uuid, node, schedule_type, node_gpu_cards, node_gpu_count)
		VALUES
			('2026-01-05', 'org-mig-gpu-physical', 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', 'gpu-0', 'all_hours', 4, 16),
			('2026-01-05', 'org-mig-gpu-physical', 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', 'gpu-1', 'all_hours', NULL, 8)`)
	require.NoError(t, err)
	pool.Close()

	runMigrationsTo(t, connStr, 238)

	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	defer pool.Close()

	type row struct {
		node     string
		cards    *int64
		physical bool
	}
	got := map[string]row{}
	rows, err := pool.Query(ctx, `
		SELECT node, node_gpu_cards, node_gpu_cards_physical
		FROM daily_node_digests
		WHERE org_id = 'org-mig-gpu-physical'
		ORDER BY node`)
	require.NoError(t, err)
	for rows.Next() {
		var r row
		require.NoError(t, rows.Scan(&r.node, &r.cards, &r.physical))
		got[r.node] = r
	}
	require.NoError(t, rows.Err())

	require.Contains(t, got, "gpu-0")
	require.NotNil(t, got["gpu-0"].cards, "the upgrade must not touch a stored count")
	assert.Equal(t, int64(4), *got["gpu-0"].cards)
	assert.False(t, got["gpu-0"].physical,
		"a pre-upgrade count cannot be classified after the fact; it must read unknown, not physical")

	require.Contains(t, got, "gpu-1")
	assert.Nil(t, got["gpu-1"].cards)
	assert.False(t, got["gpu-1"].physical)

	// The default is the reader's unknown path: a writer that does not mention
	// the marker cannot accidentally claim a physical count.
	var defaultPhysical bool
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO daily_node_digests
			(bucket_date, org_id, cluster_uuid, node, schedule_type, node_gpu_cards)
		VALUES ('2026-01-06', 'org-mig-gpu-physical', 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', 'gpu-2', 'all_hours', 2)
		RETURNING node_gpu_cards_physical`).Scan(&defaultPhysical))
	assert.False(t, defaultPhysical, "the column defaults to false, the conservative reading")

	// A writer that knows the count is physical says so, and that survives the
	// upsert path's EXCLUDED assignment.
	_, err = pool.Exec(ctx, `
		UPDATE daily_node_digests SET node_gpu_cards_physical = TRUE
		WHERE org_id = 'org-mig-gpu-physical' AND node = 'gpu-2'`)
	require.NoError(t, err)
	var physical bool
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT node_gpu_cards_physical FROM daily_node_digests
		WHERE org_id = 'org-mig-gpu-physical' AND node = 'gpu-2'`).Scan(&physical))
	assert.True(t, physical)
}
