// Package metrics registers Prometheus collectors via promauto, which is safe if tests import this
// package multiple times (no MustRegister/double-registration panic in normal Go test runs).
package metrics

import (
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

type QuotaWriter string
type QuotaGrain string

const (
	QuotaWriterNamespaceIngest QuotaWriter = "namespace_ingest"
	QuotaWriterClusterIngest   QuotaWriter = "cluster_ingest"
	QuotaWriterNamespaceRun    QuotaWriter = "namespace_recommendations"
	QuotaWriterClusterRun      QuotaWriter = "cluster_recommendations"
	QuotaWriterReconcile       QuotaWriter = "reconcile"
	QuotaWriterHistory         QuotaWriter = "history"
	QuotaWriterSavings         QuotaWriter = "savings"

	QuotaGrainNamespace QuotaGrain = "namespace"
	QuotaGrainCluster   QuotaGrain = "cluster"
)

var (
	quotaWriterFenceRejections = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "rosocp_quota_writer_fence_rejections_total",
		Help: "Quota writes rejected by the database quota writer fence.",
	}, []string{"writer"})
	quotaRecommendationsWritten = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "rosocp_quota_recommendations_written_total",
		Help: "Committed current quota recommendation writes by grain and verdict outcome.",
	}, []string{"grain", "outcome"})
)

// ObserveQuotaFenceRejection excludes ordinary ACL failures with the same SQLSTATE.
func ObserveQuotaFenceRejection(writer QuotaWriter, err error) {
	var pgErr *pgconn.PgError
	if err != nil && errors.As(err, &pgErr) && pgErr.Code == "42501" &&
		strings.HasPrefix(pgErr.Message, "quota used writer fence: ") {
		quotaWriterFenceRejections.WithLabelValues(string(writer)).Inc()
	}
}

// RecordQuotaRecommendations records actual writes after the transaction commits.
func RecordQuotaRecommendations(grain QuotaGrain, written, unknown int) {
	if unknown > 0 {
		quotaRecommendationsWritten.WithLabelValues(string(grain), "unknown").Add(float64(unknown))
	}
	if written > unknown {
		quotaRecommendationsWritten.WithLabelValues(string(grain), "other").Add(float64(written - unknown))
	}
}

// Bounded pipeline phase label values (ADR-0243: no tenant-specific labels).
const (
	PhaseDownload             = "download"
	PhaseParseDigest          = "parse_digest"
	PhaseWriteDigests         = "write_digests"
	PhaseRecommend            = "recommend"
	PhaseWriteRecommendations = "write_recommendations"
	PhasePostProcess          = "post_process"
	PhaseMetadataRefresh      = "metadata_refresh"
)

