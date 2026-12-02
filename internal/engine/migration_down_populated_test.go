package engine

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #846: populated downgrade scenarios. The empty-schema roundtrip
// (TestMigrationRoundtrip) proves the down scripts execute; these prove
// what they do to DATA. Every scenario seeds the collision shapes that
// are legal under the up-migration's contract, then downgrades past the
// migration under test:
//   - success scenarios assert the predecessor contract is restored;
//   - guard scenarios assert the fail-loud policy message (asserting
//     the MESSAGE text, never just "an error", so removing a guard
//     cannot pass: the raw PostgreSQL failure carries no remediation).
//
// Guard scenarios use golang-migrate's Force to land on the target
// version without walking the whole chain down (the chain below 25 is
// not exercised anywhere and is not this issue's scope); the guard runs
// FIRST in each down file, so the version the schema reached by is
// immaterial to what is under test.

// newDownScenarioDB starts a fresh Postgres and returns its connStr.
func newDownScenarioDB(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("down_test"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pgContainer.Terminate(ctx) })
	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	return connStr
}

// migrateUpTo runs all migrations up.
func migrateUpTo(t *testing.T, connStr string) {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	require.NoError(t, m.Up())
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
}

// migrateDownTo targets a version; wantErr (empty = must succeed)
// asserts the outcome, matching message text for failures.
func migrateDownTo(t *testing.T, connStr string, target uint, wantErr string) {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	err = m.Migrate(target)
	srcErr, dbErr := m.Close()
	if wantErr == "" {
		require.NoError(t, err)
	} else {
		require.Error(t, err, "the downgrade must fail loud, not silently proceed")
		// #846 review P3: golang-migrate embeds the whole migration file
		// in the error text, so a Contains match would pass even when the
		// guard never fired and a LATER statement failed. The guard's
		// runtime message LEADS the error ("migration failed: <PG
		// error> in line 0: <file>") — match the prefix, never the
		// excerpt.
		assert.True(t, strings.HasPrefix(err.Error(), "migration failed: "+wantErr),
			"the guard's message must lead the error (got: %.200s)", err.Error())
	}
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
}

// forceVersion pins the golang-migrate version without running
// migrations (test scaffolding for guard scenarios).
func forceVersion(t *testing.T, connStr string, version int) {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	require.NoError(t, m.Force(version))
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
}

// scenarioPool opens a pgx pool for seeding and assertions.
func scenarioPool(t *testing.T, connStr string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// S1 (#846 close criterion): 113-down restores the actual predecessor
// contract — the five-column term key 64-up established — and succeeds
// on populated multi-term data. Baseline: the current 113-down adds a
// four-column constraint over legal multi-term rows and fails.
func TestMigrationDown_PVC113_PopulatedMultiTermSucceeds(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO pvc_recommendation_sets (org_id, cluster_uuid, namespace, persistentvolumeclaim, term)
		VALUES ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'pvc-a', 'short'),
		       ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'pvc-a', 'medium')`)
	require.NoError(t, err, "multi-term PVCs are legal under the 113-up contract")

	migrateDownTo(t, connStr, 112, "")

	var def string
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT pg_get_constraintdef(oid)
		FROM pg_constraint
		WHERE conname = 'pvc_recommendation_sets_org_cluster_ns_pvc_term_key'
		  AND conrelid = 'pvc_recommendation_sets'::regclass
	`).Scan(&def))
	assert.Contains(t, def, "org_id, cluster_uuid, namespace, persistentvolumeclaim, term",
		"113-down must restore the five-column term key 64-up established (columns, not just the name)")
}

