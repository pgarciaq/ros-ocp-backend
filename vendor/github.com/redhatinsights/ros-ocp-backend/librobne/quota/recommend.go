package quota

import "github.com/redhatinsights/ros-ocp-backend/librobne/types"

// usedHardOperand is one final utilization numerator and its hard limit.
// UsedValue carries presence, so observed zero stays distinct from unknown.
type usedHardOperand struct {
	used UsedValue
	hard int64
}

// knownUsedOperand returns a known aggregate operand, or unknown when the
// aggregate/resource is incomplete.
func knownUsedOperand(known bool, value int64) UsedValue {
	if !known {
		return UnknownUsed()
	}
	return KnownUsed(value)
}

// maxKnown is the exact max operation: it requires both operands. A known
// operand next to an unknown one is a lower bound, not an exact result.
func maxKnown(a, b UsedValue) UsedValue {
	if !a.Known || !b.Known {
		return UnknownUsed()
	}
	return KnownUsed(maxInt64(a.Value, b.Value))
}

// maxKnownLowerBound is only for independent high-signal detection. When one
// operand is unknown, the known operand is a lower bound on their max; when
// both are unknown there is no evidence. Never use this for exact sizing or
// utilization.
func maxKnownLowerBound(a, b UsedValue) UsedValue {
	switch {
	case a.Known && b.Known:
		return KnownUsed(maxInt64(a.Value, b.Value))
	case a.Known:
		return a
	case b.Known:
		return b
	default:
		return UnknownUsed()
	}
}

// RecommendQuotas produces per-namespace quota recommendations from deposited snapshots.
// Query/persist stay in the product. ApplyQuotaSavings is a separate call after this returns.
func RecommendQuotas(
	snapshots []NamespaceQuotaSnapshot,
	aggregates map[string]ContainerQuotaAggregate,
	orgID, clusterUUID string,
	cfg QuotaRecConfig,
) []QuotaRec {
	var recs []QuotaRec
	for _, snap := range snapshots {
		if !snap.hasHardLimits() {
			continue
		}
		agg := aggregates[snap.Namespace]
		recs = append(recs, ComputeQuotaRecommendation(orgID, clusterUUID, snap, agg, cfg))
	}
	return recs
}

