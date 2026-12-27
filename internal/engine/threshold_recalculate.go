package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/redhatinsights/ros-ocp-backend/internal/asyncjobs"
	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/gpu"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

const thresholdRecalcMaxConcurrent = 3

func thresholdRecalcConcurrency() int {
	n := config.GetConfig().ThresholdRecalcConcurrency
	if n <= 0 {
		return thresholdRecalcMaxConcurrent
	}
	return n
}

var (
	thresholdRecalculationTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "ros_threshold_recalculation_total",
			Help: "Threshold-triggered recommendation recalculations per recommendation type and outcome",
		},
		[]string{"recommendation_type", "status"},
	)

	// clusterRecalcFunc runs recommendation logic for one cluster; tests may replace it.
	clusterRecalcFunc = defaultRecalculateCluster

	// recalcHandlers maps recommendation types (e.g. "snapshot") to their handler functions.
	// Sub-packages register themselves via RegisterRecalcHandler during init().
	recalcHandlersMu sync.RWMutex
	recalcHandlers   = map[string]func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error{}

	// thresholdRecalcHookMu guards access to thresholdRecalcHook and thresholdRecalcRunHook.
	thresholdRecalcHookMu sync.Mutex

	// thresholdRecalcHook runs at the start of TriggerThresholdRecalculationAsync (tests only).
	thresholdRecalcHook func(orgID, recType string)

	// thresholdRecalcRunHook runs at the start of each RecalculateThresholdsForOrg invocation (tests only).
	thresholdRecalcRunHook func(orgID, recType string)

	// thresholdRecalcDoneHook runs after a type's recalculation run returns (tests only).
	thresholdRecalcDoneHook func(orgID, recType string)
)

// RegisterRecalcHandler registers a per-cluster recalculation function for the given
// recommendation type. Sub-packages (e.g. engine/snapshot) call this during init() so
// the root engine can dispatch without importing them (avoiding import cycles).
func RegisterRecalcHandler(recType string, fn func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error) {
	recalcHandlersMu.Lock()
	recalcHandlers[recType] = fn
	recalcHandlersMu.Unlock()
}

// lookupRecalcHandler returns the registered handler for a recommendation type, or nil.
func lookupRecalcHandler(recType string) func(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	recalcHandlersMu.RLock()
	fn := recalcHandlers[recType]
	recalcHandlersMu.RUnlock()
	return fn
}

// SetClusterRecalcFuncForTest replaces the per-cluster recalculation function and returns a restore func.
func SetClusterRecalcFuncForTest(fn func(context.Context, *pgxpool.Pool, string, string, string) error) func() {
	prev := clusterRecalcFunc
	clusterRecalcFunc = fn
	return func() { clusterRecalcFunc = prev }
}

// SetThresholdRecalcHookForTest registers a hook invoked when async recalculation is triggered.
func SetThresholdRecalcHookForTest(hook func(orgID, recType string)) {
	thresholdRecalcHookMu.Lock()
	thresholdRecalcHook = hook
	thresholdRecalcHookMu.Unlock()
}

// ClearThresholdRecalcHookForTest removes the test hook.
func ClearThresholdRecalcHookForTest() {
	thresholdRecalcHookMu.Lock()
	thresholdRecalcHook = nil
	thresholdRecalcHookMu.Unlock()
}

// SetThresholdRecalcRunHookForTest registers a hook invoked when RecalculateThresholdsForOrg starts.
func SetThresholdRecalcRunHookForTest(hook func(orgID, recType string)) {
	thresholdRecalcHookMu.Lock()
	thresholdRecalcRunHook = hook
	thresholdRecalcHookMu.Unlock()
}

// ClearThresholdRecalcRunHookForTest removes the recalc run test hook.
func ClearThresholdRecalcRunHookForTest() {
	thresholdRecalcHookMu.Lock()
	thresholdRecalcRunHook = nil
	thresholdRecalcHookMu.Unlock()
}

