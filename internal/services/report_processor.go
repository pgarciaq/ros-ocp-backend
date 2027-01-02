package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/confluentinc/confluent-kafka-go/v2/kafka"
	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sirupsen/logrus"

	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/snapshot"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	kafka_internal "github.com/redhatinsights/ros-ocp-backend/internal/kafka"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	"github.com/redhatinsights/ros-ocp-backend/librobne/topology"
)

// coreFallbackOwner maps a payload type to the plugin whose compiled-in
// registration owns its legacy per-file fallback writer. Container, namespace,
// SLO, apitax, nodepool and HCP-capacity are deliberately absent: they are
// either always compiled in or have no build-set plugin gate. The HCP
// capacity fallback in particular stays unconditional (#1240 ruling 3).
func coreFallbackOwner(csvType types.PayloadType) string {
	switch csvType {
	case types.PayloadTypeStorage:
		return "pvc"
	case types.PayloadTypeSnapshot:
		return "snapshot"
	case types.PayloadTypeClusterQuota:
		return "cluster-quota"
	case types.PayloadTypeVM, types.PayloadTypeVMGPU, types.PayloadTypeVMPVC:
		return "vm"
	default:
		return ""
	}
}

// compiledOutCoreFallback reports the owning plugin when a per-file fallback
// must be suppressed because its plugin is physically absent from this build.
// It consults CompiledIn, never EnabledFor: env-disabling a plugin in a full
// build must leave the legacy fallback byte-identical.
func compiledOutCoreFallback(csvType types.PayloadType) (string, bool) {
	owner := coreFallbackOwner(csvType)
	return owner, owner != "" && !plugin.CompiledIn(owner)
}

// ingestCSVFromURL downloads a report payload and runs native plugin ingest or a fallback handler.
func ingestCSVFromURL(
	ctx context.Context,
	fileURL, orgID, clusterUUID, csvType string,
	fallback func(context.Context, *pgxpool.Pool, io.Reader, string, string) error,
) error {
	// Defense in depth for callers that reach a legacy fallback directly:
	// processNativeFile applies the same compiled-presence gate before it
	// starts per-file I/O. Keep the writer itself safe as well, so a future
	// call path cannot resurrect a compiled-out domain.
	if owner, skip := compiledOutCoreFallback(types.PayloadType(csvType)); skip {
		logging.ForOrg(orgID, clusterUUID).Warnf(
			"skipping %s fallback: %s plugin is not compiled into this build", csvType, owner)
		return nil
	}

	var body io.ReadCloser
	if err := metrics.ObservePhase(metrics.PhaseDownload, func() error {
		var err error
		body, err = utils.ReadCSVBodyFromUrl(fileURL)
		return err
	}); err != nil {
		csvFetchError.Inc()
		return fmt.Errorf("fetch %s CSV: %w", csvType, err)
	}
	defer func() { _ = body.Close() }()

	pool := db.GetPool()
	return metrics.ObservePhase(metrics.PhaseParseDigest, func() error {
		handled, err := nativeCSVIngestViaPlugins(ctx, pool, body, orgID, clusterUUID, csvType)
		if err != nil {
			return err
		}
		if !handled && fallback != nil {
			return fallback(ctx, pool, body, orgID, clusterUUID)
		}
		return nil
	})
}

// nativeCSVIngestViaPlugins delegates to [plugin.DispatchCSV] which finds the
// enabled CSVIngestor for csvType, runs IngestCSV, then fires matching IngestHooks.
// Returns handled=false when no ingestor claimed csvType (caller should use the
// legacy fallback path).
func nativeCSVIngestViaPlugins(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID, csvType string) (handled bool, err error) {
	handled, _, hookErrs, err := plugin.DispatchCSV(ctx, pool, r, orgID, clusterUUID, csvType)
	if err != nil {
		auxErrs, ok := auxiliaryIngestHookErrors(err)
		if !ok {
			return handled, err
		}
		applyIngestHookFailures(ctx, pool, orgID, clusterUUID, "auxiliary digest domain", auxErrs, handled)
		return handled, nil
	}
	applyIngestHookFailures(ctx, pool, orgID, clusterUUID, "IngestHook", hookErrs, handled)
	return handled, nil
}

// auxiliaryIngestHookErrors re-shapes a post-commit auxiliary digest failure
// (#1009) into the ADR-0102 non-fatal form. The container digests are already
// committed, so a GPU/node flush failure is a degraded auxiliary domain — not
// a failed ingest — and takes the same path as an IngestHook failure: logged,
// counted under ros_ocp_plugin_hook_errors_total{plugin=<domain>}, and
// surfaced as the cluster's ingest_hooks_failed flag.
//
// Returns ok=false for every other error, which stays fatal.
func auxiliaryIngestHookErrors(err error) ([]plugin.HookError, bool) {
	var aux *ingestion.AuxiliaryError
	if !errors.As(err, &aux) {
		return nil, false
	}
	out := make([]plugin.HookError, 0, len(aux.Failures))
	for _, failure := range aux.Failures {
		out = append(out, plugin.HookError{HookName: failure.Domain, Err: failure.Err})
	}
	return out, true
}

// auxiliaryFatalCause returns the fatal cause carried alongside an
// *AuxiliaryError, or nil when the error is purely auxiliary (#1171). A
// non-nil cause keeps its own transient/permanent classification: the
// auxiliary domains are still recorded, but the file still fails.
func auxiliaryFatalCause(err error) error {
	var aux *ingestion.AuxiliaryError
	if errors.As(err, &aux) {
		return aux.Fatal
	}
	return nil
}