// S2: 64-down drops the term column (creating the duplicates) and then
// adds the four-column contract — the guard must block on multi-term
// data instead of failing on a raw constraint error.
func TestMigrationDown_PVC64_GuardBlocksMultiTerm(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO pvc_recommendation_sets (org_id, cluster_uuid, namespace, persistentvolumeclaim, term)
		VALUES ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'pvc-a', 'short'),
		       ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'pvc-a', 'medium')`)
	require.NoError(t, err)
	forceVersion(t, connStr, 64)
	migrateDownTo(t, connStr, 63, "downgrade 000064 blocked")
}

// S3: 125-down narrows quota identity back to one row per namespace —
// the guard must block on multi-quota-name data.
func TestMigrationDown_Quota125_GuardBlocksMultiQuota(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO quota_recommendation_sets (org_id, cluster_uuid, namespace, quota_name)
		VALUES ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'cpu'),
		       ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'memory')`)
	require.NoError(t, err, "multiple quota names per namespace are legal under 125-up")
	forceVersion(t, connStr, 125)
	migrateDownTo(t, connStr, 124, "downgrade 000125 blocked")
}

// S4 (owner decision 2026-11-13): 185-down must not silently delete the
// business-hours stream — the guard blocks with the exact deterministic
// cleanup statement. Baseline: the current 185-down deletes the BH rows
// and succeeds, silently.
func TestMigrationDown_VM185_GuardBlocksDualSchedule(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO daily_vm_digests (org_id, cluster_uuid, vm_name, namespace, bucket_date, schedule_type)
		VALUES ('org1', '11111111-1111-1111-1111-111111111111', 'vm-a', 'ns', '2026-01-05', 'all_hours'),
		       ('org1', '11111111-1111-1111-1111-111111111111', 'vm-a', 'ns', '2026-01-05', 'business_hours')`)
	require.NoError(t, err, "dual-stream VM digests are legal under 185-up")
	forceVersion(t, connStr, 185)
	migrateDownTo(t, connStr, 184, "downgrade 000185 blocked")
}

// S5: 189-down narrows the GPU natural key back to cluster scope — the
// guard replaces the documented-but-raw constraint failure with the
// policy message. Baseline: raw "could not create unique index" with no
// remediation.
func TestMigrationDown_GPU189_GuardBlocksCrossOrg(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	// gpu_container_digests is partitioned by interval_start month; the
	// ingestion layer ensures partitions at write time (same statement).
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS gpu_container_digests_202601 PARTITION OF gpu_container_digests
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO gpu_container_digests (interval_start, org_id, cluster_uuid, namespace, workload, container_name, gpu_model_name)
		VALUES ('2026-01-05 00:00:00', 'org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'ctr', 'model-a'),
		       ('2026-01-05 00:00:00', 'org2', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'ctr', 'model-a')`)
	require.NoError(t, err, "cross-org GPU digests are legal under 189-up")
	forceVersion(t, connStr, 189)
	migrateDownTo(t, connStr, 188, "downgrade 000189 blocked")
}

