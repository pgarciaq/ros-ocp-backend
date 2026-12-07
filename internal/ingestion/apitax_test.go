package ingestion

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestParseAPITaxRows_Golden parses the shared golden fixture (thin W5
// contract: webhook|window|le|bucket|total|rejected|collected|source).
// The operator side must byte-match this file.
func TestParseAPITaxRows_Golden(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "apitax_golden.csv"))
	require.NoError(t, err)
	rows, err := ParseAPITaxRows(strings.NewReader(string(data)))
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, "pod.network-node-identity.openshift.io", rows[0].WebhookName)
	assert.InDelta(t, 0.5, rows[0].Le, 1e-9)
	assert.True(t, rows[0].HasTotal && rows[0].HasRejected)
	assert.Equal(t, "kubernetes", rows[2].Source)
}

// TestParseAPITaxRows_SkipMalformed and MissingColumns live in librobne
// (parser unit); ingest trusts the parser's skip counters here.

// refreshedAPITaxGolden returns the golden fixture with different counters
// (#1007), so a re-ingest is observably an upsert rather than a first insert.
func refreshedAPITaxGolden(t *testing.T, data []byte) string {
	t.Helper()
	refreshed := string(data)
	for _, swap := range [][2]string{
		{"+Inf,102,102,2,", "+Inf,205,205,7,"},
		{",0.5,87,102,2,", ",0.5,150,205,7,"},
	} {
		require.Contains(t, refreshed, swap[0], "golden fixture drifted; refresh fixture not applicable")
		refreshed = strings.Replace(refreshed, swap[0], swap[1], 1)
	}
	return refreshed
}

// TestProcessAPITaxCSV_DBStoreRoundTrip proves golden rows land once and a
// re-emitted window refreshes them, with totals joined onto bucket rows.
//
// The second ingest carries *different* counters (#1007). Feeding identical
// bytes only exercised first-insert values, so a DO NOTHING regression stayed
// green while a re-uploaded window silently kept stale totals — exactly what
// the upsert exists to prevent.
func TestProcessAPITaxCSV_DBStoreRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-apitax-store-" + t.Name()
	clusterUUID := testutil.TestClusterUUID

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_tax_rollups WHERE org_id = $1`, orgID)
	})

	data, err := os.ReadFile(filepath.Join("testdata", "apitax_golden.csv"))
	require.NoError(t, err)
	require.NoError(t, ProcessAPITaxCSV(ctx, pool, strings.NewReader(string(data)), orgID, clusterUUID))

	refreshed := refreshedAPITaxGolden(t, data)
	require.NoError(t, ProcessAPITaxCSV(ctx, pool, strings.NewReader(refreshed), orgID, clusterUUID))

	var count int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hosted_api_tax_rollups WHERE org_id = $1`, orgID).Scan(&count))
	assert.Equal(t, 3, count, "same-window re-ingest must upsert, not duplicate")

	var total, rejected int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT total_count, rejected_count FROM hosted_api_tax_rollups
		 WHERE org_id = $1 AND webhook_name LIKE 'pod.network%' AND le = '+Infinity'::float8`,
		orgID).Scan(&total, &rejected))
	assert.Equal(t, int64(205), total, "re-ingest must refresh total_count (DO NOTHING keeps 102)")
	assert.Equal(t, int64(7), rejected, "re-ingest must refresh rejected_count (DO NOTHING keeps 2)")

	var bucket int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT bucket_count FROM hosted_api_tax_rollups
		 WHERE org_id = $1 AND webhook_name LIKE 'pod.network%' AND le = 0.5`,
		orgID).Scan(&bucket))
	assert.Equal(t, int64(150), bucket, "re-ingest must refresh bucket_count (DO NOTHING keeps 87)")
}

// TestProcessAPITaxCSV_OrgScopedUpsert proves the rollup is keyed by org: the
// same (cluster_uuid, webhook_name, window_start, window_end, le) tuple ingested
// for a second org is a separate row with its own totals.
//
// The mutation this guards is a migration + upsert change made together
// (#1061): drop org_id from the primary key (migrations/000204) *and* from the
// ON CONFLICT target. Dropping it from one side alone is a hard error, so the
// pair is needed to make the "bug" runnable. The test DB is created fresh per
// process, which means an edited migration takes effect — do not "restore" the
// migration to make this test pass.
func TestProcessAPITaxCSV_OrgScopedUpsert(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgA := "org-apitax-scope-a-" + t.Name()
	orgB := "org-apitax-scope-b-" + t.Name()
	clusterUUID := testutil.TestClusterUUID

	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM hosted_api_tax_rollups WHERE org_id = ANY($1)`, []string{orgA, orgB})
	})

	data, err := os.ReadFile(filepath.Join("testdata", "apitax_golden.csv"))
	require.NoError(t, err)
	for _, orgID := range []string{orgA, orgB} {
		require.NoError(t, ProcessAPITaxCSV(ctx, pool, strings.NewReader(string(data)), orgID, clusterUUID),
			"ingest for %s must not be rejected by another org's rows", orgID)
	}

	// Refresh one org only. The other org's rows must not move: sharing a key
	// would make them the same row, so this is where the collision shows.
	require.NoError(t, ProcessAPITaxCSV(ctx, pool, strings.NewReader(refreshedAPITaxGolden(t, data)), orgA, clusterUUID))

	for _, tc := range []struct {
		org       string
		wantTotal int64
	}{
		{orgA, 205}, // refreshed
		{orgB, 102}, // untouched golden totals
	} {
		var count int
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT count(*) FROM hosted_api_tax_rollups WHERE org_id = $1`, tc.org).Scan(&count))
		assert.Equal(t, 3, count, "org %s must own its own three rollup rows", tc.org)

		var total int64
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT total_count FROM hosted_api_tax_rollups
			 WHERE org_id = $1 AND webhook_name LIKE 'pod.network%' AND le = '+Infinity'::float8`,
			tc.org).Scan(&total))
		assert.Equal(t, tc.wantTotal, total,
			"org %s totals must stay independent: a shared key would overwrite the other org", tc.org)
	}
}
