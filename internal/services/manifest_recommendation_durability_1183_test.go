package services

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

// #1183 (V21-LEG5-MISC-04-S20): the deferred recommendation run was owed by an
// in-memory timer alone. ADR-0165 defers the run past the Kafka ack, so the
// message that would otherwise carry the obligation is already committed —
// a restart between a failed attempt and its retry dropped the run for good.
// The obligation is now a row written at defer time, and startup rehydrates it.

// durableDebouncerTestMsg builds a message whose synthesized manifest ID is
// distinct per date, so the rows these tests write cannot collide.
func durableDebouncerTestMsg(date string) types.KafkaMsg {
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=" + date + "/ocp_ros_usage.csv"}
	return msg
}

// pendingRowCount reports how many durable obligations exist for a manifest.
func pendingRowCount(t *testing.T, pool *pgxpool.Pool, manifestID string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM pending_manifest_recommendations WHERE manifest_id = $1`, manifestID).Scan(&n))
	return n
}

func pendingAttempts(t *testing.T, pool *pgxpool.Pool, manifestID string) int {
	t.Helper()
	var n int
	err := pool.QueryRow(context.Background(),
		`SELECT attempts FROM pending_manifest_recommendations WHERE manifest_id = $1`, manifestID).Scan(&n)
	if err != nil {
		return -1
	}
	return n
}

func clearPendingRow(t *testing.T, pool *pgxpool.Pool, manifestID string) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		`DELETE FROM pending_manifest_recommendations WHERE manifest_id = $1`, manifestID)
	require.NoError(t, err)
}

// fastDebouncerRetries shortens the retry ladder so a test does not wait on the
// production backoff. The quiet period is set separately per test.
func fastDebouncerRetries(t *testing.T) {
	t.Helper()
	prevBase, prevMax := synthManifestRetryBaseDelay, synthManifestRetryMaxDelay
	synthManifestRetryBaseDelay, synthManifestRetryMaxDelay = 50*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() {
		synthManifestRetryBaseDelay, synthManifestRetryMaxDelay = prevBase, prevMax
	})
}

// A retry that was about to fire when the process stopped must run on the next
// start. This is the filed case: the offset was already committed, so nothing
// but the durable row can still say the cycle is owed.
func TestDeferredManifestRecommendations_SurviveRestart(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)
	fastDebouncerRetries(t)

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	msg := durableDebouncerTestMsg("2026-07-01")
	manifestID := synthesizeManifestID(msg)
	t.Cleanup(func() { clearPendingRow(t, pool, manifestID) })

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		if runCount.Add(1) == 1 {
			return assert.AnError
		}
		return nil
	})
	t.Cleanup(restore)

	deferSynthManifestRecommendations(ctx, pool, msg, manifestID)

	require.Equal(t, 1, pendingRowCount(t, pool, manifestID),
		"the obligation must be durably recorded when the run is DEFERRED, not when it fails: "+
			"the offset is committed right after this call, and a marker written only on failure "+
			"leaves a run that has not attempted yet with nothing to replay (#1183)")

	require.Eventually(t, func() bool {
		return runCount.Load() >= 1
	}, 5*time.Second, 20*time.Millisecond, "fixture: the deferred run must attempt at least once")

	require.Eventually(t, func() bool {
		return pendingAttempts(t, pool, manifestID) >= 1
	}, 5*time.Second, 20*time.Millisecond,
		"a failed attempt must move the durable obligation's due time, "+
			"or a restart would replay it against the same expired instant")

	// Restart: the timers die with the process, the row stays.
	ShutdownSynthManifestDebouncers()
	require.Equal(t, 1, pendingRowCount(t, pool, manifestID),
		"shutdown must leave the obligation on disk — deleting it with the timer is the loss being repaired")
	resetSynthManifestDebouncersForTest()

	RehydrateSynthManifestRecommendations(ctx, pool)

	require.Eventually(t, func() bool {
		return runCount.Load() >= 2
	}, 5*time.Second, 20*time.Millisecond,
		"a deferred run still owed across a restart must be replayed at startup, "+
			"or the manifest's recommendation cycle is lost until an unrelated upload (#1183)")

	require.Eventually(t, func() bool {
		return pendingRowCount(t, pool, manifestID) == 0
	}, 5*time.Second, 20*time.Millisecond,
		"the obligation is cleared once the replayed run succeeds, not left to be replayed forever")
}

// The sibling case, live before the fix and independent of any restart:
// runManifestRecommendations returns nil without running while the manifest is
// still incomplete. Treated as success, the only record that a run was owed was
// deleted — so a manifest that completed after its quiet period never ran.
func TestDeferredManifestRecommendations_IncompleteManifestKeepsObligation(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)
	fastDebouncerRetries(t)

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	msg := durableDebouncerTestMsg("2026-07-02")
	manifestID := synthesizeManifestID(msg)
	t.Cleanup(func() {
		clearPendingRow(t, pool, manifestID)
		_, _ = pool.Exec(ctx, `DELETE FROM report_file_status WHERE manifest_id = $1`, manifestID)
	})

	// One registered file that has not reached done: the real completeness check,
	// written by the same helper the pipeline uses.
	require.NoError(t, model.EnsureReportFileExpectations(
		ctx, pool, manifestID, msg.Metadata.Cluster_uuid, msg.Metadata.Org_id,
		[]string{"ocp_ros_usage.csv"},
		func(string) string { return "container" },
	))

	deferSynthManifestRecommendations(ctx, pool, msg, manifestID)
	require.Equal(t, 1, pendingRowCount(t, pool, manifestID))

	require.Eventually(t, func() bool {
		return pendingAttempts(t, pool, manifestID) >= 1
	}, 5*time.Second, 20*time.Millisecond,
		"an attempt that runs nothing because the manifest is incomplete must keep the durable "+
			"obligation and record the attempt: dropping it is how a manifest that completed after "+
			"its quiet period lost its run entirely (#1183)")

	assert.Equal(t, 1, pendingRowCount(t, pool, manifestID),
		"an attempt that runs nothing (manifest incomplete) must keep the obligation: "+
			"dropping it is how a manifest completing after its quiet period lost its run (#1183)")
	_, loaded := synthManifestDebouncers.Load(manifestID)
	assert.True(t, loaded, "the entry must stay registered while the run is still owed")

	// The missing file lands; the next attempt actually runs.
	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	require.NoError(t, model.MarkReportFileDone(ctx, pool, manifestID, "ocp_ros_usage.csv"))

	require.Eventually(t, func() bool {
		return runCount.Load() >= 1
	}, 5*time.Second, 20*time.Millisecond,
		"once the manifest completes, the kept obligation must produce the run")

	require.Eventually(t, func() bool {
		return pendingRowCount(t, pool, manifestID) == 0
	}, 5*time.Second, 20*time.Millisecond)
}

// A manifest that can never complete (a file's failure is terminal until a
// re-upload) must stop being retried. Without the bound its row would be
// re-armed forever, polling the database on every backoff cap.
func TestRehydrateSynthManifestRecommendations_AbandonsExpiredObligation(t *testing.T) {
	config.ResetForTest()
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	pool := testutil.SetupTestDB(t)
	ctx := context.Background()
	msg := durableDebouncerTestMsg("2026-07-03")
	manifestID := synthesizeManifestID(msg)
	t.Cleanup(func() { clearPendingRow(t, pool, manifestID) })

	_, err := pool.Exec(ctx, `
		INSERT INTO pending_manifest_recommendations
			(manifest_id, org_id, cluster_uuid, attempts, first_deferred_at, next_attempt_at)
		VALUES ($1, $2, $3, 7, now() - make_interval(secs => $4), now() - interval '1 minute')`,
		manifestID, msg.Metadata.Org_id, msg.Metadata.Cluster_uuid,
		(synthManifestPendingMaxAge + time.Minute).Seconds(),
	)
	require.NoError(t, err)

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	before := promtest.ToFloat64(manifestRecommendationAbandonedTotal)
	RehydrateSynthManifestRecommendations(ctx, pool)

	require.Eventually(t, func() bool {
		return pendingRowCount(t, pool, manifestID) == 0
	}, 5*time.Second, 20*time.Millisecond,
		"an obligation older than the pending TTL must be abandoned instead of re-armed forever")

	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, int32(0), runCount.Load(),
		"an abandoned obligation must not run; the manifest is unreachable without a re-upload")
	assert.InDelta(t, 1, promtest.ToFloat64(manifestRecommendationAbandonedTotal)-before, 0)
}
