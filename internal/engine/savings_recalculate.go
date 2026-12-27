package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/redhatinsights/ros-ocp-backend/internal/asyncjobs"
	"github.com/redhatinsights/ros-ocp-backend/internal/clustercache"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/node"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/quota"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetheatmap"
	"github.com/redhatinsights/ros-ocp-backend/internal/fleetsummary"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

const (
	savingsRecTypeContainer    = "container"
	savingsRecTypeNode         = "node"
	savingsRecTypePVC          = "pvc"
	savingsRecTypeQuota        = "quota"
	savingsRecTypeClusterQuota = "cluster-quota"
)

var (
	savingsRecalculationTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "ros_savings_recalculation_total",
			Help: "Cost-model-triggered savings-only recalculations per recommendation type and outcome",
		},
		[]string{"recommendation_type", "status"},
	)

	// clusterSavingsRecalcFunc runs savings-only recalculation for one cluster (tests may replace).
	clusterSavingsRecalcFunc = defaultRecalculateClusterSavings

	// savingsRecalcHookMu guards access to savingsRecalcHook and savingsRecalcRunHook.
	savingsRecalcHookMu sync.Mutex

	// savingsRecalcHook runs at the start of TriggerSavingsRecalculationAsync (tests only).
	savingsRecalcHook func(orgID string, recTypes []string)

	// savingsRecalcRunHook runs at the start of each RecalculateSavingsForOrg invocation (tests only).
	savingsRecalcRunHook func(orgID string, recTypes []string)
)

// SetClusterSavingsRecalcFuncForTest replaces the per-cluster savings recalculation function.
func SetClusterSavingsRecalcFuncForTest(fn func(context.Context, *pgxpool.Pool, string, string, []string) error) func() {
	prev := clusterSavingsRecalcFunc
	clusterSavingsRecalcFunc = fn
	return func() { clusterSavingsRecalcFunc = prev }
}

// SetSavingsRecalcHookForTest registers a hook invoked when async savings recalculation is triggered.
func SetSavingsRecalcHookForTest(hook func(orgID string, recTypes []string)) {
	savingsRecalcHookMu.Lock()
	savingsRecalcHook = hook
	savingsRecalcHookMu.Unlock()
}

// ClearSavingsRecalcHookForTest removes the test hook.
func ClearSavingsRecalcHookForTest() {
	savingsRecalcHookMu.Lock()
	savingsRecalcHook = nil
	savingsRecalcHookMu.Unlock()
}

// SetSavingsRecalcRunHookForTest registers a hook invoked when RecalculateSavingsForOrg starts.
func SetSavingsRecalcRunHookForTest(hook func(orgID string, recTypes []string)) {
	savingsRecalcHookMu.Lock()
	savingsRecalcRunHook = hook
	savingsRecalcHookMu.Unlock()
}

// ClearSavingsRecalcRunHookForTest removes the recalc run test hook.
func ClearSavingsRecalcRunHookForTest() {
	savingsRecalcHookMu.Lock()
	savingsRecalcRunHook = nil
	savingsRecalcHookMu.Unlock()
}

// TriggerSavingsRecalculationAsync starts background savings-only recalculation after Koku cost model
// rate changes. The caller returns immediately; work runs in a detached goroutine.
func TriggerSavingsRecalculationAsync(pool *pgxpool.Pool, orgID, clusterUUID string, recTypes []string) {
	if pool == nil || orgID == "" {
		return
	}
	if !config.GetConfig().SavingsEstimatesEnabled || !config.GetConfig().SavingsRecalculationEnabled {
		return
	}
	types := normalizeSavingsRecTypes(recTypes)
	if len(types) == 0 {
		return
	}
	savingsRecalcHookMu.Lock()
	hook := savingsRecalcHook
	savingsRecalcHookMu.Unlock()
	if hook != nil {
		hook(orgID, types)
	}
	fleetsummary.InvalidateOrg(orgID)
	fleetheatmap.InvalidateOrg(orgID)
	clustercache.InvalidateOrg(orgID)
	asyncjobs.Go(func(ctx context.Context) {
		triggerSavingsRecalcCoalesced(ctx, pool, orgID, clusterUUID, types)
	})
}

// RecalculateSavingsForOrg recomputes estimated_savings_cents for persisted recommendations
// using current Koku effective rates. Classification and sizing are not re-run.
func RecalculateSavingsForOrg(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, recTypes []string) {
	savingsRecalcHookMu.Lock()
	runHook := savingsRecalcRunHook
	savingsRecalcHookMu.Unlock()
	if runHook != nil {
		runHook(orgID, recTypes)
	}
	log := logging.ForOrgOnly(orgID)
	started := time.Now()
	types := normalizeSavingsRecTypes(recTypes)

	costdata.InvalidateCostDataCache(orgID, clusterUUID)

	clusters, err := listClustersForSavingsRecalc(ctx, pool, orgID, clusterUUID)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"msg":   "savings recalculation failed",
			"error": err.Error(),
		}).Error("unable to list clusters")
		for _, rt := range types {
			savingsRecalculationTotal.WithLabelValues(rt, "error").Inc()
		}
		return
	}

	log.WithFields(map[string]interface{}{
		"msg":                  "savings recalculation started",
		"recommendation_types": types,
		"clusters":             len(clusters),
		"cluster_filter":       clusterUUID != "",
	}).Info("savings recalculation started")

	if len(clusters) == 0 {
		log.WithFields(map[string]interface{}{
			"msg":         "savings recalculation completed",
			"duration_ms": time.Since(started).Milliseconds(),
		}).Info("savings recalculation completed")
		for _, rt := range types {
			savingsRecalculationTotal.WithLabelValues(rt, "success").Inc()
		}
		return
	}

	workers := thresholdRecalcConcurrency()
	jobs := make(chan string, len(clusters))
	var wg sync.WaitGroup
	var processed int
	var mu sync.Mutex

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for clusterID := range jobs {
				if err := ctx.Err(); err != nil {
					return
				}

				if err := clusterSavingsRecalcFunc(ctx, pool, orgID, clusterID, types); err != nil {
					logging.ForOrg(orgID, clusterID).WithFields(map[string]interface{}{
						"msg":   "savings recalculation cluster failed",
						"error": err.Error(),
					}).Warn("savings recalculation cluster failed")
					for _, rt := range types {
						savingsRecalculationTotal.WithLabelValues(rt, "error").Inc()
					}
					continue
				}
				if err := ctx.Err(); err != nil {
					return
				}
				mu.Lock()
				processed++
				mu.Unlock()
				for _, rt := range types {
					savingsRecalculationTotal.WithLabelValues(rt, "success").Inc()
				}
			}
		}()
	}