// ComputeQuotaRecommendation exposes quota recommendation math for API reprojection.
func ComputeQuotaRecommendation(orgID, clusterUUID string, snap NamespaceQuotaSnapshot, agg ContainerQuotaAggregate, cfg QuotaRecConfig) QuotaRec {
	rec := QuotaRec{
		OrgID:       orgID,
		ClusterUUID: clusterUUID,
		Namespace:   snap.Namespace,
		QuotaName:   snap.QuotaName,
		Snapshot:    snap,
		HeadroomBP:  cfg.HeadroomBasisPoints,
		Currency:    cfg.Currency,
	}

	// CPU/memory recommendations are derived independently from the container
	// aggregate. Unknown quota used does not suppress an independently known
	// aggregate; an incomplete aggregate does not become a known zero.
	rec.Recommended = QuotaResourceBundle{
		CPURequestMillicores: applyHeadroom(agg.CPURequestSumMC, cfg.HeadroomBasisPoints),
		CPULimitMillicores:   applyHeadroom(agg.CPULimitSumMC, cfg.HeadroomBasisPoints),
		MemoryRequestBytes:   applyHeadroom(agg.MemoryRequestSumBytes, cfg.HeadroomBasisPoints),
		MemoryLimitBytes:     applyHeadroom(agg.MemoryLimitSumBytes, cfg.HeadroomBasisPoints),
	}
	rec.RecommendedKnown = rec.RecommendedKnown.
		With(knownBit(UsedInputCPURequest, agg.ResourceKnown(UsedInputCPURequest))).
		With(knownBit(UsedInputCPULimit, agg.ResourceKnown(UsedInputCPULimit))).
		With(knownBit(UsedInputMemoryRequest, agg.ResourceKnown(UsedInputMemoryRequest))).
		With(knownBit(UsedInputMemoryLimit, agg.ResourceKnown(UsedInputMemoryLimit)))

	storageRecommended := applyHeadroomUsed(snap.StorageRequestUsedBytes, cfg.HeadroomBasisPoints)
	podsRecommended := applyHeadroomUsed(snap.PodsUsed, cfg.HeadroomBasisPoints)
	rec.Recommended.StorageRequestBytes = storageRecommended.Value
	rec.Recommended.Pods = podsRecommended.Value
	if storageRecommended.Known {
		rec.RecommendedKnown = rec.RecommendedKnown.With(UsedInputStorageRequest)
	}
	if podsRecommended.Known {
		rec.RecommendedKnown = rec.RecommendedKnown.With(UsedInputPods)
	}

	// Exact final numerators require both the quota observation and the
	// container aggregate. The independent lower bounds are computed separately
	// for high-signal detection and never feed exact sizing or utilization.
	aggCPURequest := knownUsedOperand(agg.ResourceKnown(UsedInputCPURequest), agg.CPURequestSumMC)
	aggCPULimit := knownUsedOperand(agg.ResourceKnown(UsedInputCPULimit), agg.CPULimitSumMC)
	aggMemRequest := knownUsedOperand(agg.ResourceKnown(UsedInputMemoryRequest), agg.MemoryRequestSumBytes)
	aggMemLimit := knownUsedOperand(agg.ResourceKnown(UsedInputMemoryLimit), agg.MemoryLimitSumBytes)

	cpuRequestUsed := maxKnown(snap.CPURequestUsedMC, aggCPURequest)
	cpuLimitUsed := maxKnown(snap.CPULimitUsedMC, aggCPULimit)
	memRequestUsed := maxKnown(snap.MemoryRequestUsedBytes, aggMemRequest)
	memLimitUsed := maxKnown(snap.MemoryLimitUsedBytes, aggMemLimit)
	storageUsed := maxKnown(snap.StorageRequestUsedBytes, storageRecommended)
	podsUsed := maxKnown(snap.PodsUsed, podsRecommended)

	cpuRequestLower := maxKnownLowerBound(snap.CPURequestUsedMC, aggCPURequest)
	cpuLimitLower := maxKnownLowerBound(snap.CPULimitUsedMC, aggCPULimit)
	memRequestLower := maxKnownLowerBound(snap.MemoryRequestUsedBytes, aggMemRequest)
	memLimitLower := maxKnownLowerBound(snap.MemoryLimitUsedBytes, aggMemLimit)
	storageLower := maxKnownLowerBound(snap.StorageRequestUsedBytes, storageRecommended)
	podsLower := maxKnownLowerBound(snap.PodsUsed, podsRecommended)

	rec.Utilization = namespaceUtilizationBP(
		snap, cpuRequestUsed, cpuLimitUsed, memRequestUsed, memLimitUsed, storageUsed, podsUsed,
	)

	publicOperands := namespacePublicOperands(snap, cpuRequestUsed, cpuLimitUsed, memRequestUsed, memLimitUsed, storageUsed, podsUsed)
	publicMax, publicMaxKnown, publicUnknown := summarizeOperands(publicOperands[:])
	objectUnknown := snap.ObjectCountHard > 0 && !snap.ObjectCountUsed.Known
	rec.CapacityComplete = !publicUnknown

	rec.RiskLevel = classifyQuotaRisk(rec.Utilization, cfg)
	publicType, publicFreed := classifyQuotaRecommendation(
		snap, rec.Recommended, rec.RecommendedKnown, rec.Utilization, cfg,
	)
	if publicUnknown {
		// Public economics may not be claimed from incomplete public operands.
		publicType = QuotaRecTypeUnknown
		publicFreed = QuotaCapacityFreed{}
	}
	rec.PublicRecommendationType = publicType
	rec.RecommendationType, rec.CapacityFreed = publicType, publicFreed
	if !rec.CapacityComplete {
		// A partial capacity claim is not a claim at all.
		rec.CapacityFreed = QuotaCapacityFreed{}
	}

	// Independent high-signal operands: when the exact max is unknown because
	// one side is unknown, the known side still bounds the result from below.
	// This can justify a final raise/high, but never exact utilization, public
	// economics, or notifications unsupported by observed evidence.
	highOperands := namespacePublicOperands(
		snap, cpuRequestLower, cpuLimitLower, memRequestLower, memLimitLower, storageLower, podsLower,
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
		// Fail closed. Unknown cannot fabricate a verdict, but independently
		// observed notifications are still derived below from known values.
		rec.RiskLevel = QuotaRiskUnknown
		rec.RecommendationType = QuotaRecTypeUnknown
		if !rec.CapacityComplete {
			rec.CapacityFreed = QuotaCapacityFreed{}
		}
	}
	rec.NotificationCodes = QuotaNotificationCodes(snap, rec)

	reason := rec.RecommendationType
	if rec.RecommendationType == QuotaRecTypeUnknown {
		reason = QuotaReasonUsedUnknown
		if !publicUnknown && objectUnknown {
			reason = QuotaReasonObjectCountUsedUnknown
		}
	}
	// The exact public max is unknown when any participating operand is
	// unknown: the known subset is only a lower bound. Reporting it as the
	// exact factor would turn an unknown operand into a fabricated verdict
	// input on the explanation surface.
	exactPublicMaxKnown := publicMaxKnown && !publicUnknown
	explInt64, explMaxUtil := quotaExplPtrs(
		agg.CPURequestSumMC, agg.ResourceKnown(UsedInputCPURequest),
		agg.MemoryRequestSumBytes, agg.ResourceKnown(UsedInputMemoryRequest),
		cpuRequestUsed.Value, cpuRequestUsed.Known,
		publicMax, exactPublicMaxKnown,
	)
	rec.Expl = types.QuotaExplanationFactors{
		HeadroomBP:           int32(cfg.HeadroomBasisPoints), //nolint:gosec // G115: configured basis points bounded 0-10000
		ContainerCPUSumMC:    explInt64[0],
		ContainerMemSumBytes: explInt64[1],
		SignalCCPUUsedMC:     explInt64[2],
		MaxUtilizationBP:     explMaxUtil,
		RiskLevel:            rec.RiskLevel,
		RecommendationReason: reason,
	}

	return rec
}

