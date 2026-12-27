package quota

import "github.com/redhatinsights/ros-ocp-backend/librobne/types"

// RecommendClusterQuotas produces per-CRQ recommendations from deposited snapshots.
// nsAggs is keyed by ClusterQuotaName. Query/persist stay in the product.
// ApplyClusterQuotaSavings is a separate call after this returns.
func RecommendClusterQuotas(
	snapshots []ClusterQuotaSnapshot,
	nsAggs map[string]NamespaceQuotaClusterAggregate,
	orgID, clusterUUID string,
	cfg QuotaRecConfig,
) []ClusterQuotaRec {
	var recs []ClusterQuotaRec
	for _, snap := range snapshots {
		if !snap.hasHardLimits() {
			continue
		}
		recs = append(recs, ComputeClusterQuotaRecommendation(orgID, clusterUUID, snap, nsAggs[snap.ClusterQuotaName], cfg))
	}
	return recs
}

// ComputeClusterQuotaRecommendation exposes cluster-quota recommendation math for API reprojection.
func ComputeClusterQuotaRecommendation(
	orgID, clusterUUID string,
	snap ClusterQuotaSnapshot,
	nsAgg NamespaceQuotaClusterAggregate,
	cfg QuotaRecConfig,
) ClusterQuotaRec {
	rec := ClusterQuotaRec{
		OrgID:            orgID,
		ClusterUUID:      clusterUUID,
		ClusterQuotaName: snap.ClusterQuotaName,
		Namespaces:       snap.Namespaces,
		Snapshot:         snap,
	}

	// Exact base numerators require both the cluster quota observation and the
	// namespace aggregate. Independent lower bounds are kept separate for
	// high-signal detection; they never feed exact sizing or utilization.
	nsCPURequest := nsAgg.Recommended(UsedInputCPURequest)
	nsCPULimit := nsAgg.Recommended(UsedInputCPULimit)
	nsMemRequest := nsAgg.Recommended(UsedInputMemoryRequest)
	nsMemLimit := nsAgg.Recommended(UsedInputMemoryLimit)

	baseCPURequest := maxKnown(snap.CPURequestUsedMC, nsCPURequest)
	baseCPULimit := maxKnown(snap.CPULimitUsedMC, nsCPULimit)
	baseMemRequest := maxKnown(snap.MemoryRequestUsedBytes, nsMemRequest)
	baseMemLimit := maxKnown(snap.MemoryLimitUsedBytes, nsMemLimit)
	cpuRequestLower := maxKnownLowerBound(snap.CPURequestUsedMC, nsCPURequest)
	memRequestLower := maxKnownLowerBound(snap.MemoryRequestUsedBytes, nsMemRequest)

	cpuRequestRec := applyHeadroomUsed(baseCPURequest, cfg.HeadroomBasisPoints)
	cpuLimitRec := applyHeadroomUsed(baseCPULimit, cfg.HeadroomBasisPoints)
	memRequestRec := applyHeadroomUsed(baseMemRequest, cfg.HeadroomBasisPoints)
	memLimitRec := applyHeadroomUsed(baseMemLimit, cfg.HeadroomBasisPoints)
	storageRecommended := applyHeadroomUsed(snap.StorageRequestUsedBytes, cfg.HeadroomBasisPoints)
	podsRecommended := applyHeadroomUsed(snap.PodsUsed, cfg.HeadroomBasisPoints)

	rec.Recommended = QuotaResourceBundle{
		CPURequestMillicores: cpuRequestRec.Value,
		CPULimitMillicores:   cpuLimitRec.Value,
		MemoryRequestBytes:   memRequestRec.Value,
		MemoryLimitBytes:     memLimitRec.Value,
	}
	rec.StorageRecommendedBytes = storageRecommended.Value
	rec.PodsRecommended = podsRecommended.Value
	rec.RecommendedKnown = rec.RecommendedKnown.
		With(knownBit(UsedInputCPURequest, cpuRequestRec.Known)).
		With(knownBit(UsedInputCPULimit, cpuLimitRec.Known)).
		With(knownBit(UsedInputMemoryRequest, memRequestRec.Known)).
		With(knownBit(UsedInputMemoryLimit, memLimitRec.Known)).
		With(knownBit(UsedInputStorageRequest, storageRecommended.Known)).
		With(knownBit(UsedInputPods, podsRecommended.Known))

	// Final numerators match the exact base formula.
	storageUsed := maxKnown(snap.StorageRequestUsedBytes, storageRecommended)
	podsUsed := maxKnown(snap.PodsUsed, podsRecommended)
	storageLower := maxKnownLowerBound(snap.StorageRequestUsedBytes, storageRecommended)
	podsLower := maxKnownLowerBound(snap.PodsUsed, podsRecommended)

	// The public output needs only percent pointers. Keep the verdict operands
	// as scalars so intermediate basis-point pointers do not escape to the heap.
	rec.UtilizationCPURequestPercent, rec.UtilizationMemoryRequestPercent,
		rec.UtilizationStorageRequestPercent, rec.UtilizationPodsPercent =
		clusterUtilizationPercents(snap, baseCPURequest, baseMemRequest, storageUsed, podsUsed)

	publicOperands := clusterPublicOperands(snap, baseCPURequest, baseMemRequest, storageUsed, podsUsed)
	publicMax, publicMaxKnown, publicUnknown := summarizeOperands(publicOperands[:])
	objectUnknown := snap.ObjectCountHard > 0 && !snap.ObjectCountUsed.Known
	rec.CapacityComplete = !publicUnknown

	// Public classification may use an independently observed object-count
	// high, but never partial public operands.
	publicVerdictMax := publicMax
	if snap.ObjectCountHard > 0 && snap.ObjectCountUsed.Known {
		bp := int((snap.ObjectCountUsed.Value * 10000) / snap.ObjectCountHard)
		if !publicMaxKnown || bp > publicVerdictMax {
			publicVerdictMax = bp
		}
	}

	rec.RiskLevel = classifyClusterQuotaRisk(publicVerdictMax, cfg)
	publicType, publicFreed := classifyClusterQuotaRecommendation(
		snap, rec.Recommended, rec.StorageRecommendedBytes, rec.PodsRecommended, rec.RecommendedKnown, publicVerdictMax, cfg,
	)
	if publicUnknown {
		publicType = QuotaRecTypeUnknown
		publicFreed = QuotaCapacityFreed{}
	}
	rec.PublicRecommendationType = publicType
	rec.RecommendationType, rec.CapacityFreed = publicType, publicFreed
	if !rec.CapacityComplete {
		rec.CapacityFreed = QuotaCapacityFreed{}
	}

	// Independent high-signal lower bounds. Object count remains verdict-only.
	highOperands := clusterPublicOperands(
		snap, cpuRequestLower, memRequestLower, storageLower, podsLower,
	)
	verdictMax, verdictKnown, _ := summarizeOperands(highOperands[:])
	if snap.ObjectCountHard > 0 && snap.ObjectCountUsed.Known {
		bp := int((snap.ObjectCountUsed.Value * 10000) / snap.ObjectCountHard)
		if !verdictKnown || bp > verdictMax {
			verdictMax = bp
		}
		verdictKnown = true
	}
	knownHigh := verdictKnown && verdictMax >= cfg.HighRiskThresholdBP
	switch {
	case !publicUnknown && !objectUnknown:
		// Existing behavior: every participating input is known.
	case knownHigh:
		// An independently observed high/blocking signal survives any other
		// unknown participating dimension. Unknown object count cannot veto a
		// known public high, and known object-count high survives unknown public
		// data.
		rec.RiskLevel = QuotaRiskHigh
		rec.RecommendationType = QuotaRecTypeRaise
		if !rec.CapacityComplete {
			rec.CapacityFreed = QuotaCapacityFreed{}
		}
	default:
		rec.RiskLevel = QuotaRiskUnknown
		rec.RecommendationType = QuotaRecTypeUnknown
		if !rec.CapacityComplete {
			rec.CapacityFreed = QuotaCapacityFreed{}
		}
	}
	rec.NotificationCodes = ClusterQuotaNotificationCodes(rec)

	reason := rec.RecommendationType
	if rec.RecommendationType == QuotaRecTypeUnknown {
		reason = QuotaReasonUsedUnknown
		if !publicUnknown && objectUnknown {
			reason = QuotaReasonObjectCountUsedUnknown
		}
	}
	// As on the namespace surface, a known subset does not make the exact
	// public max known while another participating operand is unknown.
	exactPublicMaxKnown := publicMaxKnown && !publicUnknown
	explInt64, explMaxUtil := quotaExplPtrs(
		nsAgg.CPURequestRecommendedMC, nsAgg.ResourceKnown(UsedInputCPURequest),
		nsAgg.MemoryRequestRecommendedBytes, nsAgg.ResourceKnown(UsedInputMemoryRequest),
		baseCPURequest.Value, baseCPURequest.Known,
		publicMax, exactPublicMaxKnown,
	)
	rec.Expl = types.ClusterQuotaExplanationFactors{
		HeadroomBP:           int32(cfg.HeadroomBasisPoints), //nolint:gosec // G115: configured basis points bounded 0-10000
		NSQuotaCPUSumMC:      explInt64[0],
		NSQuotaMemSumBytes:   explInt64[1],
		BaseCPUMC:            explInt64[2],
		MaxUtilizationBP:     explMaxUtil,
		RecommendationReason: reason,
	}

	return rec
}