// applyIngestHookFailures records non-fatal auxiliary failures and keeps the
// per-cluster degradation flag in step with them. `kind` labels the log line:
// "IngestHook" for real hooks, "auxiliary digest domain" for post-commit
// digest flushes that took the same non-fatal path (#1009).
func applyIngestHookFailures(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, kind string, hookErrs []plugin.HookError, handled bool) {
	log := logging.GetLogger()
	for _, he := range hookErrs {
		log.Warnf("%s %s failed (non-fatal): org=%s cluster=%s %v", kind, he.HookName, orgID, clusterUUID, he.Err)
		PluginHookErrors.WithLabelValues(he.HookName, "after_ingest").Inc()
	}
	if len(hookErrs) > 0 {
		if setErr := engine.SetClusterIngestHooksFailed(ctx, pool, orgID, clusterUUID, true); setErr != nil {
			log.Warnf("unable to mark ingest_hooks_failed: %v", setErr)
		}
	} else if handled {
		if setErr := engine.SetClusterIngestHooksFailed(ctx, pool, orgID, clusterUUID, false); setErr != nil {
			log.Warnf("unable to clear ingest_hooks_failed: %v", setErr)
		}
	}
}

// processContainerDigestFallback mirrors container CSV ingestion when no CSVIngestor handles "container":
// parse digests, then upsert GPU/node digest tables only for plugins enabled in ROS_ENABLED_PLUGINS / defaults.
// Auxiliary failures after the container digests commit follow the same
// non-fatal path as the plugin dispatch (#1009).
func processContainerDigestFallback(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
	coverage, err := ingestion.ParseAndDigestCSV(ctx, pool, r, orgID, clusterUUID, ingestion.ParseDigestOptions{
		EnableGPU:  plugin.EnabledFor("gpu"),
		EnableNode: plugin.EnabledFor("node"),
	})
	if err == nil {
		// #1183 (DATA-06): this fallback is the second way a container CSV
		// lands, and skipping the dispatch left every coverage observer blind
		// on it — the HCP pin-miss tripwire read zero for exactly the ingest
		// it exists to watch. Same dispatch as the batch path (#1083), with
		// the real per-file coverage; hook failures stay non-fatal (ADR-0102).
		hookErrs := plugin.RunIngestHooks(ctx, pool, string(types.PayloadTypeContainer),
			plugin.IngestResult{Coverage: coverage}, orgID, clusterUUID)
		applyIngestHookFailures(ctx, pool, orgID, clusterUUID, "IngestHook", hookErrs, true)
		return nil
	}
	auxErrs, ok := auxiliaryIngestHookErrors(err)
	if !ok {
		return err
	}
	applyIngestHookFailures(ctx, pool, orgID, clusterUUID, "auxiliary digest domain", auxErrs, true)
	return nil
}

// reportTopologyFacts extracts manifest topology facts from an enriched
// Kafka message (#580). Present means any field set: an all-empty topology
// object is meaningless, so absence and emptiness degrade identically.
func reportTopologyFacts(msg types.KafkaMsg) (topology.TopologyFacts, bool) {
	facts := msg.Metadata.Topology
	if facts.ControlPlaneTopology == "" && facts.HostedClusterCount == 0 &&
		len(facts.HostedControlPlaneNamespaces) == 0 && !facts.ManagedByHypershift {
		return topology.TopologyFacts{}, false
	}
	return facts, true
}

// persistTopologyFacts writes manifest topology facts to the clusters row
// from an enriched message: the W0 classification (#580/#407) and, when the
// facts carry one, the W1.1 hosted-control-plane namespace list (#590).
// Best-effort with warn-and-continue — unreadable state degrades to
// unknown/empty downstream, never fails the run. pool must be non-nil
// (callers guard with db.GetPool()).
//
// The clusters row is owned by source-sync, which may not have run yet for
// a new cluster; without a row both UPDATEs below would silently no-op and
// the cycle's deferred recommendations would run generic (#612). So facts
// presence also bootstraps the row first (idempotent, same keys
// source-sync uses). Facts-less messages persist nothing and create
// nothing.
func persistTopologyFacts(ctx context.Context, pool *pgxpool.Pool, kafkaMsg types.KafkaMsg) {
	facts, ok := reportTopologyFacts(kafkaMsg)
	if !ok {
		return
	}
	if err := pgrec.EnsureIngestClusterRow(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Source_id, kafkaMsg.Metadata.Cluster_uuid, kafkaMsg.Metadata.Cluster_alias, time.Now().UTC()); err != nil {
		logging.GetLogger().Errorf("unable to ensure clusters row, topology persist may no-op: %v", err)
	}
	topo := topology.Classify(facts)
	if err := pgrec.UpdateClusterTopology(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Source_id, kafkaMsg.Metadata.Cluster_uuid, topo); err != nil {
		logging.GetLogger().Errorf("unable to persist cluster topology: %v", err)
	}
	if err := pgrec.UpdateHCPNamespaces(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Source_id, kafkaMsg.Metadata.Cluster_uuid, facts.HostedControlPlaneNamespaces); err != nil {
		logging.GetLogger().Errorf("unable to persist hcp namespaces: %v", err)
	}
	// W1.2 snapshot persistence (#632): report-scoped mapping by manifest
	// identity. Best-effort like the row above: persistence failures degrade
	// to unassociated recommendations, never fail the run.
	if len(facts.HCPSnapshot) > 0 {
		manifestID := manifestIDFromMsg(kafkaMsg)
		if err := pgrec.UpsertHCPSnapshots(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, manifestID, facts.HCPSnapshot); err != nil {
			logging.GetLogger().Errorf("unable to persist hcp snapshot: %v", err)
		}
	}
}

