package metrics

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQuotaWriterMetrics(t *testing.T) {
	rejections := quotaWriterFenceRejections.WithLabelValues("reconcile")
	before := testutil.ToFloat64(rejections)
	ObserveQuotaFenceRejection(QuotaWriterReconcile, &pgconn.PgError{Code: "42501", Message: "permission denied for table quota_recommendation_sets"})
	ObserveQuotaFenceRejection(QuotaWriterReconcile, &pgconn.PgError{Code: "40001", Message: "quota used writer fence: unattested write"})
	ObserveQuotaFenceRejection(QuotaWriterReconcile, nil)
	assert.Equal(t, before, testutil.ToFloat64(rejections), "only quota-fence 42501 counts")
	ObserveQuotaFenceRejection(QuotaWriterReconcile, fmt.Errorf("quota write: %w",
		&pgconn.PgError{Code: "42501", Message: "quota used writer fence: unattested write to quota_recommendation_sets"}))
	assert.Equal(t, before+1, testutil.ToFloat64(rejections), "wrapped fence rejection remains observable")

	unknown := quotaRecommendationsWritten.WithLabelValues("namespace", "unknown")
	other := quotaRecommendationsWritten.WithLabelValues("namespace", "other")
	beforeUnknown, beforeOther := testutil.ToFloat64(unknown), testutil.ToFloat64(other)
	RecordQuotaRecommendations(QuotaGrainNamespace, 5, 2)
	RecordQuotaRecommendations(QuotaGrainNamespace, 0, 0)
	assert.Equal(t, beforeUnknown+2, testutil.ToFloat64(unknown))
	assert.Equal(t, beforeOther+3, testutil.ToFloat64(other))
}

func TestMetricsRegisteredWithDescriptionsAndHistogramBuckets(t *testing.T) {
	t.Parallel()

	// HistogramVec / Counter may not emit samples until touched at least once.
	DBQueryDuration.WithLabelValues("metric_test").Observe(0)
	RecommendationDuration.WithLabelValues("metric_test").Observe(0)
	PipelinePhaseDuration.WithLabelValues(PhaseDownload).Observe(0)
	PipelineTotalDuration.WithLabelValues("success").Observe(0)
	KafkaMessagesProcessed.Inc()
	KafkaDLQMessagesTotal.Inc()
	KafkaRetriesTotal.Inc()
	SetIngestGroupsInMemory(1)
	IncIngestFlushTotal()
	ObserveIngestFlush(time.Now())
	IncCSVRowsSkipped("metric_test", 1)
	IncDigestShrinkSkips("metric_test", 1)
	HCPNamespaceRowsTotal.Inc()
	HCPPinMissTotal.Inc()
	HCPAssociationTotal.WithLabelValues("associated").Add(1)
	HCPAdvisoriesTotal.WithLabelValues("do_not_add_workers_first").Inc()
	HCPCorrelatorRunsTotal.WithLabelValues("fired").Inc()
	HCPCorrelatorRunsTotal.WithLabelValues("silent").Inc()
	KafkaConsumerLag.WithLabelValues("test-topic", "0").Set(42)
	KafkaConsumerLagTotal.WithLabelValues("test-topic").Set(42)
	IncGPUTimeslicingBackfillCluster("succeeded")
	IncGPUTimeslicingBackfillCluster("failed")

	names := []string{
		"rosocp_db_query_duration_seconds",
		"rosocp_recommendation_duration_seconds",
		"rosocp_pipeline_phase_duration_seconds",
		"rosocp_pipeline_total_duration_seconds",
		"rosocp_kafka_messages_processed_total",
		"rosocp_kafka_dlq_messages_total",
		"rosocp_kafka_retries_total",
		"rosocp_ingest_groups_in_memory",
		"rosocp_ingest_flush_total",
		"rosocp_ingest_flush_duration_seconds",
		"rosocp_csv_rows_skipped_total",
		"rosocp_digest_shrink_skips_total",
		"rosocp_hcp_namespace_rows_total",
		"rosocp_hcp_pin_miss_total",
		"rosocp_hcp_association_total",
		"rosocp_hcp_correlation_advisories_total",
		"rosocp_hcp_correlator_runs_total",
		"rosocp_kafka_consumer_lag",
		"rosocp_kafka_consumer_lag_total",
		"rosocp_gpu_timeslicing_backfill_clusters_total",
	}

	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)

	index := make(map[string]*dto.MetricFamily, len(mfs))
	for _, mf := range mfs {
		index[mf.GetName()] = mf
	}

	for _, name := range names {
		mf, ok := index[name]
		require.Truef(t, ok, "expected metric %q to be registered", name)
		require.NotNil(t, mf.Help)
		require.NotEmpty(t, mf.GetHelp(), "metric %q help must be non-empty", name)

		switch mf.GetType() {
		case dto.MetricType_HISTOGRAM:
			require.NotEmpty(t, mf.GetMetric(), "metric %q must have at least one histogram metric", name)
			h := mf.GetMetric()[0].GetHistogram()
			require.NotNil(t, h)
			require.NotEmpty(t, h.GetBucket(), "metric %q histogram buckets must be configured", name)
		case dto.MetricType_COUNTER:
			require.NotEmpty(t, mf.GetMetric(), "metric %q must expose counter samples", name)
		case dto.MetricType_GAUGE:
			require.NotEmpty(t, mf.GetMetric(), "metric %q must expose gauge samples", name)
		default:
			t.Fatalf("unexpected metric type for %q: %v", name, mf.GetType())
		}
	}

	require.NotEmpty(t, prometheus.DefBuckets, "sanity: prometheus.DefBuckets must be non-empty")

	phaseMF := index["rosocp_pipeline_phase_duration_seconds"]
	gotPhaseBuckets := phaseMF.GetMetric()[0].GetHistogram().GetBucket()
	expectedBuckets := prometheus.ExponentialBuckets(0.01, 3, 12)
	require.Len(t, gotPhaseBuckets, len(expectedBuckets))
	for i, b := range expectedBuckets {
		require.NotNil(t, gotPhaseBuckets[i].UpperBound)
		assert.InEpsilon(t, b, gotPhaseBuckets[i].GetUpperBound(), 1e-9,
			"pipeline phase bucket %d upper_bound mismatch", i)
	}

	dbMF := index["rosocp_db_query_duration_seconds"]
	gotBuckets := dbMF.GetMetric()[0].GetHistogram().GetBucket()
	require.Len(t, gotBuckets, len(prometheus.DefBuckets))
	for i, b := range prometheus.DefBuckets {
		require.NotNil(t, gotBuckets[i].UpperBound)
		assert.InEpsilon(t, b, gotBuckets[i].GetUpperBound(), 1e-9,
			"bucket %d upper_bound mismatch", i)
	}
}

