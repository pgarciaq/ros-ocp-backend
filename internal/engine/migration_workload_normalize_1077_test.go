package engine

// #1077 leg 1: migration 000152 lowercases workload_type on seven of the
// largest tables. On a steady-state install no row matches and the migration
// is a cheap no-op scan; on an install whose rows predate lowercase ingestion
// every row matches and golang-migrate's single transaction holds locks and
// bloats those tables for the whole rewrite. The migration cannot make that
// cheaper by itself, so it must say so: it raises a WARNING naming the large
// participating tables and the out-of-band pre-step
// (scripts/pre-normalize-workload-type.sh, docs/operations/large-table-migrations.md).
//
// These tests pin the three properties the warning depends on:
//   - silent when nothing is large (the normal case, including a fresh install);
//   - loud, naming the table and the pre-step, when a participant is large;
//   - silent for a table that has never been analyzed (reltuples = -1), because
//     "unknown" cannot be judged and over-warning trains operators to ignore it.
//
// They also pin that the statements themselves still normalize and are
// idempotent — the pre-step runs the same LOWER() rewrite out of band, so the
// migration must be a zero-row pass, not a different transformation.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// workloadNormalizeMigration reads migration 000152 and splits it into the
// advisory DO block and the normalizing statements, so a change to one half
// cannot silently invalidate the other half's tests.
func workloadNormalizeMigration(t *testing.T) (doBlock, statements string) {
	t.Helper()
	path := filepath.Join(testutil.MigrationsPath(), "000152_normalize_workload_type_lowercase.up.sql")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed migrations tree
	require.NoError(t, err, "read 000152 up migration")
	sqlText := string(raw)

	start := strings.Index(sqlText, "DO $$")
	require.NotEqual(t, -1, start, "000152 must keep the large-table warning block")
	end := strings.Index(sqlText[start:], "END $$;")
	require.NotEqual(t, -1, end, "000152 warning block must terminate with END $$;")
	end += start

	doBlock = sqlText[start : end+len("END $$;")]
	statements = strings.TrimSpace(sqlText[end+len("END $$;"):])
	require.Contains(t, statements, "UPDATE org_container_keys",
		"000152 must keep the normalizing UPDATEs after the warning block")
	return doBlock, statements
}

// noticeCollector records every PostgreSQL notice the session receives.
type noticeCollector struct {
	mu      sync.Mutex
	notices []string
}

func (c *noticeCollector) onNotice(_ *pgconn.PgConn, n *pgconn.Notice) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notices = append(c.notices, n.Severity+": "+n.Message)
}

func (c *noticeCollector) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.notices
	c.notices = nil
	return out
}

// execWithNotices runs sqlText on a dedicated connection with a notice
// handler, so RAISE WARNING reaches the assertion instead of the log.
func execWithNotices(t *testing.T, connString, sqlText string) []string {
	t.Helper()
	cfg, err := pgx.ParseConfig(connString)
	require.NoError(t, err)
	col := &noticeCollector{}
	cfg.OnNotice = col.onNotice

	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	_, err = conn.Exec(ctx, sqlText)
	require.NoError(t, err)
	return col.take()
}

// setRelTuples forces the planner estimate pg_class reports for a table. The
// migration reads reltuples, so this drives the warning without inserting the
// hundred thousand rows a real install would carry (and without waiting for
// autovacuum to publish a fresh estimate).
func setRelTuples(t *testing.T, connString, table string, reltuples int64) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connString)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	// A table the current schema no longer has (000172 drops
	// container_usage_samples) simply has no estimate to set; the migration's
	// to_regclass() guard treats it the same way.
	_, err = conn.Exec(ctx,
		`UPDATE pg_class SET reltuples = $1 WHERE oid = to_regclass($2)`, float32(reltuples), table)
	require.NoError(t, err, "set reltuples for %s", table)
}

// workloadNormalizeTables mirrors the participating list in 000152's DO block.
var workloadNormalizeTables = []string{
	"daily_container_digests",
	"container_usage_samples",
	"recommendation_sets",
	"gpu_container_digests",
	"org_container_keys",
	"recommendation_quality",
	"workloads",
}

func setAllRelTuples(t *testing.T, connString string, value int64) {
	t.Helper()
	for _, table := range workloadNormalizeTables {
		setRelTuples(t, connString, table, value)
	}
}

