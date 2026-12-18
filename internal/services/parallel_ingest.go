package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"

	"github.com/go-gota/gota/dataframe"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sirupsen/logrus"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	kafka_internal "github.com/redhatinsights/ros-ocp-backend/internal/kafka"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"
	"github.com/redhatinsights/ros-ocp-backend/internal/types/kruizePayload"
	namespacePayload "github.com/redhatinsights/ros-ocp-backend/internal/types/kruizePayload/namespace"
	w "github.com/redhatinsights/ros-ocp-backend/internal/types/workload"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils/kruize"
)

// parallelIngestFiles processes manifest files concurrently with bounded parallelism.
// Returns a transient error (if any goroutine hit one — triggers Kafka retry) and
// a bool indicating whether any file had a permanent failure.
func parallelIngestFiles(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID string,
	useNativeCSVIngest bool,
	rhAccount *model.RHAccount,
	cluster *model.Cluster,
) (transientErr error, permanentFailed bool) {
	// Files carry their original indices throughout (filename derivation
	// reads Object_keys by index).
	remaining := make([]vmFamilyFile, 0, len(kafkaMsg.Files))
	for i, f := range kafkaMsg.Files {
		remaining = append(remaining, vmFamilyFile{idx: i, file: f})
	}

	// groupTransient holds the first file-group transient error (a VM orphan
	// or a container batch failure, #757/#758) so the manifest's other file
	// groups still process before it is returned to drive the retry ladder.
	var groupTransient error
	if useNativeCSVIngest {
		ingestion.EnsureIngestPartitionsForWindow(ctx, pool)

		// #707: VM-family files of one payload digest in a single batch —
		// per-file passes clobbered same-day rows split across files (the
		// full-replacement upsert kept only the last file's rows). Instance-
		// types files and every other type keep the existing per-file paths.
		if plugin.EnabledFor("vm") {
			vmFiles, otherFiles := partitionVMFamilyFiles(remaining)
			if len(vmFiles) > 0 {
				tErr, pErr := processVMFileBatch(ctx, pool, log, kafkaMsg, manifestID, vmFiles)
				if pErr {
					permanentFailed = true
				}
				remaining = otherFiles
				if len(remaining) == 0 {
					return tErr, permanentFailed
				}
				if tErr != nil {
					// #757 (fresh-context review finding): a VM-family
					// transient error (an orphaned companion) must not
					// block the manifest's other file families. They
					// process now — done-skipping keeps the ladder's
					// replays cheap — and the transient error is returned
					// afterwards to drive the orphan's retries.
					groupTransient = tErr
				}
			}
		}

		// #758: the manifest's container CSVs digest in ONE batch — per-file
		// streams replaced the same container/day digest key, so count-based
		// producer splits lost every file but the last. The batch's staging
		// threshold keeps memory bounded (option B, owner-approved).
		if plugin.EnabledFor("container") {
			containerFiles, otherFiles := partitionContainerFiles(remaining)
			if len(containerFiles) > 0 {
				tErr, pErr := processContainerFileBatch(ctx, pool, log, kafkaMsg, manifestID, containerFiles)
				if pErr {
					permanentFailed = true
				}
				remaining = otherFiles
				if len(remaining) == 0 {
					if groupTransient != nil {
						return groupTransient, permanentFailed
					}
					return tErr, permanentFailed
				}
				if tErr != nil && groupTransient == nil {
					groupTransient = tErr
				}
			}
		}

		// #1005: the manifest's namespace CSVs digest in ONE batch — per-file
		// streams replaced the same namespace/day digest key, so count-based
		// producer splits lost every part but the last (percentiles,
		// sample_count and the ResourceQuota snapshot). The batch's staging
		// threshold keeps memory bounded (same design as containers, #758).
		if plugin.EnabledFor("namespace") {
			namespaceFiles, otherFiles := partitionNamespaceFiles(remaining)
			if len(namespaceFiles) > 0 {
				tErr, pErr := processNamespaceFileBatch(ctx, pool, log, kafkaMsg, manifestID, namespaceFiles)
				if pErr {
					permanentFailed = true
				}
				remaining = otherFiles
				if len(remaining) == 0 {
					if groupTransient != nil {
						return groupTransient, permanentFailed
					}
					return tErr, permanentFailed
				}
				if tErr != nil && groupTransient == nil {
					groupTransient = tErr
				}
			}
		}

		// #1166 (V21-LEG5-DATA-05, V21-LEG1-S18-04): the manifest's storage
		// CSVs digest in ONE batch, so the write can REPLACE a day instead of
		// accumulating into it. Additive accumulation doubled sample_count on
		// a re-driven file (crash before the done-mark) or a re-upload under a
		// new manifest, re-weighting usage_bytes_avg and inflating the day.
		if plugin.EnabledFor("pvc") {
			storageFiles, otherFiles := partitionStorageFiles(remaining)
			if len(storageFiles) > 0 {
				tErr, pErr := processStorageFileBatch(ctx, pool, log, kafkaMsg, manifestID, storageFiles)
				if pErr {
					permanentFailed = true
				}
				remaining = otherFiles
				if len(remaining) == 0 {
					if groupTransient != nil {
						return groupTransient, permanentFailed
					}
					return tErr, permanentFailed
				}
				if tErr != nil && groupTransient == nil {
					groupTransient = tErr
				}
			}
		}
	}

	appCfg := config.GetConfig()
	workers := appCfg.ManifestDownloadWorkers
	if workers <= 0 {
		workers = 2
	}

	// For a single file, skip the goroutine overhead entirely.
	if len(remaining) <= 1 {
		for _, f := range remaining {
			tErr, pErr := processOneFile(ctx, pool, log, kafkaMsg, manifestID, useNativeCSVIngest, rhAccount, cluster, f.idx, f.file)
			if tErr != nil {
				return tErr, permanentFailed
			}
			if pErr {
				permanentFailed = true
			}
		}
		return groupTransient, permanentFailed
	}

	// Use errgroup with bounded concurrency. A transient error cancels remaining work
	// via the derived context. Permanent errors are tracked separately.
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(workers)

	var permFailed atomic.Bool
	var transientOnce sync.Once
	var firstTransient error
	// Seed with the VM-family transient (#757): if no per-file transient
	// occurs, it is the one returned to drive the orphan's retry ladder.
	if groupTransient != nil {
		transientOnce.Do(func() { firstTransient = groupTransient })
	}

	for _, f := range remaining {
		f := f
		eg.Go(func() error {
			tErr, pErr := processOneFile(egCtx, pool, log, kafkaMsg, manifestID, useNativeCSVIngest, rhAccount, cluster, f.idx, f.file)
			if pErr {
				permFailed.Store(true)
			}
			if tErr != nil {
				transientOnce.Do(func() { firstTransient = tErr })
				return tErr // cancels egCtx so other goroutines stop
			}
			return nil
		})
	}

	_ = eg.Wait()
	return firstTransient, permFailed.Load()
}