var (
	DBQueryDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "rosocp_db_query_duration_seconds",
			Help:    "Duration of database queries",
			Buckets: prometheus.DefBuckets,
		},
		[]string{"operation"},
	)

	RecommendationDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name: "rosocp_recommendation_duration_seconds",
			Help: "Duration of recommendation computation",
			// #896: the sibling pipeline histograms' ladder. DefBuckets tops
			// out at 10 s while the container phase ran ~15 s per observation
			// (~112 s pre-tuning) — every slow observation landed in +Inf and
			// the histogram could not answer "how slow, and did it get
			// faster?". The exponential ladder spans 0.01 s to ~1771 s and
			// keeps every duration metric on the same le-ladder.
			Buckets: prometheus.ExponentialBuckets(0.01, 3, 12),
		},
		[]string{"type"},
	)

	PipelinePhaseDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "rosocp_pipeline_phase_duration_seconds",
			Help:    "Duration of each pipeline phase in seconds (download, parse_digest, write_digests, recommend, write_recommendations, post_process, metadata_refresh)",
			Buckets: prometheus.ExponentialBuckets(0.01, 3, 12),
		},
		[]string{"phase"},
	)

	PipelineTotalDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "rosocp_pipeline_total_duration_seconds",
			Help:    "End-to-end Kafka manifest processing duration in seconds",
			Buckets: prometheus.ExponentialBuckets(0.01, 3, 12),
		},
		[]string{"status"},
	)

	RecommendationsWritten = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_recommendations_written_total",
			Help: "Total recommendations written, labeled by type (container, namespace, node, pvc, snapshot)",
		},
		[]string{"type"},
	)

	// GPUTimeslicingBackfillClusters counts node GPU time-slicing backfill
	// clusters by outcome, incremented exactly once per attempted cluster.
	// No org/cluster labels (ADR-0243 tenant-label convention); per-cluster
	// failure detail stays in the engine's Warn logs (#1242).
	GPUTimeslicingBackfillClustersTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_gpu_timeslicing_backfill_clusters_total",
			Help: "Node GPU time-slicing backfill clusters by outcome (succeeded, failed), incremented once per attempted cluster",
		},
		[]string{"outcome"},
	)

	KafkaMessagesProcessed = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_kafka_messages_processed_total",
			Help: "Kafka messages processed successfully by the consumer handler",
		},
	)

	KafkaDLQMessagesTotal = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_kafka_dlq_messages_total",
			Help: "Kafka messages routed to the dead-letter topic after exhausting transient retries",
		},
	)

	KafkaDLQFailedTotal = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_kafka_dlq_failed_total",
			Help: "Kafka messages dropped with alert: DLQ attempts exhausted, or every redelivery produce failed while the commit path still worked (#803)",
		},
	)

	KafkaRetriesTotal = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_kafka_retries_total",
			Help: "Kafka messages requeued with an incremented retry count after transient processing errors",
		},
	)

	IngestGroupsInMemory = promauto.NewGauge(
		prometheus.GaugeOpts{
			Name: "rosocp_ingest_groups_in_memory",
			Help: "Current number of container-day digest groups held in memory during streaming ingest",
		},
	)

	IngestFlushTotal = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_ingest_flush_total",
			Help: "Total digest batch writes during ingest (one per streaming CSV at EOF; one per staged spill)",
		},
	)

	IngestFlushDuration = promauto.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "rosocp_ingest_flush_duration_seconds",
			Help:    "Duration of digest batch writes during ingest (streaming EOF write or staged spill)",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
		},
	)

	AnalyticsIncompleteTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_analytics_incomplete_total",
			Help: "Container ingestion batches where history or quality analytics writes failed (degraded mode). Per-org/cluster context is logged structurally.",
		},
		[]string{"error_type"},
	)

	CSVRowsSkipped = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_csv_rows_skipped_total",
			Help: "CSV rows skipped during parse/validation, labeled by report type",
		},
		[]string{"report_type"},
	)

	// digestShrinkSkips counts digest rows refused by the shrink guard — a
	// later, less-complete delivery (smaller sample_count) whose replacement
	// of a more complete stored day the upsert declined (#1231). Labeled by
	// grain (pvc, container, namespace); no org/cluster labels
	// (ADR-0243 tenant-label convention) — per-row context stays in the
	// writer's Warn logs.
	digestShrinkSkips = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_digest_shrink_skips_total",
			Help: "Digest rows refused by the shrink guard (a less-complete delivery replacing a more complete day), labeled by grain",
		},
		[]string{"grain"},
	)

	// CompatCollapseSkipped counts entities (containers, namespaces) absent
	// from compat list pages for lack of a short/cost representative row
	// (#607, #599 Phase 5). Native writes all six term/engine rows per
	// entity, so sustained counts indicate a writer or pipeline problem
	// worth investigating, not normal operation.
	CompatCollapseSkipped = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_compat_collapse_skipped_containers_total",
			Help: "Entities skipped by compat list collapse for lack of a short/cost representative row, labeled by entity",
		},
		[]string{"entity"},
	)

	DigestRowsCapExceeded = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_digest_rows_cap_exceeded_total",
			Help: "Number of times a cluster's digest row count exceeded ROS_MAX_DIGEST_ROWS_PER_CLUSTER, causing recommendation to be skipped",
		},
	)

	DigestRowsCapWarning = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_digest_rows_cap_warning_total",
			Help: "Number of times a cluster reached 80% of ROS_MAX_DIGEST_ROWS_PER_CLUSTER",
		},
	)

	HCPNamespaceRowsTotal = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_hcp_namespace_rows_total",
			Help: "Container rows or digest groups observed in known HCP namespaces by the hcp ingest hook (#630, #1083)",
		},
	)

	HCPPinMissTotal = promauto.NewCounter(
		prometheus.CounterOpts{
			Name: "rosocp_hcp_pin_miss_total",
			Help: "Distinct HCP-namespace workloads outside the pinned inventory observed by the hcp ingest hook (#630)",
		},
	)

	HCPAssociationTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_hcp_association_total",
			Help: "Recommendation rows associated or cleared of HostedCluster IDs by HCP marking (#632)",
		},
		[]string{"result"},
	)

	HCPAdvisoriesTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_hcp_correlation_advisories_total",
			Help: "Correlation advisories written by the thin correlator, labeled by verdict (#646)",
		},
		[]string{"verdict"},
	)

	HCPCorrelatorRunsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_hcp_correlator_runs_total",
			Help: "Correlator evaluations labeled by outcome: fired advisories vs silent windows (#646)",
		},
		[]string{"outcome"},
	)

	HCPAdvisoryVerdictCollisionsTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "rosocp_hcp_advisory_verdict_collisions_total",
			Help: "Advisory writes where a different verdict already held the (org, hosted cluster, window, management cluster) key. kept is the verdict that stands, dropped the one withheld or replaced (#1084)",
		},
		[]string{"kept", "dropped"},
	)

	KafkaConsumerLag = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "rosocp_kafka_consumer_lag",
			Help: "Per-partition Kafka consumer lag (high watermark minus committed offset) for assigned partitions",
		},
		[]string{"topic", "partition"},
	)

	KafkaConsumerLagTotal = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "rosocp_kafka_consumer_lag_total",
			Help: "Aggregate Kafka consumer lag across all assigned partitions, labeled by topic",
		},
		[]string{"topic"},
	)
)