// ProcessReport handles one ROS upload event. It adapts kafka.MessageHandler's
// concrete consumer to the committer interface the settlement path needs; a nil
// consumer stays nil so no interface wrapping a nil pointer reaches CommitMessage.
func ProcessReport(ctx context.Context, msg *kafka.Message, consumer *kafka.Consumer) {
	var committer kafkaCommitter
	if consumer != nil {
		committer = consumer
	}
	processReport(ctx, msg, committer, kafkaProducerForRetry())
}

func processReport(ctx context.Context, msg *kafka.Message, committer kafkaCommitter, producer kafkaMessageProducer) {
	log := logging.GetLogger()
	validate := validator.New()

	pipelineStart := time.Now()
	pipelineSucceeded := false
	defer func() {
		status := "error"
		if pipelineSucceeded {
			status = "success"
		}
		metrics.ObservePipelineTotal(status, pipelineStart)
	}()

	commitOnPermanentFailure := func(reason string) {
		logPoisonMessage(log, msg, reason, nil)
		if committer != nil {
			if err := kafka_internal.CommitMessage(committer, msg); err != nil {
				log.Errorf("unable to commit poison message: %v", err)
			}
		}
	}

	var kafkaMsg types.KafkaMsg
	if !json.Valid([]byte(msg.Value)) {
		log.Errorf("Received message on kafka topic is not valid JSON (len=%d, partition=%s)", len(msg.Value), msg.TopicPartition)
		commitOnPermanentFailure("invalid JSON")
		return
	}
	if err := json.Unmarshal(msg.Value, &kafkaMsg); err != nil {
		log.Errorf("Unable to decode kafka message (len=%d, partition=%s): %v", len(msg.Value), msg.TopicPartition, err)
		commitOnPermanentFailure("unmarshal failed")
		return
	}
	if err := validate.Struct(kafkaMsg); err != nil {
		log.Errorf("Invalid kafka message: %s", err)
		commitOnPermanentFailure("validation failed")
		return
	}
	// W0 topology on the processor path (#580, #590): persist manifest facts
	// (classification + hosted-control-plane namespace list) when masu
	// enriches the message. Best-effort with warn-and-continue: unreadable
	// facts degrade to unknown/empty downstream, never fail the run.
	if pool := db.GetPool(); pool != nil {
		persistTopologyFacts(ctx, pool, kafkaMsg)
	}
	log = logging.Set_request_details(kafkaMsg)

	var kafkaTransientErr error
	var reportProcessingFailed bool
	recordKafkaTransient := func(err error) {
		if err != nil && isTransientKafkaProcessingError(err) {
			kafkaTransientErr = err
		}
	}
	if err := ctx.Err(); err != nil {
		log.Warnf("ProcessReport interrupted during shutdown: %v", err)
		recordKafkaTransient(err)
		return
	}

	// Create RHAccount and Cluster once before the file loop so both native
	// and legacy paths have valid rows for JOINs in the API read path.
	rhAccount := model.RHAccount{
		Account: kafkaMsg.Metadata.Account,
		OrgId:   kafkaMsg.Metadata.Org_id,
	}
	if err := rhAccount.CreateRHAccount(); err != nil {
		log.Errorf("unable to get or add record to rh_accounts table: %v. Error: %v", rhAccount, err)
		recordKafkaTransient(err)
		return
	}

	cluster := model.Cluster{
		TenantID:       rhAccount.ID,
		OrgID:          kafkaMsg.Metadata.Org_id,
		SourceId:       kafkaMsg.Metadata.Source_id,
		ClusterUUID:    kafkaMsg.Metadata.Cluster_uuid,
		ClusterAlias:   kafkaMsg.Metadata.Cluster_alias,
		LastReportedAt: time.Now().UTC(),
	}
	if err := cluster.CreateCluster(); err != nil {
		log.Errorf("unable to get or add record to clusters table: %v. Error: %v", cluster, err)
		recordKafkaTransient(err)
		return
	}
	clustercache.InvalidateOrg(kafkaMsg.Metadata.Org_id)

	pool := db.GetPool()
	manifestID := resolveManifestID(&kafkaMsg, log)
	if err := ensureManifestExpectations(ctx, pool, kafkaMsg); err != nil {
		log.Errorf("unable to register expected manifest files: %v", err)
		recordKafkaTransient(err)
		return
	}

	// Parallel file download+ingest bounded by ManifestDownloadWorkers.
	// Transient errors cancel remaining goroutines; permanent errors are recorded per-file.
	fileTransientErr, filePermanentFailed := parallelIngestFiles(ctx, pool, log, kafkaMsg, manifestID)
	if fileTransientErr != nil {
		recordKafkaTransient(fileTransientErr)
	}
	if filePermanentFailed {
		reportProcessingFailed = true
	}

	if recErr := scheduleManifestRecommendations(ctx, pool, kafkaMsg); recErr != nil {
		log.Errorf("deferred manifest recommendations failed: %v", recErr)
		if isTransientKafkaProcessingError(recErr) {
			recordKafkaTransient(recErr)
		}
	}

	appCfg := config.GetConfig()
	if settleKafkaMessage(log, appCfg, msg, committer, producer, kafkaTransientErr, reportProcessingFailed) {
		pipelineSucceeded = true
	}
}

