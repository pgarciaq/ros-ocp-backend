package engine

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1164: 000228 repriced the freed-CPU saving by multiplying whole cores the
// predecessor writer had already truncated, so a 1500 mC saving was stored as
// 1000 and a sub-1000 mC saving was stored as NULL. Both operands were written
// in exact millicores, so 000237 re-derives the saving as
// cpu_request_hard - cpu_request_recommended — the identity librobne/quota
// uses — for truncated rows and for rows whose saving the truncation destroyed.
//
// The fixture is seeded in the pre-000228 representation (whole cores in
// savings_cpu_cores_freed), because that is where the truncation happened: a
// recommendation that freed 1500 mC wrote 1. Seeding at 236 instead would skip
// the ×1000 and could not distinguish the migration fixing the value from the
// value having been exact all along.
//
// Every case below except the last two is a row shape the predecessor writer or
// the current writer actually produces. The last two are the residual census
// shape — no usable operand pair — which no writer produces, but which the
// migration must leave alone rather than guess at.
func TestMigrationClusterQuotaSavingsRepair(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	ctx := context.Background()
	connStr := setupMigratePostgres(t)

	runMigrationsTo(t, connStr, 227)

	type seeded struct {
		hard, rec *int64 // millicores, as the writer stores them
		cores     *int64 // pre-000228 saving: whole cores, truncated by the writer
	}
	rows := map[string]seeded{
		// 1500 mC freed, predecessor wrote 1 core; 000228 made it 1000.
		"truncated": {int64Ptr(4000), int64Ptr(2500), int64Ptr(1)},
		// 500 mC freed, predecessor wrote 0 → NULL; scope B recovers it.
		"truncated_to_null": {int64Ptr(3000), int64Ptr(2500), nil},
		// A row the current writer produces: the stored value already is the delta.
		"already_exact": {int64Ptr(6000), int64Ptr(2000), int64Ptr(4)},
		// No tighten (rec == hard): the writer stores NULL, and so must this.
		"not_tightened": {int64Ptr(2000), int64Ptr(2000), nil},
		// rec == 0 fails the writer's guard, so no saving was ever recorded.
		"zero_recommended": {int64Ptr(4000), int64Ptr(0), nil},
		// Residual: no usable operand pair, but a saving is stored. No writer
		// produces this shape; the migration leaves it and the census counts it.
		"missing_hard":  {nil, int64Ptr(2500), int64Ptr(7)},
		"over_reported": {int64Ptr(2000), int64Ptr(2500), int64Ptr(1)},
	}

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	for name, s := range rows {
		_, err := pool.Exec(ctx, `
			INSERT INTO cluster_quota_recommendation_sets
				(org_id, cluster_uuid, cluster_quota_name,
				 cpu_request_hard, cpu_request_recommended, savings_cpu_cores_freed)
			VALUES ('org-mig-repair', 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee', $1, $2, $3, $4)`,
			name, s.hard, s.rec, s.cores)
		require.NoError(t, err, "seed %s", name)
	}
	pool.Close()

	// 000228 renamed and multiplied. This is the state the P1 shows the customer:
	// 1500 mC of freed CPU stored as 1000, and 500 mC stored as nothing at all.
	runMigrationsTo(t, connStr, 236)

	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	wantAt236 := map[string]*int64{
		"truncated":         int64Ptr(1000),
		"truncated_to_null": nil,
		"already_exact":     int64Ptr(4000),
		"not_tightened":     nil,
		"zero_recommended":  nil,
		"missing_hard":      int64Ptr(7000),
		"over_reported":     int64Ptr(1000),
	}
	for name, want := range wantAt236 {
		requireSaving(t, ctx, pool, name, want,
			"000228 must still produce the truncated saving (the state 000237 repairs)")
	}
	pool.Close()

	runMigrationsTo(t, connStr, 237)

	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	wantAt237 := map[string]*int64{
		"truncated":         int64Ptr(1500),
		"truncated_to_null": int64Ptr(500),
		"already_exact":     int64Ptr(4000),
		"not_tightened":     nil,
		"zero_recommended":  nil,
		"missing_hard":      int64Ptr(7000),
		"over_reported":     int64Ptr(1000),
	}
	for name, want := range wantAt237 {
		requireSaving(t, ctx, pool, name, want, "000237 must store hard - rec exactly")
	}

	// The residual census the migration documents: rows with a stored saving and
	// no usable operand pair. Exactly the two seeded above, never a repaired row.
	var residual int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM cluster_quota_recommendation_sets
		WHERE org_id = 'org-mig-repair'
		  AND savings_cpu_millicores_freed IS NOT NULL
		  AND (cpu_request_hard IS NULL
			   OR cpu_request_recommended IS NULL
			   OR cpu_request_recommended <= 0
			   OR cpu_request_hard <= cpu_request_recommended)`).Scan(&residual))
	require.Equal(t, 2, residual, "residual census must count only the unusable operand pairs")

	// Idempotence is a property, not a hope: re-running the up script must touch
	// no row, so a deploy that re-executes it cannot drift a value.
	upSQL, err := os.ReadFile(filepath.Join(testutil.MigrationsPath(),
		"000237_cluster_quota_savings_repair.up.sql"))
	require.NoError(t, err)
	tag, err := pool.Exec(ctx, string(upSQL))
	require.NoError(t, err)
	require.Equal(t, int64(0), tag.RowsAffected(),
		"the repair must be a no-op once every row satisfies the writer's invariant")
	pool.Close()

	// The down migration is a documented no-op: downgrading must not re-truncate.
	runMigrationsTo(t, connStr, 236)
	pool, err = pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	defer pool.Close()
	for name, want := range wantAt237 {
		requireSaving(t, ctx, pool, name, want, "the no-op down migration must not re-truncate")
	}
}

// requireSaving asserts one seeded row's stored saving, NULL included.
func requireSaving(t *testing.T, ctx context.Context, pool *pgxpool.Pool, name string, want *int64, msg string) {
	t.Helper()
	var got sql.NullInt64
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT savings_cpu_millicores_freed
		FROM cluster_quota_recommendation_sets
		WHERE org_id = 'org-mig-repair' AND cluster_quota_name = $1`, name).Scan(&got))
	if want == nil {
		require.False(t, got.Valid, "%s: %s (NULL expected)", name, msg)
		return
	}
	require.True(t, got.Valid, "%s: %s (a saving must be present)", name, msg)
	require.Equal(t, *want, got.Int64, "%s: %s", name, msg)
}
