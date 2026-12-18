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
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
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

var manifestRecommendationAbandonedTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "rosocp_manifest_recommendation_abandoned_total",
	Help: "Deferred manifest recommendation runs abandoned because the manifest never became runnable within the pending TTL",
})

var manifestRecommendationMarkerErrorsTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "rosocp_manifest_recommendation_marker_errors_total",
	Help: "Failures persisting or clearing the durable deferred-run obligation; retries then survive only in memory",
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

// synthManifestPendingMaxAge bounds how long an obligation that never becomes
// runnable keeps being retried (#1183).
//
// A file's failure is terminal until a re-upload rewrites its status, so a
// manifest can sit permanently short of complete; without a bound its row would
// be re-armed forever, polling the database every synthManifestRetryMaxDelay.
// An hour is far longer than any legitimate multi-file ingest takes, and every
// defer or file activity renews the obligation, so a manifest that is still
// being fed never expires underneath the work.
var synthManifestPendingMaxAge = time.Hour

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
	// firstDeferredAt is when the obligation was last renewed. It is held here
	// as well as in the durable row so the abandonment decision needs no query
	// on the retry path; rehydration seeds it from the row.
	firstDeferredAt time.Time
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
		// A real manifest ID is the publisher's own retry handle: the message
		// that carries the last file runs the engines, so an incomplete
		// manifest here is a no-op rather than an obligation to keep (#1183).
		_, err := runManifestRecommendations(ctx, pool, kafkaMsg)
		return err
	}
	deferSynthManifestRecommendations(ctx, pool, kafkaMsg, manifestID)
	return nil
}

// deferSynthManifestRecommendations records the obligation durably, then arms
// the quiet-period timer.
//
// The order matters: the Kafka offset is committed at the pipeline tail, right
// after this returns (ADR-0165 defers the run past the ack). Everything the run
// needs must therefore be on disk before that commit — the timer alone is what
// a restart used to lose (#1183).
func deferSynthManifestRecommendations(ctx context.Context, pool *pgxpool.Pool, kafkaMsg types.KafkaMsg, manifestID string) {
	manifestRecommendationDeferredTotal.Inc()

	entryIface, _ := synthManifestDebouncers.LoadOrStore(manifestID, &synthManifestDebounce{})
	entry := entryIface.(*synthManifestDebounce)

	entry.mu.Lock()
	defer entry.mu.Unlock()

	now := time.Now().UTC()
	entry.kafkaMsg = kafkaMsg
	entry.pool = pool
	entry.retries = 0
	entry.firstDeferredAt = now

	period := synthManifestQuietPeriod()
	// Write before arming the timer: the offset is committed at the pipeline
	// tail right after this returns, and a timer that fired first could complete
	// the run and clear the row the write then resurrects (#1183).
	recordPendingManifestRecommendation(ctx, pool, kafkaMsg, manifestID, now.Add(period))
	scheduleSynthManifestTimer(entry, manifestID, period)

	log := logging.ForOrg(kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid)
	log.Infof("manifest %s synthesized — deferring recommendations for %s quiet period", manifestID, period)
}

// recordPendingManifestRecommendation persists (or renews) the deferred-run
// obligation. Best effort by design: a bookkeeping failure degrades to the
// previous in-memory-only behaviour and must never fail the ingest tail.
func recordPendingManifestRecommendation(ctx context.Context, pool *pgxpool.Pool, kafkaMsg types.KafkaMsg, manifestID string, nextAttemptAt time.Time) {
	if pool == nil {
		return
	}
	// WithoutCancel: the caller's context may already be unwinding, and losing
	// this row on a shutdown race is precisely the loss being repaired.
	writeCtx := context.WithoutCancel(ctx)
	if err := model.UpsertPendingManifestRecommendation(writeCtx, pool, manifestID,
		kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, nextAttemptAt); err != nil {
		manifestRecommendationMarkerErrorsTotal.Inc()
		logging.ForOrg(kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid).
			Warnf("unable to persist deferred recommendation obligation for %s (a retry will not survive a restart): %v", manifestID, err)
	}
}