// ResolvePublicRecommendationType reconstructs only the pre-verdict public
// classification from the formula inputs that are persisted on a
// recommendation row. It does not rerun sizing or the final verdict, so
// object-count-only unknowns keep their public tightening economics without
// changing the final verdict/risk/reason.
func (r QuotaRec) ResolvePublicRecommendationType(cfg QuotaRecConfig) string {
	if !r.CapacityComplete {
		return QuotaRecTypeUnknown
	}
	publicType, _ := classifyQuotaRecommendation(
		r.Snapshot, r.Recommended, r.RecommendedKnown, r.Utilization, cfg,
	)
	return publicType
}

func knownBit(bit UsedInputMask, known bool) UsedInputMask {
	if known {
		return bit
	}
	return 0
}

func knownInt64Ptr(known bool, value int64) *int64 {
	if !known {
		return nil
	}
	v := value
	return &v
}

func knownInt32Ptr(known bool, value int) *int32 {
	if !known {
		return nil
	}
	v := int32(value) //nolint:gosec // G115: utilization basis points bounded by input ratios
	return &v
}

func knownIntPtr(known bool, value int) *int {
	if !known {
		return nil
	}
	v := value
	return &v
}

func utilizationBPValue(used UsedValue, hard int64) (int, bool) {
	if !used.Known || hard <= 0 {
		return 0, false
	}
	return int((used.Value * 10000) / hard), true
}

// namespaceUtilizationBP materializes the public utilization pointers. The
// complete-input fast path uses two exact-sized backing arrays; sparse inputs
// retain the per-value allocation behavior so absent operands stay nil.
func namespaceUtilizationBP(
	snap NamespaceQuotaSnapshot,
	cpuRequest, cpuLimit, memRequest, memLimit, storage, pods UsedValue,
) QuotaUtilizationBP {
	cpuRequestBP, cpuRequestKnown := utilizationBPValue(cpuRequest, snap.CPURequestHardMC)
	cpuLimitBP, cpuLimitKnown := utilizationBPValue(cpuLimit, snap.CPULimitHardMC)
	memRequestBP, memRequestKnown := utilizationBPValue(memRequest, snap.MemoryRequestHardBytes)
	memLimitBP, memLimitKnown := utilizationBPValue(memLimit, snap.MemoryLimitHardBytes)
	storageBP, storageKnown := utilizationBPValue(storage, snap.StorageRequestHardBytes)
	podsBP, podsKnown := utilizationBPValue(pods, snap.PodsHard)
	objectBP, objectKnown := utilizationBPValue(snap.ObjectCountUsed, snap.ObjectCountHard)

	if cpuRequestKnown && cpuLimitKnown && memRequestKnown && memLimitKnown &&
		storageKnown && podsKnown && objectKnown {
		first := &[3]int{cpuRequestBP, cpuLimitBP, memRequestBP}
		second := &[4]int{memLimitBP, storageBP, podsBP, objectBP}
		return QuotaUtilizationBP{
			CPURequestBP:     &first[0],
			CPULimitBP:       &first[1],
			MemoryRequestBP:  &first[2],
			MemoryLimitBP:    &second[0],
			StorageRequestBP: &second[1],
			PodsBP:           &second[2],
			ObjectCountBP:    &second[3],
		}
	}

	return QuotaUtilizationBP{
		CPURequestBP:     knownIntPtr(cpuRequestKnown, cpuRequestBP),
		CPULimitBP:       knownIntPtr(cpuLimitKnown, cpuLimitBP),
		MemoryRequestBP:  knownIntPtr(memRequestKnown, memRequestBP),
		MemoryLimitBP:    knownIntPtr(memLimitKnown, memLimitBP),
		StorageRequestBP: knownIntPtr(storageKnown, storageBP),
		PodsBP:           knownIntPtr(podsKnown, podsBP),
		ObjectCountBP:    knownIntPtr(objectKnown, objectBP),
	}
}