// vmFamilyFile is a manifest file routed to the VM digest batch, carrying
// its original index for filename derivation.
type vmFamilyFile struct {
	idx  int
	file string
}

// partitionVMFamilyFiles splits the manifest's files into VM-family members
// (usage / gpu-device / pvc, excluding the instance-types JSON) and the
// rest. Classification mirrors processNativeFile's routing.
func partitionVMFamilyFiles(files []vmFamilyFile) (vmFiles, otherFiles []vmFamilyFile) {
	for _, f := range files {
		if vm.IsClusterInstanceTypesFile(f.file) {
			otherFiles = append(otherFiles, f)
			continue
		}
		switch utils.DetermineCSVType(f.file) {
		case types.PayloadTypeVM, types.PayloadTypeVMGPU, types.PayloadTypeVMPVC:
			vmFiles = append(vmFiles, f)
		default:
			otherFiles = append(otherFiles, f)
		}
	}
	return vmFiles, otherFiles
}

// processVMFileBatch digests all VM-family files of one payload in a single
// accumulator (#707): same-day rows across files merge; per-file manifest
// state and error isolation are preserved (a failed file takes the
// per-file error path; batch-mates keep their rows). Cross-payload
// replacement semantics are unchanged (KMO's monthly accumulator).
func processVMFileBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID string,
	vmFiles []vmFamilyFile,
) (transientErr error, permanentFailed bool) {
	if !plugin.EnabledFor("vm") {
		// #650: skipping a disabled plugin's files is Done, not silence.
		for _, f := range vmFiles {
			filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
			log.Warnf("vm plugin disabled, skipping %s without ingest (marking done)", filename)
			markFileDone(ctx, pool, log, manifestID, filename)
		}
		return nil, false
	}

	orgID := kafkaMsg.Metadata.Org_id
	clusterUUID := kafkaMsg.Metadata.Cluster_uuid
	batch, err := ingestion.NewVMDigestBatch(ctx, pool, orgID, clusterUUID)
	if err != nil {
		// Schedule-cache load failure is environmental: transient, nothing marked done.
		log.Errorf("VM batch setup failed: %v", err)
		return err, false
	}

	// Succeeded files are marked done only after the flush: a failed flush
	// leaves them unmarked so the manifest retry re-processes them
	// (ingest is idempotent). Companion files carry their orphan status
	// out of the flush (#757): an orphaned companion is NOT successful
	// persistence and stays unmarked.
	var succeeded []string
	companions := make(map[string]*ingestion.VMCompanionFile)
	for _, f := range vmFiles {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		// #757: usage files skip when done; companion files always re-apply.
		// Their upserts are idempotent replacement writes, and re-applying
		// the full set in file order preserves last-file-wins semantics
		// when an orphaned earlier companion re-processes after a later
		// one already landed (fresh-context review finding).
		fileType := utils.DetermineCSVType(f.file)
		companionFile := fileType == types.PayloadTypeVMGPU || fileType == types.PayloadTypeVMPVC
		if !companionFile && shouldSkipProcessedFile(ctx, pool, manifestID, filename) {
			log.Infof("skipping already-processed file %s for manifest %s", filename, manifestID)
			continue
		}
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeVM))
		// Download directly and route via the batch's AddFile. The plugin
		// dispatch (ingestCSVFromURL) is per-file by trait design and would
		// run the plugin's per-file ProcessVMCSV, defeating the batch; the
		// VM plugin returns no hook rows, so nothing is bypassed.
		err := func() error {
			var body io.ReadCloser
			if err := metrics.ObservePhase(metrics.PhaseDownload, func() error {
				var err error
				body, err = utils.ReadCSVBodyFromUrl(f.file)
				return err
			}); err != nil {
				csvFetchError.Inc()
				return fmt.Errorf("fetch vm CSV: %w", err)
			}
			defer func() { _ = body.Close() }()
			return metrics.ObservePhase(metrics.PhaseParseDigest, func() error {
				_, companion, err := batch.AddFile(ctx, body)
				if companion != nil {
					companions[filename] = companion
				}
				return err
			})
		}()
		if err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeVM), err)
			permanentFailed = true
			continue
		}
		succeeded = append(succeeded, filename)
	}

	if err := batch.Flush(ctx); err != nil {
		if isTransientKafkaProcessingError(err) {
			return err, false
		}
		// Permanent flush failure fails the whole batch's succeeded files:
		// none were marked done, and their data did not land.
		for _, filename := range succeeded {
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeVM), err)
		}
		return nil, true
	}
	var orphaned []string
	for _, filename := range succeeded {
		if c := companions[filename]; c != nil && c.Orphaned() {
			orphaned = append(orphaned, filename)
			continue
		}
		markFileDone(ctx, pool, log, manifestID, filename)
	}
	if len(orphaned) > 0 {
		// #757: a companion whose usage parent never materialized is not
		// successful persistence. The files stay undone; the transient
		// error sends the message through the manifest retry ladder
		// (visible DLQ escalation instead of silent loss — #806 tracks
		// the delayed-redrive follow-up).
		var missing []string
		for _, filename := range orphaned {
			missing = append(missing, companions[filename].MissingParents()...)
		}
		log.Warnf("VM companion files without usage parents (will retry): %v — missing: %v",
			orphaned, missing)
		orphanErr := fmt.Errorf("vm companion files without usage parents %v: %w",
			orphaned, ingestion.ErrVMCompanionOrphaned)
		if config.GetConfig().KafkaAutoCommit {
			// Autocommit mode has no retry ladder — the handler tail drops
			// transient errors — so relying on redelivery would strand the
			// file in processing forever. Mark it terminally failed
			// instead: visible, and not successful persistence (#757).
			for _, filename := range orphaned {
				handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeVM), orphanErr)
			}
			return nil, true
		}
		return orphanErr, false
	}
	return nil, permanentFailed
}

