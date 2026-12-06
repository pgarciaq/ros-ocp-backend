package correlate

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// seedZombieSnapshotIncarnation writes one complete association snapshot for
// one HCP namespace carrying an incarnation UID. The manifest id is part of
// the PK, so a predecessor and a successor of the same spec.clusterID can
// coexist when both are retained.
func seedZombieSnapshotIncarnation(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgID, mgmt, hc, ns, hcUID, manifest string, observed time.Time) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO manifest_hcp_snapshots (
			manifest_id, org_id, cluster_uuid, hcp_namespace,
			hosted_cluster_id, hc_uid, observed_at, complete
		) VALUES ($1,$2,$3,$4,$5,$6,$7,TRUE)
		ON CONFLICT (manifest_id, hcp_namespace) DO UPDATE SET
			hc_uid = EXCLUDED.hc_uid, observed_at = EXCLUDED.observed_at`,
		manifest, orgID, mgmt, ns, hc, hcUID, observed.UTC())
	require.NoError(t, err)
}

// zombieIncarnationFixture seeds the standard idle fixture — 14 idle days of
// guest digests plus a provisioned control plane under "clusters-hc9" — and
// then clears the association snapshots, which callers own.
func zombieIncarnationFixture(t *testing.T, orgID string) *pgxpool.Pool {
	t.Helper()
	pool := zombieFixture(t, orgID, zMgmt1, zHC1, idleHosted(0, nil), mgmtOn())
	ctx := context.Background()
	_, err := pool.Exec(ctx, `DELETE FROM manifest_hcp_snapshots WHERE org_id = $1`, orgID)
	require.NoError(t, err)
	return pool
}

// #1069: a HostedCluster recreated under the same spec.clusterID keeps its
// cluster id but gets a new HcUID. The idle leg reads digests keyed by that
// id, so a successor is judged on whatever the predecessor left in the
// trailing window.
//
// The reported shape: the predecessor uploaded container payloads but no
// topology, so only the successor's association snapshots exist and the
// namespace resolves to it (strict incarnation rule satisfied). The successor
// is one hour old and its own CP is provisioned; the 14-day window is all
// predecessor idle days. Before the fix that is a HIGH-confidence
// review_unused_hosted_cluster for a cluster that has not existed for a day.
func TestZombie_RecreatedIncarnationHasNoHistory(t *testing.T) {
	org := testutil.TestOrgID + "-z-incarnation-recreated"
	pool := zombieIncarnationFixture(t, org)
	ctx := context.Background()
	now := time.Now().UTC()

	seedZombieSnapshotIncarnation(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc9",
		"uid-successor", "z-inc-successor-"+t.Name(), now.Add(-time.Hour))

	fired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	assert.Equal(t, 0, fired,
		"a recreated incarnation must start with no history: the predecessor's idle days are not evidence for it")
	assert.Empty(t, zombieAdvisories(t, ctx, pool, org))
}

// The bound is the incarnation's FIRST observation, not its latest: a cluster
// that has been up for months keeps evaluating, otherwise every established
// cluster would be silenced as soon as its newest snapshot landed.
func TestZombie_EstablishedIncarnationStillFires(t *testing.T) {
	org := testutil.TestOrgID + "-z-incarnation-established"
	pool := zombieIncarnationFixture(t, org)
	ctx := context.Background()
	now := time.Now().UTC()

	seedZombieSnapshotIncarnation(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc9",
		"uid-stable", "z-inc-first-"+t.Name(), now.AddDate(0, 0, -30))
	seedZombieSnapshotIncarnation(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc9",
		"uid-stable", "z-inc-latest-"+t.Name(), now.Add(-time.Hour))

	fired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	assert.Equal(t, 1, fired,
		"an incarnation whose first observation predates the window still fires on idle evidence")
}

// Two fresh snapshots claiming the same spec.clusterID with different HcUIDs
// are ambiguous: one incarnation may be established while the other is brand
// new, and nothing in the digest key tells them apart. Precision-first is to
// evaluate neither rather than pick one — picking the established UID would
// judge the newcomer on the other's history.
func TestZombie_AmbiguousIncarnationsAreSilent(t *testing.T) {
	org := testutil.TestOrgID + "-z-incarnation-ambiguous"
	pool := zombieIncarnationFixture(t, org)
	ctx := context.Background()
	now := time.Now().UTC()

	// The established incarnation is still reporting (fresh) but its first
	// observation is 20 days old, so a MIN(hc_uid) pick would evaluate and
	// fire on the idle window. The guard must stop that.
	seedZombieSnapshotIncarnation(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc9",
		"aaa-established", "z-inc-a-old-"+t.Name(), now.AddDate(0, 0, -20))
	seedZombieSnapshotIncarnation(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc9",
		"aaa-established", "z-inc-a-new-"+t.Name(), now.Add(-2*time.Hour))
	seedZombieSnapshotIncarnation(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc10",
		"zzz-newcomer", "z-inc-b-"+t.Name(), now.Add(-time.Hour))

	fired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	assert.Equal(t, 0, fired, "two fresh incarnations are unproven identity — silence, never a guess")
	assert.Empty(t, zombieAdvisories(t, ctx, pool, org))
}

// Snapshot rows without an incarnation signal (the migration default, and
// reporters that never sent hcUID) keep the pre-#1069 evaluation: identity
// cannot be invented, and silencing every legacy deployment would be a
// behavior change outside this issue.
func TestZombie_LegacySnapshotWithoutHcUIDStillEvaluates(t *testing.T) {
	org := testutil.TestOrgID + "-z-incarnation-legacy"
	pool := zombieIncarnationFixture(t, org)
	ctx := context.Background()
	seedZombieSnapshot(t, ctx, pool, org, zMgmt1, zHC1, "clusters-hc9",
		"z-inc-legacy-"+t.Name(), time.Now().UTC().Add(-time.Hour))

	fired, err := RunZombieCycle(ctx, pool)
	require.NoError(t, err)
	assert.Equal(t, 1, fired, "no incarnation signal means no bound — the legacy path is unchanged")
}

// The short lane shares the idle leg, so it must not inherit predecessor
// history either. Same recreated shape, three parked NodePool days.
func TestZombieShort_RecreatedIncarnationHasNoHistory(t *testing.T) {
	org := testutil.TestOrgID + "-z-short-incarnation"
	pool := shortFixture(t, org, zShortMg, zShortHC, 3)
	ctx := context.Background()
	now := time.Now().UTC()
	_, err := pool.Exec(ctx, `DELETE FROM manifest_hcp_snapshots WHERE org_id = $1`, org)
	require.NoError(t, err)
	seedZombieSnapshotIncarnation(t, ctx, pool, org, zShortMg, zShortHC, "clusters-hc9",
		"uid-successor", "z-short-inc-"+t.Name(), now.Add(-time.Hour))

	fired, err := RunZombieShortCycle(ctx, pool)
	require.NoError(t, err)
	assert.Equal(t, 0, fired, "the short lane must honour the incarnation bound too")
}