enqueue:
	for _, cu := range clusters {
		select {
		case <-ctx.Done():
			break enqueue
		case jobs <- cu:
		}
	}
	close(jobs)
	wg.Wait()

	if containsSavingsRecType(types, savingsRecTypeContainer) {
		if err := model.RefreshOrgRecommendationStats(ctx, pool, orgID); err != nil {
			log.Warnf("savings recalc: refresh org recommendation stats failed: %v", err)
		}
	}

	log.WithFields(map[string]interface{}{
		"msg":                  "savings recalculation completed",
		"clusters_processed":   processed,
		"recommendation_types": types,
		"duration_ms":          time.Since(started).Milliseconds(),
	}).Info("savings recalculation completed")
}

func listClustersForSavingsRecalc(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]string, error) {
	clusterUUID = strings.TrimSpace(clusterUUID)
	if clusterUUID != "" {
		return []string{clusterUUID}, nil
	}
	return ListClustersForOrg(ctx, pool, orgID)
}

func defaultRecalculateClusterSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, recTypes []string) error {
	start, end := RecalcDateRange()
	var costData *costdata.ClusterCostData
	if config.GetConfig().SavingsEstimatesEnabled {
		costData = FetchRecalcCostData(ctx, orgID, clusterUUID, start, end)
	}

	var errs []error
	if containsSavingsRecType(recTypes, savingsRecTypeContainer) {
		if err := recalculateContainerSavings(ctx, pool, orgID, clusterUUID, costData); err != nil {
			errs = append(errs, err)
		}
		if err := recalculateGPUSavings(ctx, pool, orgID, clusterUUID, costData); err != nil {
			errs = append(errs, err)
		}
	}
	if containsSavingsRecType(recTypes, savingsRecTypeNode) {
		if err := recalculateNodeSavings(ctx, pool, orgID, clusterUUID, costData); err != nil {
			errs = append(errs, err)
		}
	}
	if containsSavingsRecType(recTypes, savingsRecTypePVC) {
		if err := recalculatePVCSavings(ctx, pool, orgID, clusterUUID, costData); err != nil {
			errs = append(errs, err)
		}
	}
	if containsSavingsRecType(recTypes, savingsRecTypeQuota) {
		if err := recalculateQuotaSavings(ctx, pool, orgID, clusterUUID, costData); err != nil {
			errs = append(errs, err)
		}
	}
	if containsSavingsRecType(recTypes, savingsRecTypeClusterQuota) {
		if err := recalculateClusterQuotaSavings(ctx, pool, orgID, clusterUUID, costData); err != nil {
			errs = append(errs, err)
		}
	}
	return errorsJoin(errs)
}

func recalculateGPUSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, costData *costdata.ClusterCostData) error {
	terms, err := LoadTermConfigCached(ctx, pool, orgID, "gpu")
	if err != nil {
		terms = DefaultTermsForPlugin("gpu")
	}
	return StoreGPUClassifications(ctx, pool, orgID, clusterUUID, terms, costData)
}

func recalculateContainerSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, costData *costdata.ClusterCostData) error {
	recs, err := loadContainerRecsForSavingsRecalc(ctx, pool, orgID, clusterUUID)
	if err != nil {
		return fmt.Errorf("load container recommendations: %w", err)
	}
	if len(recs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	ApplySavingsEstimates(recs, costdata.ClusterCostDataToRateCard(costData), HoursInMonth(now.Year(), now.Month()))
	return updateContainerSavings(ctx, pool, recs)
}

func recalculateNodeSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, costData *costdata.ClusterCostData) error {
	nodeSettings, err := ResolveNodeThresholdSettings(ctx, pool, orgID)
	if err != nil {
		logging.ForOrg(orgID, clusterUUID).Warnf("savings recalc: load node thresholds failed, using defaults: %v", err)
		nodeSettings = DefaultNodeThresholdSettings()
	}
	cfg := NodeRecConfigFromThresholds(nodeSettings)

	recs, err := loadNodeRecsForSavingsRecalc(ctx, pool, orgID, clusterUUID, cfg.AllocatableFactor)
	if err != nil {
		return fmt.Errorf("load node recommendations: %w", err)
	}
	if len(recs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	ApplyNodeSavings(recs, costData, HoursInMonth(now.Year(), now.Month()))
	return updateNodeSavings(ctx, pool, orgID, clusterUUID, recs)
}

func recalculatePVCSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, costData *costdata.ClusterCostData) error {
	recs, err := loadPVCRecsForSavingsRecalc(ctx, pool, orgID, clusterUUID)
	if err != nil {
		return fmt.Errorf("load PVC recommendations: %w", err)
	}
	if len(recs) == 0 {
		return nil
	}
	ApplyPVCSavings(recs, costData)
	return updatePVCSavings(ctx, pool, recs)
}

func recalculateQuotaSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, costData *costdata.ClusterCostData) error {
	cfg, err := ResolveQuotaRecConfig(ctx, pool, orgID)
	if err != nil {
		return fmt.Errorf("resolve quota settings: %w", err)
	}
	recs, guards, err := loadQuotaRecsForSavingsRecalcWithGuards(ctx, pool, orgID, clusterUUID, cfg)
	if err != nil {
		return fmt.Errorf("load quota recommendations: %w", err)
	}
	if len(recs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	quota.ApplyQuotaSavings(recs, costData, HoursInMonth(now.UTC().Year(), now.UTC().Month()))
	return updateQuotaSavings(ctx, pool, recs, guards)
}

func recalculateClusterQuotaSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, costData *costdata.ClusterCostData) error {
	cfg, err := ResolveClusterQuotaRecConfig(ctx, pool, orgID)
	if err != nil {
		return fmt.Errorf("resolve cluster-quota settings: %w", err)
	}
	recs, guards, err := loadClusterQuotaRecsForSavingsRecalcWithGuards(ctx, pool, orgID, clusterUUID, cfg)
	if err != nil {
		return fmt.Errorf("load cluster-quota recommendations: %w", err)
	}
	if len(recs) == 0 {
		return nil
	}
	now := time.Now().UTC()
	quota.ApplyClusterQuotaSavings(recs, costData, HoursInMonth(now.UTC().Year(), now.UTC().Month()))
	return updateClusterQuotaSavings(ctx, pool, recs, guards)
}