func TestWorkloadNormalizeMigration_WarnsOnlyForLargeTables(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	connString := pool.Config().ConnString()
	doBlock, _ := workloadNormalizeMigration(t)

	// reltuples is a catalog value that outlives the per-test truncate; start
	// from a known state and leave one behind, so later tests in the shared
	// database do not inherit or trip over an estimate this test invented.
	setAllRelTuples(t, connString, 0)
	t.Cleanup(func() { setAllRelTuples(t, connString, 0) })

	t.Run("silent when no participating table is large", func(t *testing.T) {
		notices := execWithNotices(t, connString, doBlock)
		assert.Empty(t, notices,
			"a fresh or already-normalized install must not be told to pre-normalize")
	})

	t.Run("warns naming the large table and the pre-step", func(t *testing.T) {
		setRelTuples(t, connString, "recommendation_sets", 100000)
		t.Cleanup(func() { setRelTuples(t, connString, "recommendation_sets", 0) })

		notices := execWithNotices(t, connString, doBlock)
		require.Len(t, notices, 1, "exactly one advisory warning: %v", notices)
		msg := notices[0]
		assert.Contains(t, msg, "WARNING:")
		assert.Contains(t, msg, "000152")
		assert.Contains(t, msg, "recommendation_sets (~100000 rows)",
			"the warning must name the table an operator has to pre-normalize")
		assert.Contains(t, msg, "scripts/pre-normalize-workload-type.sh",
			"the warning must name the out-of-band pre-step")
		assert.NotContains(t, msg, "org_container_keys",
			"small participating tables are not the operator's problem")
	})

	t.Run("silent for a table that has never been analyzed", func(t *testing.T) {
		// -1 is pg_class's "never analyzed" sentinel. The block clamps it to 0:
		// unjudgeable is not the same as large.
		setRelTuples(t, connString, "workloads", -1)
		t.Cleanup(func() { setRelTuples(t, connString, "workloads", 0) })

		notices := execWithNotices(t, connString, doBlock)
		assert.Empty(t, notices,
			"an estimate the migration cannot judge must stay silent, not warn")
	})
}

func TestWorkloadNormalizeMigration_NormalizesAndIsIdempotent(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	_, statements := workloadNormalizeMigration(t)

	const orgID = "org-1077-normalize"

	// 000152 runs before 000172, which drops container_usage_samples. The head
	// schema therefore no longer has the table this migration updates, so the
	// test restores the state 000152 actually executes against: the table with
	// the one column the statement touches.
	_, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS container_usage_samples (workload_type TEXT)`)
	require.NoError(t, err, "restore container_usage_samples for the 000152 schema state")
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM org_container_keys WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS container_usage_samples`)
	})
	_, err = pool.Exec(ctx, `INSERT INTO container_usage_samples (workload_type) VALUES ('ReplicaSet')`)
	require.NoError(t, err)

	assertContainerSamples := func(step string) {
		t.Helper()
		var types []string
		qRows, err := pool.Query(ctx, `SELECT workload_type FROM container_usage_samples ORDER BY workload_type`)
		require.NoError(t, err)
		for qRows.Next() {
			var wt string
			require.NoError(t, qRows.Scan(&wt))
			types = append(types, wt)
		}
		require.NoError(t, qRows.Err())
		qRows.Close()
		assert.Equal(t, []string{"replicaset"}, types, "container_usage_samples after %s", step)
	}

	rows := []struct{ workload, container, workloadType string }{
		{"demo-app", "api", "DaemonSet"},
		{"demo-app", "worker", "deployment"}, // already lowercase: the WHERE must skip it
		{"web", "nginx", "StatefulSet"},
	}
	for _, r := range rows {
		_, err := pool.Exec(ctx, `
			INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name)
			VALUES ($1, $2, 'ns-1077', $3, $4, $5)`,
			orgID, testutil.TestClusterUUID, r.workload, r.workloadType, r.container)
		require.NoError(t, err)
	}

	// The migration runs as one transaction; executing the statements inside
	// one matches how golang-migrate applies them and proves no statement
	// depends on a commit in between.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, statements)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	assertTypes := func(step string) {
		t.Helper()
		// Keyed by container_name: workload alone is not unique (demo-app has
		// an already-lowercase row and a PascalCase one), and a workload-keyed
		// map would let the wrong row satisfy the assertion.
		got := map[string]string{}
		qRows, err := pool.Query(ctx,
			`SELECT container_name, workload_type FROM org_container_keys WHERE org_id = $1`, orgID)
		require.NoError(t, err)
		for qRows.Next() {
			var container, wt string
			require.NoError(t, qRows.Scan(&container, &wt))
			got[container] = wt
		}
		require.NoError(t, qRows.Err())
		qRows.Close()
		assert.Equal(t, map[string]string{
			"api":    "daemonset",
			"worker": "deployment",
			"nginx":  "statefulset",
		}, got, "after %s", step)
	}

	assertTypes("the migration")
	assertContainerSamples("the migration")

	// Idempotence is what makes the out-of-band pre-step safe in either order:
	// running it before or after the migration must leave the same data.
	tx, err = pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, statements)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	assertTypes("a second pass")
	assertContainerSamples("a second pass")
}
