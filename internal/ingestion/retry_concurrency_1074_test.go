package ingestion

// #1074: ingestion upserts under retry and concurrency.
//
//   - PVC: a transient error part-way through a storage file left earlier rows
//     committed, and the manifest retry ladder applied them again — the
//     additive sample_count then reported roughly double. The file now commits
//     atomically, so a re-drive is one application.
//   - node/VM hourly digests: the batch ranged over a Go map, so concurrent
//     overlapping transactions acquired row locks in random order and could
//     deadlock (40P01) with no retry. Keys are sorted (matching the unique
//     index) and the whole batch retries transparently.

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func TestSortedNodeHourlyDigestKeys_DeterministicAndSorted(t *testing.T) {
	digests := make(map[NodeHourlyDigestKey]NodeHourlyDigestResult, 200)
	for i := 0; i < 200; i++ {
		digests[NodeHourlyDigestKey{
			NodeName:   fmt.Sprintf("node-%03d", i%11),
			BucketDate: time.Date(2026, 8, 1+(i%28), 0, 0, 0, 0, time.UTC),
			Hour:       i % 24,
		}] = NodeHourlyDigestResult{}
	}

	less := func(a, b NodeHourlyDigestKey) int {
		if c := cmpStr(a.NodeName, b.NodeName); c != 0 {
			return c
		}
		if a.BucketDate.Before(b.BucketDate) {
			return -1
		}
		if a.BucketDate.After(b.BucketDate) {
			return 1
		}
		return a.Hour - b.Hour
	}

	first := sortedNodeHourlyDigestKeys(digests)
	require.Len(t, first, len(digests))
	assert.True(t, slices.IsSortedFunc(first, less), "keys must come out in unique-index order")

	// Go randomizes map iteration; 100 identical outputs over 200 keys cannot
	// pass by luck — only a sorted order does.
	for i := 0; i < 100; i++ {
		assert.Equal(t, first, sortedNodeHourlyDigestKeys(digests),
			"identical output on every call (iteration %d) — map order must not leak through", i)
	}
}

