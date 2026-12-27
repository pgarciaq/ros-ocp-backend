package ingestion

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func quotaTestAgg(orgID, clusterUUID, ns, quota string, day time.Time, podsHard int64) *namespaceQuotaDigestAgg {
	key := namespaceQuotaDigestKey{
		orgID:       orgID,
		clusterUUID: clusterUUID,
		namespace:   ns,
		quotaName:   quota,
		reportDate:  day,
	}
	return &namespaceQuotaDigestAgg{key: key, podsHard: podsHard}
}

// #1171 (V21-LEG1-S17-02): the quota writer loops one autocommit upsert per
// key. Unsorted, two concurrent runs acquire row locks in different orders and
// PostgreSQL kills one with 40P01 — which escaped to the caller and failed the
// whole namespace flush. The writer now orders entries by the table's unique
// index and retries the loop.
func TestUpsertNamespaceQuotaDigests_RetriesDeadlock(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-quota-retry-" + uuid.NewString()[:8]
	clusterUUID := uuid.NewString()
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	seq := "seq_quota_retry_" + suffix
	fn := "fn_quota_retry_" + suffix
	trigger := "tr_quota_retry_" + suffix

	_, err := pool.Exec(ctx, fmt.Sprintf(`CREATE SEQUENCE %s`, seq))
	require.NoError(t, err)
	// Exactly one injected deadlock: the retry's nextval() is > 1 and the
	// statement succeeds, which is what a real transient deadlock looks like.
	_, err = pool.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			IF nextval('%s') = 1 THEN
				RAISE EXCEPTION 'injected deadlock' USING ERRCODE = '40P01';
			END IF;
			RETURN NEW;
		END
		$fn$`, fn, seq))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, fmt.Sprintf(
		`CREATE TRIGGER %s BEFORE INSERT ON daily_namespace_quota_digests FOR EACH ROW EXECUTE FUNCTION %s()`,
		trigger, fn))
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON daily_namespace_quota_digests`, trigger))
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP SEQUENCE IF EXISTS %s`, seq))
		_, _ = pool.Exec(bg, `DELETE FROM daily_namespace_quota_digests WHERE org_id = $1`, orgID)
	})

	aggs := map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg{
		quotaTestAgg(orgID, clusterUUID, "ns-a", "quota-1", day, 4).key: quotaTestAgg(orgID, clusterUUID, "ns-a", "quota-1", day, 4),
		quotaTestAgg(orgID, clusterUUID, "ns-b", "quota-1", day, 7).key: quotaTestAgg(orgID, clusterUUID, "ns-b", "quota-1", day, 7),
	}

	require.NoError(t, upsertNamespaceQuotaDigestsFromAggs(ctx, pool, aggs),
		"a 40P01 deadlock must be retried, not propagated to the namespace flush")

	var written int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_namespace_quota_digests WHERE org_id = $1`, orgID).Scan(&written))
	assert.Equal(t, 2, written, "the retried attempt must write every key")
}

// #1171 (S17-02): the ORDER is the fix — the deadlock above is what unsorted
// concurrent writers cause. Pre-fix the loop ranged over a map, so 8 keys had
// a 1-in-40320 chance of landing in index order.
func TestUpsertNamespaceQuotaDigests_WritesInIndexOrder(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	ctx := context.Background()
	orgID := "org-quota-order-" + uuid.NewString()[:8]
	clusterUUID := uuid.NewString()
	day := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	logTable := "quota_order_log_" + suffix
	fn := "fn_quota_order_" + suffix
	trigger := "tr_quota_order_" + suffix

	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE %s (seq bigserial, label text NOT NULL)`, logTable))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			INSERT INTO %s (label) VALUES (NEW.namespace || '/' || NEW.quota_name);
			RETURN NEW;
		END
		$fn$`, fn, logTable))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, fmt.Sprintf(
		`CREATE TRIGGER %s BEFORE INSERT ON daily_namespace_quota_digests FOR EACH ROW EXECUTE FUNCTION %s()`,
		trigger, fn))
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON daily_namespace_quota_digests`, trigger))
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP TABLE IF EXISTS %s`, logTable))
		_, _ = pool.Exec(bg, `DELETE FROM daily_namespace_quota_digests WHERE org_id = $1`, orgID)
	})

	// Insertion order deliberately reverse-sorted.
	aggs := make(map[namespaceQuotaDigestKey]*namespaceQuotaDigestAgg)
	var want []string
	for i := 7; i >= 0; i-- {
		ns := fmt.Sprintf("ns-%02d", i)
		agg := quotaTestAgg(orgID, clusterUUID, ns, "quota-a", day, int64(i))
		aggs[agg.key] = agg
	}
	for i := 0; i < 8; i++ {
		want = append(want, fmt.Sprintf("ns-%02d/quota-a", i))
	}

	require.NoError(t, upsertNamespaceQuotaDigestsFromAggs(ctx, pool, aggs))

	rows, err := pool.Query(ctx, fmt.Sprintf(`SELECT label FROM %s ORDER BY seq`, logTable))
	require.NoError(t, err)
	defer rows.Close()
	var got []string
	for rows.Next() {
		var label string
		require.NoError(t, rows.Scan(&label))
		got = append(got, label)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, want, got,
		"quota upserts must follow the unique-index order so concurrent writers cannot deadlock")
}