// clearPendingManifestRecommendation drops an obligation whose run succeeded or
// was abandoned.
func clearPendingManifestRecommendation(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, manifestID string) {
	if pool == nil {
		return
	}
	if err := model.DeletePendingManifestRecommendation(context.WithoutCancel(ctx), pool, manifestID); err != nil {
		manifestRecommendationMarkerErrorsTotal.Inc()
		logging.ForOrg(orgID, clusterUUID).
			Warnf("unable to clear deferred recommendation obligation for %s (the next start will re-run it): %v", manifestID, err)
	}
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

// dropSynthManifestEntry removes the in-memory entry for good: the generation
// bump makes any timer or notify still holding this pointer a no-op.
func dropSynthManifestEntry(manifestID string, entry *synthManifestDebounce) {
	entry.mu.Lock()
	entry.generation++
	if entry.timer != nil {
		entry.timer.Stop()
		entry.timer = nil
	}
	entry.mu.Unlock()
	synthManifestDebouncers.Delete(manifestID)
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
	log := logging.ForOrg(msg.Metadata.Org_id, msg.Metadata.Cluster_uuid)
	ran, err := runManifestRecommendations(ctx, p, msg)
	switch {
	case err != nil:
		// The message was already acked as success (ADR-0165 defers the run
		// past the ack), so dropping the entry loses the cycle entirely. Keep
		// it and retry with backoff until it succeeds or shutdown (#1075).
		log.Errorf("deferred manifest recommendations failed; will retry: %v", err)
		retrySynthManifestRecommendations(manifestID, entry, gen)
	case !ran:
		// Nothing ran because the manifest is not complete yet. This used to
		// look like success and drop the only record that a run was owed — the
		// case where the file the quiet period was waiting on lands later
		// (#1183). Keep the obligation and try again.
		log.Infof("manifest %s still incomplete — keeping the deferred run owed", manifestID)
		retrySynthManifestRecommendations(manifestID, entry, gen)
	default:
		dropSynthManifestEntry(manifestID, entry)
		clearPendingManifestRecommendation(ctx, p, msg.Metadata.Org_id, msg.Metadata.Cluster_uuid, manifestID)
	}
}

// retrySynthManifestRecommendations re-arms a deferred run that failed or could
// not run yet, and moves the durable obligation's due time out with it.
// firedGen is the generation the attempt ran under: if new file activity
// already scheduled a fresher timer, that one supersedes this retry.
func retrySynthManifestRecommendations(manifestID string, entry *synthManifestDebounce, firedGen uint64) {
	entry.mu.Lock()
	if debouncerShutdown.Load() {
		entry.mu.Unlock()
		synthManifestDebouncers.Delete(manifestID)
		return
	}
	if entry.generation != firedGen {
		entry.mu.Unlock()
		return
	}
	if !entry.firstDeferredAt.IsZero() && time.Since(entry.firstDeferredAt) >= synthManifestPendingMaxAge {
		msg := entry.kafkaMsg
		p := entry.pool
		age := time.Since(entry.firstDeferredAt)
		entry.mu.Unlock()

		dropSynthManifestEntry(manifestID, entry)
		manifestRecommendationAbandonedTotal.Inc()
		clearPendingManifestRecommendation(debouncerRunContext(), p, msg.Metadata.Org_id, msg.Metadata.Cluster_uuid, manifestID)
		logging.ForOrg(msg.Metadata.Org_id, msg.Metadata.Cluster_uuid).Warnf(
			"abandoning deferred recommendations for manifest %s after %s: it never became completable (a re-upload for the same date renews it)",
			manifestID, age.Round(time.Second))
		return
	}
	entry.retries++
	delay := synthManifestRetryDelay(entry.retries)
	manifestRecommendationRetriesTotal.Inc()
	attempt := entry.retries
	pool := entry.pool
	msg := entry.kafkaMsg
	scheduleSynthManifestTimer(entry, manifestID, delay)
	entry.mu.Unlock()

	logging.ForOrg(msg.Metadata.Org_id, msg.Metadata.Cluster_uuid).
		Warnf("retrying deferred manifest recommendations in %s (attempt %d)", delay, attempt)

	if pool != nil {
		if err := model.ReschedulePendingManifestRecommendation(
			context.WithoutCancel(debouncerRunContext()), pool, manifestID, time.Now().UTC().Add(delay)); err != nil {
			manifestRecommendationMarkerErrorsTotal.Inc()
			logging.ForOrg(msg.Metadata.Org_id, msg.Metadata.Cluster_uuid).
				Warnf("unable to persist the retry for manifest %s: %v", manifestID, err)
		}
	}
}

// notifySynthManifestFileActivity resets the quiet-period timer when new files register
// for a synthesized manifest ID, and renews the durable obligation so a manifest
// that is still being fed cannot be abandoned underneath the work (#1183).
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
	if entry.timer == nil {
		entry.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	period := synthManifestQuietPeriod()
	entry.firstDeferredAt = now
	pool := entry.pool
	msg := entry.kafkaMsg
	// Write before arming: a timer that fired first could complete the run and
	// clear the row, and the late write would then resurrect it as a stale
	// obligation (#1183).
	recordPendingManifestRecommendation(context.Background(), pool, msg, manifestID, now.Add(period))
	scheduleSynthManifestTimer(entry, manifestID, period)
	entry.mu.Unlock()
}

// ShutdownSynthManifestDebouncers stops pending quiet-period timers and skips their callbacks.
// The durable obligations stay in the table: that is what lets the next start
// pick the runs back up (#1183).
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

// RehydrateSynthManifestRecommendations restores the deferred recommendation
// runs that were still owed when the process last stopped (#1183).
//
// Called at startup after InitSynthManifestDebouncer. A row's due time may have
// passed while the process was down; those runs fire immediately, which is the
// point — the recommendation cycle they carry was already acked.
func RehydrateSynthManifestRecommendations(ctx context.Context, pool *pgxpool.Pool) {
	if pool == nil || debouncerShutdown.Load() {
		return
	}
	pending, err := model.ListPendingManifestRecommendations(ctx, pool)
	if err != nil {
		manifestRecommendationMarkerErrorsTotal.Inc()
		logging.GetLogger().Warnf("unable to rehydrate deferred manifest recommendation obligations: %v", err)
		return
	}
	if len(pending) == 0 {
		return
	}

	now := time.Now().UTC()
	restored := 0
	for _, row := range pending {
		if !isSynthesizedManifestID(row.ManifestID) {
			// Only synthesized manifests are deferred here. A row for anything
			// else is stale bookkeeping and would arm a run the publisher's own
			// message is responsible for.
			clearPendingManifestRecommendation(ctx, pool, row.OrgID, row.ClusterUUID, row.ManifestID)
			continue
		}
		if now.Sub(row.FirstDeferredAt) >= synthManifestPendingMaxAge {
			manifestRecommendationAbandonedTotal.Inc()
			clearPendingManifestRecommendation(ctx, pool, row.OrgID, row.ClusterUUID, row.ManifestID)
			logging.ForOrg(row.OrgID, row.ClusterUUID).Warnf(
				"abandoning deferred recommendations for manifest %s after %s: it never became completable (a re-upload for the same date renews it)",
				row.ManifestID, now.Sub(row.FirstDeferredAt).Round(time.Second))
			continue
		}

		// The engines read org, cluster and manifest id from the message; the
		// original payload is long gone by design (the offset was committed).
		var msg types.KafkaMsg
		msg.Metadata.Org_id = row.OrgID
		msg.Metadata.Cluster_uuid = row.ClusterUUID
		msg.Metadata.Manifest_id = row.ManifestID

		entry := &synthManifestDebounce{
			kafkaMsg:        msg,
			pool:            pool,
			retries:         row.Attempts, // continue the backoff where it stopped
			firstDeferredAt: row.FirstDeferredAt,
		}
		synthManifestDebouncers.Store(row.ManifestID, entry)

		delay := row.NextAttemptAt.Sub(now)
		if delay < 0 {
			delay = 0
		}
		entry.mu.Lock()
		scheduleSynthManifestTimer(entry, row.ManifestID, delay)
		entry.mu.Unlock()
		restored++
	}
	logging.GetLogger().Infof("rehydrated %d deferred manifest recommendation obligation(s)", restored)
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
