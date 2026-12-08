package engine

// #1146: 000026 created org_recommendation_terms with a type-agnostic
// CHECK (window_days BETWEEN 1 AND 90). 000065 added recommendation_type but
// left the bound type-agnostic, and no later migration relaxed it — while the
// PVC plugin declares MaxWindowDays() = 365 and the terms handler validates
// against that plugin bound. A PVC term of 91..365 therefore passed validation
// and failed the INSERT, surfacing as 503 "database error".
//
// 000235 widens the CHECK to the global plugin maximum (365), keeping the
// handler as the per-type authority. These tests pin that the widening is a
// widening (not a dropped constraint: 366 and 0 still violate it), and that
// the down-migration refuses to restore the narrower bound over rows it made
// legal instead of clamping or deleting tenant configuration.

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// term_ord is part of the primary key and CHECKed to 1..3, so each probe row
// takes its own org instead of its own ordinal.
const insertTermWindowSQL = `
	INSERT INTO org_recommendation_terms
		(org_id, recommendation_type, term_ord, window_days, min_data_days)
	VALUES ($1, 'pvc', 1, $2, 1)`

func insertTermWindow(pool *pgxpool.Pool, ctx context.Context, tag string, days int) error {
	_, err := pool.Exec(ctx, insertTermWindowSQL, fmt.Sprintf("org-mig-1146-%s", tag), days)
	return err
}

func TestMigrationTermWindowDaysWidenedTo365(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	ctx := context.Background()
	connStr := setupMigratePostgres(t)

	// An install at 234 already holds tenant rows within the old bound; adding
	// a CHECK validates them, so the upgrade must carry them across unchanged.
	runMigrationsTo(t, connStr, 234)
	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	require.NoError(t, insertTermWindow(pool, ctx, "pre-upgrade", 30))
	pool.Close()

	runMigrationsTo(t, connStr, 235)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	var carried int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT window_days FROM org_recommendation_terms WHERE org_id = 'org-mig-1146-pre-upgrade'`).
		Scan(&carried))
	require.Equal(t, 30, carried, "the upgrade must preserve rows the old bound allowed")

	// The whole promised range must be storable, and the upper end is the
	// plugin's 365 — not "anything".
	for _, days := range []int{1, 90, 180, 365} {
		require.NoErrorf(t, insertTermWindow(pool, ctx, fmt.Sprintf("ok-%d", days), days),
			"window_days %d must satisfy the widened CHECK", days)
	}
	for _, days := range []int{0, 366} {
		err := insertTermWindow(pool, ctx, fmt.Sprintf("bad-%d", days), days)
		require.Errorf(t, err, "window_days %d must still violate the CHECK", days)
		require.Containsf(t, err.Error(), "org_recommendation_terms_window_days_check",
			"window_days %d must be rejected by the check constraint, not by some other "+
				"failure: %v", days, err)
	}
	pool.Close()

	// The down migration restores 1..90, so rows 000235-up made legal block it.
	// It must say so and name them, never clamp or delete.
	err = migrateTo(t, connStr, 234)
	require.Error(t, err, "the down migration must refuse rows above 90")
	require.Contains(t, err.Error(), "downgrade 000235 blocked")
	require.Contains(t, err.Error(), "2 term row(s)", "the guard must count the offending rows")

	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM org_recommendation_terms WHERE window_days > 90`)
	require.NoError(t, err)
	pool.Close()

	// The failure left the version dirty at the target of a downgrade that
	// executed nothing; restore the applied version before retrying (#000012's
	// remediation).
	forceMigrationVersion(t, connStr, 235)
	runMigrationsTo(t, connStr, 234)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	defer pool.Close()
	err = insertTermWindow(pool, ctx, "restored-180", 180)
	require.Error(t, err, "the restored predecessor contract caps window_days at 90")
	require.Contains(t, err.Error(), "org_recommendation_terms_window_days_check")
}