// S6: 12-down re-adds UNIQUE(account) — the guard must block on
// duplicate accounts. NULL accounts do not collide (Postgres UNIQUE
// treats NULLs as distinct), so the guard counts non-null values only.
func TestMigrationDown_Accounts12_GuardBlocksDuplicateAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO rh_accounts (account, org_id)
		VALUES ('acct-dup', 'org1'), ('acct-dup', 'org2')`)
	require.NoError(t, err, "duplicate accounts are legal under 12-up (constraint removed)")
	forceVersion(t, connStr, 12)
	migrateDownTo(t, connStr, 11, "downgrade 000012 blocked")
}

// S7: 28-down re-adds UQ_Recommendation(workload_id, container_name) —
// the guard must block on duplicate workload/container pairs. NULL keys
// do not collide (as with 12).
func TestMigrationDown_RecommendationSets28_GuardBlocksDuplicateWorkloadContainer(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	// The FK chain: recommendation_sets.workload_id → workloads →
	// clusters → rh_accounts.
	_, err := pool.Exec(context.Background(), `
		INSERT INTO rh_accounts (id, account, org_id) VALUES (1, 'acct-28', 'org1');
		INSERT INTO clusters (id, tenant_id, source_id, cluster_uuid, cluster_alias)
		VALUES (1, 1, 'src', '11111111-1111-1111-1111-111111111111', 'c');
		INSERT INTO workloads (id, org_id, cluster_id, experiment_name, namespace, workload_type, workload_name, containers, metrics_upload_at)
		VALUES (123, 'org1', 1, 'exp', 'ns', 'Deployment', 'wl', ARRAY['ctr'], NOW())`)
	require.NoError(t, err, "the FK parent chain for the duplicate pair")
	_, err = pool.Exec(context.Background(), `
		INSERT INTO recommendation_sets (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine, workload_id, updated_at)
		VALUES ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'Deployment', 'ctr', 'short', 'cost', 123, NOW()),
		       ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'Deployment', 'ctr', 'medium', 'cost', 123, NOW())`)
	require.NoError(t, err, "duplicate workload/container pairs are legal under 28-up (constraint dropped)")
	forceVersion(t, connStr, 28)
	migrateDownTo(t, connStr, 27, "downgrade 000028 blocked")
}

// S8 (#846 review P2): the guard's recovery instructions are followable.
// A guard failure leaves the database dirty at the TARGET version having
// executed nothing (golang-migrate marks dirty before running; the guard
// is the first statement and the file runs in one transaction). The
// documented recovery — clean up deliberately, force the SOURCE version,
// re-run — must succeed end to end.
func TestMigrationDown_PVC64_GuardRecoverySequenceWorks(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO pvc_recommendation_sets (org_id, cluster_uuid, namespace, persistentvolumeclaim, term)
		VALUES ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'pvc-a', 'short'),
		       ('org1', '11111111-1111-1111-1111-111111111111', 'ns', 'pvc-a', 'medium')`)
	require.NoError(t, err)
	forceVersion(t, connStr, 64)

	// The guard refuses.
	migrateDownTo(t, connStr, 63, "downgrade 000064 blocked")

	// Operator cleanup: keep one term per identity.
	_, err = pool.Exec(context.Background(), `
		DELETE FROM pvc_recommendation_sets
		WHERE ctid NOT IN (SELECT MIN(ctid) FROM pvc_recommendation_sets
			GROUP BY org_id, cluster_uuid, namespace, persistentvolumeclaim)`)
	require.NoError(t, err)

	// Recovery per the guard message: force the SOURCE version, re-run.
	forceVersion(t, connStr, 64)
	migrateDownTo(t, connStr, 63, "")

	var dropped bool
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT NOT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'pvc_recommendation_sets' AND column_name = 'term'
		)`).Scan(&dropped))
	assert.True(t, dropped, "after recovery the 64-down must complete — the term column is gone")
}

// S9 (#846 review P3): 67-down must not silently delete the
// business-hours container/namespace digest streams.
func TestMigrationDown_Digests67_GuardBlocksBusinessHours(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS daily_container_digests_202601 PARTITION OF daily_container_digests
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO daily_container_digests (bucket_date, org_id, cluster_uuid, namespace, workload, workload_type, container_name, schedule_type)
		VALUES ('2026-01-05', 'org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'Deployment', 'ctr', 'all_hours'),
		       ('2026-01-05', 'org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'Deployment', 'ctr', 'business_hours')`)
	require.NoError(t, err, "dual-stream container digests are legal under 67-up")
	forceVersion(t, connStr, 67)
	migrateDownTo(t, connStr, 66, "downgrade 000067 blocked")
}