// partitionContainerFiles splits the container CSVs out of the manifest's
// files for the digest batch (#758); everything else keeps the per-file path.
func partitionContainerFiles(files []vmFamilyFile) (containerFiles, otherFiles []vmFamilyFile) {
	for _, f := range files {
		if utils.DetermineCSVType(f.file) == types.PayloadTypeContainer {
			containerFiles = append(containerFiles, f)
			continue
		}
		otherFiles = append(otherFiles, f)
	}
	return containerFiles, otherFiles
}

// applyDeferredBatchAux records construction-time auxiliary failures on a
// path that never reaches Flush (#1171): the all-files-done replay, where the
// BH prune still ran but no primary write follows.
func applyDeferredBatchAux(
	ctx context.Context,
	pool *pgxpool.Pool,
	kafkaMsg types.KafkaMsg,
	aux *ingestion.AuxiliaryError,
) {
	if aux == nil {
		return
	}
	auxErrs, _ := auxiliaryIngestHookErrors(aux)
	applyIngestHookFailures(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid,
		"auxiliary digest domain", auxErrs, true)
}

// processContainerFileBatch digests a manifest's container CSVs in ONE batch
// (#758, #707's container analog): per-file streams computed and replaced
// the same container/day digest key, so count-based producer splits lost
// every file but the last. Files are marked done only after a successful
// Flush; the batch's staging threshold bounds memory (option B).
func processContainerFileBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID string,
	containerFiles []vmFamilyFile,
) (transientErr error, permanentFailed bool) {
	batch, err := ingestion.NewContainerDigestBatch(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, manifestID, ingestion.ParseDigestOptions{
		EnableGPU:  plugin.EnabledFor("gpu"),
		EnableNode: plugin.EnabledFor("node"),
	})
	if err != nil {
		// Schedule-cache load / staging-cleanup failure is environmental.
		log.Errorf("container batch setup failed: %v", err)
		return err, false
	}

	// The per-file plugin dispatch is bypassed (#707/#757 precedent): the
	// batch streams every file into shared accumulators, so there is no
	// per-file result to hand hooks. After Flush the batch runs the hooks
	// once for the file set with its coverage, so per-file observers (the
	// hcp tripwire, #1083) still see batched container files.
	// Crash-window correctness (#758 review finding): done-marking is
	// per-file, but a retry that skips done files individually would digest
	// only the un-done subset and REPLACE the complete distribution. Skip
	// only when EVERY batch file is done; any un-done file re-processes the
	// whole set (upserts are idempotent).
	allDone := true
	for _, f := range containerFiles {
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		if !shouldSkipProcessedFile(ctx, pool, manifestID, filename) {
			allDone = false
			break
		}
	}
	if allDone {
		log.Infof("skipping fully-processed container batch for manifest %s (%d files)",
			manifestID, len(containerFiles))
		// #1171: construction already ran the BH prune, so a no-op replay
		// must not hide a prune failure it deferred. Recording it keeps the
		// degradation visible without re-failing done files.
		applyDeferredBatchAux(ctx, pool, kafkaMsg, batch.DeferredAuxiliaryFailures())
		return nil, false
	}

	var succeeded []string
	// degradationRecorded tracks an auxiliary failure already applied to the
	// cluster flag in THIS run, so the hook observer cannot clear it (#1171).
	degradationRecorded := false
	for _, f := range containerFiles {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeContainer))
		err := func() error {
			var body io.ReadCloser
			if err := metrics.ObservePhase(metrics.PhaseDownload, func() error {
				var err error
				body, err = utils.ReadCSVBodyFromUrl(f.file)
				return err
			}); err != nil {
				csvFetchError.Inc()
				return fmt.Errorf("fetch container CSV: %w", err)
			}
			defer func() { _ = body.Close() }()
			return metrics.ObservePhase(metrics.PhaseParseDigest, func() error {
				_, err := batch.AddFile(ctx, body)
				return err
			})
		}()
		if err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeContainer), err)
			permanentFailed = true
			continue
		}
		succeeded = append(succeeded, filename)
	}

	if err := batch.Flush(ctx); err != nil {
		// Auxiliary digest failures after the container commit are non-fatal
		// (#1009): the container data landed, so the files are still done and
		// the degradation is recorded like a hook failure.
		auxErrs, auxiliary := auxiliaryIngestHookErrors(err)
		if auxiliary {
			applyIngestHookFailures(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid,
				"auxiliary digest domain", auxErrs, true)
			// #1171: the hook observer below clears the cluster flag when it
			// has nothing to report. It must not erase a degradation this
			// run just recorded, or the failure becomes invisible again.
			degradationRecorded = true
		}
		// #1171: a fatal cause can travel with the auxiliary failures (a
		// failed staged-run delete, a constructor prune error). It keeps the
		// classification it would have had alone.
		fatal := err
		if auxiliary {
			fatal = auxiliaryFatalCause(err)
		}
		if fatal != nil {
			if isTransientKafkaProcessingError(fatal) {
				return fatal, false
			}
			// Permanent flush failure fails the whole batch's succeeded files:
			// none were marked done, and their data did not land.
			for _, filename := range succeeded {
				handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeContainer), fatal)
			}
			return nil, true
		}
	}
	// Per-file hook observers (#1083): the batch bypasses DispatchCSV, so it
	// runs the hooks once for the file set with the batch's coverage (before
	// done-marking, so a crash cannot silently skip the observation). Hooks
	// are non-fatal; the flag clearing is skipped when their result already
	// recorded a degradation.
	if len(succeeded) > 0 {
		hookErrs := plugin.RunIngestHooks(ctx, pool, "container",
			plugin.IngestResult{Coverage: batch.Coverage()},
			kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid)
		if len(hookErrs) > 0 {
			applyIngestHookFailures(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid,
				"IngestHook", hookErrs, true)
		} else if !degradationRecorded {
			if err := engine.SetClusterIngestHooksFailed(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, false); err != nil {
				log.Warnf("unable to clear ingest_hooks_failed: %v", err)
			}
		}
	}
	for _, filename := range succeeded {
		markFileDone(ctx, pool, log, manifestID, filename)
	}
	return nil, permanentFailed
}