func TestMetricsPromautoRepeatedObserveDoesNotPanic(t *testing.T) {
	t.Parallel()

	const workers = 32
	const iters = 50

	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("unexpected panic: %v", r)
				}
			}()
			for i := 0; i < iters; i++ {
				DBQueryDuration.WithLabelValues("test_op").Observe(0.001)
				RecommendationDuration.WithLabelValues("container").Observe(0.002)
				KafkaMessagesProcessed.Inc()
			}
		}()
	}
	wg.Wait()
}

func TestObservePhaseRecordsHistogram(t *testing.T) {
	t.Parallel()

	const phase = PhaseParseDigest
	err := ObservePhase(phase, func() error {
		time.Sleep(2 * time.Millisecond)
		return nil
	})
	require.NoError(t, err)

	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)

	var found bool
	for _, mf := range mfs {
		if mf.GetName() != "rosocp_pipeline_phase_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "phase" && lp.GetValue() == phase {
					h := m.GetHistogram()
					require.NotNil(t, h)
					assert.Greater(t, h.GetSampleCount(), uint64(0))
					assert.Greater(t, h.GetSampleSum(), 0.0)
					found = true
				}
			}
		}
	}
	require.True(t, found, "expected histogram sample for phase %q", phase)
}

func TestObservePipelineTotalRecordsStatus(t *testing.T) {
	t.Parallel()

	ObservePipelineTotal("success", time.Now().Add(-10*time.Millisecond))
	ObservePipelineTotal("error", time.Now().Add(-5*time.Millisecond))

	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)

	statuses := map[string]bool{}
	for _, mf := range mfs {
		if mf.GetName() != "rosocp_pipeline_total_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "status" {
					statuses[lp.GetValue()] = true
				}
			}
		}
	}
	assert.True(t, statuses["success"])
	assert.True(t, statuses["error"])
}

// TestRecommendationDurationBucketsSpanObservedRange pins #896: the
// recommendation histogram's buckets must span the range its types actually
// occupy, so a quantile is computable for every type label. At filing the
// container phase ran ~15 s per observation (pre-tuning ~112 s) while
// prometheus.DefBuckets tops out at 10 s — every slow observation landed in
// +Inf and the histogram could not answer "how slow, and did it get
// faster?".
func TestRecommendationDurationBucketsSpanObservedRange(t *testing.T) {
	t.Parallel()

	RecommendationDuration.WithLabelValues("metric_test_span").Observe(15)
	RecommendationDuration.WithLabelValues("metric_test_span").Observe(112)

	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)

	for _, mf := range mfs {
		if mf.GetName() != "rosocp_recommendation_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			lbl := m.GetLabel()
			if len(lbl) != 1 || lbl[0].GetValue() != "metric_test_span" {
				continue
			}
			h := m.GetHistogram()
			require.NotNil(t, h)
			buckets := h.GetBucket()
			require.NotEmpty(t, buckets)
			lastFinite := buckets[len(buckets)-1]
			// #896: both the observed 15 s and the pre-tuning-era 112 s must
			// land in a finite bucket — +Inf receives nothing.
			assert.InDelta(t, lastFinite.GetCumulativeCount(), h.GetSampleCount(), 0,
				"observations at 15s/112s must land in finite buckets, not +Inf (#896)")
			assert.GreaterOrEqual(t, lastFinite.GetUpperBound(), 112.0,
				"the largest finite bucket must cover the pre-tuning-era ~112s mean (#896)")
		}
		return
	}
	t.Fatal("rosocp_recommendation_duration_seconds not found in gathered metrics")
}