// S10 (#846 review P3): 182-down must not silently delete the
// business-hours node digest stream.
func TestMigrationDown_Node182_GuardBlocksBusinessHours(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS daily_node_digests_202601 PARTITION OF daily_node_digests
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO daily_node_digests (bucket_date, org_id, cluster_uuid, node, schedule_type)
		VALUES ('2026-01-05', 'org1', '11111111-1111-1111-1111-111111111111', 'node-a', 'all_hours'),
		       ('2026-01-05', 'org1', '11111111-1111-1111-1111-111111111111', 'node-a', 'business_hours')`)
	require.NoError(t, err, "dual-stream node digests are legal under 182-up")
	forceVersion(t, connStr, 182)
	migrateDownTo(t, connStr, 181, "downgrade 000182 blocked")
}

// S11 (#846 review P3): 183-down must not silently delete the
// business-hours GPU digest stream.
func TestMigrationDown_GPU183_GuardBlocksBusinessHours(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS gpu_container_digests_202601 PARTITION OF gpu_container_digests
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO gpu_container_digests (interval_start, org_id, cluster_uuid, namespace, workload, container_name, gpu_model_name, schedule_type)
		VALUES ('2026-01-05 00:00:00', 'org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'ctr', 'model-a', 'all_hours'),
		       ('2026-01-05 00:00:00', 'org1', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'ctr', 'model-a', 'business_hours')`)
	require.NoError(t, err, "dual-stream GPU digests are legal under 183-up")
	forceVersion(t, connStr, 183)
	migrateDownTo(t, connStr, 182, "downgrade 000183 blocked")
}

// #1046: six further narrowing down-migrations were missing the #846
// guard (S12–S17). Each test seeds the collision shape the matching
// up-migration made legal, asserts the guard's policy message leads the
// failure, asserts the widened artifact is still in place (the guard is
// the first statement and the file is one transaction, so nothing ran),
// then follows the message's documented recovery — deliberate cleanup,
// force the SOURCE version, re-run — and asserts the narrowed contract
// really is restored.

// migrateDownGuardError runs a down migration expected to be refused by
// its guard and returns the error text, so a caller can assert the count
// the message carries — not just its prefix (#1046 acceptance).
func migrateDownGuardError(t *testing.T, connStr string, target uint) string {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	migErr := m.Migrate(target)
	srcErr, dbErr := m.Close()
	require.Error(t, migErr, "the downgrade must fail loud, not silently proceed")
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
	return migErr.Error()
}

// natKeyIndexDef returns gpu_container_digests_natural_key's definition.
func natKeyIndexDef(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var def string
	require.NoError(t, pool.QueryRow(context.Background(), `
		SELECT indexdef FROM pg_indexes
		WHERE indexname = 'gpu_container_digests_natural_key'
		  AND schemaname = 'public'`).Scan(&def))
	return def
}