// settleKafkaMessage is the handler tail: it decides how the consumed offset is
// settled once the pipeline has run.
//
// Manual commit (KAFKA_AUTO_COMMIT=false, the product default) owns the outcome:
// transient failures are handed to the retry/DLQ ladder and only completed work
// is committed. Auto-commit leaves the outcome to librdkafka, which stores an
// offset when the message is polled and commits it ~5s later regardless of
// processing (#893) — so that mode can neither retry nor dead-letter, and the
// pipeline's own error is the only record.
//
// Returns whether the message counts as successfully processed.
func settleKafkaMessage(
	log *logrus.Entry,
	cfg *config.Config,
	msg *kafka.Message,
	committer kafkaCommitter,
	producer kafkaMessageProducer,
	kafkaTransientErr error,
	reportProcessingFailed bool,
) bool {
	if committer != nil && !cfg.KafkaAutoCommit {
		if kafkaTransientErr != nil {
			handleKafkaTransientError(committer, producer, msg, kafkaTransientErr)
			return false
		}
		if err := kafka_internal.CommitMessage(committer, msg); err != nil {
			log.Errorf("kafka: unable to commit offset after successful processing (%s): %v", msg.TopicPartition, err)
			return false
		}
		metrics.KafkaMessagesProcessed.Inc()
		return true
	}
	if cfg.KafkaAutoCommit && kafkaTransientErr == nil && !reportProcessingFailed {
		metrics.KafkaMessagesProcessed.Inc()
		return true
	}
	return false
}

// processContainerCSVNative runs ingest and recommendations (used by unit tests).
func processContainerCSVNative(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := processContainerCSVIngest(ctx, fileURL, kafkaMsg); err != nil {
		return err
	}
	return runContainerRecommendations(ctx, kafkaMsg)
}

// processContainerCSVIngest downloads a container CSV and upserts daily digests.
func processContainerCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, "container", func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return processContainerDigestFallback(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		log.Errorf("native engine: digest processing failed: %v", err)
		ingestionErrors.WithLabelValues("digest").Inc()
		return fmt.Errorf("digest processing: %w", err)
	}
	return nil
}