func loadContainerRecsForSavingsRecalc(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]ContainerRec, error) {
	rows, err := pool.Query(ctx, `
		SELECT org_id, cluster_uuid::text, namespace, workload, COALESCE(workload_type, ''), container_name,
			term, engine,
			COALESCE(rec_cpu_request_millicores, 0), COALESCE(rec_memory_request_kib, 0),
			COALESCE(current_cpu_request_millicores, 0), COALESCE(current_memory_request_kib, 0),
			COALESCE(pod_count_avg, 0), COALESCE(desired_replicas, 0),
			COALESCE(idle_state, 'active'), notification_codes
		FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid AND stale = false`,
		orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var recs []ContainerRec
	for rows.Next() {
		var r ContainerRec
		var idleState string
		if err := rows.Scan(
			&r.OrgID, &r.ClusterUUID, &r.Namespace, &r.Workload, &r.WorkloadType, &r.ContainerName,
			&r.Term, &r.Engine,
			&r.RecCPURequestMC, &r.RecMemRequestKiB,
			&r.CurrentCPURequestMC, &r.CurrentMemRequestKiB,
			&r.PodCountAvg, &r.DesiredReplicas,
			&idleState, &r.NotificationCodes,
		); err != nil {
			return nil, err
		}
		r.IdleState = IdleState(idleState)
		recs = append(recs, r)
	}
	return recs, rows.Err()
}

func loadNodeRecsForSavingsRecalc(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, allocatableFactor float64) ([]NodeRec, error) {
	rows, err := pool.Query(ctx, `
		SELECT nr.node, nr.term, nr.engine,
			COALESCE(nr.recommended_cpu_cores, 0), COALESCE(nr.recommended_memory_gib, 0),
			COALESCE(nr.node_count_reduction, 0), nr.notification_codes,
			d.max_cpu_allocatable_mc, d.max_mem_allocatable_kib,
			d.max_cpu_requests_mc, d.max_mem_requests_kib
		FROM node_recommendations nr
		LEFT JOIN LATERAL (
			SELECT max_cpu_allocatable_mc, max_mem_allocatable_kib,
				max_cpu_requests_mc, max_mem_requests_kib
			FROM daily_node_digests
			WHERE org_id = nr.org_id AND cluster_uuid = nr.cluster_uuid AND node = nr.node
			  AND schedule_type = 'all_hours'
			ORDER BY bucket_date DESC
			LIMIT 1
		) d ON true
		WHERE nr.org_id = $1 AND nr.cluster_uuid = $2::uuid`,
		orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	const kibPerGiB = 1024 * 1024
	var recs []NodeRec
	for rows.Next() {
		var r NodeRec
		var recCPUCores, recMemGiB float64
		var maxCPUAlloc, maxMemAlloc *int64
		var maxCPUReq, maxMemReq int64
		if err := rows.Scan(
			&r.Node, &r.Term, &r.Engine,
			&recCPUCores, &recMemGiB, &r.NodeCountReduction, &r.NotificationCodes,
			&maxCPUAlloc, &maxMemAlloc, &maxCPUReq, &maxMemReq,
		); err != nil {
			return nil, err
		}
		r.RecommendedCPUMC = int64(recCPUCores * 1000)
		r.RecommendedMemKiB = int64(recMemGiB * float64(kibPerGiB))
		r.CurrentCPUMC = node.ResolveAllocatable(maxCPUAlloc, maxCPUReq, allocatableFactor)
		r.CurrentMemKiB = node.ResolveAllocatableMem(maxMemAlloc, maxMemReq, allocatableFactor)
		recs = append(recs, r)
	}
	return recs, rows.Err()
}

func loadPVCRecsForSavingsRecalc(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]PVCRec, error) {
	rows, err := pool.Query(ctx, `
		SELECT org_id, cluster_uuid::text, namespace, persistentvolumeclaim,
			COALESCE(capacity_bytes, 0),
			recommended_bytes, notification_codes, term
		FROM pvc_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var recs []PVCRec
	for rows.Next() {
		var r PVCRec
		if err := rows.Scan(
			&r.OrgID, &r.ClusterUUID, &r.Namespace, &r.PVC,
			&r.CapacityBytes, &r.RecommendedBytes, &r.NotificationCodes, &r.Term,
		); err != nil {
			return nil, err
		}
		recs = append(recs, r)
	}
	return recs, rows.Err()
}

// loadQuotaRecsForSavingsRecalcWithGuards loads the full public savings
// population and the exact raw stored state from which each price will be
// derived. The guards let writers verify the stored state before updating it.
func loadQuotaRecsForSavingsRecalcWithGuards(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	cfg quota.QuotaRecConfig,
) ([]quota.QuotaRec, []quota.SavingsWriteGuard, error) {
	rows, err := pool.Query(ctx, `
		SELECT org_id, cluster_uuid::text, namespace, COALESCE(quota_name, ''),
			recommendation_type, capacity_complete, used_semantics, used_input_mask,
			cpu_request_hard_millicores, cpu_limit_hard_millicores,
			memory_request_hard_bytes, memory_limit_hard_bytes,
			cpu_request_used_millicores, cpu_limit_used_millicores,
			memory_request_used_bytes, memory_limit_used_bytes,
			storage_request_hard_bytes, storage_request_used_bytes,
			pods_hard, pods_used, object_count_hard, object_count_used,
			cpu_request_recommended_millicores, cpu_limit_recommended_millicores,
			memory_request_recommended_bytes, memory_limit_recommended_bytes,
			storage_request_recommended_bytes, pods_recommended,
			cpu_request_utilization_bp, cpu_limit_utilization_bp,
			memory_request_utilization_bp, memory_limit_utilization_bp,
			utilization_storage_request_bp, utilization_pods_bp,
			cpu_freed_millicores, memory_freed_bytes,
			storage_freed_bytes, pods_freed,
			expl_container_cpu_sum_mc, expl_container_mem_sum_bytes,
			estimated_savings_cents
		FROM quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var recs []quota.QuotaRec
	var guards []quota.SavingsWriteGuard
	for rows.Next() {
		var r quota.QuotaRec
		var semantics, inputMask int16
		var storedCapacityComplete bool
		var (
			cpuReqHard, cpuLimHard, memReqHard, memLimHard *int64
			cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
			storageHard, storageUsed, podsHard, podsUsed   *int64
			objectHard, objectUsed                         *int64
			cpuReqRec, cpuLimRec, memReqRec, memLimRec     *int64
			storageRec, podsRec                            *int64
			cpuReqUtil, cpuLimUtil, memReqUtil, memLimUtil *int64
			storageUtil, podsUtil                          *int64
			cpuFreed, memFreed, storageFreed, podsFreed    *int64
			explContainerCPU, explContainerMem             *int64
			oldSavings                                     *int64
		)
		if err := rows.Scan(
			&r.OrgID, &r.ClusterUUID, &r.Namespace, &r.QuotaName,
			&r.RecommendationType, &storedCapacityComplete, &semantics, &inputMask,
			&cpuReqHard, &cpuLimHard, &memReqHard, &memLimHard,
			&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
			&storageHard, &storageUsed, &podsHard, &podsUsed, &objectHard, &objectUsed,
			&cpuReqRec, &cpuLimRec, &memReqRec, &memLimRec, &storageRec, &podsRec,
			&cpuReqUtil, &cpuLimUtil, &memReqUtil, &memLimUtil, &storageUtil, &podsUtil,
			&cpuFreed, &memFreed, &storageFreed, &podsFreed,
			&explContainerCPU, &explContainerMem,
			&oldSavings,
		); err != nil {
			return nil, nil, err
		}

		sem := quota.UsedSemantics(semantics)
		r.CapacityComplete = storedCapacityComplete
		r.Snapshot = quota.NamespaceQuotaSnapshot{
			Namespace:               r.Namespace,
			QuotaName:               r.QuotaName,
			CPURequestHardMC:        int64Value(cpuReqHard),
			CPULimitHardMC:          int64Value(cpuLimHard),
			MemoryRequestHardBytes:  int64Value(memReqHard),
			MemoryLimitHardBytes:    int64Value(memLimHard),
			CPURequestUsedMC:        quota.UsedFromStored(cpuReqUsed, sem),
			CPULimitUsedMC:          quota.UsedFromStored(cpuLimUsed, sem),
			MemoryRequestUsedBytes:  quota.UsedFromStored(memReqUsed, sem),
			MemoryLimitUsedBytes:    quota.UsedFromStored(memLimUsed, sem),
			StorageRequestHardBytes: int64Value(storageHard),
			StorageRequestUsedBytes: quota.UsedFromStored(storageUsed, sem),
			PodsHard:                int64Value(podsHard),
			PodsUsed:                quota.UsedFromStored(podsUsed, sem),
			ObjectCountHard:         int64Value(objectHard),
			ObjectCountUsed:         quota.UsedFromStored(objectUsed, sem),
			UsedSemantics:           sem,
			UsedInput:               quota.UsedInputMaskFromInt16(inputMask),
		}
		if sem == quota.UsedSemanticsLegacy {
			// capacity_complete was added with the presence migration, so its
			// default FALSE says nothing about a legacy row. Reconstruct the
			// public-capacity gate from D3: positive used is known, zero/NULL is
			// ambiguous, and hard-zero resources do not participate.
			r.CapacityComplete = legacyNamespacePublicCapacityComplete(r.Snapshot)
		}
		r.Recommended = quota.QuotaResourceBundle{
			CPURequestMillicores: int64Value(cpuReqRec),
			CPULimitMillicores:   int64Value(cpuLimRec),
			MemoryRequestBytes:   int64Value(memReqRec),
			MemoryLimitBytes:     int64Value(memLimRec),
			StorageRequestBytes:  int64Value(storageRec),
			Pods:                 int64Value(podsRec),
		}
		r.Utilization = quota.QuotaUtilizationBP{
			CPURequestBP:     intPtrValue(cpuReqUtil),
			CPULimitBP:       intPtrValue(cpuLimUtil),
			MemoryRequestBP:  intPtrValue(memReqUtil),
			MemoryLimitBP:    intPtrValue(memLimUtil),
			StorageRequestBP: intPtrValue(storageUtil),
			PodsBP:           intPtrValue(podsUtil),
		}
		// Object count has no utilization column. Rebuild its verdict-only BP
		// from the marker-aware observation, exactly as the formula does.
		if r.Snapshot.ObjectCountHard > 0 && r.Snapshot.ObjectCountUsed.Known {
			bp := int((r.Snapshot.ObjectCountUsed.Value * 10000) / r.Snapshot.ObjectCountHard)
			r.Utilization.ObjectCountBP = &bp
		}
		r.CapacityFreed = quota.QuotaCapacityFreed{
			CPUMillicores: int64Value(cpuFreed),
			MemoryBytes:   int64Value(memFreed),
			StorageBytes:  int64Value(storageFreed),
			PodsFreed:     int64Value(podsFreed),
		}

		if sem == quota.UsedSemanticsPresenceV1 {
			// RecommendedKnown is transient. The nullable expl_* operands are
			// the authoritative persisted evidence of aggregate completeness;
			// storage/pods recommendations are known exactly when their used
			// observation is known.
			if explContainerCPU != nil {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputCPURequest)
			}
			if explContainerMem != nil {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputMemoryRequest)
			}
			if r.Snapshot.StorageRequestUsedBytes.Known {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputStorageRequest)
			}
			if r.Snapshot.PodsUsed.Known {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputPods)
			}
			r.PublicRecommendationType = r.ResolvePublicRecommendationType(cfg)
		}
		// ApplyQuotaSavings overwrites eligible rows. Starting every loaded row
		// at zero is what clears stale money from newly ineligible rows.
		r.EstimatedSavingsCents = 0

		guards = append(guards, quota.SavingsWriteGuard{
			OrgID:                     r.OrgID,
			ClusterUUID:               r.ClusterUUID,
			Namespace:                 r.Namespace,
			QuotaName:                 r.QuotaName,
			RecommendationType:        r.RecommendationType,
			CapacityComplete:          storedCapacityComplete,
			UsedSemantics:             semantics,
			UsedInputMask:             inputMask,
			CPURequestHard:            cpuReqHard,
			CPULimitHard:              cpuLimHard,
			MemoryRequestHard:         memReqHard,
			MemoryLimitHard:           memLimHard,
			CPURequestUsed:            cpuReqUsed,
			CPULimitUsed:              cpuLimUsed,
			MemoryRequestUsed:         memReqUsed,
			MemoryLimitUsed:           memLimUsed,
			StorageRequestHard:        storageHard,
			StorageRequestUsed:        storageUsed,
			PodsHard:                  podsHard,
			PodsUsed:                  podsUsed,
			ObjectCountHard:           objectHard,
			ObjectCountUsed:           objectUsed,
			CPURequestRecommended:     cpuReqRec,
			CPULimitRecommended:       cpuLimRec,
			MemoryRequestRecommended:  memReqRec,
			MemoryLimitRecommended:    memLimRec,
			StorageRequestRecommended: storageRec,
			PodsRecommended:           podsRec,
			CPURequestUtilization:     cpuReqUtil,
			CPULimitUtilization:       cpuLimUtil,
			MemoryRequestUtilization:  memReqUtil,
			MemoryLimitUtilization:    memLimUtil,
			StorageRequestUtilization: storageUtil,
			PodsUtilization:           podsUtil,
			CPUFreed:                  cpuFreed,
			MemoryFreed:               memFreed,
			StorageFreed:              storageFreed,
			PodsFreed:                 podsFreed,
			ExplContainerCPU:          explContainerCPU,
			ExplContainerMemory:       explContainerMem,
			OldEstimatedSavingsCents:  oldSavings,
		})
		recs = append(recs, r)
	}
	return recs, guards, rows.Err()
}