// SetThresholdRecalcDoneHookForTest registers a hook invoked after a type's
// recalculation run returns (tests only).
func SetThresholdRecalcDoneHookForTest(hook func(orgID, recType string)) {
	thresholdRecalcHookMu.Lock()
	thresholdRecalcDoneHook = hook
	thresholdRecalcHookMu.Unlock()
}

// ClearThresholdRecalcDoneHookForTest removes the recalc done test hook.
func ClearThresholdRecalcDoneHookForTest() {
	thresholdRecalcHookMu.Lock()
	thresholdRecalcDoneHook = nil
	thresholdRecalcHookMu.Unlock()
}

func thresholdRecalcDoneHookFn() func(orgID, recType string) {
	thresholdRecalcHookMu.Lock()
	hook := thresholdRecalcDoneHook
	thresholdRecalcHookMu.Unlock()
	return hook
}

// fireThresholdRecalcTrigger runs the trigger-time side effects shared by the
// per-type and ordered entry points: the test hook and cache invalidation.
func fireThresholdRecalcTrigger(orgID, recType string) {
	thresholdRecalcHookMu.Lock()
	hook := thresholdRecalcHook
	thresholdRecalcHookMu.Unlock()
	if hook != nil {
		hook(orgID, recType)
	}
	fleetsummary.InvalidateOrg(orgID)
	fleetheatmap.InvalidateOrg(orgID)
	clustercache.InvalidateOrg(orgID)
}

// idleRecalcTypes are the recalcs an idle-settings change runs.
var idleRecalcTypes = []string{"container", "gpu", "namespace", "node", "pvc"}

// TriggerIdleRecalculationAsync schedules the recalcs an idle-settings change
// needs. Namespace rolls up the container and GPU idle_state it reads
// (AggregateNamespaceIdleState), so it is dispatched only after those two runs
// have drained; firing all five independently let namespace write rows from the
// pre-change container states and stay stale until the next recalc (#1109).
// node and pvc do not feed the rollup and keep running independently.
func TriggerIdleRecalculationAsync(pool *pgxpool.Pool, orgID string) {
	if pool == nil || orgID == "" {
		return
	}
	if !config.GetConfig().ThresholdRecalculationEnabled {
		return
	}
	for _, recType := range idleRecalcTypes {
		fireThresholdRecalcTrigger(orgID, recType)
	}
	asyncjobs.Go(func(ctx context.Context) {
		var prereq, others sync.WaitGroup
		run := func(recType string, prerequisite bool) {
			defer others.Done()
			if prerequisite {
				defer prereq.Done()
			}
			triggerThresholdRecalcCoalesced(ctx, pool, orgID, recType)
		}
		others.Add(4)
		prereq.Add(2)
		go run("container", true)
		go run("gpu", true)
		go run("node", false)
		go run("pvc", false)

		prereq.Wait()
		triggerThresholdRecalcCoalesced(ctx, pool, orgID, "namespace")
		others.Wait()
	})
}

// TriggerThresholdRecalculationAsync starts background recalculation after threshold settings change.
// The PUT handler returns immediately; work runs in a detached goroutine.
func TriggerThresholdRecalculationAsync(pool *pgxpool.Pool, orgID, recType string) {
	if pool == nil || orgID == "" || recType == "" {
		return
	}
	if !config.GetConfig().ThresholdRecalculationEnabled {
		return
	}
	fireThresholdRecalcTrigger(orgID, recType)
	asyncjobs.Go(func(ctx context.Context) {
		triggerThresholdRecalcCoalesced(ctx, pool, orgID, recType)
	})
}

