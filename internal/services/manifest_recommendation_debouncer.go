package services

// ADR-0165: Defer recommendation engines for synthesized manifest IDs until quiet period expires.
import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/redhatinsights/ros-ocp-backend/internal/asyncjobs"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
)

func init() {
	asyncjobs.RegisterShutdownHook(ShutdownSynthManifestDebouncers)
}

var manifestRecommendationDeferredTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "rosocp_manifest_recommendation_deferred_total",
	Help: "Manifest recommendation runs deferred for synthesized manifest IDs pending quiet period",
})

var manifestRecommendationRetriesTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "rosocp_manifest_recommendation_retries_total",
	Help: "Deferred manifest recommendation runs retried after a failed attempt",
})

// Retry backoff for a deferred run that fails. The entry is never dropped on
// failure (it used to be: the error was logged and the entry deleted, so the
// manifest's recommendation cycle was lost until the next upload, #1075).
// Batches on a down database retry every few seconds, then back off to the
// cap instead of hammering it.
var (
	synthManifestRetryBaseDelay = 5 * time.Second
	synthManifestRetryMaxDelay  = 2 * time.Minute
)

func synthManifestRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := synthManifestRetryBaseDelay
	for i := 1; i < attempt && delay < synthManifestRetryMaxDelay; i++ {
		delay *= 2
	}
	if delay > synthManifestRetryMaxDelay {
		delay = synthManifestRetryMaxDelay
	}
	return delay
}

type synthManifestDebounce struct {
	mu         sync.Mutex
	timer      *time.Timer
	generation uint64
	retries    int
	kafkaMsg   types.KafkaMsg
	pool       *pgxpool.Pool
}

var (
	synthManifestDebouncers sync.Map // manifestID -> *synthManifestDebounce

	debouncerLifecycleCtx    context.Context
	debouncerLifecycleCancel context.CancelFunc
	debouncerLifecycleGen    atomic.Uint64
	debouncerShutdown        atomic.Bool
)

func isSynthesizedManifestID(manifestID string) bool {
	return strings.HasPrefix(manifestID, synthesizedManifestPrefix)
}

func synthManifestQuietPeriod() time.Duration {
	secs := config.GetConfig().SynthManifestQuietPeriodSecs
	if secs <= 0 {
		secs = 30
	}
	return time.Duration(secs) * time.Second
}

// InitSynthManifestDebouncer wires debouncer shutdown to parent lifecycle (processor or API).
// Pending quiet-period timers are stopped when parent is cancelled.
func InitSynthManifestDebouncer(parent context.Context) {
	if debouncerLifecycleCancel != nil {
		debouncerLifecycleCancel()
	}
	debouncerShutdown.Store(false)
	gen := debouncerLifecycleGen.Add(1)
	debouncerLifecycleCtx, debouncerLifecycleCancel = context.WithCancel(parent)
	go func(lifecycleGen uint64) {
		<-parent.Done()
		// Ignore stale shutdown goroutines from prior Init/reset cycles.
		if debouncerLifecycleGen.Load() != lifecycleGen {
			return
		}
		ShutdownSynthManifestDebouncers()
	}(gen)
}

func debouncerRunContext() context.Context {
	if debouncerLifecycleCtx != nil {
		return debouncerLifecycleCtx
	}
	return asyncjobs.Context()
}

// scheduleManifestRecommendations runs recommendations immediately for real manifest IDs,
// or debounces synthesized manifests until a quiet period passes with no new file activity.
func scheduleManifestRecommendations(ctx context.Context, pool *pgxpool.Pool, kafkaMsg types.KafkaMsg) error {
	manifestID := manifestIDFromMsg(kafkaMsg)
	if !isSynthesizedManifestID(manifestID) {
		return runManifestRecommendations(ctx, pool, kafkaMsg)
	}
	deferSynthManifestRecommendations(pool, kafkaMsg, manifestID)
	return nil
}

func deferSynthManifestRecommendations(pool *pgxpool.Pool, kafkaMsg types.KafkaMsg, manifestID string) {
	manifestRecommendationDeferredTotal.Inc()

	entryIface, _ := synthManifestDebouncers.LoadOrStore(manifestID, &synthManifestDebounce{})
	entry := entryIface.(*synthManifestDebounce)

	entry.mu.Lock()
	defer entry.mu.Unlock()

	entry.kafkaMsg = kafkaMsg
	entry.pool = pool
	entry.retries = 0

	period := synthManifestQuietPeriod()
	scheduleSynthManifestTimer(entry, manifestID, period)

	log := logging.ForOrg(kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid)
	log.Infof("manifest %s synthesized — deferring recommendations for %s quiet period", manifestID, period)
}