func loadClusterQuotaRecsForSavingsRecalcWithGuards(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, clusterUUID string,
	cfg quota.QuotaRecConfig,
) ([]quota.ClusterQuotaRec, []quota.SavingsWriteGuard, error) {
	rows, err := pool.Query(ctx, `
		SELECT org_id, cluster_uuid::text, cluster_quota_name,
			recommendation_type, capacity_complete, used_semantics, used_input_mask,
			cpu_request_hard, cpu_request_used, cpu_request_recommended,
			cpu_limit_hard, cpu_limit_used, cpu_limit_recommended,
			memory_request_hard, memory_request_used, memory_request_recommended,
			memory_limit_hard, memory_limit_used, memory_limit_recommended,
			storage_request_hard, storage_request_used, storage_request_recommended,
			pods_hard, pods_used, pods_recommended,
			object_count_hard, object_count_used,
			utilization_cpu_request_percent, utilization_memory_request_percent,
			utilization_storage_request_percent, utilization_pods_percent,
			expl_ns_quota_cpu_sum_mc, expl_ns_quota_mem_sum_bytes, expl_base_cpu_mc,
			savings_cpu_millicores_freed, savings_memory_bytes_freed,
			savings_storage_bytes_freed, savings_pods_freed,
			estimated_savings_cents
		FROM cluster_quota_recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid`,
		orgID, clusterUUID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var recs []quota.ClusterQuotaRec
	var guards []quota.SavingsWriteGuard
	for rows.Next() {
		var r quota.ClusterQuotaRec
		var semantics, inputMask int16
		var storedCapacityComplete bool
		var (
			cpuReqHard, cpuReqUsed, cpuReqRec    *int64
			cpuLimHard, cpuLimUsed, cpuLimRec    *int64
			memReqHard, memReqUsed, memReqRec    *int64
			memLimHard, memLimUsed, memLimRec    *int64
			storageHard, storageUsed, storageRec *int64
			podsHard, podsUsed, podsRec          *int64
			objectHard, objectUsed               *int64
			cpuReqUtil, memReqUtil, storageUtil  *int64
			podsUtil                             *int64
			explNSCPU, explNSMem, explBaseCPU    *int64
			cpuFreed, memFreed, storageFreed     *int64
			podsFreed                            *int64
			oldSavings                           *int64
		)
		if err := rows.Scan(
			&r.OrgID, &r.ClusterUUID, &r.ClusterQuotaName,
			&r.RecommendationType, &storedCapacityComplete, &semantics, &inputMask,
			&cpuReqHard, &cpuReqUsed, &cpuReqRec,
			&cpuLimHard, &cpuLimUsed, &cpuLimRec,
			&memReqHard, &memReqUsed, &memReqRec,
			&memLimHard, &memLimUsed, &memLimRec,
			&storageHard, &storageUsed, &storageRec,
			&podsHard, &podsUsed, &podsRec,
			&objectHard, &objectUsed,
			&cpuReqUtil, &memReqUtil, &storageUtil, &podsUtil,
			&explNSCPU, &explNSMem, &explBaseCPU,
			&cpuFreed, &memFreed, &storageFreed, &podsFreed,
			&oldSavings,
		); err != nil {
			return nil, nil, err
		}

		sem := quota.UsedSemantics(semantics)
		r.CapacityComplete = storedCapacityComplete
		r.Snapshot = quota.ClusterQuotaSnapshot{
			ClusterQuotaName:        r.ClusterQuotaName,
			CPURequestHardMC:        int64Value(cpuReqHard),
			CPULimitHardMC:          int64Value(cpuLimHard),
			MemoryRequestHardBytes:  int64Value(memReqHard),
			MemoryLimitHardBytes:    int64Value(memLimHard),
			CPURequestUsedMC:        quota.UsedFromStored(cpuReqUsed, sem),
			CPULimitUsedMC:          quota.UsedFromStored(cpuLimUsed, sem),
			MemoryRequestUsedBytes:  quota.UsedFromStored(memReqUsed, sem),
			MemoryLimitUsedBytes:    quota.UsedFromStored(memLimUsed, sem),
			StorageRequestHardBytes: int64Value(storageHard),
			StorageRequestUsedBytes: quota.UsedFromStored(storageUsed, sem),
			PodsHard:                int64Value(podsHard),
			PodsUsed:                quota.UsedFromStored(podsUsed, sem),
			ObjectCountHard:         int64Value(objectHard),
			ObjectCountUsed:         quota.UsedFromStored(objectUsed, sem),
			UsedSemantics:           sem,
			UsedInput:               quota.UsedInputMaskFromInt16(inputMask),
		}
		if sem == quota.UsedSemanticsLegacy {
			r.CapacityComplete = legacyClusterPublicCapacityComplete(r.Snapshot)
		}
		r.Recommended = quota.QuotaResourceBundle{
			CPURequestMillicores: int64Value(cpuReqRec),
			CPULimitMillicores:   int64Value(cpuLimRec),
			MemoryRequestBytes:   int64Value(memReqRec),
			MemoryLimitBytes:     int64Value(memLimRec),
		}
		r.StorageRecommendedBytes = int64Value(storageRec)
		r.PodsRecommended = int64Value(podsRec)
		r.UtilizationCPURequestPercent = intPtrValue(cpuReqUtil)
		r.UtilizationMemoryRequestPercent = intPtrValue(memReqUtil)
		r.UtilizationStorageRequestPercent = intPtrValue(storageUtil)
		r.UtilizationPodsPercent = intPtrValue(podsUtil)
		r.CapacityFreed = quota.QuotaCapacityFreed{
			CPUMillicores: int64Value(cpuFreed),
			MemoryBytes:   int64Value(memFreed),
			StorageBytes:  int64Value(storageFreed),
			PodsFreed:     int64Value(podsFreed),
		}
		r.Expl.NSQuotaCPUSumMC = explNSCPU
		r.Expl.NSQuotaMemSumBytes = explNSMem
		r.Expl.BaseCPUMC = explBaseCPU

		if sem == quota.UsedSemanticsPresenceV1 {
			// BaseCPUMC is present only when both the quota observation and the
			// namespace aggregate were known. Memory's base is rebuilt from its
			// persisted namespace aggregate plus the quota observation.
			if explBaseCPU != nil {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputCPURequest)
			}
			if explNSMem != nil && r.Snapshot.MemoryRequestUsedBytes.Known {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputMemoryRequest)
			}
			if r.Snapshot.StorageRequestUsedBytes.Known {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputStorageRequest)
			}
			if r.Snapshot.PodsUsed.Known {
				r.RecommendedKnown = r.RecommendedKnown.With(quota.UsedInputPods)
			}
			r.PublicRecommendationType = r.ResolvePublicRecommendationType(cfg)
		}
		r.EstimatedSavingsCents = 0

		guards = append(guards, quota.SavingsWriteGuard{
			OrgID:                     r.OrgID,
			ClusterUUID:               r.ClusterUUID,
			ClusterQuotaName:          r.ClusterQuotaName,
			RecommendationType:        r.RecommendationType,
			CapacityComplete:          storedCapacityComplete,
			UsedSemantics:             semantics,
			UsedInputMask:             inputMask,
			CPURequestHard:            cpuReqHard,
			CPULimitHard:              cpuLimHard,
			MemoryRequestHard:         memReqHard,
			MemoryLimitHard:           memLimHard,
			CPURequestUsed:            cpuReqUsed,
			CPULimitUsed:              cpuLimUsed,
			MemoryRequestUsed:         memReqUsed,
			MemoryLimitUsed:           memLimUsed,
			StorageRequestHard:        storageHard,
			StorageRequestUsed:        storageUsed,
			PodsHard:                  podsHard,
			PodsUsed:                  podsUsed,
			ObjectCountHard:           objectHard,
			ObjectCountUsed:           objectUsed,
			CPURequestRecommended:     cpuReqRec,
			CPULimitRecommended:       cpuLimRec,
			MemoryRequestRecommended:  memReqRec,
			MemoryLimitRecommended:    memLimRec,
			StorageRequestRecommended: storageRec,
			PodsRecommended:           podsRec,
			CPURequestUtilization:     cpuReqUtil,
			MemoryRequestUtilization:  memReqUtil,
			StorageRequestUtilization: storageUtil,
			PodsUtilization:           podsUtil,
			CPUFreed:                  cpuFreed,
			MemoryFreed:               memFreed,
			StorageFreed:              storageFreed,
			PodsFreed:                 podsFreed,
			ExplNamespaceCPU:          explNSCPU,
			ExplNamespaceMemory:       explNSMem,
			ExplBaseCPU:               explBaseCPU,
			OldEstimatedSavingsCents:  oldSavings,
		})
		recs = append(recs, r)
	}
	return recs, guards, rows.Err()
}

