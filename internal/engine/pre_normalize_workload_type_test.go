package engine

// #1185: scripts/pre-normalize-workload-type.sh is the operator's instructed
// way to make migration 000152 cheap (000152's own warning names it, and
// docs/operations/large-table-migrations.md calls its batches bounded). It
// batched by bare `ctid`, and a tuple address is local to its physical
// relation: `(0,1)` exists in every partition of a partitioned table. So the
// CTE selected BATCH addresses and the parent UPDATE updated every row at those
// addresses in every partition - the real bound was
// `BATCH * populated partitions` - and, because the predicate was not
// re-applied to the update target, already-normalised rows at matching
// addresses were rewritten too.
//
// These tests execute the script's own SQL (extracted between the BATCH_SQL
// markers it carries, so the statement cannot drift from what ships) against a
// real PostgreSQL, because the defect is PostgreSQL's tuple-address semantics
// and no string assertion can see it.
//
// The mutation anchor: with the four partitioned tables unpartitioned the
// fan-out is invisible, so the two-partition fixture is the point. Reverting the
// statement to `WHERE t.ctid = batch.ctid` without `tableoid` makes the first
// case report 2 rows changed for a BATCH=1 batch.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// preNormalizeBatchSQLTemplate returns the batch statement exactly as
// scripts/pre-normalize-workload-type.sh ships it, with its `${table}` and
// `${BATCH}` shell placeholders intact.
func preNormalizeBatchSQLTemplate(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "scripts", "pre-normalize-workload-type.sh")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed script in this repository
	require.NoError(t, err, "read scripts/pre-normalize-workload-type.sh")

	const begin, end = "-- BATCH_SQL_BEGIN", "-- BATCH_SQL_END"
	script := string(raw)
	start := strings.Index(script, begin)
	require.NotEqual(t, -1, start,
		"the script must keep its %s marker: this test executes the statement the script ships, "+
			"so inlining it again would leave the test behind — #1185", begin)
	stop := strings.Index(script[start:], end)
	require.NotEqual(t, -1, stop, "the script must keep its %s marker — #1185", end)

	sql := script[start+len(begin) : start+stop]
	require.Contains(t, sql, "UPDATE ${table}",
		"the extracted region must be the UPDATE statement, not an empty or moved block — #1185")
	require.Contains(t, sql, "LIMIT ${BATCH}",
		"the extracted region must be the batched UPDATE — #1185")
	return sql
}

// runPreNormalizeBatch runs one batch the way the script does: substitute the
// table and the batch size, execute, report the rows changed.
func runPreNormalizeBatch(t *testing.T, pool *pgxpool.Pool, template, table string, batch int) int64 {
	t.Helper()
	sql := strings.ReplaceAll(template, "${table}", table)
	sql = strings.ReplaceAll(sql, "${BATCH}", strconv.Itoa(batch))
	tag, err := pool.Exec(context.Background(), sql)
	require.NoError(t, err, "pre-normalize batch failed:\n%s", sql)
	return tag.RowsAffected()
}

// runPreNormalizeLoop is the script's `while :; do ... done` loop, with the same
// stop rule (a batch that changes nothing ends the table) and the same total.
func runPreNormalizeLoop(t *testing.T, pool *pgxpool.Pool, template, table string, batch int) (total int64, iterations int) {
	t.Helper()
	for {
		iterations++
		updated := runPreNormalizeBatch(t, pool, template, table, batch)
		if updated == 0 {
			return total, iterations
		}
		total += updated
		require.Less(t, iterations, 10000, "the loop must terminate on a zero row count, not spin")
	}
}