// runContainerRecommendations computes and persists container recommendations for a cluster.
func runContainerRecommendations(ctx context.Context, kafkaMsg types.KafkaMsg) error {
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	pool := db.GetPool()

	now := time.Now().UTC()
	appCfg := config.GetConfig()
	start := now.AddDate(0, 0, -appCfg.MaxLookbackDays)
	oomCfg := engine.OOMBumpParams()

	var costData *costdata.ClusterCostData
	if appCfg.SavingsEstimatesEnabled {
		costProvider := getCostDataProvider(appCfg)
		var costErr error
		costData, costErr = costProvider.GetEffectiveRates(ctx, orgID, clusterUUID, start, now)
		if costErr != nil {
			log.Warnf("native engine: cost data fetch failed (NotifNoCostData applied via ApplySavingsEstimates): %v", costErr)
			costData = nil
		}
		// #942: derive the Tier-B GPU rate from the same window the spend
		// covers, so GPU savings survive without a configured rate. No-op
		// without GPU spend or inventory; never overrides the configured rate.
		if err := engine.EnsureTierBGPURate(ctx, pool, orgID, clusterUUID, start, now, costData); err != nil {
			log.Warnf("native engine: tier-b gpu rate derivation failed (gpu savings may be unpriced): %v", err)
		}
	}
	card := costdata.ClusterCostDataToRateCard(costData)

	oldRecs, err := engine.ReadClusterOldRecommendationsByEngine(ctx, pool, orgID, clusterUUID)
	if err != nil {
		log.Errorf("native engine: reading old recommendations failed: %v", err)
		oldRecs = nil
	}

	engine.EnsureRecommendationPartitionsAtStartup(ctx, pool)

	batchState := &engine.ContainerRecBatchState{}
	totalWritten := 0
	strictAnalytics := appCfg.IngestStrictAnalytics

	cycleStart := time.Now().UTC()
	tRec := cycleStart
	err = engine.RecommendWorkloadsStreaming(ctx, pool, orgID, clusterUUID, start, now, oomCfg, func(batch []engine.ContainerRec) error {
		var n int
		writeErr := metrics.ObservePhase(metrics.PhaseWriteRecommendations, func() error {
			var batchErr error
			n, batchErr = engine.WriteContainerRecBatch(
				ctx, pool, log, batch, oldRecs, card, orgID, clusterUUID, strictAnalytics, batchState,
				func() { ingestionErrors.WithLabelValues("write").Inc() },
				engine.HoursInMonth(now.Year(), now.Month()),
			)
			return batchErr
		})
		if writeErr != nil {
			return writeErr
		}
		totalWritten += n
		return nil
	})
	metrics.ObservePipelinePhase(metrics.PhaseRecommend, tRec)
	metrics.ObserveRecommendation("container", tRec)

	if err != nil {
		log.Errorf("native engine: recommendation failed: %v", err)
		ingestionErrors.WithLabelValues("recommend").Inc()
		return fmt.Errorf("recommend workloads: %w", err)
	}

	if totalWritten == 0 {
		log.Info("native engine: no recommendations produced")
		return nil
	}
	metrics.IncRecommendationsWritten("container", totalWritten)
	log.Infof("native engine: wrote %d recommendations", totalWritten)

	markedStale, staleErr := engine.MarkUnreportedContainersStale(ctx, pool, orgID, clusterUUID, cycleStart)
	if staleErr != nil {
		log.Warnf("native engine: marking unreported containers stale failed: %v", staleErr)
	} else if markedStale > 0 {
		log.Infof("native engine: marked %d unreported container recommendations stale", markedStale)
	}

	// HCP association marking (#632, option B): post-write pass, warn-and-continue.
	if hcAssoc, hcCleared, hcErr := engine.MarkHCPAssociationsForRun(ctx, pool, orgID, clusterUUID); hcErr != nil {
		log.Warnf("native engine: HCP association marking failed: %v", hcErr)
	} else if hcAssoc+hcCleared > 0 {
		log.Infof("native engine: HCP associations: %d associated, %d cleared", hcAssoc, hcCleared)
	}

	if refreshErr := metrics.ObservePhase(metrics.PhaseMetadataRefresh, func() error {
		return engine.RefreshOrgMetadata(ctx, pool, orgID)
	}); refreshErr != nil {
		log.Errorf("native engine: org metadata refresh failed: %v", refreshErr)
		return fmt.Errorf("refresh org metadata: %w", refreshErr)
	}

	if oldRecs == nil {
		log.Warn("native engine: skipping quality metrics (old recs unavailable)")
		batchState.Degraded = true
	}

	if batchState.Degraded {
		log.WithFields(map[string]interface{}{
			"org_id": orgID, "cluster_uuid": clusterUUID, "strict_analytics": strictAnalytics,
		}).Warn("native engine: analytics pipeline incomplete (history and/or quality) — container recommendations were written")
		if markErr := engine.SetClusterAnalyticsIncomplete(ctx, pool, orgID, clusterUUID, true); markErr != nil {
			log.Warnf("native engine: failed to mark cluster analytics incomplete: %v", markErr)
		}
	} else if totalWritten > 0 {
		if markErr := engine.SetClusterAnalyticsIncomplete(ctx, pool, orgID, clusterUUID, false); markErr != nil {
			log.Warnf("native engine: failed to clear cluster analytics incomplete flag: %v", markErr)
		}
	}

	tPost := time.Now()
	eg, egCtx := errgroup.WithContext(ctx)

	if plugin.EnabledFor("gpu") {
		eg.Go(func() error {
			tGPU := time.Now()
			if err := engine.MarkContainersWithGPU(egCtx, pool, orgID, clusterUUID); err != nil {
				log.Warnf("native engine: marking GPU containers failed: %v", err)
			}
			gpuTerms, termErr := engine.LoadTermConfigCached(egCtx, pool, orgID, "gpu")
			if termErr != nil {
				log.Warnf("native engine: load term config for GPU classification failed: %v", termErr)
				gpuTerms = engine.DefaultTermsForPlugin("gpu")
			}
			if err := engine.StoreGPUClassifications(egCtx, pool, orgID, clusterUUID, gpuTerms, costData); err != nil {
				log.Warnf("native engine: storing GPU classifications failed: %v", err)
			}
			if err := engine.ComputeAndPersistNodeGPUTimeSlicingRecs(egCtx, pool, orgID, clusterUUID, gpuTerms, costData); err != nil {
				log.Warnf("native engine: persist node GPU time-slicing failed: %v", err)
			}
			if err := engine.PersistGPUMIGRecommendationSets(egCtx, pool, orgID, clusterUUID, gpuTerms, costData); err != nil {
				log.Warnf("native engine: persist GPU MIG recommendation sets failed: %v", err)
			}
			metrics.ObserveRecommendation("gpu", tGPU)
			return nil
		})
	}

	eg.Go(func() error {
		return runNodeRecommendations(egCtx, pool, orgID, clusterUUID, start, now, costData)
	})

	if err := eg.Wait(); err != nil {
		log.Warnf("native engine: post-container recommendations incomplete: %v", err)
		return fmt.Errorf("post-container recommendations: %w", err)
	}

	if plugin.EnabledFor("quota") {
		if quotaErr := engine.RunQuotaRecommendations(ctx, pool, orgID, clusterUUID); quotaErr != nil {
			log.Warnf("native engine: quota recommendations failed: %v", quotaErr)
			PluginHookErrors.WithLabelValues("quota", "after_container_recs").Inc()
		}
	}
	if plugin.EnabledFor("cluster-quota") {
		if crqErr := engine.RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID); crqErr != nil {
			log.Warnf("native engine: cluster-quota recommendations failed: %v", crqErr)
			PluginHookErrors.WithLabelValues("cluster-quota", "after_container_recs").Inc()
		}
	}
	metrics.ObservePipelinePhase(metrics.PhasePostProcess, tPost)
	return nil
}