func scheduleSynthManifestTimer(entry *synthManifestDebounce, manifestID string, period time.Duration) {
	entry.generation++
	gen := entry.generation
	if entry.timer != nil {
		entry.timer.Stop()
	}
	entry.timer = time.AfterFunc(period, func() {
		fireSynthManifestRecommendations(manifestID, entry, gen)
	})
}

func fireSynthManifestRecommendations(manifestID string, entry *synthManifestDebounce, gen uint64) {
	entry.mu.Lock()
	if debouncerShutdown.Load() || entry.generation != gen {
		entry.mu.Unlock()
		return
	}
	msg := entry.kafkaMsg
	p := entry.pool
	entry.mu.Unlock()

	ctx := debouncerRunContext()
	if err := ctx.Err(); err != nil {
		return
	}
	if err := runManifestRecommendations(ctx, p, msg); err != nil {
		// The message was already acked as success (ADR-0165 defers the run
		// past the ack), so dropping the entry loses the cycle entirely. Keep
		// it and retry with backoff until it succeeds or shutdown (#1075).
		log := logging.ForOrg(msg.Metadata.Org_id, msg.Metadata.Cluster_uuid)
		log.Errorf("deferred manifest recommendations failed; will retry: %v", err)
		retrySynthManifestRecommendations(manifestID, entry, gen)
		return
	}
	synthManifestDebouncers.Delete(manifestID)
}

// retrySynthManifestRecommendations re-arms a failed deferred run. firedGen is
// the generation the failed attempt ran under: if new file activity already
// scheduled a fresher timer, that one supersedes this retry.
func retrySynthManifestRecommendations(manifestID string, entry *synthManifestDebounce, firedGen uint64) {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if debouncerShutdown.Load() {
		synthManifestDebouncers.Delete(manifestID)
		return
	}
	if entry.generation != firedGen {
		return
	}
	entry.retries++
	delay := synthManifestRetryDelay(entry.retries)
	manifestRecommendationRetriesTotal.Inc()
	logging.ForOrg(entry.kafkaMsg.Metadata.Org_id, entry.kafkaMsg.Metadata.Cluster_uuid).
		Warnf("retrying deferred manifest recommendations in %s (attempt %d)", delay, entry.retries)
	scheduleSynthManifestTimer(entry, manifestID, delay)
}

// notifySynthManifestFileActivity resets the quiet-period timer when new files register
// for a synthesized manifest ID.
func notifySynthManifestFileActivity(manifestID string) {
	if !isSynthesizedManifestID(manifestID) {
		return
	}
	entryIface, ok := synthManifestDebouncers.Load(manifestID)
	if !ok {
		return
	}
	entry := entryIface.(*synthManifestDebounce)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.timer == nil {
		return
	}
	scheduleSynthManifestTimer(entry, manifestID, synthManifestQuietPeriod())
}

// ShutdownSynthManifestDebouncers stops pending quiet-period timers and skips their callbacks.
func ShutdownSynthManifestDebouncers() {
	debouncerShutdown.Store(true)
	if debouncerLifecycleCancel != nil {
		debouncerLifecycleCancel()
	}
	synthManifestDebouncers.Range(func(key, value any) bool {
		entry := value.(*synthManifestDebounce)
		entry.mu.Lock()
		entry.generation++
		if entry.timer != nil {
			entry.timer.Stop()
			entry.timer = nil
		}
		entry.mu.Unlock()
		synthManifestDebouncers.Delete(key)
		return true
	})
}

func resetSynthManifestDebouncersForTest() {
	debouncerShutdown.Store(false)
	debouncerLifecycleGen.Add(1)
	if debouncerLifecycleCancel != nil {
		debouncerLifecycleCancel()
	}
	debouncerLifecycleCtx = nil
	debouncerLifecycleCancel = nil
	synthManifestDebouncers.Range(func(key, value any) bool {
		entry := value.(*synthManifestDebounce)
		entry.mu.Lock()
		entry.generation++
		if entry.timer != nil {
			entry.timer.Stop()
			entry.timer = nil
		}
		entry.mu.Unlock()
		synthManifestDebouncers.Delete(key)
		return true
	})
}