// preNormalizeFixture creates a parent table with n monthly partitions and
// returns the parent name. Each partition starts empty, so the first row in each
// one lands at ctid (0,1) - the collision the defect depends on.
func preNormalizeFixture(t *testing.T, pool *pgxpool.Pool, name string, partitions int) string {
	t.Helper()
	ctx := context.Background()

	_, err := pool.Exec(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, name))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := pool.Exec(context.Background(), fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, name))
		assert.NoError(t, dropErr, "drop the %s fixture", name)
	})

	_, err = pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE %s (bucket_date date NOT NULL, workload_type text) PARTITION BY RANGE (bucket_date)`, name))
	require.NoError(t, err)

	for i := 0; i < partitions; i++ {
		from := time.Date(2026, time.Month(1+i), 1, 0, 0, 0, 0, time.UTC)
		to := from.AddDate(0, 1, 0)
		_, err = pool.Exec(ctx, fmt.Sprintf(
			`CREATE TABLE %[1]s_p%[2]d PARTITION OF %[1]s FOR VALUES FROM ('%[3]s') TO ('%[4]s')`,
			name, i+1, from.Format("2006-01-02"), to.Format("2006-01-02")))
		require.NoError(t, err)
	}
	return name
}

// seedPartition inserts a row into a fixture partition and returns its ctid.
func seedPartition(t *testing.T, pool *pgxpool.Pool, table string, partition int, bucketDate, workloadType string) string {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, fmt.Sprintf(
		`INSERT INTO %s_p%d (bucket_date, workload_type) VALUES ($1, $2)`, table, partition),
		bucketDate, workloadType)
	require.NoError(t, err)

	var ctid string
	require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT ctid::text FROM %s_p%d WHERE workload_type = $1`, table, partition), workloadType).Scan(&ctid))
	return ctid
}