// ResolvePublicRecommendationType reconstructs only the pre-verdict public
// classification from persisted formula inputs. Cluster rows persist the exact
// base CPU and namespace aggregate inputs in expl_*; memory base is rebuilt
// from the namespace memory aggregate and the quota observation. No final
// verdict, risk, explanation, or recommendation value is rewritten.
func (r ClusterQuotaRec) ResolvePublicRecommendationType(cfg QuotaRecConfig) string {
	if !r.CapacityComplete {
		return QuotaRecTypeUnknown
	}
	cpuRequest := UnknownUsed()
	if r.Expl.BaseCPUMC != nil {
		cpuRequest = KnownUsed(*r.Expl.BaseCPUMC)
	}
	memRequest := UnknownUsed()
	if r.Expl.NSQuotaMemSumBytes != nil && r.Snapshot.MemoryRequestUsedBytes.Known {
		memRequest = KnownUsed(maxInt64(
			r.Snapshot.MemoryRequestUsedBytes.Value,
			*r.Expl.NSQuotaMemSumBytes,
		))
	}
	storageUsed := finalUsedWithOperand(
		r.Snapshot.StorageRequestUsedBytes,
		r.RecommendedKnown.Has(UsedInputStorageRequest),
		r.StorageRecommendedBytes,
	)
	podsUsed := finalUsedWithOperand(
		r.Snapshot.PodsUsed,
		r.RecommendedKnown.Has(UsedInputPods),
		r.PodsRecommended,
	)

	publicOperands := clusterPublicOperands(r.Snapshot, cpuRequest, memRequest, storageUsed, podsUsed)
	verdictMax, _, _ := summarizeOperands(publicOperands[:])
	if r.Snapshot.ObjectCountHard > 0 && r.Snapshot.ObjectCountUsed.Known {
		bp := int((r.Snapshot.ObjectCountUsed.Value * 10000) / r.Snapshot.ObjectCountHard)
		if bp > verdictMax {
			verdictMax = bp
		}
	}

	publicType, _ := classifyClusterQuotaRecommendation(
		r.Snapshot, r.Recommended, r.StorageRecommendedBytes, r.PodsRecommended,
		r.RecommendedKnown, verdictMax, cfg,
	)
	return publicType
}

