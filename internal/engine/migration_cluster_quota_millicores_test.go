package engine

import (
	"context"
	"database/sql"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// #1096: 000228 renames savings_cpu_cores_freed to
// savings_cpu_millicores_freed and backfills the whole cores every existing
// non-NULL value represents. The down migration restores the predecessor
// representation: whole cores, NULL for "no saving recorded".
func TestMigrationClusterQuotaSavingsMillicoresBackfill(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	ctx := context.Background()
	connStr := setupMigratePostgres(t)

	runMigrationsTo(t, connStr, 227)

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO cluster_quota_recommendation_sets
			(org_id, cluster_uuid, cluster_quota_name, savings_cpu_cores_freed)
		VALUES
			('org-mig-crq', '11111111-2222-3333-4444-555555555555', 'whole', 1),
			('org-mig-crq', '11111111-2222-3333-4444-555555555555', 'none', NULL)`)
	require.NoError(t, err)
	pool.Close()

	runMigrationsTo(t, connStr, 228)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	for name, want := range map[string]*int64{"whole": int64Ptr(1000), "none": nil} {
		var got sql.NullInt64
		err := pool.QueryRow(ctx, `
			SELECT savings_cpu_millicores_freed
			FROM cluster_quota_recommendation_sets
			WHERE org_id = 'org-mig-crq' AND cluster_quota_name = $1`, name).Scan(&got)
		require.NoError(t, err)
		if want == nil {
			require.False(t, got.Valid, "NULL must stay NULL after the backfill")
			continue
		}
		require.True(t, got.Valid, "%s must keep its saving", name)
		require.Equal(t, *want, got.Int64, "backfill must convert whole cores to millicores")
	}
	pool.Close()

	runMigrationsTo(t, connStr, 227)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	defer pool.Close()
	for name, want := range map[string]*int64{"whole": int64Ptr(1), "none": nil} {
		var got sql.NullInt64
		err := pool.QueryRow(ctx, `
			SELECT savings_cpu_cores_freed
			FROM cluster_quota_recommendation_sets
			WHERE org_id = 'org-mig-crq' AND cluster_quota_name = $1`, name).Scan(&got)
		require.NoError(t, err)
		if want == nil {
			require.False(t, got.Valid, "the down migration must restore NULL for no saving")
			continue
		}
		require.True(t, got.Valid, "%s must keep its saving", name)
		require.Equal(t, *want, got.Int64, "the down migration must restore whole cores")
	}
}