// legacyNamespacePublicCapacityComplete reconstructs the public savings gate
// for a marker-0 row. The presence-era capacity_complete column is not
// authoritative for legacy rows; D3 is: hard-zero does not participate, a
// positive stored used value is known, and zero/NULL stays ambiguous.
func legacyNamespacePublicCapacityComplete(s quota.NamespaceQuotaSnapshot) bool {
	for _, operand := range []struct {
		hard int64
		used quota.UsedValue
	}{
		{s.CPURequestHardMC, s.CPURequestUsedMC},
		{s.CPULimitHardMC, s.CPULimitUsedMC},
		{s.MemoryRequestHardBytes, s.MemoryRequestUsedBytes},
		{s.MemoryLimitHardBytes, s.MemoryLimitUsedBytes},
		{s.StorageRequestHardBytes, s.StorageRequestUsedBytes},
		{s.PodsHard, s.PodsUsed},
	} {
		if operand.hard > 0 && !operand.used.Known {
			return false
		}
	}
	return true
}

func legacyClusterPublicCapacityComplete(s quota.ClusterQuotaSnapshot) bool {
	for _, operand := range []struct {
		hard int64
		used quota.UsedValue
	}{
		{s.CPURequestHardMC, s.CPURequestUsedMC},
		{s.MemoryRequestHardBytes, s.MemoryRequestUsedBytes},
		{s.StorageRequestHardBytes, s.StorageRequestUsedBytes},
		{s.PodsHard, s.PodsUsed},
	} {
		if operand.hard > 0 && !operand.used.Known {
			return false
		}
	}
	return true
}