func clusterPublicOperands(
	snap ClusterQuotaSnapshot,
	cpuRequest, memRequest, storage, pods UsedValue,
) [4]usedHardOperand {
	return [4]usedHardOperand{
		{used: cpuRequest, hard: snap.CPURequestHardMC},
		{used: memRequest, hard: snap.MemoryRequestHardBytes},
		{used: storage, hard: snap.StorageRequestHardBytes},
		{used: pods, hard: snap.PodsHard},
	}
}

func BPToPercentInt(bp *int) *int {
	if bp == nil {
		return nil
	}
	pct := *bp / 100
	return &pct
}

func bpToPercentInt(bp *int) *int {
	return BPToPercentInt(bp)
}

func utilizationPercentValue(used UsedValue, hard int64) (int, bool) {
	bp, known := utilizationBPValue(used, hard)
	if !known {
		return 0, false
	}
	return bp / 100, true
}

// clusterUtilizationPercents materializes only the public percentage pointers.
// Complete inputs share one exact-sized backing array; sparse inputs retain
// the per-value nil and allocation behavior.
func clusterUtilizationPercents(
	snap ClusterQuotaSnapshot,
	cpuRequest, memRequest, storage, pods UsedValue,
) (*int, *int, *int, *int) {
	cpuPct, cpuKnown := utilizationPercentValue(cpuRequest, snap.CPURequestHardMC)
	memPct, memKnown := utilizationPercentValue(memRequest, snap.MemoryRequestHardBytes)
	storagePct, storageKnown := utilizationPercentValue(storage, snap.StorageRequestHardBytes)
	podsPct, podsKnown := utilizationPercentValue(pods, snap.PodsHard)

	if cpuKnown && memKnown && storageKnown && podsKnown {
		block := &[4]int{cpuPct, memPct, storagePct, podsPct}
		return &block[0], &block[1], &block[2], &block[3]
	}

	return knownIntPtr(cpuKnown, cpuPct),
		knownIntPtr(memKnown, memPct),
		knownIntPtr(storageKnown, storagePct),
		knownIntPtr(podsKnown, podsPct)
}