type quotaExplIntBlock struct {
	int64Values [3]int64
	int32Value  int32
}

// quotaExplPtrs packs the four nullable explanation scalars into one backing
// block when all are present; sparse inputs keep their original nil/allocation
// shape. The fields remain distinct typed pointers for the public structs.
func quotaExplPtrs(
	value0 int64, known0 bool,
	value1 int64, known1 bool,
	value2 int64, known2 bool,
	value32 int, known32 bool,
) ([3]*int64, *int32) {
	if known0 && known1 && known2 && known32 {
		block := &quotaExplIntBlock{
			int64Values: [3]int64{value0, value1, value2},
			int32Value:  int32(value32), //nolint:gosec // G115: utilization basis points bounded by input ratios
		}
		return [3]*int64{
			&block.int64Values[0],
			&block.int64Values[1],
			&block.int64Values[2],
		}, &block.int32Value
	}

	return [3]*int64{
		knownInt64Ptr(known0, value0),
		knownInt64Ptr(known1, value1),
		knownInt64Ptr(known2, value2),
	}, knownInt32Ptr(known32, value32)
}

// finalUsedWithOperand returns max(used, operand) only when both are known.
func finalUsedWithOperand(used UsedValue, operandKnown bool, operand int64) UsedValue {
	if !operandKnown {
		return UnknownUsed()
	}
	return maxWithUsed(used, operand)
}

func namespacePublicOperands(
	snap NamespaceQuotaSnapshot,
	cpuRequest, cpuLimit, memRequest, memLimit, storage, pods UsedValue,
) [6]usedHardOperand {
	return [6]usedHardOperand{
		{used: cpuRequest, hard: snap.CPURequestHardMC},
		{used: cpuLimit, hard: snap.CPULimitHardMC},
		{used: memRequest, hard: snap.MemoryRequestHardBytes},
		{used: memLimit, hard: snap.MemoryLimitHardBytes},
		{used: storage, hard: snap.StorageRequestHardBytes},
		{used: pods, hard: snap.PodsHard},
	}
}

// summarizeOperands is the single fixed-size operand accumulator. It returns
// the largest known utilization, whether any participating operand is known,
// and whether any participating operand is unknown. Fixed-size arrays keep the
// formula allocation-free; slices are views over caller-owned arrays.
func summarizeOperands(operands []usedHardOperand) (maxBP int, maxKnown, unknown bool) {
	for _, operand := range operands {
		if operand.hard <= 0 {
			continue
		}
		if !operand.used.Known {
			unknown = true
			continue
		}
		bp := int((operand.used.Value * 10000) / operand.hard)
		if !maxKnown || bp > maxBP {
			maxBP = bp
		}
		maxKnown = true
	}
	return maxBP, maxKnown, unknown
}

// applyHeadroom scales value by headroomBP basis points (e.g., 11000 = 110%).
// Integer division truncates fractional results, so very small values (e.g., 1 mc
// at 10% headroom) receive zero additional headroom. This is acceptable because
// production quotas are in the hundreds-to-thousands range.
func applyHeadroom(value int64, headroomBP int) int64 {
	if value <= 0 {
		return 0
	}
	return (value * int64(headroomBP)) / 10000
}