func int64Value(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

func intPtrValue(v *int64) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}

const containerSavingsUpdateSQL = `
	UPDATE recommendation_sets
	SET estimated_savings_cents = $1,
	    notification_codes = $2,
	    estimated_cpu_savings_cents = $3,
	    estimated_memory_savings_cents = $4,
	    updated_at = now()
	WHERE org_id = $5 AND cluster_uuid = $6::uuid
	  AND namespace = $7 AND workload = $8 AND workload_type = $9
	  AND container_name = $10 AND term = $11 AND engine = $12`

func updateContainerSavings(ctx context.Context, pool *pgxpool.Pool, recs []ContainerRec) error {
	if len(recs) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for chunkStart := 0; chunkStart < len(recs); chunkStart += db.MaxPgxBatchQueue {
		chunkEnd := min(chunkStart+db.MaxPgxBatchQueue, len(recs))
		chunk := recs[chunkStart:chunkEnd]
		batch := &pgx.Batch{}
		for _, r := range chunk {
			batch.Queue(containerSavingsUpdateSQL,
				r.EstimatedSavingsCents, r.NotificationCodes,
				r.EstimatedCPUSavingsCents, r.EstimatedMemSavingsCents,
				r.OrgID, r.ClusterUUID, r.Namespace, r.Workload, r.WorkloadType, r.ContainerName, r.Term, r.Engine,
			)
		}
		if err := FlushRecommendationBatch(ctx, tx, batch); err != nil {
			return fmt.Errorf("update container savings: %w", err)
		}
	}
	return tx.Commit(ctx)
}

