package services

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

func TestInitSynthManifestDebouncer_StaleShutdownGoroutineIgnored(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	ctx1, cancel1 := context.WithCancel(context.Background())
	// Cleanup (not inline cancel): SetupTestDB below skips under -short,
	// aborting the test before line 44's cancel1() runs — without this the
	// ctx1 watcher goroutine leaks and TestMain goleak fails (#614).
	t.Cleanup(cancel1)
	InitSynthManifestDebouncer(ctx1)

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	InitSynthManifestDebouncer(ctx2)

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	cancel1()
	time.Sleep(150 * time.Millisecond)

	deferSynthManifestRecommendations(context.Background(), pool, msg, synthesizeManifestID(msg))

	require.Eventually(t, func() bool {
		return runCount.Load() == 1
	}, 3*time.Second, 20*time.Millisecond, "stale shutdown goroutine must not prevent debounced runs")
}

func TestScheduleManifestRecommendations_DefersSynthesizedManifest(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	before := promtest.ToFloat64(manifestRecommendationDeferredTotal)
	err := scheduleManifestRecommendations(context.Background(), pool, msg)
	require.NoError(t, err)
	assert.Equal(t, int32(0), runCount.Load())
	assert.InDelta(t, 1, promtest.ToFloat64(manifestRecommendationDeferredTotal)-before, 0)

	require.Eventually(t, func() bool {
		return runCount.Load() == 1
	}, 3*time.Second, 20*time.Millisecond)
}

func TestScheduleManifestRecommendations_RunsImmediatelyForRealManifest(t *testing.T) {
	config.ResetForTest()
	resetSynthManifestDebouncersForTest()

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Metadata.Manifest_id = "real-manifest-id"

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	err := scheduleManifestRecommendations(context.Background(), pool, msg)
	require.NoError(t, err)
	assert.Equal(t, int32(1), runCount.Load())
}

func TestNotifySynthManifestFileActivity_ResetsQuietPeriod(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}
	manifestID := synthesizeManifestID(msg)

	var runCount atomic.Int32
	var mu sync.Mutex
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	deferSynthManifestRecommendations(context.Background(), pool, msg, manifestID)
	time.Sleep(700 * time.Millisecond)
	notifySynthManifestFileActivity(manifestID)
	time.Sleep(700 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, int32(0), runCount.Load(), "quiet period reset should prevent early run")

	require.Eventually(t, func() bool {
		return runCount.Load() == 1
	}, 3*time.Second, 20*time.Millisecond)
}

func setRunManifestRecommendationsHookForTest(
	hook func(context.Context, *pgxpool.Pool, types.KafkaMsg) error,
) func() {
	prev := runManifestRecommendationsHook
	runManifestRecommendationsHook = hook
	return func() { runManifestRecommendationsHook = prev }
}

func TestShutdownSynthManifestDebouncers_SkipsPendingTimers(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "2")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	parent, cancel := context.WithCancel(context.Background())
	InitSynthManifestDebouncer(parent)
	t.Cleanup(cancel)

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}
	manifestID := synthesizeManifestID(msg)

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return nil
	})
	t.Cleanup(restore)

	deferSynthManifestRecommendations(context.Background(), pool, msg, manifestID)
	ShutdownSynthManifestDebouncers()

	time.Sleep(2500 * time.Millisecond)
	assert.Equal(t, int32(0), runCount.Load(), "shutdown should prevent deferred recommendation runs")
}

func TestNotifySynthManifestFileActivity_NoDoubleFireUnderBurstyResets(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}
	manifestID := synthesizeManifestID(msg)

	var runCount atomic.Int32
	fired := make(chan struct{})
	var firedOnce sync.Once
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		firedOnce.Do(func() { close(fired) })
		return nil
	})
	t.Cleanup(restore)

	deferSynthManifestRecommendations(context.Background(), pool, msg, manifestID)
	for i := 0; i < 240; i++ {
		notifySynthManifestFileActivity(manifestID)
	}

	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for debounced manifest recommendations to fire")
	}
	assert.Equal(t, int32(1), runCount.Load(), "generation guard should allow only one deferred run")
}

// #1075 leg 2: a failed deferred run used to be logged and its debounce entry
// deleted while the triggering Kafka message was already acked — the manifest's
// recommendation cycle was lost until the next upload. The entry must survive
// and retry with backoff.
func TestDeferredManifestRecommendations_RetriesUntilSuccess(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	prevBase, prevMax := synthManifestRetryBaseDelay, synthManifestRetryMaxDelay
	synthManifestRetryBaseDelay, synthManifestRetryMaxDelay = 50*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() {
		synthManifestRetryBaseDelay, synthManifestRetryMaxDelay = prevBase, prevMax
	})

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}
	manifestID := synthesizeManifestID(msg)

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		if runCount.Add(1) == 1 {
			return assert.AnError
		}
		return nil
	})
	t.Cleanup(restore)

	before := promtest.ToFloat64(manifestRecommendationRetriesTotal)
	deferSynthManifestRecommendations(context.Background(), pool, msg, manifestID)

	require.Eventually(t, func() bool {
		return runCount.Load() >= 2
	}, 5*time.Second, 20*time.Millisecond, "a failed deferred run must be retried, not dropped")

	require.Eventually(t, func() bool {
		_, loaded := synthManifestDebouncers.Load(manifestID)
		return !loaded
	}, 5*time.Second, 20*time.Millisecond, "the entry is removed once the retry succeeds")

	assert.InDelta(t, 1, promtest.ToFloat64(manifestRecommendationRetriesTotal)-before, 0)
}

// While the failure persists the entry stays armed and keeps retrying; the
// retry counter is what the next backoff is derived from.
func TestDeferredManifestRecommendations_KeepsEntryWhileFailing(t *testing.T) {
	config.ResetForTest()
	t.Setenv("ROS_SYNTH_MANIFEST_QUIET_PERIOD", "1")
	resetSynthManifestDebouncersForTest()
	t.Cleanup(resetSynthManifestDebouncersForTest)

	prevBase, prevMax := synthManifestRetryBaseDelay, synthManifestRetryMaxDelay
	synthManifestRetryBaseDelay, synthManifestRetryMaxDelay = 30*time.Millisecond, 60*time.Millisecond
	t.Cleanup(func() {
		synthManifestRetryBaseDelay, synthManifestRetryMaxDelay = prevBase, prevMax
	})

	pool := testutil.SetupTestDB(t)
	msg := testKafkaMsg()
	msg.Object_keys = []string{"org1234567/source=abc/date=2026-06-11/ocp_ros_usage.csv"}
	manifestID := synthesizeManifestID(msg)

	var runCount atomic.Int32
	restore := setRunManifestRecommendationsHookForTest(func(context.Context, *pgxpool.Pool, types.KafkaMsg) error {
		runCount.Add(1)
		return assert.AnError
	})
	t.Cleanup(restore)

	deferSynthManifestRecommendations(context.Background(), pool, msg, manifestID)

	require.Eventually(t, func() bool {
		return runCount.Load() >= 2
	}, 5*time.Second, 20*time.Millisecond, "the entry must not be dropped after the first failure")

	entryIface, loaded := synthManifestDebouncers.Load(manifestID)
	require.True(t, loaded, "the debounce entry stays registered while retries are pending")
	entry := entryIface.(*synthManifestDebounce)
	entry.mu.Lock()
	retries := entry.retries
	entry.mu.Unlock()
	assert.GreaterOrEqual(t, retries, 1)
}