// S12: 45-down restores the GPU natural key without gpu_model_name —
// rows for one container/interval under two GPU models are legal under
// 45-up and collide on the narrow key.
func TestMigrationDown_GPU45_GuardBlocksMultiModel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS gpu_container_digests_202601 PARTITION OF gpu_container_digests
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO gpu_container_digests (interval_start, org_id, cluster_uuid, namespace, workload, container_name, gpu_model_name)
		VALUES ('2026-01-05 00:00:00', 'org-1046-45', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'ctr', 'model-a'),
		       ('2026-01-05 00:00:00', 'org-1046-45', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'ctr', 'model-b')`)
	require.NoError(t, err, "one container/interval under two GPU models is legal under 45-up")
	forceVersion(t, connStr, 45)
	guardErr := migrateDownGuardError(t, connStr, 44)
	assert.True(t, strings.HasPrefix(guardErr, "migration failed: downgrade 000045 blocked: 1 "),
		"the guard's message must lead the error with the collision count (got: %.200s)", guardErr)

	assert.Contains(t, natKeyIndexDef(t, pool), "gpu_model_name",
		"the guard ran first: the widened index must still be in place")

	// Documented recovery: keep one model deliberately, force 45, re-run.
	_, err = pool.Exec(context.Background(), `
		DELETE FROM gpu_container_digests WHERE org_id = 'org-1046-45' AND gpu_model_name = 'model-b'`)
	require.NoError(t, err)
	forceVersion(t, connStr, 45)
	migrateDownTo(t, connStr, 44, "")
	assert.NotContains(t, natKeyIndexDef(t, pool), "gpu_model_name",
		"after recovery the 45-down must restore the 5-column natural key")
}

// S13: 65-down drops recommendation_type — per-type term settings for one
// org/term_ord are legal under 65-up and collide on the restored
// (org_id, term_ord) key.
func TestMigrationDown_Terms65_GuardBlocksMultiType(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		INSERT INTO org_recommendation_terms (org_id, recommendation_type, term_ord, window_days)
		VALUES ('org-1046-65', 'cost', 1, 7), ('org-1046-65', 'performance', 1, 7)`)
	require.NoError(t, err, "per-type term settings are legal under 65-up")
	forceVersion(t, connStr, 65)
	guardErr := migrateDownGuardError(t, connStr, 64)
	assert.True(t, strings.HasPrefix(guardErr, "migration failed: downgrade 000065 blocked: 1 "),
		"the guard's message must lead the error with the collision count (got: %.200s)", guardErr)

	assert.True(t, columnExists(t, pool, "org_recommendation_terms", "recommendation_type"),
		"the guard ran first: recommendation_type must still be in place")

	_, err = pool.Exec(context.Background(), `
		DELETE FROM org_recommendation_terms WHERE org_id = 'org-1046-65' AND recommendation_type = 'performance'`)
	require.NoError(t, err)
	forceVersion(t, connStr, 65)
	migrateDownTo(t, connStr, 64, "")
	assert.False(t, columnExists(t, pool, "org_recommendation_terms", "recommendation_type"),
		"after recovery the 65-down must drop recommendation_type")
	assert.Equal(t, []string{"org_id", "term_ord"},
		queryPrimaryKeyColumns(t, pool, "org_recommendation_terms"))
}

// S14: 68-down narrows the sample key onto workload — same-name workloads
// of different types are legal under 68-up and collide on the narrow key.
// container_usage_samples is dropped at 172-up, so the fixture walks the
// chain down to 171 first (child 172-down recreates the table, partitions
// excluded — the test creates one).
func TestMigrationDown_Samples68_GuardBlocksMultiWorkloadType(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	migrateDownTo(t, connStr, 171, "")
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS container_usage_samples_202601 PARTITION OF container_usage_samples
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO container_usage_samples (sample_time, org_id, cluster_uuid, namespace, workload, workload_type, container_name, cpu_usage_mc, mem_usage_kib)
		VALUES ('2026-01-05 00:00:00', 'org-1046-68', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'deployment', 'ctr', 100, 1024),
		       ('2026-01-05 00:00:00', 'org-1046-68', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'daemonset', 'ctr', 100, 1024)`)
	require.NoError(t, err, "same-name workloads of different types are legal under 68-up")
	forceVersion(t, connStr, 68)
	guardErr := migrateDownGuardError(t, connStr, 67)
	assert.True(t, strings.HasPrefix(guardErr, "migration failed: downgrade 000068 blocked: 1 "),
		"the guard's message must lead the error with the collision count (got: %.200s)", guardErr)

	assert.Contains(t, queryPrimaryKeyColumns(t, pool, "container_usage_samples"), "workload_type",
		"the guard ran first: the 7-column key must still be in place")

	_, err = pool.Exec(context.Background(), `
		DELETE FROM container_usage_samples WHERE org_id = 'org-1046-68' AND workload_type = 'daemonset'`)
	require.NoError(t, err)
	forceVersion(t, connStr, 68)
	migrateDownTo(t, connStr, 67, "")
	assert.NotContains(t, queryPrimaryKeyColumns(t, pool, "container_usage_samples"), "workload_type",
		"after recovery the 68-down must restore the 6-column key")
}

// S15: 129-down drops engine — cost and performance quality rows for one
// container at one measured_at are legal under 129-up and collide on the
// engine-less key.
func TestMigrationDown_Quality129_GuardBlocksDualEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS recommendation_quality_202601 PARTITION OF recommendation_quality
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO recommendation_quality (measured_at, org_id, cluster_uuid, namespace, workload, workload_type, container_name, engine)
		VALUES ('2026-01-05 00:00:00', 'org-1046-129', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'deployment', 'ctr', 'cost'),
		       ('2026-01-05 00:00:00', 'org-1046-129', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'deployment', 'ctr', 'performance')`)
	require.NoError(t, err, "dual-engine quality rows are legal under 129-up")
	forceVersion(t, connStr, 129)
	guardErr := migrateDownGuardError(t, connStr, 128)
	assert.True(t, strings.HasPrefix(guardErr, "migration failed: downgrade 000129 blocked: 1 "),
		"the guard's message must lead the error with the collision count (got: %.200s)", guardErr)

	assert.True(t, columnExists(t, pool, "recommendation_quality", "engine"),
		"the guard ran first: engine must still be in place")

	_, err = pool.Exec(context.Background(), `
		DELETE FROM recommendation_quality WHERE org_id = 'org-1046-129' AND engine = 'performance'`)
	require.NoError(t, err)
	forceVersion(t, connStr, 129)
	migrateDownTo(t, connStr, 128, "")
	assert.False(t, columnExists(t, pool, "recommendation_quality", "engine"),
		"after recovery the 129-down must drop engine")
	assert.NotContains(t, queryPrimaryKeyColumns(t, pool, "recommendation_quality"), "engine")
}