// partitionNamespaceFiles splits the namespace CSVs out of the manifest's
// files for the digest batch (#1005); everything else keeps the per-file path.
func partitionNamespaceFiles(files []vmFamilyFile) (namespaceFiles, otherFiles []vmFamilyFile) {
	for _, f := range files {
		if utils.DetermineCSVType(f.file) == types.PayloadTypeNamespace {
			namespaceFiles = append(namespaceFiles, f)
			continue
		}
		otherFiles = append(otherFiles, f)
	}
	return namespaceFiles, otherFiles
}

// partitionStorageFiles splits the manifest's storage CSVs out of its files for
// the digest batch (#1166); everything else keeps the per-file path.
func partitionStorageFiles(files []vmFamilyFile) (storageFiles, otherFiles []vmFamilyFile) {
	for _, f := range files {
		if utils.DetermineCSVType(f.file) == types.PayloadTypeStorage {
			storageFiles = append(storageFiles, f)
			continue
		}
		otherFiles = append(otherFiles, f)
	}
	return storageFiles, otherFiles
}

// processNamespaceFileBatch digests a manifest's namespace CSVs in ONE batch
// (#1005, #758's namespace analog): per-file streams computed and replaced the
// same namespace/day digest key, so count-based producer splits lost every
// file but the last — percentiles, sample_count and the quota snapshot.
// Files are marked done only after a successful Flush; the batch's staging
// threshold bounds memory.
func processNamespaceFileBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID string,
	namespaceFiles []vmFamilyFile,
) (transientErr error, permanentFailed bool) {
	batch, err := ingestion.NewNamespaceDigestBatch(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, manifestID)
	if err != nil {
		// Schedule-cache load / stale-sweep failure is environmental.
		log.Errorf("namespace batch setup failed: %v", err)
		return err, false
	}

	// Crash-window correctness (same rule as the container batch, #758
	// review finding): done-marking is per-file, but a retry that skipped
	// done files individually would digest only the un-done subset and
	// REPLACE the complete distribution. Skip only when EVERY batch file is
	// done; any un-done file re-processes the whole set (upserts are
	// idempotent).
	allDone := true
	for _, f := range namespaceFiles {
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		if !shouldSkipProcessedFile(ctx, pool, manifestID, filename) {
			allDone = false
			break
		}
	}
	if allDone {
		log.Infof("skipping fully-processed namespace batch for manifest %s (%d files)",
			manifestID, len(namespaceFiles))
		// #1171: same rule as the container batch — a deferred prune failure
		// stays visible on a no-op replay.
		applyDeferredBatchAux(ctx, pool, kafkaMsg, batch.DeferredAuxiliaryFailures())
		return nil, false
	}

	var succeeded []string
	// Same rule as the container batch (#1171).
	degradationRecorded := false
	for _, f := range namespaceFiles {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeNamespace))
		err := func() error {
			var body io.ReadCloser
			if err := metrics.ObservePhase(metrics.PhaseDownload, func() error {
				var err error
				body, err = utils.ReadCSVBodyFromUrl(f.file)
				return err
			}); err != nil {
				csvFetchError.Inc()
				return fmt.Errorf("fetch namespace CSV: %w", err)
			}
			defer func() { _ = body.Close() }()
			return metrics.ObservePhase(metrics.PhaseParseDigest, func() error {
				_, err := batch.AddFile(ctx, body)
				return err
			})
		}()
		if err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeNamespace), err)
			permanentFailed = true
			continue
		}
		succeeded = append(succeeded, filename)
	}

	if err := batch.Flush(ctx); err != nil {
		// #1171: namespace construction defers BH-prune failures, so this
		// path now shares the container batch's auxiliary treatment — the
		// namespace digests landed, and the degradation is recorded instead
		// of failing files whose primary data would only be replayed.
		auxErrs, auxiliary := auxiliaryIngestHookErrors(err)
		if auxiliary {
			applyIngestHookFailures(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid,
				"auxiliary digest domain", auxErrs, true)
			// #1171: keep the parity clear below from erasing the
			// degradation this run just recorded.
			degradationRecorded = true
		}
		fatal := err
		if auxiliary {
			fatal = auxiliaryFatalCause(err)
		}
		if fatal != nil {
			if isTransientKafkaProcessingError(fatal) {
				return fatal, false
			}
			// Permanent flush failure fails the whole batch's succeeded files:
			// none were marked done, and their data did not land.
			for _, filename := range succeeded {
				handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeNamespace), fatal)
			}
			return nil, true
		}
	}
	for _, filename := range succeeded {
		markFileDone(ctx, pool, log, manifestID, filename)
	}
	// Mirror the plugin dispatch's post-ingest flag clearing. The namespace
	// plugin declares no IngestHooks today, so this is parity rather than a
	// data path. Only when files actually ingested: an all-done replay runs
	// no plugin, and clearing unconditionally could hide a later hook failure
	// (#758 review finding).
	if len(succeeded) > 0 && !degradationRecorded {
		if err := engine.SetClusterIngestHooksFailed(ctx, pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, false); err != nil {
			log.Warnf("unable to clear ingest_hooks_failed: %v", err)
		}
	}
	return nil, permanentFailed
}