// RecalculateThresholdsForOrg re-runs the recommendation engine for all clusters in an org.
func RecalculateThresholdsForOrg(ctx context.Context, pool *pgxpool.Pool, orgID, recType string) {
	thresholdRecalcHookMu.Lock()
	runHook := thresholdRecalcRunHook
	thresholdRecalcHookMu.Unlock()
	if runHook != nil {
		runHook(orgID, recType)
	}
	log := logging.ForOrgOnly(orgID)
	started := time.Now()

	clusters, err := ListClustersForOrg(ctx, pool, orgID)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"msg":                 "threshold recalculation failed",
			"recommendation_type": recType,
			"error":               err.Error(),
		}).Error("unable to list clusters")
		thresholdRecalculationTotal.WithLabelValues(recType, "error").Inc()
		return
	}

	log.WithFields(map[string]interface{}{
		"msg":                 "threshold recalculation started",
		"recommendation_type": recType,
		"clusters":            len(clusters),
	}).Info("threshold recalculation started")

	if len(clusters) == 0 {
		log.WithFields(map[string]interface{}{
			"msg":                 "threshold recalculation completed",
			"recommendation_type": recType,
			"clusters_processed":  0,
			"duration_ms":         time.Since(started).Milliseconds(),
		}).Info("threshold recalculation completed")
		thresholdRecalculationTotal.WithLabelValues(recType, "success").Inc()
		return
	}

	sem := thresholdRecalcConcurrency()
	jobs := make(chan string, len(clusters))
	var wg sync.WaitGroup
	var processed int
	var skipped int
	var mu sync.Mutex

	currentHash, hashErr := computeThresholdSettingsHash(ctx, pool, orgID, recType)
	if hashErr != nil {
		log.WithFields(map[string]interface{}{
			"msg":                 "threshold recalculation hash failed",
			"recommendation_type": recType,
			"error":               hashErr.Error(),
		}).Warn("unable to compute threshold hash; recalculating all clusters")
		currentHash = ""
	}

	for w := 0; w < sem; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for clusterID := range jobs {
				if err := ctx.Err(); err != nil {
					return
				}
				if currentHash != "" {
					skip, err := shouldSkipClusterThresholdRecalc(ctx, pool, orgID, clusterID, recType, currentHash)
					if err != nil {
						logging.ForOrg(orgID, clusterID).Warnf("threshold recalc skip check failed: %v", err)
					} else if skip {
						mu.Lock()
						skipped++
						mu.Unlock()
						thresholdRecalculationTotal.WithLabelValues(recType, "skipped").Inc()
						continue
					}
				}
				if err := ctx.Err(); err != nil {
					return
				}

				if err := clusterRecalcFunc(ctx, pool, orgID, clusterID, recType); err != nil {
					logging.ForOrg(orgID, clusterID).WithFields(map[string]interface{}{
						"msg":                 "threshold recalculation cluster failed",
						"recommendation_type": recType,
						"error":               err.Error(),
					}).Warn("threshold recalculation cluster failed")
					thresholdRecalculationTotal.WithLabelValues(recType, "error").Inc()
					continue
				}
				mu.Lock()
				processed++
				mu.Unlock()
				if currentHash != "" {
					if err := setClusterRecalcHash(ctx, pool, orgID, clusterID, recType, currentHash); err != nil {
						logging.ForOrg(orgID, clusterID).Warnf("threshold recalc hash persist failed: %v", err)
					}
				}
				thresholdRecalculationTotal.WithLabelValues(recType, "success").Inc()
			}
		}()
	}

enqueue:
	for _, clusterUUID := range clusters {
		select {
		case <-ctx.Done():
			break enqueue
		case jobs <- clusterUUID:
		}
	}
	close(jobs)
	wg.Wait()

	log.WithFields(map[string]interface{}{
		"msg":                 "threshold recalculation completed",
		"recommendation_type": recType,
		"clusters_processed":  processed,
		"clusters_skipped":    skipped,
		"duration_ms":         time.Since(started).Milliseconds(),
	}).Info("threshold recalculation completed")
}

// ListClustersForOrg returns cluster UUIDs registered for the organization.
func ListClustersForOrg(ctx context.Context, pool *pgxpool.Pool, orgID string) ([]string, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT c.cluster_uuid
		FROM clusters c
		WHERE c.org_id = $1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list clusters for org: %w", err)
	}
	defer rows.Close()

	var uuids []string
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("scan cluster uuid: %w", err)
		}
		uuids = append(uuids, uuid)
	}
	return uuids, rows.Err()
}

func defaultRecalculateCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, recType string) error {
	// Generation gate (#591): recalculation respects plugin enablement like
	// the processor path. RecType strings match registry plugin names 1:1.
	if !plugin.EnabledFor(recType) {
		return nil
	}
	switch recType {
	case "container":
		return recalculateContainerCluster(ctx, pool, orgID, clusterUUID)
	case "namespace":
		return recalculateNamespaceCluster(ctx, pool, orgID, clusterUUID)
	case "node":
		return recalculateNodeCluster(ctx, pool, orgID, clusterUUID)
	case "gpu":
		return recalculateGPUCluster(ctx, pool, orgID, clusterUUID)
	case "pvc":
		return recalculatePVCCluster(ctx, pool, orgID, clusterUUID)
	case "quota":
		return RunQuotaRecommendations(ctx, pool, orgID, clusterUUID)
	case "cluster-quota":
		return RunClusterQuotaRecommendations(ctx, pool, orgID, clusterUUID)
	default:
		if fn := lookupRecalcHandler(recType); fn != nil {
			return fn(ctx, pool, orgID, clusterUUID)
		}
		return fmt.Errorf("unsupported recommendation_type %q", recType)
	}
}

func RecalcDateRange() (time.Time, time.Time) {
	now := time.Now().UTC()
	cfg := config.GetConfig()
	start := now.AddDate(0, 0, -cfg.MaxLookbackDays)
	return start, now
}

func RecalcCostDataProvider() costdata.CostDataProvider {
	cfg := config.GetConfig()
	if !cfg.SavingsEstimatesEnabled || cfg.KokuMasuURL == "" {
		return &costdata.NilCostDataProvider{}
	}
	timeout := time.Duration(cfg.GlobalHTTPClientTimeoutSecs) * time.Second
	return costdata.NewHTTPCostDataProvider(cfg.KokuMasuURL, timeout)
}

// StrictCostDataResult is the quota-specific effective-rates outcome. Data is
// present only for usable and empty_model outcomes. Callers must not apply a
// pricing pass for disabled, unconfigured, no-eligible-rows, or error outcomes.
type StrictCostDataResult struct {
	Outcome costdata.CostDataOutcome  `json:"outcome"`
	Data    *costdata.ClusterCostData `json:"-"`
}

// PricingApplied reports whether this result represents a successful pricing
// pass. A valid empty model is successful and evaluates eligible rows at zero.
func (r StrictCostDataResult) PricingApplied() bool {
	return r.Outcome == costdata.CostOutcomeUsable || r.Outcome == costdata.CostOutcomeEmptyModel
}

// FetchStrictQuotaCostData is the quota-only strict effective-rates adapter.
// It deliberately does not use FetchRecalcCostData: non-quota recommendation
// wrappers retain their historical best-effort behavior, while quota normal
// runs and reconciliation must abort before writes on every typed failure,
// including every Koku 404.
func FetchStrictQuotaCostData(
	ctx context.Context,
	orgID, clusterUUID string,
	asOf time.Time,
	eligible bool,
) (StrictCostDataResult, error) {
	if !eligible {
		return StrictCostDataResult{Outcome: costdata.CostOutcomeNoEligibleRows}, nil
	}
	cfg := config.GetConfig()
	if !cfg.SavingsEstimatesEnabled {
		return StrictCostDataResult{Outcome: costdata.CostOutcomeDisabled}, nil
	}
	if cfg.KokuMasuURL == "" {
		return StrictCostDataResult{Outcome: costdata.CostOutcomeUnconfigured}, nil
	}

	start := asOf.UTC().AddDate(0, 0, -cfg.MaxLookbackDays)
	provider := costdata.NewHTTPCostDataProvider(
		cfg.KokuMasuURL,
		time.Duration(cfg.GlobalHTTPClientTimeoutSecs)*time.Second,
	)
	data, err := provider.GetEffectiveRatesFresh(ctx, orgID, clusterUUID, start, asOf.UTC())
	if err != nil {
		outcome := costdata.CostDataOutcomeOf(err)
		logging.ForOrg(orgID, clusterUUID).Warnf("quota cost data fetch failed (%s): %v", outcome, err)
		return StrictCostDataResult{Outcome: outcome}, err
	}
	if data == nil {
		err := &costdata.EffectiveRatesError{
			Outcome: costdata.CostOutcomeInvalidPayload,
			Err:     fmt.Errorf("koku effective-rates returned an empty payload"),
		}
		return StrictCostDataResult{Outcome: costdata.CostOutcomeInvalidPayload}, err
	}
	outcome := costdata.CostOutcomeUsable
	if len(data.ConfiguredRates) == 0 {
		outcome = costdata.CostOutcomeEmptyModel
	}
	return StrictCostDataResult{Outcome: outcome, Data: data}, nil
}