// applyHeadroomUsed applies headroom only to a known used observation.
// Unknown stays unknown; observed zero remains a known zero.
func applyHeadroomUsed(used UsedValue, headroomBP int) UsedValue {
	if !used.Known {
		return UnknownUsed()
	}
	return KnownUsed(applyHeadroom(used.Value, headroomBP))
}

// maxWithUsed returns max(used, other) when used is known. Unknown used stays
// unknown so an independent operand cannot become an exact lower bound.
func maxWithUsed(used UsedValue, other int64) UsedValue {
	if !used.Known {
		return UnknownUsed()
	}
	return KnownUsed(maxInt64(used.Value, other))
}

// maxKnownUtilization returns the largest utilization among participating
// operands (hard > 0 and known numerator). Observed zero participates and
// makes known=true; known=false means every participating numerator is
// unknown. No participating operand also returns known=false.
func maxKnownUtilization(operands ...usedHardOperand) (int, bool) {
	maxBP, known, _ := summarizeOperands(operands)
	return maxBP, known
}

// UtilizationBP returns used/hard as basis points, or nil when hard is unset.
func UtilizationBP(used, hard int64) *int {
	if hard <= 0 {
		return nil
	}
	bp := int((used * 10000) / hard)
	return &bp
}

func utilizationBP(used, hard int64) *int {
	return UtilizationBP(used, hard)
}

// maxUtilizationBP is the namespace PUBLIC max: six public resources, never
// object count. Nil/unknown utilization does not become a known zero.
func maxUtilizationBP(util QuotaUtilizationBP) int {
	maxBP := 0
	known := false
	for _, v := range []*int{
		util.CPURequestBP, util.CPULimitBP, util.MemoryRequestBP, util.MemoryLimitBP,
		util.StorageRequestBP, util.PodsBP,
	} {
		if v == nil {
			continue
		}
		if !known || *v > maxBP {
			maxBP = *v
		}
		known = true
	}
	return maxBP
}

// maxVerdictUtilizationBP includes object count for risk, raise, and blocking
// classification only.
func maxVerdictUtilizationBP(util QuotaUtilizationBP) int {
	maxBP := maxUtilizationBP(util)
	if util.ObjectCountBP != nil && *util.ObjectCountBP > maxBP {
		maxBP = *util.ObjectCountBP
	}
	return maxBP
}

func classifyQuotaRisk(util QuotaUtilizationBP, cfg QuotaRecConfig) string {
	maxBP := maxVerdictUtilizationBP(util)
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

func classifyQuotaRecommendation(
	snap NamespaceQuotaSnapshot,
	recommended QuotaResourceBundle,
	recommendedKnown UsedInputMask,
	util QuotaUtilizationBP,
	cfg QuotaRecConfig,
) (string, QuotaCapacityFreed) {
	freed := QuotaCapacityFreed{}
	needsRaise := maxVerdictUtilizationBP(util) >= cfg.HighRiskThresholdBP

	cpuTighten := recommendedKnown.Has(UsedInputCPURequest) && snap.CPURequestHardMC > 0 &&
		recommended.CPURequestMillicores > 0 && recommended.CPURequestMillicores < snap.CPURequestHardMC
	memTighten := recommendedKnown.Has(UsedInputMemoryRequest) && snap.MemoryRequestHardBytes > 0 &&
		recommended.MemoryRequestBytes > 0 && recommended.MemoryRequestBytes < snap.MemoryRequestHardBytes
	storageTighten := recommendedKnown.Has(UsedInputStorageRequest) && snap.StorageRequestHardBytes > 0 &&
		recommended.StorageRequestBytes > 0 && recommended.StorageRequestBytes < snap.StorageRequestHardBytes
	podsTighten := recommendedKnown.Has(UsedInputPods) && snap.PodsHard > 0 &&
		recommended.Pods > 0 && recommended.Pods < snap.PodsHard

	if cpuTighten {
		freed.CPUMillicores = snap.CPURequestHardMC - recommended.CPURequestMillicores
	}
	if memTighten {
		freed.MemoryBytes = snap.MemoryRequestHardBytes - recommended.MemoryRequestBytes
	}
	if storageTighten {
		freed.StorageBytes = snap.StorageRequestHardBytes - recommended.StorageRequestBytes
	}
	if podsTighten {
		freed.PodsFreed = snap.PodsHard - recommended.Pods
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

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
