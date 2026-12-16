package engine

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// snapshotSettingsCostColumn reads the shipped type of the one money column in
// snapshot_settings. data_type is the PostgreSQL type name ("real", "numeric");
// precision and scale are NULL for anything that is not numeric.
func snapshotSettingsCostColumn(t *testing.T, pool *pgxpool.Pool) (dataType string, precision, scale *int) {
	t.Helper()
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT data_type, numeric_precision, numeric_scale
		FROM information_schema.columns
		WHERE table_schema = 'public' AND table_name = 'snapshot_settings'
		  AND column_name = 'cost_per_gib_month_usd'`,
	).Scan(&dataType, &precision, &scale))
	return dataType, precision, scale
}

// TestMigration_SnapshotCostRateIsNumeric is the #1216 regression: the tenant's
// $/GiB-month rate is money, and money does not live in a binary float.
//
// A REAL column stores 0.07 as the nearest float32, and the driver widens that
// to float64 on scan, so the settings API served 0.07000000029802322 for a rate
// the tenant typed as 0.07. The class was already ruled on by
// 000074_savings_usd_to_cents; this column is the one it did not reach.
func TestMigration_SnapshotCostRateIsNumeric(t *testing.T) {
	pool := testutil.SetupTestDB(t)

	dataType, precision, scale := snapshotSettingsCostColumn(t, pool)
	require.Equal(t, "numeric", dataType,
		"cost_per_gib_month_usd is %s: money in a binary float cannot hold what the tenant typed "+
			"(a real column widens a $0.07 rate to 0.07000000029802322 on the wire) — #1216",
		dataType)
	require.NotNil(t, precision, "the rate column must be a sized numeric, not bare numeric")
	require.NotNil(t, scale, "the rate column must pin its decimal places")
	assert.Equal(t, 12, *precision, "numeric(12,6) holds the whole [0, 1000] range with room to spare")
	assert.Equal(t, 6, *scale, "six decimal places is what a sub-cent $/GiB-month rate needs")
}

// TestMigration_SnapshotCostRateNumeric_RoundsExistingRates proves what the
// migration does to DATA, not just to the DDL: an org whose rate was written
// through the REAL column comes out with the decimal the tenant typed, and the
// -1 unset sentinel (#1001) survives exactly.
//
// The fixture is only meaningful while the predecessor column really carries the
// float32 artefact, so the test asserts that before migrating — a numeric column
// all along would make the round-trip assertions prove nothing.
func TestMigration_SnapshotCostRateNumeric_RoundsExistingRates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	ctx := context.Background()
	connStr := setupMigratePostgres(t)

	runMigrationsTo(t, connStr, 238)

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO snapshot_settings (org_id, cost_per_gib_month_usd) VALUES
			('org-mig-cost-rate', 0.07),
			('org-mig-cost-rate-six-dp', 0.123456),
			('org-mig-cost-rate-default', 0.05),
			('org-mig-cost-rate-unset', -1)`)
	require.NoError(t, err)

	var preArtefact float64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT cost_per_gib_month_usd FROM snapshot_settings WHERE org_id = 'org-mig-cost-rate'`,
	).Scan(&preArtefact))
	require.Equal(t, float64(float32(0.07)), preArtefact,
		"the pre-migration real column must carry the float32 artefact; "+
			"if it does not, this round-trip proves nothing")
	pool.Close()

	runMigrationsTo(t, connStr, 239)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)

	dataType, _, _ := snapshotSettingsCostColumn(t, pool)
	require.Equal(t, "numeric", dataType, "000239 must change the rate column's type")

	for _, tc := range []struct {
		org  string
		want float64
	}{
		{"org-mig-cost-rate", 0.07},
		{"org-mig-cost-rate-six-dp", 0.123456},
		{"org-mig-cost-rate-default", 0.05},
		{"org-mig-cost-rate-unset", -1},
	} {
		var got float64
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT cost_per_gib_month_usd FROM snapshot_settings WHERE org_id = $1`, tc.org,
		).Scan(&got))
		assert.Equal(t, tc.want, got,
			"%s: the migration must round the stored artefact back to the decimal the tenant typed", tc.org)
	}
	pool.Close()

	// The down migration restores the predecessor representation, float32
	// approximation included. Asserting it keeps the round-trip honest instead
	// of letting a down script drift silently.
	runMigrationsTo(t, connStr, 238)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	defer pool.Close()

	dataType, _, _ = snapshotSettingsCostColumn(t, pool)
	require.Equal(t, "real", dataType, "000239's down migration must restore the REAL column")

	var down float64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT cost_per_gib_month_usd FROM snapshot_settings WHERE org_id = 'org-mig-cost-rate'`,
	).Scan(&down))
	assert.Equal(t, float64(float32(0.07)), down,
		"REAL is lossy by definition: down restores the float32 approximation")
}