// ObserveDB records elapsed time for a labeled DB operation.
func ObserveDB(operation string, start time.Time) {
	DBQueryDuration.WithLabelValues(operation).Observe(time.Since(start).Seconds())
}

// ObserveRecommendation records elapsed time for a recommendation type (container, node, gpu, pvc, namespace).
func ObserveRecommendation(typ string, start time.Time) {
	RecommendationDuration.WithLabelValues(typ).Observe(time.Since(start).Seconds())
}

// ObservePipelinePhase records elapsed time for a pipeline phase.
func ObservePipelinePhase(phase string, start time.Time) {
	PipelinePhaseDuration.WithLabelValues(phase).Observe(time.Since(start).Seconds())
}

// ObservePhase runs fn and records its wall-clock duration under phase.
func ObservePhase(phase string, fn func() error) error {
	start := time.Now()
	err := fn()
	PipelinePhaseDuration.WithLabelValues(phase).Observe(time.Since(start).Seconds())
	return err
}

// ObservePipelineTotal records end-to-end manifest processing duration.
// status must be "success" or "error".
func ObservePipelineTotal(status string, start time.Time) {
	PipelineTotalDuration.WithLabelValues(status).Observe(time.Since(start).Seconds())
}

// IncRecommendationsWritten increments the written counter for a recommendation type.
func IncRecommendationsWritten(typ string, count int) {
	RecommendationsWritten.WithLabelValues(typ).Add(float64(count))
}

// IncGPUTimeslicingBackfillCluster increments the node GPU time-slicing
// backfill per-cluster outcome counter; outcome must be "succeeded" or
// "failed" (#1242).
func IncGPUTimeslicingBackfillCluster(outcome string) {
	GPUTimeslicingBackfillClustersTotal.WithLabelValues(outcome).Inc()
}

// SetIngestGroupsInMemory updates the in-memory digest group gauge during streaming ingest.
func SetIngestGroupsInMemory(count int) {
	IngestGroupsInMemory.Set(float64(count))
}

// ObserveIngestFlush records the duration of a digest batch write
// (the streaming EOF write, or a staged spill on the batch path).
func ObserveIngestFlush(start time.Time) {
	IngestFlushDuration.Observe(time.Since(start).Seconds())
}

// IncIngestFlushTotal increments the incremental flush counter.
func IncIngestFlushTotal() {
	IngestFlushTotal.Inc()
}

// IncAnalyticsIncomplete increments the analytics-incomplete counter for a cluster batch failure.
// errorType must be "history" or "quality". orgID and clusterUUID are accepted for call-site
// compatibility; tenant context must be logged at the call site.
func IncAnalyticsIncomplete(orgID, clusterUUID, errorType string) {
	_ = orgID
	_ = clusterUUID
	AnalyticsIncompleteTotal.WithLabelValues(errorType).Inc()
}

// IncCSVRowsSkipped increments the skipped-row counter for a report type (e.g. container, vm).
func IncCSVRowsSkipped(reportType string, count int) {
	if count <= 0 {
		return
	}
	CSVRowsSkipped.WithLabelValues(reportType).Add(float64(count))
}

// IncDigestShrinkSkips increments the shrink-guard skip counter for a digest
// grain (pvc, container, namespace) by the number of refused rows (#1231).
// No-op on n <= 0 to keep the series absent normally.
func IncDigestShrinkSkips(grain string, n int) {
	if n <= 0 {
		return
	}
	digestShrinkSkips.WithLabelValues(grain).Add(float64(n))
}

// IncCompatCollapseSkipped counts entities skipped by compat list
// collapse (#607; entity label extended to namespaces in #599 Phase 5).
// No-op on zero to keep the series absent normally.
func IncCompatCollapseSkipped(entity string, count int) {
	if count <= 0 {
		return
	}
	CompatCollapseSkipped.WithLabelValues(entity).Add(float64(count))
}