// S16: 200-down drops hosted_cluster_id — a recreated HC's same-day
// history rows are legal under 200-up and collide on the 9-column key.
func TestMigrationDown_History200_GuardBlocksMultiHostedCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS recommendation_history_202601 PARTITION OF recommendation_history
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO recommendation_history (recorded_at, org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine, hosted_cluster_id)
		VALUES ('2026-01-05 00:00:00', 'org-1046-200', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'deployment', 'ctr', 'short', 'cost', 'hc-a'),
		       ('2026-01-05 00:00:00', 'org-1046-200', '11111111-1111-1111-1111-111111111111', 'ns', 'wl', 'deployment', 'ctr', 'short', 'cost', 'hc-b')`)
	require.NoError(t, err, "same-day rows for two hosted clusters are legal under 200-up")
	forceVersion(t, connStr, 200)
	guardErr := migrateDownGuardError(t, connStr, 199)
	assert.True(t, strings.HasPrefix(guardErr, "migration failed: downgrade 000200 blocked: 1 "),
		"the guard's message must lead the error with the collision count (got: %.200s)", guardErr)

	assert.True(t, columnExists(t, pool, "recommendation_history", "hosted_cluster_id"),
		"the guard ran first: hosted_cluster_id must still be in place")

	_, err = pool.Exec(context.Background(), `
		DELETE FROM recommendation_history WHERE org_id = 'org-1046-200' AND hosted_cluster_id = 'hc-b'`)
	require.NoError(t, err)
	forceVersion(t, connStr, 200)
	migrateDownTo(t, connStr, 199, "")
	assert.False(t, columnExists(t, pool, "recommendation_history", "hosted_cluster_id"),
		"after recovery the 200-down must drop hosted_cluster_id")
	assert.NotContains(t, queryPrimaryKeyColumns(t, pool, "recommendation_history"), "hosted_cluster_id")
}

// S17: 202-down drops source — the same bucket histogram from two sources
// is legal under 202-up and collides on the source-less key.
func TestMigrationDown_SLORollup202_GuardBlocksMultiSource(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	connStr := newDownScenarioDB(t)
	migrateUpTo(t, connStr)
	pool := scenarioPool(t, connStr)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE IF NOT EXISTS hosted_api_bucket_rollups_202601 PARTITION OF hosted_api_bucket_rollups
		FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')`)
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), `
		INSERT INTO hosted_api_bucket_rollups (window_start, window_end, org_id, cluster_uuid, hc_cluster_id, verb_group, le, bucket_count, collected_at, source)
		VALUES ('2026-01-05 00:00:00', '2026-01-05 01:00:00', 'org-1046-202', '11111111-1111-1111-1111-111111111111', 'hc-a', 'read', 0.5, 1, NOW(), 'kubernetes'),
		       ('2026-01-05 00:00:00', '2026-01-05 01:00:00', 'org-1046-202', '11111111-1111-1111-1111-111111111111', 'hc-a', 'read', 0.5, 1, NOW(), 'metrics-server')`)
	require.NoError(t, err, "the same bucket from two sources is legal under 202-up")
	forceVersion(t, connStr, 202)
	guardErr := migrateDownGuardError(t, connStr, 201)
	assert.True(t, strings.HasPrefix(guardErr, "migration failed: downgrade 000202 blocked: 1 "),
		"the guard's message must lead the error with the collision count (got: %.200s)", guardErr)

	assert.True(t, columnExists(t, pool, "hosted_api_bucket_rollups", "source"),
		"the guard ran first: source must still be in place")

	_, err = pool.Exec(context.Background(), `
		DELETE FROM hosted_api_bucket_rollups WHERE org_id = 'org-1046-202' AND source = 'metrics-server'`)
	require.NoError(t, err)
	forceVersion(t, connStr, 202)
	migrateDownTo(t, connStr, 201, "")
	assert.False(t, columnExists(t, pool, "hosted_api_bucket_rollups", "source"),
		"after recovery the 202-down must drop source")
	assert.NotContains(t, queryPrimaryKeyColumns(t, pool, "hosted_api_bucket_rollups"), "source")
}