// processStorageFileBatch digests a manifest's storage CSVs in ONE batch
// (#1166): the digest write REPLACES a (namespace, pvc, day) row instead of
// accumulating into it, so a re-driven file or a re-upload must contribute its
// files as a set. Per-file writes additively doubled sample_count and
// re-weighted usage_bytes_avg.
//
// Files are marked done only after a successful Flush. The replay rule is the
// container/namespace rule (#758/#1005 reviews): skip only when EVERY batch
// file is done; any un-done file re-processes the whole set. Skipping done
// files individually would replace a complete day with the un-done subset.
func processStorageFileBatch(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID string,
	storageFiles []vmFamilyFile,
) (transientErr error, permanentFailed bool) {
	batch := ingestion.NewPVCDigestBatch(pool, kafkaMsg.Metadata.Org_id, kafkaMsg.Metadata.Cluster_uuid, manifestID)

	allDone := true
	for _, f := range storageFiles {
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		if !shouldSkipProcessedFile(ctx, pool, manifestID, filename) {
			allDone = false
			break
		}
	}
	if allDone {
		log.Infof("skipping fully-processed storage batch for manifest %s (%d files)",
			manifestID, len(storageFiles))
		return nil, false
	}

	var succeeded []string
	for _, f := range storageFiles {
		if err := ctx.Err(); err != nil {
			return err, false
		}
		filename := filenameForFileIndex(kafkaMsg, f.file, f.idx)
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeStorage))
		err := func() error {
			var body io.ReadCloser
			if err := metrics.ObservePhase(metrics.PhaseDownload, func() error {
				var err error
				body, err = utils.ReadCSVBodyFromUrl(f.file)
				return err
			}); err != nil {
				csvFetchError.Inc()
				return fmt.Errorf("fetch storage CSV: %w", err)
			}
			defer func() { _ = body.Close() }()
			return metrics.ObservePhase(metrics.PhaseParseDigest, func() error {
				_, err := batch.AddFile(ctx, body)
				return err
			})
		}()
		if err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeStorage), err)
			permanentFailed = true
			continue
		}
		succeeded = append(succeeded, filename)
	}

	if err := batch.Flush(ctx); err != nil {
		if isTransientKafkaProcessingError(err) {
			return err, false
		}
		// Permanent flush failure fails the whole batch's succeeded files:
		// none were marked done, and their data did not land.
		for _, filename := range succeeded {
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, string(types.PayloadTypeStorage), err)
		}
		return nil, true
	}
	for _, filename := range succeeded {
		markFileDone(ctx, pool, log, manifestID, filename)
	}
	// No ingest_hooks_failed clearing here: no IngestHook matches "storage"
	// (GPU/node/HCP declare "container"), so a storage batch cannot have set
	// the flag — and clearing it would mask a container-domain hook failure
	// recorded for the same manifest.
	return nil, permanentFailed
}

// processOneFile handles a single file from the manifest. Returns a transient error
// (should cancel the group) or a permanent failure indicator.
func processOneFile(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID string,
	useNativeCSVIngest bool,
	rhAccount *model.RHAccount,
	cluster *model.Cluster,
	fileIdx int,
	file string,
) (transientErr error, permanentFailed bool) {
	if err := ctx.Err(); err != nil {
		return err, false
	}

	filename := filenameForFileIndex(kafkaMsg, file, fileIdx)
	if shouldSkipProcessedFile(ctx, pool, manifestID, filename) {
		log.Infof("skipping already-processed file %s for manifest %s", filename, manifestID)
		return nil, false
	}

	// Native ingest path (plugin-based engine).
	if useNativeCSVIngest {
		return processNativeFile(ctx, pool, log, kafkaMsg, manifestID, filename, file)
	}

	// Legacy Kruize fallback path.
	return processLegacyFile(log, kafkaMsg, file, rhAccount, cluster)
}