func countUppercase(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT count(*) FROM %s WHERE workload_type != lower(workload_type)`, table)).Scan(&n))
	return n
}

// TestPreNormalizeWorkloadType_BatchIsBoundedToBatchRows is acceptance case 1:
// two partitions, one uppercase row each at the same ctid, BATCH=1 - a batch
// updates exactly one row, not one per partition.
func TestPreNormalizeWorkloadType_BatchIsBoundedToBatchRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	template := preNormalizeBatchSQLTemplate(t)

	table := preNormalizeFixture(t, pool, "exp_pnw_bounded", 2)
	p1 := seedPartition(t, pool, table, 1, "2026-01-05", "DaemonSet")
	p2 := seedPartition(t, pool, table, 2, "2026-02-05", "Deployment")
	require.Equal(t, p1, p2,
		"the fixture must place both rows at the same tuple address; a unique address would make this test prove nothing")

	updated := runPreNormalizeBatch(t, pool, template, table, 1)
	assert.Equal(t, int64(1), updated,
		"a BATCH=1 batch must change one row; %d means the ctid join fanned out across partitions — #1185", updated)
	assert.Equal(t, 1, countUppercase(t, pool, table),
		"exactly one of the two rows may be normalised by a single-row batch")
}

// TestPreNormalizeWorkloadType_DoesNotRewriteNormalisedRows is acceptance case
// 2: an already-lowercase row at an address the batch selects must not be
// touched. A rewrite there shows up as a new ctid (PostgreSQL writes a new
// tuple version for an UPDATE, even one that stores the same value).
func TestPreNormalizeWorkloadType_DoesNotRewriteNormalisedRows(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	template := preNormalizeBatchSQLTemplate(t)

	table := preNormalizeFixture(t, pool, "exp_pnw_rewrite", 2)
	lowerBefore := seedPartition(t, pool, table, 1, "2026-01-05", "daemonset")
	upper := seedPartition(t, pool, table, 2, "2026-02-05", "Deployment")
	require.Equal(t, lowerBefore, upper, "the fixture must collide at one tuple address")

	// The tuple version itself, not just its address: an UPDATE writes a new
	// version with a new xmin, whether or not it stores a different value.
	var xminBefore string
	require.NoError(t, pool.QueryRow(context.Background(),
		fmt.Sprintf(`SELECT xmin::text FROM %s_p1`, table)).Scan(&xminBefore))

	updated := runPreNormalizeBatch(t, pool, template, table, 1)
	require.Equal(t, int64(1), updated, "only the uppercase row may change")

	var lowerAfter, xminAfter, value string
	require.NoError(t, pool.QueryRow(context.Background(),
		fmt.Sprintf(`SELECT ctid::text, xmin::text, workload_type FROM %s_p1`, table)).
		Scan(&lowerAfter, &xminAfter, &value))

	assert.Equal(t, lowerBefore, lowerAfter,
		"the already-normalised row was rewritten (ctid moved from %s to %s): the UPDATE must re-apply "+
			"workload_type != lower(workload_type) to its target — #1185", lowerBefore, lowerAfter)
	assert.Equal(t, xminBefore, xminAfter,
		"the already-normalised row got a new tuple version (xmin %s -> %s) — #1185", xminBefore, xminAfter)
	assert.Equal(t, "daemonset", value)
}

// TestPreNormalizeWorkloadType_ReportsRowsActuallyChanged is acceptance case 3:
// the count the operator sizes the next batch from is the rows that changed, and
// the loop stops when a batch changes nothing.
func TestPreNormalizeWorkloadType_ReportsRowsActuallyChanged(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	template := preNormalizeBatchSQLTemplate(t)

	table := preNormalizeFixture(t, pool, "exp_pnw_count", 2)
	// Two uppercase rows per partition plus one already-normalised row, so the
	// reported total cannot be satisfied by rewrite-of-same-value either.
	var want int64
	for _, partition := range []int{1, 2} {
		for i, workloadType := range []string{"DaemonSet", "StatefulSet"} {
			seedPartition(t, pool, table, partition, fmt.Sprintf("2026-0%d-1%d", partition, i), workloadType)
			want++
		}
	}
	seedPartition(t, pool, table, 1, "2026-01-20", "replicaset")
	require.Equal(t, int(want), countUppercase(t, pool, table))
	require.Less(t, want, int64(10000), "sanity: the fixture must fit one batch")

	total, iterations := runPreNormalizeLoop(t, pool, template, table, 1)
	assert.Equal(t, want, total,
		"the reported total must be the rows that changed (%d), not partitions x batches", want)
	assert.Equal(t, int(want)+1, iterations,
		"at BATCH=1 the loop needs one iteration per changed row plus the zero-count stop")
	assert.Equal(t, 0, countUppercase(t, pool, table), "the loop must leave no uppercase row behind")

	// Re-running is the documented no-op (#1077's idempotence claim).
	total, iterations = runPreNormalizeLoop(t, pool, template, table, 1)
	assert.Equal(t, int64(0), total, "a second run must change nothing")
	assert.Equal(t, 1, iterations, "a second run must stop on its first batch")
}

// TestPreNormalizeWorkloadType_NonPartitionedTableStaysCorrect covers the three
// non-partitioned participants: the same statement (tableoid is the table's own
// oid there) must still normalise in n batches at BATCH=1.
func TestPreNormalizeWorkloadType_NonPartitionedTableStaysCorrect(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	template := preNormalizeBatchSQLTemplate(t)

	const table = "exp_pnw_plain"
	_, err := pool.Exec(context.Background(), fmt.Sprintf(`DROP TABLE IF EXISTS %s`, table))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, dropErr := pool.Exec(context.Background(), fmt.Sprintf(`DROP TABLE IF EXISTS %s`, table))
		assert.NoError(t, dropErr)
	})
	_, err = pool.Exec(context.Background(),
		fmt.Sprintf(`CREATE TABLE %s (id serial PRIMARY KEY, workload_type text NOT NULL)`, table))
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), fmt.Sprintf(
		`INSERT INTO %s (workload_type) VALUES ('DaemonSet'), ('daemonset'), ('Deployment'), ('ReplicaSet')`, table))
	require.NoError(t, err)

	total, iterations := runPreNormalizeLoop(t, pool, template, table, 1)
	assert.Equal(t, int64(3), total, "three uppercase rows must be normalised")
	assert.Equal(t, 4, iterations, "three changed rows plus the zero-count stop")
	assert.Equal(t, 0, countUppercase(t, pool, table))
}