// TestNarrowingDownMigrations1046_GuardsPresent is the DB-free half of the
// #1046 coverage: it pins that each of the six down files opens with the
// #846 guard (a DO block that runs before any DROP/ALTER) and that the
// message carries the three required parts — the migration tag, the
// collision-count placeholder, and the dirty-at-target recovery note.
// The populated scenarios above (S12–S17) prove the SQL itself in CI.
func TestNarrowingDownMigrations1046_GuardsPresent(t *testing.T) {
	cases := []struct {
		file    string
		tag     string
		dirtyAt string
		first   string // first non-guard statement the block must precede
	}{
		{"000045_gpu_digests_unique_add_model.down.sql", "downgrade 000045 blocked", "dirty at 44", "DROP INDEX"},
		{"000065_org_recommendation_terms_add_type.down.sql", "downgrade 000065 blocked", "dirty at 64", "ALTER TABLE"},
		{"000068_container_usage_samples_pk_workload_type.down.sql", "downgrade 000068 blocked", "dirty at 67", "ALTER TABLE"},
		{"000129_recommendation_quality_engine.down.sql", "downgrade 000129 blocked", "dirty at 128", "ALTER TABLE"},
		{"000200_history_hosted_cluster.down.sql", "downgrade 000200 blocked", "dirty at 199", "ALTER TABLE"},
		{"000202_slo_rollup_source.down.sql", "downgrade 000202 blocked", "dirty at 201", "ALTER TABLE"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile("../../migrations/" + tc.file)
			require.NoError(t, err)
			sql := string(raw)

			guardAt := strings.Index(sql, "DO $$")
			require.NotEqual(t, -1, guardAt, "the file must open with the #846 guard")
			firstStmt := strings.Index(sql, tc.first)
			require.NotEqual(t, -1, firstStmt, "fixture: %q must exist in the file", tc.first)
			assert.Less(t, guardAt, firstStmt,
				"the guard must run before the narrowing DDL (guard at %d, %q at %d)", guardAt, tc.first, firstStmt)
			assert.Contains(t, sql, "RAISE EXCEPTION '"+tc.tag+": %",
				"the message must name the migration and carry the collision count")
			assert.Contains(t, sql, tc.dirtyAt,
				"the message must state the dirty-at-target recovery note")
			assert.Contains(t, sql, "Deduplicate deliberately",
				"the message must state the remediation")
		})
	}
}