func processNativeFile(
	ctx context.Context,
	pool *pgxpool.Pool,
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	manifestID, filename, file string,
) (transientErr error, permanentFailed bool) {
	if plugin.EnabledFor("vm") && vm.IsClusterInstanceTypesFile(file) {
		reportType := "cluster_instance_types"
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processClusterInstanceTypesIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
			return nil, true
		}
		markFileDone(ctx, pool, log, manifestID, filename)
		return nil, false
	}

	csvType := utils.DetermineCSVType(file)
	reportType := string(csvType)
	if csvType == types.PayloadTypeUnknown {
		log.Infof("skipping unrecognized file %s (type %s)", filename, reportType)
		markFileDone(ctx, pool, log, manifestID, filename)
		return nil, false
	}

	// #1171 (S18-01/DATA-02): the published contract is that
	// ROS_DISABLED_PLUGINS=namespace "stops namespace ingestion"
	// (docs-site/known-issues.md). The batch gate alone did not: a
	// namespace manifest skipped by the batch fell through to this
	// per-file replacement ingest, which keeps the LAST part only
	// (sample_count 12 instead of 24 for a two-part file). Container is
	// deliberately NOT gated here — its deny path has a tested
	// "fallback still ingests" contract (#1159).
	if csvType == types.PayloadTypeNamespace && !plugin.EnabledFor("namespace") {
		log.Infof("skipping namespace file %s: namespace plugin disabled", filename)
		// Create the tracking row before marking it done: markFileDone is an
		// UPDATE, and the typed branches create the row via markFileProcessing.
		// Without it the file would stay un-tracked and every manifest retry
		// would re-skip it instead of completing.
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		markFileDone(ctx, pool, log, manifestID, filename)
		return nil, false
	}

	switch csvType {
	case types.PayloadTypeContainer:
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processContainerCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
			return nil, true
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeNamespace:
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processNamespaceCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
			return nil, true
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeStorage:
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processStorageCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
			return nil, true
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeSnapshot:
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processSnapshotCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
			return nil, true
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeSLO:
		// #644 load-bearing: SLO ingest never permanently fails
		// (skip-with-counters, always Done). A poisoned file must not gate
		// container recommendations via manifest completeness. Transient
		// fetch errors still retry; all other errors warn + mark Done.
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processSLOCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			log.Warnf("slo ingestion failed (non-fatal, marking done): %v", err)
			IngestionFileFailures.WithLabelValues(reportType, "slo-nonfatal").Inc()
			markFileDone(ctx, pool, log, manifestID, filename)
			return nil, false
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeAPITax:
		// Thin W5 (#393): same never-fails contract as SLO — warn +
		// Done, never Failed, so a poisoned file cannot stall a manifest
		// (the #650 default guard would also catch it, but explicit beats
		// silent for a known type).
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processAPITaxCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			log.Warnf("apitax ingestion failed (non-fatal, marking done): %v", err)
			IngestionFileFailures.WithLabelValues(reportType, "apitax-nonfatal").Inc()
			markFileDone(ctx, pool, log, manifestID, filename)
			return nil, false
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeNodepool:
		// #673 (Child A of #660): same never-fails contract as SLO/apitax
		// — warn + Done, never Failed, so a poisoned file cannot stall
		// a manifest.
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processNodepoolCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			log.Warnf("nodepool ingestion failed (non-fatal, marking done): %v", err)
			IngestionFileFailures.WithLabelValues(reportType, "nodepool-nonfatal").Inc()
			markFileDone(ctx, pool, log, manifestID, filename)
			return nil, false
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeHCPCapacity:
		// W4 fleet-capacity snapshots (#392): same never-fails contract as
		// SLO/apitax/nodepool — warn + Done, never Failed.
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processHCPCapacityCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			log.Warnf("hcp-capacity ingestion failed (non-fatal, marking done): %v", err)
			IngestionFileFailures.WithLabelValues(reportType, "hcp-capacity-nonfatal").Inc()
			markFileDone(ctx, pool, log, manifestID, filename)
			return nil, false
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeClusterQuota:
		markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
		if err := processClusterQuotaCSVIngest(ctx, file, kafkaMsg); err != nil {
			if isTransientKafkaProcessingError(err) {
				return err, false
			}
			handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
			return nil, true
		}
		markFileDone(ctx, pool, log, manifestID, filename)

	case types.PayloadTypeVM, types.PayloadTypeVMGPU, types.PayloadTypeVMPVC:
		if plugin.EnabledFor("vm") {
			markFileProcessing(ctx, pool, log, kafkaMsg, filename, reportType)
			if err := processVMCsvIngest(ctx, file, kafkaMsg, csvType); err != nil {
				if isTransientKafkaProcessingError(err) {
					return err, false
				}
				handlePermanentFileError(ctx, pool, log, kafkaMsg, filename, reportType, err)
				return nil, true
			}
			markFileDone(ctx, pool, log, manifestID, filename)
		} else {
			// #650: skipping a disabled plugin's files is Done, not silence.
			// The fall-through used to stall the whole manifest; VM engines
			// already no-op when disabled, so recs proceed without VM data.
			log.Warnf("vm plugin disabled, skipping %s without ingest (marking done)", filename)
			markFileDone(ctx, pool, log, manifestID, filename)
		}

	default:
		// #650 fail-safe: a recognized type with no case above must never
		// stall a manifest. Warn + Done mirrors the Unknown branch: a file
		// that can never succeed must not retry-loop forever as Failed.
		log.Warnf("unhandled recognized file type %s for %s — marking done without ingest", reportType, filename)
		markFileDone(ctx, pool, log, manifestID, filename)
	}

	return nil, false
}