func TestSortedVMHourlyDigestKeys_DeterministicAndSorted(t *testing.T) {
	digests := make(map[VMHourlyDigestKey]VMHourlyDigestResult, 200)
	for i := 0; i < 200; i++ {
		digests[VMHourlyDigestKey{
			Namespace:  fmt.Sprintf("ns-%03d", i%7),
			VMName:     fmt.Sprintf("vm-%03d", i%13),
			BucketDate: time.Date(2026, 8, 1+(i%28), 0, 0, 0, 0, time.UTC),
			Hour:       i % 24,
		}] = VMHourlyDigestResult{}
	}

	less := func(a, b VMHourlyDigestKey) int {
		if c := cmpStr(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		if c := cmpStr(a.VMName, b.VMName); c != 0 {
			return c
		}
		if a.BucketDate.Before(b.BucketDate) {
			return -1
		}
		if a.BucketDate.After(b.BucketDate) {
			return 1
		}
		return a.Hour - b.Hour
	}

	first := sortedVMHourlyDigestKeys(digests)
	require.Len(t, first, len(digests))
	assert.True(t, slices.IsSortedFunc(first, less), "keys must come out in unique-index order")

	for i := 0; i < 100; i++ {
		assert.Equal(t, first, sortedVMHourlyDigestKeys(digests),
			"identical output on every call (iteration %d) — map order must not leak through", i)
	}
}

// A file that fails part-way must commit nothing. Pre-fix each digest was its
// own implicit transaction, so pvc-a was already written when pvc-poison
// failed; the retry then re-applied it and sample_count reported 2x.
func TestUpsertPVCDigests_FailedFileCommitsNothingAndRedriveLandsOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-pvc-1074"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	testutil.EnsureMonthlyPartition(t, pool, "daily_pvc_digests", day)

	const poison = "pvc-poison"
	_, err := pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION pvc_1074_fail() RETURNS trigger AS $$
		BEGIN
			IF NEW.persistentvolumeclaim = '`+poison+`' THEN
				RAISE EXCEPTION 'simulated transient failure' USING ERRCODE = '40001';
			END IF;
			RETURN NEW;
		END $$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		CREATE TRIGGER pvc_1074_fail_trg BEFORE INSERT ON daily_pvc_digests
		FOR EACH ROW EXECUTE FUNCTION pvc_1074_fail()`)
	require.NoError(t, err)

	digests := []PVCDigestResult{
		{Namespace: "ns-a", PVC: "pvc-a", BucketDate: day, SampleCount: 4, UsageBytesAvg: 100},
		{Namespace: "ns-a", PVC: poison, BucketDate: day, SampleCount: 4, UsageBytesAvg: 100},
		{Namespace: "ns-a", PVC: "pvc-c", BucketDate: day, SampleCount: 4, UsageBytesAvg: 100},
	}

	err = UpsertPVCDigests(ctx, pool, digests, orgID, cluster)
	require.ErrorContains(t, err, "simulated transient failure")

	var committed int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM daily_pvc_digests WHERE org_id = $1 AND cluster_uuid = $2`, orgID, cluster,
	).Scan(&committed))
	require.Zero(t, committed,
		"a file that fails part-way must commit nothing; the partial commit is what makes the retry double-count")

	// The retry ladder re-drives the same file once the transient fault clears.
	_, err = pool.Exec(ctx, `DROP TRIGGER pvc_1074_fail_trg ON daily_pvc_digests`)
	require.NoError(t, err)
	require.NoError(t, UpsertPVCDigests(ctx, pool, digests, orgID, cluster))

	var samples int64
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT sample_count FROM daily_pvc_digests
		 WHERE org_id = $1 AND cluster_uuid = $2 AND persistentvolumeclaim = 'pvc-a'`, orgID, cluster,
	).Scan(&samples))
	assert.Equal(t, int64(4), samples, "the re-driven file must land exactly once, not twice")
}

// The retry half is not just the shared helper: the upsert must call it. A
// one-shot deadlock raised by the first inserted row is retried transparently
// and every digest lands.
func TestUpsertHourlyNodeDigests_RetriesDeadlockTransparently(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	orgID := "org-node-1074"
	cluster := testutil.TestClusterUUID
	day := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	testutil.EnsureMonthlyPartition(t, pool, "hourly_node_digests", day)

	// nextval() advances outside the transaction, so the fault really is
	// one-shot: the aborted attempt cannot roll its own marker back.
	_, err := pool.Exec(ctx, `CREATE SEQUENCE node_1074_deadlock_seq`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		CREATE OR REPLACE FUNCTION node_1074_deadlock() RETURNS trigger AS $$
		BEGIN
			IF nextval('node_1074_deadlock_seq') = 1 THEN
				RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01';
			END IF;
			RETURN NEW;
		END $$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		CREATE TRIGGER node_1074_deadlock_trg BEFORE INSERT ON hourly_node_digests
		FOR EACH ROW EXECUTE FUNCTION node_1074_deadlock()`)
	require.NoError(t, err)

	digests := map[NodeHourlyDigestKey]NodeHourlyDigestResult{
		{NodeName: "node-a", BucketDate: day, Hour: 0}: {NodeName: "node-a", BucketDate: day, Hour: 0, SampleCount: 1},
		{NodeName: "node-a", BucketDate: day, Hour: 1}: {NodeName: "node-a", BucketDate: day, Hour: 1, SampleCount: 1},
		{NodeName: "node-a", BucketDate: day, Hour: 2}: {NodeName: "node-a", BucketDate: day, Hour: 2, SampleCount: 1},
	}
	require.NoError(t, UpsertHourlyNodeDigests(ctx, pool, orgID, cluster, digests),
		"a deadlock on the first attempt must be retried, not surfaced")

	var rows int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM hourly_node_digests WHERE org_id = $1 AND cluster_uuid = $2`, orgID, cluster,
	).Scan(&rows))
	assert.Equal(t, 3, rows, "every digest lands once the retry succeeds")
}

// The sorted-key helpers are unit-tested above, but nothing at the database
// boundary can observe lock ACQUISITION order — a batch built by ranging the
// map would pass every other test in this file. Pin the call sites at the
// source so a future edit cannot quietly drop the deterministic order (the
// same gap the namespace precedent has).
func TestHourlyDigestUpsertsBuildBatchesFromSortedKeys(t *testing.T) {
	cases := []struct {
		file   string
		fn     string
		sorted string
	}{
		{"node_hourly_digest.go", "func UpsertHourlyNodeDigests", "sortedNodeHourlyDigestKeys(digests)"},
		{"vm_hourly_digest.go", "func UpsertHourlyVMDigests", "sortedVMHourlyDigestKeys(digests)"},
	}
	for _, tc := range cases {
		t.Run(tc.fn, func(t *testing.T) {
			src, err := os.ReadFile(tc.file) //nolint:gosec // G304: fixed repo-relative source path
			if err != nil {
				t.Fatalf("reading %s: %v", tc.file, err)
			}
			body := string(src)
			start := strings.Index(body, tc.fn)
			if start < 0 {
				t.Fatalf("%s not found in %s", tc.fn, tc.file)
			}
			fn := body[start:]
			if end := strings.Index(fn[1:], "\nfunc "); end >= 0 {
				fn = fn[:end+1]
			}
			if !strings.Contains(fn, tc.sorted) {
				t.Fatalf("%s must build its batch from %s, not from raw map iteration", tc.fn, tc.sorted)
			}
			if strings.Contains(fn, "range digests") {
				t.Fatalf("%s still ranges the digest map — lock order would be random per run", tc.fn)
			}
		})
	}
}