// runNodeRecommendations queries daily_node_digests for the cluster, computes
// Tier 1 node utilization signals, and persists the results.
func runNodeRecommendations(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, start, end time.Time, costData *costdata.ClusterCostData) error {
	// Generation gate (#591): disabled plugin writes nothing. First line,
	// before any DB use, so the disabled path is DB-free by construction.
	if !plugin.EnabledFor("node") {
		return nil
	}
	t0 := time.Now()
	defer func() {
		metrics.ObservePipelinePhase(metrics.PhaseRecommend, t0)
		metrics.ObserveRecommendation("node", t0)
	}()

	log := logging.ForOrg(orgID, clusterUUID)

	digests, err := engine.QueryNodeDigests(ctx, pool, orgID, clusterUUID, start, end)
	if err != nil {
		log.Warnf("node recs: query digests failed: %v", err)
		return fmt.Errorf("query node digests: %w", err)
	}
	if len(digests) == 0 {
		log.Info("node recs: no node digests")
		return nil
	}

	terms, err := engine.LoadTermConfigCached(ctx, pool, orgID, "node")
	if err != nil {
		log.Errorf("node recs: load term config failed, using defaults: %v", err)
		terms = engine.DefaultTermsForPlugin("node")
	}

	nodeSettings, err := engine.ResolveNodeThresholdSettings(ctx, pool, orgID)
	if err != nil {
		log.Warnf("node recs: load threshold settings failed, using defaults: %v", err)
		nodeSettings = engine.DefaultNodeThresholdSettings()
	}

	cfg := engine.NodeRecConfigFromThresholds(nodeSettings)
	recs := engine.RecommendNodes(digests, cfg, nodeSettings, terms, engine.ClusterTopologyForRun(ctx, pool, orgID, clusterUUID))
	if len(recs) == 0 {
		log.Info("node recs: no recommendations produced")
		return nil
	}

	now := time.Now().UTC()
	engine.ApplyNodeSavings(recs, costData, engine.HoursInMonth(now.Year(), now.Month()))

	validTerms := make([]string, len(terms))
	for i, tc := range terms {
		validTerms[i] = tc.Name
	}
	if err := metrics.ObservePhase(metrics.PhaseWriteRecommendations, func() error {
		return engine.PersistNodeRecommendations(ctx, pool, orgID, clusterUUID, recs, validTerms)
	}); err != nil {
		log.Errorf("node recs: persist failed: %v", err)
		return fmt.Errorf("persist node recommendations: %w", err)
	}
	metrics.IncRecommendationsWritten("node", len(recs))
	return nil
}

func processNamespaceCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, "namespace", func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessNamespaceCSVToDigests(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		log.Errorf("native namespace engine: digest processing failed: %v", err)
		return fmt.Errorf("namespace digest processing: %w", err)
	}
	return nil
}

func runNamespaceRecommendations(ctx context.Context, kafkaMsg types.KafkaMsg) error {
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	pool := db.GetPool()

	now := time.Now().UTC()
	nsCfg := config.GetConfig()
	start := now.AddDate(0, 0, -nsCfg.MaxLookbackDays)
	tNs := time.Now()
	results, err := engine.RecommendAllNamespaces(ctx, pool, orgID, clusterUUID, start, now)
	metrics.ObservePipelinePhase(metrics.PhaseRecommend, tNs)
	metrics.ObserveRecommendation("namespace", tNs)
	if err != nil {
		log.Errorf("native namespace engine: recommendation failed: %v", err)
		return fmt.Errorf("recommend namespaces: %w", err)
	}

	if len(results) == 0 {
		log.Info("native namespace engine: no recommendations produced")
		return nil
	}

	if nsCfg.SavingsEstimatesEnabled {
		costProvider := getCostDataProvider(nsCfg)
		costData, costErr := costProvider.GetEffectiveRates(ctx, orgID, clusterUUID, start, now)
		if costErr != nil {
			log.Warnf("native namespace engine: cost data fetch failed (NotifNoCostData applied): %v", costErr)
			costData = nil
		}
		nsNow := time.Now().UTC()
		engine.ApplyNamespaceSavingsEstimates(results, costData, engine.HoursInMonth(nsNow.Year(), nsNow.Month()))
	}

	if err := metrics.ObservePhase(metrics.PhaseWriteRecommendations, func() error {
		return engine.WriteNamespaceRecommendations(ctx, pool, results)
	}); err != nil {
		log.Errorf("native namespace engine: writing recommendations failed: %v", err)
		return fmt.Errorf("write namespace recommendations: %w", err)
	}

	tPost := time.Now()
	if err := engine.AggregateNamespaceIdleState(ctx, pool, orgID, clusterUUID); err != nil {
		log.Errorf("native namespace engine: idle state aggregation failed: %v", err)
		return fmt.Errorf("aggregate namespace idle state: %w", err)
	}
	metrics.IncRecommendationsWritten("namespace", len(results))
	log.Infof("native namespace engine: wrote %d all-hours recommendations", len(results))

	namespaceAnalyticsDegraded, histErr := engine.WriteNamespaceRecommendationHistories(
		ctx, pool, results, isTransientKafkaProcessingError,
	)
	if histErr != nil {
		log.Errorf("native namespace engine: writing history failed: %v", histErr)
		return fmt.Errorf("write namespace history: %w", histErr)
	}
	if namespaceAnalyticsDegraded {
		log.Warn("native namespace engine: analytics pipeline incomplete (history) — namespace recommendations were written")
	}

	if err := model.RefreshOrgNamespaceKeys(ctx, pool, orgID); err != nil {
		log.Errorf("native namespace engine: refresh org namespace keys failed: %v", err)
		return fmt.Errorf("refresh org namespace keys: %w", err)
	}

	if plugin.EnabledFor("quota") {
		if quotaErr := engine.RunQuotaRecommendations(ctx, pool, orgID, clusterUUID); quotaErr != nil {
			log.Warnf("native namespace engine: quota recommendations failed: %v", quotaErr)
			PluginHookErrors.WithLabelValues("quota", "after_namespace_ingest").Inc()
		}
	}
	metrics.ObservePipelinePhase(metrics.PhasePostProcess, tPost)
	return nil
}

func processClusterQuotaCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeClusterQuota), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessClusterQuotaCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		log.Errorf("native cluster-quota engine: ingest failed: %v", err)
		return fmt.Errorf("cluster-quota ingest: %w", err)
	}
	return nil
}

func processClusterInstanceTypesIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	var body io.ReadCloser
	if err := metrics.ObservePhase(metrics.PhaseDownload, func() error {
		var err error
		body, err = utils.ReadCSVBodyFromUrl(fileURL)
		return err
	}); err != nil {
		csvFetchError.Inc()
		log.Errorf("native VM engine: unable to fetch cluster instance types JSON: %v", err)
		return fmt.Errorf("fetch cluster instance types JSON: %w", err)
	}
	defer func() { _ = body.Close() }()

	pool := db.GetPool()
	if err := metrics.ObservePhase(metrics.PhaseParseDigest, func() error {
		return vm.IngestClusterInstanceTypesFromReader(ctx, pool, body, orgID, clusterUUID)
	}); err != nil {
		log.Errorf("native VM engine: cluster instance types ingest failed: %v", err)
		return fmt.Errorf("cluster instance types ingest: %w", err)
	}
	log.Info("native VM engine: cluster instance types ingested")
	return nil
}

func processVMCsvIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg, csvType types.PayloadType) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(csvType), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessVMCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		log.Errorf("native VM engine: ingest failed: %v", err)
		return fmt.Errorf("VM ingest: %w", err)
	}
	return nil
}

func processStorageCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeStorage), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessStorageCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		log.Errorf("native storage engine: digest processing failed: %v", err)
		return fmt.Errorf("storage digest processing: %w", err)
	}
	return nil
}

func runStorageRecommendations(ctx context.Context, kafkaMsg types.KafkaMsg) error {
	// Generation gate (#591): see runNodeRecommendations.
	if !plugin.EnabledFor("pvc") {
		return nil
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	pool := db.GetPool()

	terms, err := engine.LoadTermConfigCached(ctx, pool, orgID, "pvc")
	if err != nil {
		log.Errorf("native storage engine: load term config failed, using defaults: %v", err)
		terms = engine.DefaultTermsForPlugin("pvc")
	}

	// Read old PVC recommendations before overwriting (for quality metrics).
	oldPVCRecs, oldErr := engine.ReadClusterOldPVCRecommendations(ctx, pool, orgID, clusterUUID)
	if oldErr != nil {
		log.Warnf("native storage engine: reading old PVC recommendations failed: %v", oldErr)
	}

	tPVC := time.Now()
	results, err := engine.RecommendPVCs(ctx, pool, orgID, clusterUUID, terms)
	metrics.ObservePipelinePhase(metrics.PhaseRecommend, tPVC)
	metrics.ObserveRecommendation("pvc", tPVC)
	if err != nil {
		log.Errorf("native storage engine: PVC recommendation failed: %v", err)
		return fmt.Errorf("recommend PVCs: %w", err)
	}

	if len(results) == 0 {
		log.Info("native storage engine: no PVC recommendations")
		return nil
	}

	appCfg := config.GetConfig()
	var costData *costdata.ClusterCostData
	if appCfg.SavingsEstimatesEnabled {
		now := time.Now().UTC()
		start := now.AddDate(0, 0, -appCfg.MaxLookbackDays)
		costProvider := getCostDataProvider(appCfg)
		var costErr error
		costData, costErr = costProvider.GetEffectiveRates(ctx, orgID, clusterUUID, start, now)
		if costErr != nil {
			log.Warnf("native storage engine: cost data fetch failed (NotifNoCostData applied via ApplyPVCSavings): %v", costErr)
			costData = nil
		}
	}
	engine.ApplyPVCSavings(results, costData)

	validTerms := make([]string, len(terms))
	for i, tc := range terms {
		validTerms[i] = tc.Name
	}
	if err := metrics.ObservePhase(metrics.PhaseWriteRecommendations, func() error {
		return engine.WritePVCRecommendations(ctx, pool, results, validTerms)
	}); err != nil {
		log.Errorf("native storage engine: writing PVC recommendations failed: %v", err)
		return fmt.Errorf("write PVC recommendations: %w", err)
	}
	metrics.IncRecommendationsWritten("pvc", len(results))
	log.Infof("native storage engine: wrote %d PVC recommendations", len(results))

	// Write PVC quality metrics.
	if oldPVCRecs != nil {
		qualityRows := engine.BuildPVCQualityRows(results, oldPVCRecs, nil)
		if qualErr := engine.WritePVCQuality(ctx, pool, qualityRows); qualErr != nil {
			log.Warnf("native storage engine: writing PVC quality metrics failed: %v", qualErr)
		}
	}

	return nil
}

func processSnapshotCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeSnapshot), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessSnapshotCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		log.Errorf("native snapshot engine: ingestion failed: %v", err)
		return fmt.Errorf("snapshot ingestion: %w", err)
	}
	return nil
}