func processLegacyFile(
	log *logrus.Entry,
	kafkaMsg types.KafkaMsg,
	file string,
	rhAccount *model.RHAccount,
	cluster *model.Cluster,
) (transientErr error, permanentFailed bool) {
	appCfg := config.GetConfig()
	csvType := utils.DetermineCSVType(file)
	if csvType == types.PayloadTypeUnknown {
		return nil, false
	}

	data, fetchError := utils.ReadCSVFromUrl(file)
	if fetchError != nil {
		csvFetchError.Inc()
		log.Errorf("unable to read CSV from URL: %s", fetchError.Error())
		if isTransientKafkaProcessingError(fetchError) {
			return fetchError, false
		}
		return nil, true
	}
	columnHeaders := types.GetColumnMapping(csvType)
	df := dataframe.LoadRecords(data, dataframe.WithTypes(columnHeaders))
	df, parseError := utils.Aggregate_data(csvType, df)
	if parseError != nil {
		log.Errorf("unable to process %s; error: %s ", file, parseError.Error())
		ingestionErrors.WithLabelValues("csv_parse").Inc()
		switch csvType {
		case types.PayloadTypeNamespace:
			invalidNamespaceCSV.Inc()
		case types.PayloadTypeContainer:
			invalidCSV.Inc()
		}
		return nil, true
	}

	switch csvType {
	case types.PayloadTypeContainer:
		k8s_object_groups := df.GroupBy("namespace", "k8s_object_type", "k8s_object_name").GetGroups()
		for _, v := range k8s_object_groups {
			all_interval_end_time := v.Col("interval_end").Records()
			maxEndTime, err := utils.MaxIntervalEndTime(all_interval_end_time)
			if err != nil {
				log.Errorf("unable to convert string to time: %s", err)
				continue
			}

			k8s_object := v.Maps()
			namespace := kruizePayload.AssertAndConvertToString(k8s_object[0]["namespace"])
			k8s_object_type := k8s_object[0]["k8s_object_type"].(string)
			k8s_object_name := k8s_object[0]["k8s_object_name"].(string)

			experiment_name := utils.GenerateExperimentName(
				kafkaMsg.Metadata.Org_id,
				kafkaMsg.Metadata.Source_id,
				kafkaMsg.Metadata.Cluster_uuid,
				namespace,
				k8s_object_type,
				k8s_object_name,
			)

			cluster_identifier := kafkaMsg.Metadata.Org_id + ";" + kafkaMsg.Metadata.Cluster_uuid
			container_names, err := kruize.Create_kruize_experiments(experiment_name, cluster_identifier, k8s_object)
			if err != nil {
				log.Error(err)
				continue
			}

			workload := model.Workload{
				OrgId:           rhAccount.OrgId,
				ClusterID:       cluster.ID,
				ExperimentName:  experiment_name,
				Namespace:       namespace,
				WorkloadType:    w.WorkloadType(k8s_object_type),
				WorkloadName:    k8s_object_name,
				Containers:      container_names,
				MetricsUploadAt: maxEndTime,
			}
			if err := workload.CreateWorkload(); err != nil {
				log.Errorf("unable to save workload record: %v. Error: %v", workload, err)
				if isTransientKafkaProcessingError(err) {
					return err, false
				}
				continue
			}

			var k8s_object_chunks [][]kruizePayload.UpdateResult
			update_result_payload_data := kruizePayload.GetUpdateResultPayload(experiment_name, k8s_object)
			if len(update_result_payload_data) > appCfg.KruizeMaxBulkChunkSize {
				k8s_object_chunks = SliceMetricsUpdatePayloadToChunks(update_result_payload_data)
			} else {
				k8s_object_chunks = append(k8s_object_chunks, update_result_payload_data)
			}

			for _, chunk := range k8s_object_chunks {
				usage_data_byte, err := kruize.Update_results(experiment_name, chunk)
				if err != nil {
					log.Error(err, experiment_name)
					continue
				}

				workload_metric_arr := []model.WorkloadMetrics{}
				for _, data := range usage_data_byte {
					interval_start_time, err := utils.ConvertISO8601StringToTime(data.Interval_start_time)
					if err != nil {
						log.Errorf("Error for start time: %s", err)
						continue
					}
					interval_end_time, err := utils.ConvertISO8601StringToTime(data.Interval_end_time)
					if err != nil {
						log.Errorf("Error for end time: %s", err)
						continue
					}

					for _, container := range data.Kubernetes_objects[0].Containers {
						container_usage_metrics, err := json.Marshal(container.Metrics)
						if err != nil {
							log.Errorf("Unable to marshal container usage data: %v", err.Error())
							continue
						}

						workload_metric := model.WorkloadMetrics{
							OrgId:         rhAccount.OrgId,
							WorkloadID:    workload.ID,
							ContainerName: container.Container_name,
							IntervalStart: interval_start_time,
							IntervalEnd:   interval_end_time,
							UsageMetrics:  container_usage_metrics,
						}
						workload_metric_arr = append(workload_metric_arr, workload_metric)
					}
				}
				if err := model.BatchInsertWorkloadMetrics(workload_metric_arr, rhAccount.OrgId); err != nil {
					log.Errorf("unable to batch insert to workload_metrics table. %v", err.Error())
					if isTransientKafkaProcessingError(err) {
						return err, false
					}
					continue
				}
			}

			maxEndtimeFromReport := maxEndTime.UTC()
			messageData := types.RecommendationKafkaMsg{
				Request_id: kafkaMsg.Request_id,
				Metadata: types.RecommendationMetadata{
					Org_id:             kafkaMsg.Metadata.Org_id,
					Workload_id:        workload.ID,
					Max_endtime_report: maxEndtimeFromReport,
					Experiment_name:    experiment_name,
					ExperimentType:     types.PayloadTypeContainer,
				},
			}

			msgBytes, err := json.Marshal(messageData)
			if err != nil {
				log.Error("Error marshaling JSON:", err)
				continue
			}

			msgProduceErr := kafka_internal.SendMessage(msgBytes, appCfg.RecommendationTopic, experiment_name)
			if msgProduceErr != nil {
				log.Errorf("Failed to produce message: %v for experiment - %s and end_interval - %s\n", msgProduceErr.Error(), experiment_name, maxEndtimeFromReport)
			} else {
				log.Infof("Recommendation request sent for experiment - %s and end_interval - %s", experiment_name, maxEndtimeFromReport)
			}
		}

	case types.PayloadTypeNamespace:
		namespaceGroupMap := df.GroupBy("namespace").GetGroups()
		for _, v := range namespaceGroupMap {
			intervalEndTimeValues := v.Col("interval_end").Records()
			maxEndTime, err := utils.MaxIntervalEndTime(intervalEndTimeValues)
			if err != nil {
				log.Errorf("unable to convert string to time: %s", err)
				continue
			}

			namespaceRows := v.Maps()
			namespaceName := kruizePayload.AssertAndConvertToString(namespaceRows[0]["namespace"])

			experimentName := utils.GenerateNamespaceExperimentName(
				kafkaMsg.Metadata.Org_id,
				kafkaMsg.Metadata.Source_id,
				kafkaMsg.Metadata.Cluster_uuid,
				namespaceName,
			)

			clusterIdentifier := kafkaMsg.Metadata.Org_id + ";" + kafkaMsg.Metadata.Cluster_uuid
			experimentCreateError := kruize.CreateNamespaceExperiment(experimentName, clusterIdentifier, namespaceName)
			if experimentCreateError != nil {
				log.Error(experimentCreateError.Error())
				continue
			}

			workload := model.Workload{
				OrgId:           rhAccount.OrgId,
				ClusterID:       cluster.ID,
				ExperimentName:  experimentName,
				Namespace:       namespaceName,
				WorkloadType:    w.Namespace,
				MetricsUploadAt: maxEndTime,
			}
			if workloadCreateErr := workload.CreateWorkload(); workloadCreateErr != nil {
				log.Errorf("unable to save workload record: %v. Error: %v", workload, workloadCreateErr)
				if isTransientKafkaProcessingError(workloadCreateErr) {
					return workloadCreateErr, false
				}
				continue
			}

			var namespaceChunks [][]namespacePayload.UpdateNamespaceResult
			updateResultPayload := namespacePayload.GetUpdateNamespaceResultPayload(experimentName, namespaceRows)
			if len(updateResultPayload) > appCfg.KruizeMaxBulkChunkSize {
				namespaceChunks = SliceMetricsUpdatePayloadToChunks(updateResultPayload)
			} else {
				namespaceChunks = append(namespaceChunks, updateResultPayload)
			}

			for _, chunk := range namespaceChunks {
				_, err := kruize.UpdateNamespaceResults(experimentName, chunk)
				if err != nil {
					log.Error(err, experimentName)
					continue
				}

				workloadMetricSlice := []model.WorkloadMetrics{}
				for _, data := range chunk {
					interval_start_time, err := utils.ConvertISO8601StringToTime(data.IntervalStartTime)
					if err != nil {
						log.Errorf("Error for start time: %s", err)
						continue
					}
					interval_end_time, err := utils.ConvertISO8601StringToTime(data.IntervalEndTime)
					if err != nil {
						log.Errorf("Error for end time: %s", err)
						continue
					}

					namespaceMetrics := data.KubernetesObjects[0].Namespaces.Metrics
					namespaceUsageMetrics, err := json.Marshal(namespaceMetrics)
					if err != nil {
						log.Errorf("unable to marshal namespace usage data: %v", err)
						continue
					}

					workloadMetricNamespace := model.WorkloadMetrics{
						OrgId:         rhAccount.OrgId,
						WorkloadID:    workload.ID,
						NamespaceName: namespaceName,
						MetricType:    "namespace",
						IntervalStart: interval_start_time,
						IntervalEnd:   interval_end_time,
						UsageMetrics:  namespaceUsageMetrics,
					}
					workloadMetricSlice = append(workloadMetricSlice, workloadMetricNamespace)
				}

				if err := model.BatchInsertWorkloadMetrics(workloadMetricSlice, rhAccount.OrgId); err != nil {
					log.Errorf("unable to batch insert namespace metrics to workload_metrics table. Error: %v", err)
					if isTransientKafkaProcessingError(err) {
						return err, false
					}
					continue
				}
			}

			maxEndtimeFromReport := maxEndTime.UTC()
			messageData := types.RecommendationKafkaMsg{
				Request_id: kafkaMsg.Request_id,
				Metadata: types.RecommendationMetadata{
					Org_id:             kafkaMsg.Metadata.Org_id,
					Workload_id:        workload.ID,
					Max_endtime_report: maxEndtimeFromReport,
					Experiment_name:    experimentName,
					ExperimentType:     types.PayloadTypeNamespace,
				},
			}

			msgBytes, err := json.Marshal(messageData)
			if err != nil {
				log.Error("Error marshaling JSON:", err)
				continue
			}

			msgProduceErr := kafka_internal.SendMessage(msgBytes, appCfg.RecommendationTopic, experimentName)
			if msgProduceErr != nil {
				log.Errorf("failed to produce message: %v for experiment - %s and end_interval - %s\n", msgProduceErr.Error(), experimentName, maxEndtimeFromReport)
			} else {
				log.Infof("recommendation request sent for experiment - %s and end_interval - %s", experimentName, maxEndtimeFromReport)
			}
		}
	}

	return nil, false
}
