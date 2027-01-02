package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestRetentionSweep_QuotaDigestsDatePurged (#1262): daily_namespace_quota_digests
// is a plain table written unconditionally by the namespace ingest path and,
// before #1262, by nothing ever deleted. The date-based digest-month purge
// (dateRetainedTables) must bound it: rows older than the cutoff are deleted,
// recent rows survive.
//
// Fixture discipline (#779 / the Jan-1 flake campaign): the old row is 70 days
// old and the recent row is 1 day old against a 1-month cutoff — the
// classification is unambiguous on every calendar date; no month-boundary
// arithmetic.
func TestRetentionSweep_QuotaDigestsDatePurged(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-quota-digest-retention-1262"

	// #1233 Task 6: production quota retention is fenced. Seed while the
	// fence is INACTIVE (SetupTestDB's reset guarantees that), then activate
	// it so the sweep runs under production-like fencing — the purge must
	// attest transaction-locally or the DELETE raises 42501.
	now := time.Now().UTC()
	oldDate := now.AddDate(0, 0, -70)
	recentDate := now.AddDate(0, 0, -1)

	seed := `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date
		) VALUES
			($1, $2, 'ns-a', 'quota-a', $3),
			($1, $2, 'ns-a', 'quota-a', $4)`
	_, err := pool.Exec(ctx, seed, orgID, testutil.TestClusterUUID, oldDate.Format("2006-01-02"), recentDate.Format("2006-01-02"))
	require.NoError(t, err, "seeding daily_namespace_quota_digests (fence inactive)")

	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool), "quota fence must activate for the sweep to run fenced")

	require.NoError(t, RunRetentionSweep(ctx, pool, 1), "the sweep must succeed")

	var oldRows, recentRows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND report_date = $2`,
		orgID, oldDate.Format("2006-01-02")).Scan(&oldRows))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND report_date = $2`,
		orgID, recentDate.Format("2006-01-02")).Scan(&recentRows))

	assert.Zero(t, oldRows,
		"a 70-day-old quota digest row must be deleted by the digest-month date purge (cutoff 1 month)")
	assert.Equal(t, 1, recentRows,
		"a 1-day-old quota digest row must survive the digest-month date purge")
}

// TestRetentionSweep_QuotaDigestsPurgeWithFenceInactive: the fenced purge's
// fallback path — with the fence never activated (pre-#1233-activation
// deployments, tooling), the statement triggers do not block unattested
// deletes, and the purge must still bound the table with a plain delete.
// The purge is called DIRECTLY (not through RunRetentionSweep) so the
// no-error contract is pinned without the quota providers' legitimate
// fail-closed refusal muddying the assertion.
func TestRetentionSweep_QuotaDigestsPurgeWithFenceInactive(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-quota-digest-retention-1262-inactive"

	// SetupTestDB guarantees the fence is INACTIVE; do not activate it.
	now := time.Now().UTC()
	oldDate := now.AddDate(0, 0, -70)
	recentDate := now.AddDate(0, 0, -1)

	seed := `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date
		) VALUES
			($1, $2, 'ns-a', 'quota-a', $3),
			($1, $2, 'ns-a', 'quota-a', $4)`
	_, err := pool.Exec(ctx, seed, orgID, testutil.TestClusterUUID, oldDate.Format("2006-01-02"), recentDate.Format("2006-01-02"))
	require.NoError(t, err, "seeding with the fence inactive")

	purged, err := purgeDateRetainedTable(ctx, pool,
		RetentionTable{Table: "daily_namespace_quota_digests", DateColumn: "report_date", Fenced: true},
		now.AddDate(0, -1, 0))
	require.NoError(t, err, "the direct purge must succeed with the fence inactive (plain-delete fallback)")
	assert.Equal(t, int64(1), purged, "exactly the 70-day-old row is deleted")

	var oldRows, recentRows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND report_date = $2`,
		orgID, oldDate.Format("2006-01-02")).Scan(&oldRows))
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1 AND report_date = $2`,
		orgID, recentDate.Format("2006-01-02")).Scan(&recentRows))
	assert.Zero(t, oldRows,
		"a 70-day-old quota digest row must be deleted even when the fence is inactive (plain-delete fallback)")
	assert.Equal(t, 1, recentRows,
		"a 1-day-old quota digest row must survive the inactive-fence fallback delete")
}