const nodeSavingsUpdateSQL = `
	UPDATE node_recommendations
	SET estimated_savings_cents = $1,
	    notification_codes = $2,
	    updated_at = now()
	WHERE org_id = $3 AND cluster_uuid = $4::uuid
	  AND node = $5 AND term = $6 AND engine = $7`

func updateNodeSavings(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, recs []NodeRec) error {
	if len(recs) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, fmt.Sprintf("SELECT pg_advisory_xact_lock(%d)", node.NodeRecsAdvisoryLock)); err != nil {
		return fmt.Errorf("advisory lock: %w", err)
	}

	for chunkStart := 0; chunkStart < len(recs); chunkStart += db.MaxPgxBatchQueue {
		chunkEnd := min(chunkStart+db.MaxPgxBatchQueue, len(recs))
		chunk := recs[chunkStart:chunkEnd]
		batch := &pgx.Batch{}
		for _, r := range chunk {
			batch.Queue(nodeSavingsUpdateSQL,
				r.EstimatedMonthlySavingsCents, r.NotificationCodes,
				orgID, clusterUUID, r.Node, r.Term, r.Engine,
			)
		}
		if err := FlushRecommendationBatch(ctx, tx, batch); err != nil {
			return fmt.Errorf("update node savings: %w", err)
		}
	}
	return tx.Commit(ctx)
}

const pvcSavingsUpdateSQL = `
	UPDATE pvc_recommendation_sets
	SET estimated_savings_cents = $1,
	    notification_codes = $2,
	    updated_at = now()
	WHERE org_id = $3 AND cluster_uuid = $4::uuid
	  AND namespace = $5 AND persistentvolumeclaim = $6 AND term = $7`

func updatePVCSavings(ctx context.Context, pool *pgxpool.Pool, recs []PVCRec) error {
	if len(recs) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	for chunkStart := 0; chunkStart < len(recs); chunkStart += db.MaxPgxBatchQueue {
		chunkEnd := min(chunkStart+db.MaxPgxBatchQueue, len(recs))
		chunk := recs[chunkStart:chunkEnd]
		batch := &pgx.Batch{}
		for _, r := range chunk {
			batch.Queue(pvcSavingsUpdateSQL,
				r.EstimatedMonthlySavingsCents, r.NotificationCodes,
				r.OrgID, r.ClusterUUID, r.Namespace, r.PVC, r.Term,
			)
		}
		if err := FlushRecommendationBatch(ctx, tx, batch); err != nil {
			return fmt.Errorf("update pvc savings: %w", err)
		}
	}
	return tx.Commit(ctx)
}

func updateQuotaSavings(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []quota.QuotaRec,
	guards []quota.SavingsWriteGuard,
) error {
	return quota.UpdateQuotaSavings(ctx, pool, recs, guards)
}

func updateClusterQuotaSavings(
	ctx context.Context,
	pool *pgxpool.Pool,
	recs []quota.ClusterQuotaRec,
	guards []quota.SavingsWriteGuard,
) error {
	return quota.UpdateClusterQuotaSavings(ctx, pool, recs, guards)
}

// NormalizeSavingsRecTypesForAPI validates recommendation type names for the internal API.
func NormalizeSavingsRecTypesForAPI(recTypes []string) []string {
	return normalizeSavingsRecTypes(recTypes)
}

func normalizeSavingsRecTypes(recTypes []string) []string {
	if len(recTypes) == 0 {
		return []string{
			savingsRecTypeContainer,
			savingsRecTypeNode,
			savingsRecTypePVC,
			savingsRecTypeQuota,
			savingsRecTypeClusterQuota,
		}
	}
	seen := make(map[string]struct{}, len(recTypes))
	var out []string
	for _, rt := range recTypes {
		rt = strings.TrimSpace(strings.ToLower(rt))
		switch rt {
		case savingsRecTypeContainer, savingsRecTypeNode, savingsRecTypePVC,
			savingsRecTypeQuota, savingsRecTypeClusterQuota:
			if _, ok := seen[rt]; ok {
				continue
			}
			seen[rt] = struct{}{}
			out = append(out, rt)
		}
	}
	return out
}

func containsSavingsRecType(types []string, want string) bool {
	for _, t := range types {
		if t == want {
			return true
		}
	}
	return false
}

func errorsJoin(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	if len(errs) == 1 {
		return errs[0]
	}
	msgs := make([]string, len(errs))
	for i, e := range errs {
		msgs[i] = e.Error()
	}
	return fmt.Errorf("%s", strings.Join(msgs, "; "))
}