func classifyClusterQuotaRisk(maxBP int, cfg QuotaRecConfig) string {
	switch {
	case maxBP >= cfg.HighRiskThresholdBP:
		return QuotaRiskHigh
	case maxBP >= cfg.MediumRiskThresholdBP:
		return QuotaRiskMedium
	case maxBP > 0:
		return QuotaRiskLow
	default:
		return QuotaRiskNone
	}
}

func classifyClusterQuotaRecommendation(
	snap ClusterQuotaSnapshot,
	recommended QuotaResourceBundle,
	storageRecommended, podsRecommended int64,
	recommendedKnown UsedInputMask,
	verdictMax int,
	cfg QuotaRecConfig,
) (string, QuotaCapacityFreed) {
	freed := QuotaCapacityFreed{}
	needsRaise := verdictMax >= cfg.HighRiskThresholdBP

	cpuTighten := recommendedKnown.Has(UsedInputCPURequest) && snap.CPURequestHardMC > 0 &&
		recommended.CPURequestMillicores > 0 && recommended.CPURequestMillicores < snap.CPURequestHardMC
	memTighten := recommendedKnown.Has(UsedInputMemoryRequest) && snap.MemoryRequestHardBytes > 0 &&
		recommended.MemoryRequestBytes > 0 && recommended.MemoryRequestBytes < snap.MemoryRequestHardBytes
	storageTighten := recommendedKnown.Has(UsedInputStorageRequest) && snap.StorageRequestHardBytes > 0 &&
		storageRecommended > 0 && storageRecommended < snap.StorageRequestHardBytes
	podsTighten := recommendedKnown.Has(UsedInputPods) && snap.PodsHard > 0 &&
		podsRecommended > 0 && podsRecommended < snap.PodsHard

	if cpuTighten {
		freed.CPUMillicores = snap.CPURequestHardMC - recommended.CPURequestMillicores
	}
	if memTighten {
		freed.MemoryBytes = snap.MemoryRequestHardBytes - recommended.MemoryRequestBytes
	}
	if storageTighten {
		freed.StorageBytes = snap.StorageRequestHardBytes - storageRecommended
	}
	if podsTighten {
		freed.PodsFreed = snap.PodsHard - podsRecommended
	}

	if needsRaise {
		return QuotaRecTypeRaise, freed
	}
	if cpuTighten || memTighten || storageTighten || podsTighten {
		return QuotaRecTypeTighten, freed
	}
	if snap.hasHardLimits() {
		return QuotaRecTypeOptimal, freed
	}
	return QuotaRecTypeNone, freed
}
