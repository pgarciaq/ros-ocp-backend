package engine

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestMigration_000218_AdvisoriesMgmtPK pins the narrowing down-migration's
// contract after #1056.
//
// #763 introduced the 4-column key (org_id, hc_cluster_id, window_start,
// management_cluster_uuid) and its down migration collapsed multi-farm rows to
// the greatest (expires_at, management_cluster_uuid). #1056 (owner policy,
// migrations/README.md "Policy (owner decisions 2026-11-12/13): fail loud,
// never delete silently") superseded that: a later expires_at is not "the
// better advisory" — the rows describe different management clusters — so the
// down must refuse and let the operator decide which farm keeps its advisory.
//
// This test walks the full operator path the acceptance criterion describes:
// collision data seeded → down aborts naming the migration and leaves every row
// unchanged → deliberate dedupe → down succeeds and restores the 3-column key →
// up restores the 4-column key.
func TestMigration_000218_AdvisoriesMgmtPK(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	// Up state: the 4-column key.
	assert.Equal(t,
		[]string{"org_id", "hc_cluster_id", "window_start", "management_cluster_uuid"},
		queryPrimaryKeyColumns(t, pool, "hcp_correlation_advisories"),
		"the #763 key must include management_cluster_uuid")

	org := testutil.TestOrgID + "-mig-763"
	ws := time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)
	we := ws.Add(time.Hour)
	farmA := "11111111-1111-4111-8111-111111111111"
	farmB := "22222222-2222-4222-8222-222222222222"
	seed := func(mgmt, hc string, expires time.Time) {
		_, err := pool.Exec(ctx, `
			INSERT INTO hcp_correlation_advisories (
				org_id, hc_cluster_id, management_cluster_uuid, window_start, window_end,
				verdict, confidence, h_p99_s, h_threshold_s, c_ratio, n_signals, expires_at
			) VALUES ($1, $2, $3, $4, $5, 'tune_noisy_webhook', 'high', 3, 0.3, NULL, '{}', $6)`,
			org, hc, mgmt, ws, we, expires)
		require.NoError(t, err)
	}
	countRows := func() (shared, perHC int) {
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM hcp_correlation_advisories
			 WHERE org_id = $1 AND hc_cluster_id = ''`, org).Scan(&shared))
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM hcp_correlation_advisories
			 WHERE org_id = $1 AND hc_cluster_id <> ''`, org).Scan(&perHC))
		return shared, perHC
	}

	// Two farms' shared-plane rows in one org/window (only insertable under the
	// 4-column key), plus an unrelated per-HC row.
	seed(farmA, "", ws.Add(time.Hour))
	seed(farmB, "", ws.Add(2*time.Hour))
	seed(farmA, "hc-mig-763", ws.Add(time.Hour))

	downSQL, err := os.ReadFile("../../migrations/000218_hcp_advisories_mgmt_pk.down.sql")
	require.NoError(t, err)

	// 1. Collision present: the down must refuse, name itself, and delete nothing.
	_, err = pool.Exec(ctx, string(downSQL))
	require.Error(t, err, "the down migration must refuse multi-farm rows, not pick a survivor")
	assert.Contains(t, err.Error(), "downgrade 000218 blocked: 1",
		"the guard must name the migration and the collision count")
	assert.Contains(t, err.Error(), "management cluster",
		"the guard must say why the rows cannot be represented")
	assert.Contains(t, err.Error(), "Deduplicate deliberately",
		"the guard must describe the remediation")

	assert.Equal(t,
		[]string{"org_id", "hc_cluster_id", "window_start", "management_cluster_uuid"},
		queryPrimaryKeyColumns(t, pool, "hcp_correlation_advisories"),
		"a refused downgrade must leave the schema untouched")
	shared, perHC := countRows()
	assert.Equal(t, 2, shared, "a refused downgrade must delete nothing")
	assert.Equal(t, 1, perHC, "a refused downgrade must leave per-HC rows alone")

	// 2. Deliberate dedupe: the operator decides which farm keeps the shared
	//    advisory. Then the down succeeds.
	_, err = pool.Exec(ctx,
		`DELETE FROM hcp_correlation_advisories
		 WHERE org_id = $1 AND hc_cluster_id = '' AND management_cluster_uuid = $2`,
		org, farmA)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, string(downSQL))
	require.NoError(t, err, "after the documented dedupe the down must run")
	assert.Equal(t, []string{"org_id", "hc_cluster_id", "window_start"},
		queryPrimaryKeyColumns(t, pool, "hcp_correlation_advisories"),
		"the down must restore the 3-column key")
	shared, perHC = countRows()
	assert.Equal(t, 1, shared, "the deliberately kept farm row survives")
	assert.Equal(t, 1, perHC, "per-HC rows are not part of the narrowing")

	// 3. Round trip: the up restores the 4-column key — and purges the
	//    surviving shared-plane row (pre-fix rows may be undetectably mixed;
	//    farms with live evidence re-fire within the hour).
	upSQL, err := os.ReadFile("../../migrations/000218_hcp_advisories_mgmt_pk.up.sql")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, string(upSQL))
	require.NoError(t, err)
	assert.Equal(t,
		[]string{"org_id", "hc_cluster_id", "window_start", "management_cluster_uuid"},
		queryPrimaryKeyColumns(t, pool, "hcp_correlation_advisories"))
	shared, perHC = countRows()
	assert.Equal(t, 0, shared,
		"the up must purge pre-existing shared-plane rows (undetectably mixed pre-fix)")
	assert.Equal(t, 1, perHC, "per-HC rows survive the up's purge")

	// 4. After the up re-applies, two farms coexist in one org/window again.
	seed(farmA, "", ws.Add(3*time.Hour))
	seed(farmB, "", ws.Add(3*time.Hour))
	shared, _ = countRows()
	assert.Equal(t, 2, shared,
		"after the up re-applies, two farms must coexist in one org/window again")
}
