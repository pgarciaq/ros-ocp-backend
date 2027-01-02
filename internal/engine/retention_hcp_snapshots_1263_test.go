package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestRetentionSweep_HCPSnapshotsPurgeBoundsDetailRows (#1263): the table is
// written per-manifest-delivery by the HCP topology persistence path and,
// before #1263, was deleted by nothing (migration 000199's comment claimed
// otherwise). The reader-aware purge must bound it: detail rows older than
// the effective cutoff are deleted; recent rows survive; the incarnations
// group-minimum complete row is PRESERVED (the zombie evaluation's
// incarnationStart depends on it); and the effective cutoff is the LATER of
// the digest-month cutoff and ROS_MAX_LOOKBACK_DAYS (the HCP API reads
// complete snapshots within the configured lookback).
//
// Fixture discipline (#779): unambiguous day-count distances.
func TestRetentionSweep_HCPSnapshotsPurgeBoundsDetailRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-hcp-snapshots-1263"

	// The fence is activated so the sweep's quota provider legs succeed and
	// the sweep's no-error contract can be pinned (the sibling pattern).
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool),
		"quota fence must activate for the sweep to run its provider legs")

	// The lookback default (90d) would widen the effective cutoff past
	// these fixtures; pin it LOW so the 1-month digest cutoff governs this
	// test's deletions (the lookback interaction has its own test below).
	t.Setenv("ROS_MAX_LOOKBACK_DAYS", "14")
	config.ResetForTest()

	now := time.Now().UTC()
	d := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }

	seed := func(manifest, hc, uid, observedAt string, complete bool) {
		_, err := pool.Exec(ctx, `
			INSERT INTO manifest_hcp_snapshots (
				manifest_id, org_id, cluster_uuid, hcp_namespace,
				hosted_cluster_id, hc_uid, observed_at, complete
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			manifest, orgID, testutil.TestClusterUUID, "ns-"+manifest, hc, uid, observedAt, complete)
		require.NoError(t, err, "seeding %s", manifest)
	}

	// Group "hc-a": the 70-day-old row is the group minimum (must be
	// PRESERVED — the sparse-snapshot zombie case); a 40-day-old detail row
	// in the same group is past the 1-month cutoff and deletable.
	seed("manifest-min", "hc-a", "uid-a", d(70), true)
	seed("manifest-detail", "hc-a", "uid-a", d(40), true)
	// A 1-day-old row inside the cutoff: survives.
	seed("manifest-recent", "hc-a", "uid-a", d(1), true)
	// An incomplete 40-day-old row: no reader touches incomplete rows;
	// deleted past the cutoff.
	seed("manifest-incomplete", "hc-b", "uid-b", d(40), false)

	require.NoError(t, RunRetentionSweep(ctx, pool, 1), "the sweep must succeed")

	var minRows, detailRows, recentRows, incompleteRows int
	for _, q := range []struct {
		manifest string
		count    *int
	}{
		{"manifest-min", &minRows},
		{"manifest-detail", &detailRows},
		{"manifest-recent", &recentRows},
		{"manifest-incomplete", &incompleteRows},
	} {
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM manifest_hcp_snapshots WHERE org_id = $1 AND manifest_id = $2`,
			orgID, q.manifest).Scan(q.count))
	}
	assert.Equal(t, 1, minRows,
		"the 70-day-old group-minimum complete row must be PRESERVED: deleting it moves zombieIncarnationBound to the present and silences a valid advisory (the sparse-snapshot case)")
	assert.Zero(t, detailRows,
		"a 40-day-old non-minimum complete row must be deleted by the digest-month cutoff (1 month)")
	assert.Equal(t, 1, recentRows,
		"a 1-day-old row must survive the cutoff")
	assert.Zero(t, incompleteRows,
		"a 40-day-old incomplete row must be deleted: no reader filters it (every reader requires complete = TRUE)")
}

// TestRetentionSweep_HCPSnapshotsLookbackExceedsRetention: when
// ROS_MAX_LOOKBACK_DAYS exceeds the digest-month cutoff, the effective
// cutoff is the lookback — the HCP API's evidence EXISTS reads complete
// snapshots within the configured lookback, and retention must never cap
// that documented window.
func TestRetentionSweep_HCPSnapshotsLookbackExceedsRetention(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-hcp-snapshots-1263-lookback"

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool),
		"quota fence must activate for the sweep to run its provider legs")

	// Retention: 1 month (~30 days). Lookback: 90 days. A 70-day-old
	// complete non-minimum row is inside the lookback but past retention —
	// it must SURVIVE (the lookback wins). A 100-day-old row is past both —
	// deleted.
	t.Setenv("ROS_RETENTION_MONTHS", "1")
	t.Setenv("ROS_MAX_LOOKBACK_DAYS", "90")
	config.ResetForTest()
	cfg := config.GetConfig()
	require.Equal(t, 90, cfg.MaxLookbackDays, "lookback config must load")

	now := time.Now().UTC()
	d := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }

	seed := func(manifest, observedAt string) {
		_, err := pool.Exec(ctx, `
			INSERT INTO manifest_hcp_snapshots (
				manifest_id, org_id, cluster_uuid, hcp_namespace,
				hosted_cluster_id, hc_uid, observed_at, complete
			) VALUES ($1, $2, $3, $4, $5, $6, $7, TRUE)`,
			manifest, orgID, testutil.TestClusterUUID, "ns-"+manifest, "hc-x", "uid-x", observedAt)
		require.NoError(t, err, "seeding %s", manifest)
	}
	// One group ("hc-x"/"uid-x") with three rows so the group-min
	// preservation does not mask the cutoff semantics. The TRUE group
	// minimum is the 120-day row; every other row's survival is decided by
	// the cutoff alone.
	seed("manifest-group-min", d(120))
	seed("manifest-inside-lookback", d(70))
	seed("manifest-past-cutoff", d(100))

	require.NoError(t, RunRetentionSweep(ctx, pool, 1), "the sweep must succeed")

	var minRows, insideRows, pastRows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM manifest_hcp_snapshots WHERE org_id = $1 AND manifest_id = 'manifest-group-min'`,
		orgID).Scan(&minRows))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM manifest_hcp_snapshots WHERE org_id = $1 AND manifest_id = 'manifest-inside-lookback'`,
		orgID).Scan(&insideRows))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM manifest_hcp_snapshots WHERE org_id = $1 AND manifest_id = 'manifest-past-cutoff'`,
		orgID).Scan(&pastRows))
	assert.Equal(t, 1, minRows,
		"the 120-day-old group minimum is preserved unconditionally (zombie incarnation evidence)")
	assert.Equal(t, 1, insideRows,
		"a 70-day-old NON-minimum complete row inside the 90-day lookback must SURVIVE a 1-month retention: the effective window is the LONGER of the two, and this row's survival proves it (it is not the group minimum and is past the retention cutoff)")
	assert.Zero(t, pastRows,
		"a 100-day-old non-minimum row — past the 90-day lookback and the 1-month retention — must be deleted")
}