// processSLOCSVIngest downloads an SLO bucket CSV and upserts rollups (#644).
// Load-bearing: never permanently fails — errors are returned to the caller,
// which marks Done (not Failed) so a poisoned SLO file cannot gate container
// recommendations via manifest completeness.
func processSLOCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeSLO), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessSLOCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		return fmt.Errorf("slo ingestion: %w", err)
	}
	return nil
}

// processAPITaxCSVIngest downloads a webhook rollup CSV and upserts rows
// (thin W5, #393). Same load-bearing contract as SLO: never permanently
// fails — the caller marks Done so a poisoned file cannot gate container
// recommendations via manifest completeness.
func processAPITaxCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeAPITax), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessAPITaxCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		return fmt.Errorf("apitax ingestion: %w", err)
	}
	return nil
}

// processNodepoolCSVIngest downloads a NodePool snapshot CSV and upserts
// rows (#673, Child A of #660). Same load-bearing contract as SLO/apitax:
// never permanently fails — the caller marks Done so a poisoned file
// cannot gate container recommendations via manifest completeness.
func processNodepoolCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeNodepool), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessNodepoolCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		return fmt.Errorf("nodepool ingestion: %w", err)
	}
	return nil
}

// processHCPCapacityCSVIngest downloads a W4 fleet-capacity snapshot CSV
// and upserts history rows (#392). Same load-bearing contract as
// SLO/apitax/nodepool: never permanently fails — the caller marks Done so
// a poisoned capacity file cannot gate container recommendations via
// manifest completeness.
func processHCPCapacityCSVIngest(ctx context.Context, fileURL string, kafkaMsg types.KafkaMsg) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid

	err := ingestCSVFromURL(ctx, fileURL, orgID, clusterUUID, string(types.PayloadTypeHCPCapacity), func(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID string) error {
		return ingestion.ProcessHCPCapacityCSV(ctx, pool, r, orgID, clusterUUID)
	})
	if err != nil {
		return fmt.Errorf("hcp-capacity ingestion: %w", err)
	}
	return nil
}

func runSnapshotRecommendations(ctx context.Context, kafkaMsg types.KafkaMsg) error {
	// Generation gate (#591): see runNodeRecommendations.
	if !plugin.EnabledFor("snapshot") {
		return nil
	}
	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	log := logging.ForOrg(orgID, clusterUUID)

	pool := db.GetPool()

	appCfg := config.GetConfig()
	var costData *costdata.ClusterCostData
	if appCfg.SavingsEstimatesEnabled {
		now := time.Now().UTC()
		start := now.AddDate(0, 0, -appCfg.MaxLookbackDays)
		costProvider := getCostDataProvider(appCfg)
		var costErr error
		costData, costErr = costProvider.GetEffectiveRates(ctx, orgID, clusterUUID, start, now)
		if costErr != nil {
			log.Warnf("native snapshot engine: cost data fetch failed (using static snapshot cost rate): %v", costErr)
			costData = nil
		}
	}

	settings, err := snapshot.ResolveSnapshotSettings(ctx, pool, orgID, costData)
	if err != nil {
		log.Errorf("native snapshot engine: settings resolution failed: %v", err)
		return fmt.Errorf("snapshot settings: %w", err)
	}

	tSnap := time.Now()
	recs, err := snapshot.ClassifySnapshots(ctx, pool, orgID, clusterUUID, settings)
	metrics.ObservePipelinePhase(metrics.PhaseRecommend, tSnap)
	metrics.ObserveRecommendation("snapshot", tSnap)
	if err != nil {
		log.Errorf("native snapshot engine: classification failed: %v", err)
		return fmt.Errorf("classify snapshots: %w", err)
	}

	if len(recs) > 0 {
		if err := metrics.ObservePhase(metrics.PhaseWriteRecommendations, func() error {
			return snapshot.WriteSnapshotRecommendations(ctx, pool, recs)
		}); err != nil {
			log.Errorf("native snapshot engine: writing recommendations failed: %v", err)
			return fmt.Errorf("write snapshot recommendations: %w", err)
		}
		log.Infof("native snapshot engine: wrote %d snapshot recommendations", len(recs))
	}

	var removed int64
	if err := metrics.ObservePhase(metrics.PhaseWriteRecommendations, func() error {
		var reconcileErr error
		removed, reconcileErr = snapshot.ReconcileSnapshotRecommendations(ctx, pool, orgID, clusterUUID, settings.InventoryFreshHours, appCfg.SnapshotStaleGraceHours)
		return reconcileErr
	}); err != nil {
		log.Errorf("native snapshot engine: reconciliation failed: %v", err)
		return fmt.Errorf("reconcile snapshots: %w", err)
	}
	if removed > 0 {
		log.Infof("native snapshot engine: reconciled (removed) %d stale recommendations", removed)
	}
	return nil
}

// getCostDataProvider returns a CostDataProvider based on configuration.
// Returns a NilCostDataProvider if savings estimates are disabled or KOKU_MASU_URL is not configured.
func getCostDataProvider(cfg *config.Config) costdata.CostDataProvider {
	if !cfg.SavingsEstimatesEnabled || cfg.KokuMasuURL == "" {
		return &costdata.NilCostDataProvider{}
	}
	timeout := time.Duration(cfg.GlobalHTTPClientTimeoutSecs) * time.Second
	return costdata.NewHTTPCostDataProvider(cfg.KokuMasuURL, timeout)
}