// FetchRecalcCostData preserves the historical best-effort contract used by
// non-quota wrappers. Quota normal runs and reconciliation must use
// FetchStrictQuotaCostData instead.
func FetchRecalcCostData(ctx context.Context, orgID, clusterUUID string, start, end time.Time) *costdata.ClusterCostData {
	provider := RecalcCostDataProvider()
	cd, err := provider.GetEffectiveRates(ctx, orgID, clusterUUID, start, end)
	if err != nil {
		logging.ForOrg(orgID, clusterUUID).Warnf("threshold recalc: cost data fetch failed: %v", err)
		return nil
	}
	return cd
}

func recalculateContainerCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	log := logging.ForOrg(orgID, clusterUUID)
	start, now := RecalcDateRange()
	appCfg := config.GetConfig()
	oomCfg := OOMBumpParams()

	var costData *costdata.ClusterCostData
	if appCfg.SavingsEstimatesEnabled {
		costData = FetchRecalcCostData(ctx, orgID, clusterUUID, start, now)
	}
	card := costdata.ClusterCostDataToRateCard(costData)

	oldRecs, err := ReadClusterOldRecommendationsByEngine(ctx, pool, orgID, clusterUUID)
	if err != nil {
		log.Warnf("threshold recalc: reading old recommendations failed: %v", err)
		oldRecs = nil
	}

	totalWritten := 0
	cycleStart := time.Now().UTC()
	tRec := cycleStart
	hoursPerMonth := HoursInMonth(now.Year(), now.Month())
	err = RecommendWorkloadsStreaming(ctx, pool, orgID, clusterUUID, start, now, oomCfg, func(batch []ContainerRec) error {
		ApplySavingsEstimates(batch, card, hoursPerMonth)
		if oldRecs != nil {
			adoptedKeys := FindAdoptedContainers(batch, oldRecs["cost"])
			if markErr := MarkAdopted(ctx, pool, orgID, clusterUUID, adoptedKeys); markErr != nil {
				log.Warnf("threshold recalc: adoption marking incomplete: %v", markErr)
			}
		}
		if writeErr := WriteRecommendations(ctx, pool, batch); writeErr != nil {
			return writeErr
		}
		totalWritten += len(batch)
		if histErr := WriteRecommendationHistory(ctx, pool, batch, ""); histErr != nil {
			log.Warnf("threshold recalc: writing recommendation history failed: %v", histErr)
		}
		if oldRecs != nil {
			oomCounts := OOMCountsByContainer(batch)
			if qualErr := WriteRecommendationQuality(ctx, pool, batch, oldRecs, oomCounts); qualErr != nil {
				log.Warnf("threshold recalc: writing quality metrics failed: %v", qualErr)
			}
		}
		return nil
	})
	metrics.ObserveRecommendation("container", tRec)
	if err != nil {
		return fmt.Errorf("recommend workloads: %w", err)
	}
	if totalWritten > 0 {
		if markedStale, staleErr := MarkUnreportedContainersStale(ctx, pool, orgID, clusterUUID, cycleStart); staleErr != nil {
			log.Warnf("threshold recalc: marking unreported containers stale failed: %v", staleErr)
		} else if markedStale > 0 {
			log.Infof("threshold recalc: marked %d unreported container recommendations stale", markedStale)
		}
		metrics.IncRecommendationsWritten("container", totalWritten)
		if err := RefreshOrgMetadata(ctx, pool, orgID); err != nil {
			return fmt.Errorf("refresh org metadata: %w", err)
		}
	}
	return nil
}

func recalculateNamespaceCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	log := logging.ForOrg(orgID, clusterUUID)
	start, now := RecalcDateRange()

	tNs := time.Now()
	results, err := RecommendAllNamespaces(ctx, pool, orgID, clusterUUID, start, now)
	metrics.ObserveRecommendation("namespace", tNs)
	if err != nil {
		return fmt.Errorf("recommend namespaces: %w", err)
	}
	if len(results) == 0 {
		return nil
	}
	if err := WriteNamespaceRecommendations(ctx, pool, results); err != nil {
		return fmt.Errorf("write namespace recommendations: %w", err)
	}
	if err := AggregateNamespaceIdleState(ctx, pool, orgID, clusterUUID); err != nil {
		return fmt.Errorf("aggregate namespace idle state: %w", err)
	}
	metrics.IncRecommendationsWritten("namespace", len(results))
	if err := WriteNamespaceRecommendationHistory(ctx, pool, results); err != nil {
		log.Warnf("threshold recalc: writing namespace history failed: %v", err)
	}
	return nil
}

func recalculateNodeCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	log := logging.ForOrg(orgID, clusterUUID)
	start, now := RecalcDateRange()
	t0 := time.Now()
	defer func() { metrics.ObserveRecommendation("node", t0) }()

	digests, err := QueryNodeDigests(ctx, pool, orgID, clusterUUID, start, now)
	if err != nil {
		return fmt.Errorf("query node digests: %w", err)
	}
	if len(digests) == 0 {
		return nil
	}

	terms, err := LoadTermConfigCached(ctx, pool, orgID, "node")
	if err != nil {
		log.Warnf("threshold recalc: load term config failed, using defaults: %v", err)
		terms = DefaultTermsForPlugin("node")
	}

	nodeSettings, err := ResolveNodeThresholdSettings(ctx, pool, orgID)
	if err != nil {
		log.Warnf("threshold recalc: load threshold settings failed, using defaults: %v", err)
		nodeSettings = DefaultNodeThresholdSettings()
	}

	cfg := NodeRecConfigFromThresholds(nodeSettings)
	recs := RecommendNodes(digests, cfg, nodeSettings, terms, ClusterTopologyForRun(ctx, pool, orgID, clusterUUID))
	if len(recs) == 0 {
		return nil
	}

	var costData *costdata.ClusterCostData
	if config.GetConfig().SavingsEstimatesEnabled {
		costData = FetchRecalcCostData(ctx, orgID, clusterUUID, start, now)
	}
	ApplyNodeSavings(recs, costData, HoursInMonth(now.Year(), now.Month()))

	validTerms := make([]string, len(terms))
	for i, tc := range terms {
		validTerms[i] = tc.Name
	}
	if err := PersistNodeRecommendations(ctx, pool, orgID, clusterUUID, recs, validTerms); err != nil {
		return fmt.Errorf("persist node recommendations: %w", err)
	}
	metrics.IncRecommendationsWritten("node", len(recs))
	return nil
}

func recalculateGPUCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	if !plugin.EnabledFor("gpu") {
		return nil
	}
	log := logging.ForOrg(orgID, clusterUUID)
	start, now := RecalcDateRange()

	if err := MarkContainersWithGPU(ctx, pool, orgID, clusterUUID); err != nil {
		log.Warnf("threshold recalc: marking GPU containers failed: %v", err)
	}

	gpuTerms, err := LoadTermConfigCached(ctx, pool, orgID, "gpu")
	if err != nil {
		log.Warnf("threshold recalc: load GPU term config failed, using defaults: %v", err)
		gpuTerms = DefaultTermsForPlugin("gpu")
	}

	// Read old GPU MIG recommendations before overwriting (for quality metrics).
	oldGPURecs, oldErr := gpu.ReadClusterOldGPUMIGRecommendations(ctx, pool, orgID, clusterUUID)
	if oldErr != nil {
		log.Warnf("threshold recalc: reading old GPU MIG recommendations failed: %v", oldErr)
	}

	tGPU := time.Now()
	var gpuCostData *costdata.ClusterCostData
	if config.GetConfig().SavingsEstimatesEnabled {
		gpuCostData = FetchRecalcCostData(ctx, orgID, clusterUUID, start, now)
	}
	if err := StoreGPUClassifications(ctx, pool, orgID, clusterUUID, gpuTerms, gpuCostData); err != nil {
		return fmt.Errorf("store GPU classifications: %w", err)
	}
	if err := ComputeAndPersistNodeGPUTimeSlicingRecs(ctx, pool, orgID, clusterUUID, gpuTerms, gpuCostData); err != nil {
		return fmt.Errorf("persist node GPU time-slicing recommendations: %w", err)
	}
	metrics.ObservePipelinePhase(metrics.PhasePostProcess, tGPU)

	// Write GPU MIG quality metrics.
	if oldGPURecs != nil {
		currentProfiles, _ := gpu.ReadCurrentGPUProfiles(ctx, pool, orgID, clusterUUID)
		gpuRecs, _, _, _ := gpu.QueryGPURecommendations(ctx, pool, orgID, clusterUUID, start, now, gpuTerms, nil)
		qualityRows := gpu.BuildGPUMIGQualityRows(ctx, pool, orgID, clusterUUID, gpuRecs, oldGPURecs, currentProfiles)
		if qualErr := gpu.WriteGPUMIGQuality(ctx, pool, qualityRows); qualErr != nil {
			log.Warnf("threshold recalc: writing GPU MIG quality metrics failed: %v", qualErr)
		}
	}

	return nil
}

func recalculatePVCCluster(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) error {
	log := logging.ForOrg(orgID, clusterUUID)
	terms, err := LoadTermConfigCached(ctx, pool, orgID, "pvc")
	if err != nil {
		log.Warnf("threshold recalc: load PVC term config failed, using defaults: %v", err)
		terms = DefaultTermsForPlugin("pvc")
	}

	// Read old PVC recommendations before overwriting (for quality metrics).
	oldPVCRecs, oldErr := ReadClusterOldPVCRecommendations(ctx, pool, orgID, clusterUUID)
	if oldErr != nil {
		log.Warnf("threshold recalc: reading old PVC recommendations failed: %v", oldErr)
	}

	tPVC := time.Now()
	results, err := RecommendPVCs(ctx, pool, orgID, clusterUUID, terms)
	metrics.ObserveRecommendation("pvc", tPVC)
	if err != nil {
		return fmt.Errorf("recommend PVCs: %w", err)
	}
	if len(results) == 0 {
		return nil
	}

	start, now := RecalcDateRange()
	var costData *costdata.ClusterCostData
	if config.GetConfig().SavingsEstimatesEnabled {
		costData = FetchRecalcCostData(ctx, orgID, clusterUUID, start, now)
	}
	ApplyPVCSavings(results, costData)

	validTerms := make([]string, len(terms))
	for i, tc := range terms {
		validTerms[i] = tc.Name
	}
	if err := WritePVCRecommendations(ctx, pool, results, validTerms); err != nil {
		return fmt.Errorf("write PVC recommendations: %w", err)
	}
	metrics.IncRecommendationsWritten("pvc", len(results))

	// Write PVC quality metrics.
	if oldPVCRecs != nil {
		qualityRows := BuildPVCQualityRows(results, oldPVCRecs, nil)
		if qualErr := WritePVCQuality(ctx, pool, qualityRows); qualErr != nil {
			log.Warnf("threshold recalc: writing PVC quality metrics failed: %v", qualErr)
		}
	}

	return nil
}
