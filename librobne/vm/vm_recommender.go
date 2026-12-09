package vm

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/fixedpoint"
	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

const (
	vmEngineCost        = "cost"
	vmEnginePerformance = "performance"

	vmSeriesComputeOptimized = "compute-optimized"
	vmSeriesMemoryOptimized  = "memory-optimized"
	vmSeriesGeneralPurpose   = "general-purpose"

	vmIOHintHigh = "high-io"

	kibPerGiB = 1024 * 1024

	vmMinSamplesPerDay          = 20
	vmMinAgentSamplesPercentile = 20
	vmAgentStableRatio          = 0.80
	vmMinFilesystemDaysForA     = 2
)

// RecommendVM computes a VM recommendation from aggregated daily digests.
//
// now is the run clock. The term window ends on now (day-granular), not on the
// newest digest, so a VM whose data stopped before the window contributes no
// recommendation for that term (#1013). last_recommended_at is stamped with
// now: a recommendation always describes the window ending at the run date.
func RecommendVM(
	digests []Digest,
	cfg VMRecConfig,
	term TermWindow,
	engine string,
	clusterTypes []InstanceType,
	prefCtx *VMPreferenceContext,
	clusterCtx *ClusterContext,
	nodeMemGiBByNode map[string]float64,
	now time.Time,
) (*Recommendation, error) {
	if len(digests) == 0 {
		return nil, fmt.Errorf("recommend VM: no digests")
	}

	windowed := filterVMDigestsByWindow(digests, term.LookbackDays, now)
	if len(windowed) < term.MinDataDays {
		return nil, nil
	}

	latest := latestVMDigest(windowed)
	guestOS := strings.TrimSpace(latest.GuestOS)
	unknownOS := guestOS == ""
	isWindows := !unknownOS && vmIsWindows(guestOS)

	orgID := latest.OrgID
	clusterUUID := latest.ClusterUUID

	currentVCPU := vmCurrentVCPU(latest)
	currentMemGiB := vmCurrentMemoryGiB(latest)
	currentDiskGiB := vmCurrentDiskGiB(latest)

	abandonedMinDays := int(cfg.AbandonedMinDays)
	if abandonedMinDays < 1 {
		abandonedMinDays = 1
	}
	isAbandoned := DetectVMAbandoned(windowed, abandonedMinDays)

	var (
		isPowerOffCandidate bool
		powerOffIdleRatioBP *int32
	)
	if !isAbandoned {
		if candidate, idleRatio := DetectPowerOffCandidate(windowed, cfg); candidate && idleRatio != nil {
			isPowerOffCandidate = true
			bp := PowerOffIdleRatioBasisPoints(*idleRatio)
			powerOffIdleRatioBP = &bp
		}
	}

	idleCPUThreshold := cfg.IdleCPUMC
	idleMemKiB := cfg.IdleMemoryMiB * 1024
	if isWindows {
		idleCPUThreshold = cfg.IdleCPUMCWindows
		idleMemKiB = cfg.IdleMemoryMiBWindows * 1024
	}

	confidence, useAgentData := DetermineVMConfidence(windowed)
	guestAgentDetected := vmLatestDayGuestAgentStable(windowed)
	agentInterrupted := vmAgentInterrupted(windowed, useAgentData)

	useP99CPU := engine == vmEnginePerformance
	maxCPUP95 := vmMaxCPUUsage(windowed, useP99CPU)
	maxMemKiB := vmMaxMemoryUsageKiB(windowed, engine, cfg, useAgentData, isWindows)

	isIdle := !isAbandoned && maxCPUP95 < idleCPUThreshold && maxMemKiB < idleMemKiB

	memFloorGiB := cfg.LinuxMemoryFloorGiB
	if isWindows {
		memFloorGiB = cfg.WindowsMemoryFloorGiB
	}

	var (
		recommendedVCPU      int32
		recommendedMemGiB    int32
		rawRecommendedVCPU   int32
		rawRecommendedMemGiB int32
		downsizeHeld         bool
		cpuMarginBP          int32
		memMarginBP          int32
		sizingBranch         string
	)

	if isAbandoned {
		recommendedVCPU = 0
		recommendedMemGiB = 0
		rawRecommendedVCPU = 0
		rawRecommendedMemGiB = 0
		sizingBranch = "abandoned"
	} else if isIdle {
		recommendedVCPU = 1
		recommendedMemGiB = memFloorGiB
		rawRecommendedVCPU = recommendedVCPU
		rawRecommendedMemGiB = recommendedMemGiB
		sizingBranch = "idle"
	} else {
		cpuMargin := vmResolveCPUMargin(cfg, engine, windowed, useP99CPU)
		cpuMarginBP = int32(cpuMargin * float64(fixedpoint.BasisPointsScale))
		memMarginBP = int32(cfg.MemMarginMin * float64(fixedpoint.BasisPointsScale))

		recommendedMC := float64(maxCPUP95) * (1 + cpuMargin)
		rawRecommendedVCPU = int32(math.Max(1, math.Ceil(recommendedMC/1000.0)))

		if useAgentData {
			peakActualKiB := vmPeakActualMemoryKiB(windowed, engine, cfg, isWindows)
			recommendedKiB := float64(peakActualKiB) * (1 + cfg.MemMarginMin)
			rawRecommendedMemGiB = int32(math.Max(1, math.Ceil(recommendedKiB/kibPerGiB)))
		} else {
			memMargin := cfg.MemMarginMin
			recommendedKiB := float64(maxMemKiB) * (1 + memMargin)
			rawRecommendedMemGiB = int32(math.Max(1, math.Ceil(recommendedKiB/kibPerGiB)))
		}

		if rawRecommendedMemGiB < memFloorGiB {
			rawRecommendedMemGiB = memFloorGiB
		}

		recommendedVCPU = rawRecommendedVCPU
		recommendedMemGiB = rawRecommendedMemGiB

		var memHeld bool
		recommendedVCPU, downsizeHeld = applyVMDownsizeHysteresisVCPU(
			currentVCPU, recommendedVCPU, rawRecommendedVCPU, cfg, engine, windowed, useP99CPU,
		)
		recommendedMemGiB, memHeld = applyVMDownsizeHysteresisMemory(
			currentMemGiB, recommendedMemGiB, rawRecommendedMemGiB, cfg, engine, windowed,
			useAgentData, isWindows, useP99CPU,
		)
		if memHeld {
			downsizeHeld = true
		}
		if downsizeHeld {
			sizingBranch = "active_downsize"
		} else {
			sizingBranch = "active"
		}
	}

	crashLoopRestarts := vmSumRestartCounts(windowed)
	crashThreshold := cfg.CrashLoopRestartThreshold
	if crashThreshold < 1 {
		crashThreshold = 1
	}
	crashLoopDetected := crashLoopRestarts >= crashThreshold

	windowsUpdateSpike := false
	if isWindows {
		windowsUpdateSpike = vmDetectWindowsUpdateSpike(windowed)
	}

	stabilityDays := cfg.DownsizeStabilityDays
	if stabilityDays < 1 {
		stabilityDays = 3
	}

	isNetworkBound := cfg.EnableNetworkSeries && vmClassifySeriesNetwork(windowed, cfg) && vmCPUMemRatioBalanced(recommendedVCPU, recommendedMemGiB)

	ioRead, ioWrite, ioReadBPS, ioWriteBPS, ioHint := vmIOProfile(windowed, cfg)
	ioPattern := ClassifyIOPattern(windowed, cfg)

	var diskDaysUntilFull *int32
	var diskGrowthGiBPerDay *float64
	var diskExpandGiB *int32
	var hypervisorDiskGrowth bool
	if confidence != "low" {
		diskDaysUntilFull, diskGrowthGiBPerDay, diskExpandGiB, hypervisorDiskGrowth =
			vmDiskProjection(windowed, cfg)
	}

	gpuAnalysis := analyzeVMGPU(windowed, cfg)

	var (
		recommendedInstanceType *string
		recommendedSeries       *string
	)

	var currentInstanceType *string
	if match := RecognizeInstanceTypeExact(currentVCPU, currentMemGiB, clusterTypes); match != nil {
		currentInstanceType = &match.Name
	}

	gpuCountForMatch := gpuAnalysis.GPUCount
	if gpuAnalysis.ActiveGPUCount > 0 {
		gpuCountForMatch = gpuAnalysis.ActiveGPUCount
	}

	if cfg.EnableInstanceTypeMatching {
		hasPreferenceOverride := prefCtx != nil && prefCtx.SeriesForVM(latest.Namespace, latest.VMName, "") != ""
		var currentMatch *InstanceType
		if currentInstanceType != nil {
			currentMatch = LookupInstanceTypeByName(*currentInstanceType, clusterTypes)
		}
		// #1160: the equal-size shortcut pins the current type, so it has to
		// honour the GPU verdict too — an all-idle VM right-sized at its current
		// size must not keep a GPU type, and a VM that still uses a GPU must not
		// stay on a CPU-only one (V21-LEG1-S21-02, V21-LEG5-ENGINE-02-S21).
		equalSized := recommendedVCPU == currentVCPU && recommendedMemGiB == currentMemGiB &&
			currentInstanceType != nil && !hasPreferenceOverride &&
			vmInstanceSatisfiesGPU(currentMatch, gpuAnalysis, gpuCountForMatch)
		if equalSized {
			recommendedInstanceType = currentInstanceType
			if currentMatch != nil {
				recommendedSeries = &currentMatch.Series
			}
		} else {
			preferredSeries := vmClassifySeries(windowed, recommendedVCPU, recommendedMemGiB, isIdle, cfg)
			if gpuAnalysis.RequireGPUInstance {
				preferredSeries = vmSeriesGPU
			}
			preferredSeries = prefCtx.SeriesForVM(latest.Namespace, latest.VMName, preferredSeries)
			if match := MatchInstanceType(
				recommendedVCPU, recommendedMemGiB, preferredSeries, clusterTypes,
				gpuAnalysis.RequireGPUInstance, gpuCountForMatch, gpuAnalysis.MinGPUMemoryGiB,
				cfg.EnableNetworkSeries,
			); match != nil {
				recommendedInstanceType = &match.Name
				recommendedSeries = &match.Series
			} else {
				recommendedSeries = &preferredSeries
			}
		}
	}

	category := vmDeriveCategory(isAbandoned, isPowerOffCandidate, isIdle,
		currentVCPU, currentMemGiB, recommendedVCPU, recommendedMemGiB)

	notifications := vmBuildNotifications(vmNotificationParams{
		IsIdle:                  isIdle,
		IsAbandoned:             isAbandoned,
		AbandonedDays:           len(windowed),
		IsOversized:             category == VMCategoryOversized,
		GuestAgentDetected:      guestAgentDetected,
		AgentInterrupted:        agentInterrupted,
		LowConfidence:           confidence == "low",
		IOHint:                  ioHint,
		IOPattern:               ioPattern,
		DiskDaysUntilFull:       diskDaysUntilFull,
		DiskGrowthGiBPerDay:     diskGrowthGiBPerDay,
		HypervisorDiskGrowth:    hypervisorDiskGrowth,
		RecommendedInstanceType: recommendedInstanceType,
		RecommendedSeries:       recommendedSeries,
		IsNetworkBound:          isNetworkBound,
		FilesystemUsedPct:       vmLatestFilesystemUsedPct(windowed),
		UnknownOS:               unknownOS,
		WindowsUpdateSpike:      windowsUpdateSpike,
		CrashLoopRestarts:       vmCrashLoopNotificationCount(crashLoopDetected, crashLoopRestarts),
		DownsizeHeld:            downsizeHeld,
		DownsizeStabilityDays:   stabilityDays,
	})
	notifications = appendVMGPUNotifications(notifications, gpuAnalysis.NotificationCodes)

	if cfg.NetworkQoSEnabled {
		notifications = appendVMPlacementNotifications(
			notifications, EvaluateNetworkQoS(latest, isNetworkBound, cfg),
		)
	}

	if cfg.StorageTieringEnabled {
		notifications = appendVMPlacementNotifications(
			notifications, EvaluateStorageTiering(windowed, cfg),
		)
	}

	var placementNotifs []VMNotification
	isRedundantPlacement := false
	hasSharedStorage := false
	numaOversized := false
	if clusterCtx != nil && len(clusterCtx.Latest) > 0 {
		placementNotifs = append(placementNotifs, DetectSameNodeRedundancy(clusterCtx.Latest, latest, cfg)...)
		pvcNotifs, _ := DetectSharedPVCs(clusterCtx, latest, cfg)
		placementNotifs = append(placementNotifs, pvcNotifs...)
		numaCapGiB := resolveNUMANodeMemoryGiB(latest.NodeName, nodeMemGiBByNode, cfg)
		if n := CheckNUMAFit(float64(recommendedMemGiB), numaCapGiB); n != nil {
			placementNotifs = append(placementNotifs, *n)
		}
		isRedundantPlacement, hasSharedStorage, numaOversized = vmPlacementFlagsFromNotifications(placementNotifs)
	}
	notifications = appendVMPlacementNotifications(notifications, placementNotifs)

	dataDays := len(windowed)
	guestAgentUsed := useAgentData
	idleDetected := isIdle
	abandonedDetected := isAbandoned
	powerOffCandidate := isPowerOffCandidate
	gpuAction := gpuAnalysis.Action
	gpuRationale := gpuAnalysis.GPUTimeSliceRationale
	rec := &Recommendation{
		OrgID:                      orgID,
		ClusterUUID:                clusterUUID,
		VMName:                     latest.VMName,
		Namespace:                  latest.Namespace,
		NodeName:                   latest.NodeName,
		GuestOS:                    guestOS,
		CurrentVCPU:                currentVCPU,
		CurrentMemoryGiB:           currentMemGiB,
		CurrentDiskGiB:             currentDiskGiB,
		CurrentInstanceType:        currentInstanceType,
		RecommendedVCPU:            recommendedVCPU,
		RecommendedMemoryGiB:       recommendedMemGiB,
		RecommendedDiskGiB:         diskExpandGiB,
		RecommendedInstanceType:    recommendedInstanceType,
		RecommendedSeries:          recommendedSeries,
		GuestAgentDetected:         guestAgentDetected,
		Confidence:                 confidence,
		Term:                       term.Name,
		Engine:                     engine,
		Category:                   category,
		PowerOffIdleRatio:          powerOffIdleRatioBP,
		IsNetworkBound:             isNetworkBound,
		IsRedundantPlacement:       isRedundantPlacement,
		HasSharedStorage:           hasSharedStorage,
		NUMAOversized:              numaOversized,
		IOReadIOPSP95:              ioRead,
		IOWriteIOPSP95:             ioWrite,
		IOReadBPS95:                ioReadBPS,
		IOWriteBPS95:               ioWriteBPS,
		IOHint:                     ioHint,
		IOPattern:                  ioPattern,
		DiskDaysUntilFull:          diskDaysUntilFull,
		DiskGrowthGiBPerDay:        diskGrowthGiBPerDay,
		DiskRecommendedExpandGiB:   diskExpandGiB,
		Notifications:              notifications,
		GPUCount:                   gpuAnalysis.GPUCount,
		GPUModel:                   gpuAnalysis.GPUModel,
		GPUClassification:          gpuAnalysis.Classification,
		RecommendedGPUAction:       gpuAnalysis.Action,
		RecommendedGPUProfile:      gpuAnalysis.Profile,
		RecommendedTimeSliceCount:  gpuAnalysis.RecommendedTimeSliceCount,
		GPUTimeSliceConfidence:     gpuAnalysis.GPUTimeSliceConfidence,
		GPUTimeSliceRationale:      gpuAnalysis.GPUTimeSliceRationale,
		RecommendedVGPUProfile:     gpuAnalysis.RecommendedVGPUProfile,
		GPUUtilizationAvgBP:        gpuAnalysis.UtilizationAvgBP,
		LastRecommendedAt:          now,
		CreatedAt:                  now,
		UpdatedAt:                  now,
		ExplDataDays:               vmIntPtr(dataDays),
		ExplMaxCPUUsageMC:          vmInt64Ptr(int64(maxCPUP95)),
		ExplMaxMemUsageKiB:         vmInt64Ptr(maxMemKiB),
		ExplCPUMarginBP:            vmInt32Ptr(cpuMarginBP),
		ExplMemMarginBP:            vmInt32Ptr(memMarginBP),
		ExplRawRecommendedVCPU:     vmInt32Ptr(rawRecommendedVCPU),
		ExplRawRecommendedMemGiB:   vmInt32Ptr(rawRecommendedMemGiB),
		ExplDownsizeHysteresisHeld: &downsizeHeld,
		ExplGuestAgentUsed:         &guestAgentUsed,
		ExplIdleDetected:           &idleDetected,
		ExplAbandonedDetected:      &abandonedDetected,
		ExplPowerOffCandidate:      &powerOffCandidate,
		ExplSizingBranch:           vmStringPtr(sizingBranch),
		ExplGPUAction:              vmStringPtr(gpuAction),
		ExplGPURationale:           vmStringPtr(gpuRationale),
	}

	return rec, nil
}

func vmIsWindows(guestOS string) bool {
	return strings.Contains(strings.ToLower(guestOS), "windows")
}

// filterVMDigestsByWindow keeps the digests inside the term window that ends
// on the run date, day-granular: [now-(windowDays-1), now]. The end must be the
// run date, not the newest digest, or a VM whose data stopped weeks ago is
// sized from a window nobody observed recently (#1013).
func filterVMDigestsByWindow(rows []Digest, windowDays int, now time.Time) []Digest {
	if len(rows) == 0 || windowDays < 1 {
		return nil
	}
	endDay := now.Truncate(24 * time.Hour)
	cutoffDay := endDay.AddDate(0, 0, -(windowDays - 1))

	out := make([]Digest, 0, len(rows))
	for _, r := range rows {
		d := r.BucketDate.Truncate(24 * time.Hour)
		if d.Before(cutoffDay) || d.After(endDay) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func latestVMDigest(rows []Digest) Digest {
	best := rows[0]
	for _, r := range rows[1:] {
		if r.BucketDate.After(best.BucketDate) {
			best = r
		}
	}
	return best
}

func vmCurrentVCPU(d Digest) int32 {
	mc := d.CPURequestMC
	if d.CPULimitMC > mc {
		mc = d.CPULimitMC
	}
	if mc <= 0 {
		return 1
	}
	return int32(math.Max(1, math.Ceil(float64(mc)/1000.0)))
}

func vmCurrentMemoryGiB(d Digest) int32 {
	if d.MemRequestKiB <= 0 {
		return 1
	}
	return int32(math.Max(1, math.Ceil(float64(d.MemRequestKiB)/float64(kibPerGiB))))
}

func vmCurrentDiskGiB(d Digest) *int32 {
	if d.DiskAllocatedMaxBytes <= 0 {
		return nil
	}
	gib := int32(math.Ceil(float64(d.DiskAllocatedMaxBytes) / float64(1024*1024*1024)))
	return &gib
}

func vmMaxCPUUsage(days []Digest, useP99 bool) int64 {
	var peak int64
	for _, d := range days {
		v := d.CPUUsageP95MC
		if useP99 {
			v = d.CPUUsageP99MC
		}
		if v > peak {
			peak = v
		}
	}
	return peak
}

// DetermineVMConfidence evaluates guest-agent stability across digests in the term window.
// Digests should cover the lookback window; the latest bucket_date drives the decision.
func DetermineVMConfidence(digests []Digest) (confidence string, useAgentData bool) {
	if len(digests) == 0 {
		return "low", false
	}

	sorted := append([]Digest(nil), digests...)
	sortVMDigestsByDate(sorted)
	latest := sorted[len(sorted)-1]

	if latest.SampleCount < vmMinSamplesPerDay {
		return "low", false
	}

	if latest.AgentSampleCount > 0 && latest.SampleCount > 0 {
		agentRatio := float64(latest.AgentSampleCount) / float64(latest.SampleCount)
		if agentRatio >= vmAgentStableRatio {
			return "high", true
		}
	}

	for _, d := range sorted {
		if d.AgentSampleCount > 0 {
			return "moderate", false
		}
	}

	return "moderate", false
}

func vmLatestDayGuestAgentStable(days []Digest) bool {
	if len(days) == 0 {
		return false
	}
	latest := latestVMDigest(days)
	if latest.SampleCount == 0 {
		return false
	}
	return float64(latest.AgentSampleCount)/float64(latest.SampleCount) >= vmAgentStableRatio
}

func vmAgentInterrupted(days []Digest, useAgentData bool) bool {
	if useAgentData {
		return false
	}
	for _, d := range days {
		if d.AgentSampleCount > 0 {
			return true
		}
	}
	return false
}

func vmWindowsKernelReserveKiB(cfg VMRecConfig) int64 {
	if cfg.WindowsKernelReserveGiB <= 0 {
		return 0
	}
	return int64(cfg.WindowsKernelReserveGiB * float64(kibPerGiB))
}

func vmAdjustMemoryUsageKiB(kiB int64, isWindows bool, cfg VMRecConfig) int64 {
	if !isWindows {
		return kiB
	}
	adjusted := kiB - vmWindowsKernelReserveKiB(cfg)
	if adjusted < 0 {
		return 0
	}
	return adjusted
}

func vmMaxMemoryUsageKiB(days []Digest, engine string, cfg VMRecConfig, useAgentData bool, isWindows bool) int64 {
	if useAgentData {
		peak := vmPeakActualMemoryKiB(days, engine, cfg, isWindows)
		if peak > 0 {
			return peak
		}
	}
	useP99 := engine == vmEnginePerformance
	var peak int64
	for _, d := range days {
		v := d.MemUsageP95KiB
		if useP99 {
			v = d.MemUsageP99KiB
		}
		v = vmAdjustMemoryUsageKiB(v, isWindows, cfg)
		if v > peak {
			peak = v
		}
	}
	return peak
}

func vmPeakActualMemoryKiB(days []Digest, engine string, cfg VMRecConfig, isWindows bool) int64 {
	var peak int64
	for _, d := range days {
		if d.MemAvailableP95KiB == nil {
			continue
		}
		avail := *d.MemAvailableP95KiB
		actual := d.MemRequestKiB - avail
		if actual < 0 {
			actual = 0
		}
		actual = vmAdjustMemoryUsageKiB(actual, isWindows, cfg)
		if actual > peak {
			peak = actual
		}
	}
	if peak == 0 {
		return vmMaxMemoryUsageKiB(days, engine, cfg, false, isWindows)
	}
	return peak
}

func vmLastNDigests(days []Digest, n int) []Digest {
	if n <= 0 || len(days) == 0 {
		return nil
	}
	sorted := append([]Digest(nil), days...)
	sortVMDigestsByDate(sorted)
	if len(sorted) <= n {
		return sorted
	}
	return sorted[len(sorted)-n:]
}

func vmDayRawVCPU(d Digest, cpuMargin float64, useP99 bool) int32 {
	v := d.CPUUsageP95MC
	if useP99 {
		v = d.CPUUsageP99MC
	}
	return int32(math.Max(1, math.Ceil(float64(v)*(1+cpuMargin)/1000.0)))
}

func vmDayRawMemoryGiB(
	d Digest,
	memMargin float64,
	useAgentData bool,
	isWindows bool,
	cfg VMRecConfig,
	useP99 bool,
) int32 {
	var usageKiB int64
	if useAgentData && d.MemAvailableP95KiB != nil {
		usageKiB = d.MemRequestKiB - *d.MemAvailableP95KiB
		if usageKiB < 0 {
			usageKiB = 0
		}
		usageKiB = vmAdjustMemoryUsageKiB(usageKiB, isWindows, cfg)
	} else {
		usageKiB = d.MemUsageP95KiB
		if useP99 {
			usageKiB = d.MemUsageP99KiB
		}
		usageKiB = vmAdjustMemoryUsageKiB(usageKiB, isWindows, cfg)
	}
	return int32(math.Max(1, math.Ceil(float64(usageKiB)*(1+memMargin)/float64(kibPerGiB))))
}

//nolint:unparam // useP99 is plumbed for p99 hysteresis but the body always takes the p50 path
func applyVMDownsizeHysteresisVCPU(
	current, recommended, raw int32,
	cfg VMRecConfig,
	engine string,
	days []Digest,
	useP99 bool,
) (int32, bool) {
	if raw >= current {
		return recommended, false
	}
	threshold := float64(current) * cfg.DownsizeHysteresisRatio
	if float64(raw) > threshold || current-raw < cfg.MinVCPUChange {
		return current, false
	}
	if engine == vmEnginePerformance {
		stabilityDays := cfg.DownsizeStabilityDays
		if stabilityDays < 1 {
			stabilityDays = 3
		}
		if len(days) < stabilityDays {
			return current, true
		}
		cpuMargin := cfg.CPUMarginMax
		for _, d := range vmLastNDigests(days, stabilityDays) {
			// Stability uses per-day P95 even when sizing uses P99 (performance engine).
			if float64(vmDayRawVCPU(d, cpuMargin, false)) > threshold {
				return current, true
			}
		}
	}
	return raw, false
}

//nolint:unparam // useP99 is plumbed for p99 hysteresis but the body always takes the p50 path
func applyVMDownsizeHysteresisMemory(
	current, recommended, raw int32,
	cfg VMRecConfig,
	engine string,
	days []Digest,
	useAgentData bool,
	isWindows bool,
	useP99 bool,
) (int32, bool) {
	if raw >= current {
		return recommended, false
	}
	threshold := float64(current) * cfg.DownsizeHysteresisRatio
	if float64(raw) > threshold || current-raw < cfg.MinGiBChange {
		return current, false
	}
	if engine == vmEnginePerformance {
		stabilityDays := cfg.DownsizeStabilityDays
		if stabilityDays < 1 {
			stabilityDays = 3
		}
		if len(days) < stabilityDays {
			return current, true
		}
		memMargin := cfg.MemMarginMin
		memThreshold := threshold
		for _, d := range vmLastNDigests(days, stabilityDays) {
			if float64(vmDayRawMemoryGiB(d, memMargin, useAgentData, isWindows, cfg, false)) > memThreshold {
				return current, true
			}
		}
	}
	return raw, false
}

func vmSumRestartCounts(days []Digest) int32 {
	var sum int32
	for _, d := range days {
		sum += d.RestartCountSum
	}
	return sum
}

func vmCrashLoopNotificationCount(detected bool, restarts int32) int {
	if !detected {
		return 0
	}
	return int(restarts)
}

const (
	vmWindowsCPUSpikeRatio = 0.50
	vmWindowsMemSpikeRatio = 0.30
)

func vmDetectWindowsUpdateSpike(days []Digest) bool {
	var peakCPUP95, peakCPUP99, peakMemP95, peakMemP99 int64
	for _, d := range days {
		if d.CPUUsageP95MC > peakCPUP95 {
			peakCPUP95 = d.CPUUsageP95MC
		}
		if d.CPUUsageP99MC > peakCPUP99 {
			peakCPUP99 = d.CPUUsageP99MC
		}
		if d.MemUsageP95KiB > peakMemP95 {
			peakMemP95 = d.MemUsageP95KiB
		}
		if d.MemUsageP99KiB > peakMemP99 {
			peakMemP99 = d.MemUsageP99KiB
		}
	}
	if peakCPUP95 > 0 && float64(peakCPUP99-peakCPUP95)/float64(peakCPUP95) > vmWindowsCPUSpikeRatio {
		return true
	}
	if peakMemP95 > 0 && float64(peakMemP99-peakMemP95)/float64(peakMemP95) > vmWindowsMemSpikeRatio {
		return true
	}
	return false
}

func vmIOProfile(days []Digest, cfg VMRecConfig) (readIOPS, writeIOPS, readBPS, writeBPS *int64, hint *string) {
	var peakRead, peakWrite int64
	for _, d := range days {
		if d.DiskReadIOPSP95 != nil && *d.DiskReadIOPSP95 > peakRead {
			peakRead = *d.DiskReadIOPSP95
		}
		if d.DiskWriteIOPSP95 != nil && *d.DiskWriteIOPSP95 > peakWrite {
			peakWrite = *d.DiskWriteIOPSP95
		}
	}
	if peakRead > 0 {
		readIOPS = &peakRead
	}
	if peakWrite > 0 {
		writeIOPS = &peakWrite
	}

	var peakReadBPS, peakWriteBPS int64
	for _, d := range days {
		if d.DiskReadBPS95 != nil && *d.DiskReadBPS95 > peakReadBPS {
			peakReadBPS = *d.DiskReadBPS95
		}
		if d.DiskWriteBPS95 != nil && *d.DiskWriteBPS95 > peakWriteBPS {
			peakWriteBPS = *d.DiskWriteBPS95
		}
	}
	if peakReadBPS > 0 {
		readBPS = &peakReadBPS
	}
	if peakWriteBPS > 0 {
		writeBPS = &peakWriteBPS
	}

	maxIOPS := peakRead
	if peakWrite > maxIOPS {
		maxIOPS = peakWrite
	}
	if maxIOPS > cfg.HighIOPSThreshold {
		h := vmIOHintHigh
		hint = &h
	}
	return readIOPS, writeIOPS, readBPS, writeBPS, hint
}

const vmBytesPerGiB = 1024 * 1024 * 1024

// vmDiskProjection returns disk growth/expansion signals. Strategy A (guest-agent
// filesystem) runs when filesystem metrics exist; otherwise Strategy B uses hypervisor
// disk_allocated_max_bytes trending.
func vmDiskProjection(days []Digest, cfg VMRecConfig) (
	daysUntilFull *int32, growthGiBPerDay *float64, expandGiB *int32, hypervisorDiskGrowth bool,
) {
	fsDays := vmCountFilesystemDays(days)
	if fsDays >= vmMinFilesystemDaysForA {
		return vmDiskProjectionGuestAgent(days, cfg)
	}
	return vmDiskProjectionHypervisor(days, cfg)
}

func vmCountFilesystemDays(days []Digest) int {
	n := 0
	for _, d := range days {
		if d.FilesystemUsedMaxBytes != nil && d.FilesystemCapacityBytes != nil {
			n++
		}
	}
	return n
}

func vmDiskProjectionGuestAgent(days []Digest, cfg VMRecConfig) (
	daysUntilFull *int32, growthGiBPerDay *float64, expandGiB *int32, hypervisorDiskGrowth bool,
) {
	var fsDays []Digest
	for _, d := range days {
		if d.FilesystemUsedMaxBytes != nil && d.FilesystemCapacityBytes != nil {
			fsDays = append(fsDays, d)
		}
	}
	if len(fsDays) < 2 {
		return nil, nil, nil, false
	}

	sortVMDigestsByDate(fsDays)
	earliest := fsDays[0]
	latest := fsDays[len(fsDays)-1]

	usedEarliest := *earliest.FilesystemUsedMaxBytes
	usedLatest := *latest.FilesystemUsedMaxBytes
	capacity := *latest.FilesystemCapacityBytes

	daysBetween := int(latest.BucketDate.Sub(earliest.BucketDate).Hours() / 24)
	if daysBetween < 1 {
		daysBetween = 1
	}

	growthPerDay := float64(usedLatest-usedEarliest) / float64(daysBetween)
	if growthPerDay <= 0 {
		return nil, nil, nil, false
	}

	growthGiB := growthPerDay / float64(vmBytesPerGiB)
	growthGiBPerDay = &growthGiB

	remaining := float64(capacity - usedLatest)
	daysFull := int32(math.Floor(remaining / growthPerDay))
	daysUntilFull = &daysFull

	if daysFull >= 90 {
		return daysUntilFull, growthGiBPerDay, nil, false
	}

	currentUsageGiB := float64(usedLatest) / float64(vmBytesPerGiB)
	expand := vmComputeDiskExpandGiB(currentUsageGiB, growthGiB, cfg)
	expandGiB = &expand
	return daysUntilFull, growthGiBPerDay, expandGiB, false
}

func vmDiskProjectionHypervisor(days []Digest, cfg VMRecConfig) (
	daysUntilFull *int32, growthGiBPerDay *float64, expandGiB *int32, hypervisorDiskGrowth bool,
) {
	var allocDays []Digest
	for _, d := range days {
		if d.DiskAllocatedMaxBytes > 0 {
			allocDays = append(allocDays, d)
		}
	}
	if len(allocDays) < 2 {
		return nil, nil, nil, false
	}

	sortVMDigestsByDate(allocDays)
	series := make([]float64, len(allocDays))
	for i, d := range allocDays {
		series[i] = float64(d.DiskAllocatedMaxBytes)
	}

	growthPerDay := node.LinearRegressionSlope(series)
	minGrowthBytes := float64(cfg.DiskMinGrowthMiBPerDay) * 1024 * 1024
	if growthPerDay <= 0 {
		return nil, nil, nil, false
	}

	if growthPerDay < minGrowthBytes {
		return nil, nil, nil, false
	}

	growthGiB := growthPerDay / float64(vmBytesPerGiB)
	growthGiBPerDay = &growthGiB
	hypervisorDiskGrowth = true

	latest := allocDays[len(allocDays)-1]
	currentUsageGiB := float64(latest.DiskAllocatedMaxBytes) / float64(vmBytesPerGiB)
	expand := vmComputeDiskExpandGiB(currentUsageGiB, growthGiB, cfg)
	expandGiB = &expand
	return nil, growthGiBPerDay, expandGiB, hypervisorDiskGrowth
}

func vmComputeDiskExpandGiB(currentUsageGiB, growthGiB float64, cfg VMRecConfig) int32 {
	window := float64(cfg.DiskProjectionWindowDays)
	if window < 1 {
		window = 30
	}
	projectedGiB := currentUsageGiB + (growthGiB * window)
	withHeadroom := projectedGiB * (1 + cfg.DiskHeadroomPct)
	step := float64(cfg.DiskRoundStepGiB)
	if step < 1 {
		step = 10
	}
	expand := int32(math.Ceil(withHeadroom/step) * step)
	if expand < int32(step) {
		expand = int32(step)
	}
	return expand
}

func sortVMDigestsByDate(days []Digest) {
	for i := 1; i < len(days); i++ {
		for j := i; j > 0 && days[j].BucketDate.Before(days[j-1].BucketDate); j-- {
			days[j], days[j-1] = days[j-1], days[j]
		}
	}
}

func vmClassifySeries(digests []Digest, vcpu, memGiB int32, isIdle bool, cfg VMRecConfig) string {
	if isIdle || vcpu <= 0 || memGiB <= 0 {
		return vmSeriesGeneralPurpose
	}
	if cfg.EnableNetworkSeries && vmClassifySeriesNetwork(digests, cfg) && vmCPUMemRatioBalanced(vcpu, memGiB) {
		return vmSeriesNetworkOptimized
	}
	ratio := float64(vcpu) * 4.0 / float64(memGiB)
	if ratio > 2.0 {
		return vmSeriesComputeOptimized
	}
	if ratio < 0.5 {
		return vmSeriesMemoryOptimized
	}
	return vmSeriesGeneralPurpose
}

// vmDeriveCategory computes the canonical VM category from classification booleans
// and the current/recommended sizing.
func vmDeriveCategory(
	isAbandoned, isPowerOffCandidate, isIdle bool,
	currentVCPU, currentMemGiB, recommendedVCPU, recommendedMemGiB int32,
) string {
	switch {
	case isAbandoned:
		return VMCategoryAbandoned
	case isPowerOffCandidate:
		return VMCategoryPowerOffCandidate
	case isIdle:
		return VMCategoryIdle
	case recommendedVCPU > currentVCPU || recommendedMemGiB > currentMemGiB:
		return VMCategoryUndersized
	case recommendedVCPU < currentVCPU || recommendedMemGiB < currentMemGiB:
		return VMCategoryOversized
	default:
		return VMCategoryOptimized
	}
}

func vmIntPtr(v int) *int       { return &v }
func vmInt32Ptr(v int32) *int32 { return &v }
func vmInt64Ptr(v int64) *int64 { return &v }
func vmStringPtr(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func VMExplFromRecommendation(r Recommendation) types.VMExplanationFactors {
	var dataDays int
	if r.ExplDataDays != nil {
		dataDays = *r.ExplDataDays
	}
	return types.VMExplanationFactors{
		DataDays:               dataDays,
		MaxCPUUsageMC:          vmDerefInt64(r.ExplMaxCPUUsageMC),
		MaxMemUsageKiB:         vmDerefInt64(r.ExplMaxMemUsageKiB),
		CPUMarginBP:            vmDerefInt32(r.ExplCPUMarginBP),
		MemMarginBP:            vmDerefInt32(r.ExplMemMarginBP),
		RawRecommendedVCPU:     vmDerefInt32(r.ExplRawRecommendedVCPU),
		RawRecommendedMemGiB:   vmDerefInt32(r.ExplRawRecommendedMemGiB),
		DownsizeHysteresisHeld: vmDerefBool(r.ExplDownsizeHysteresisHeld),
		GuestAgentUsed:         vmDerefBool(r.ExplGuestAgentUsed),
		IdleDetected:           vmDerefBool(r.ExplIdleDetected),
		AbandonedDetected:      vmDerefBool(r.ExplAbandonedDetected),
		PowerOffCandidate:      vmDerefBool(r.ExplPowerOffCandidate),
		SizingBranch:           vmDerefString(r.ExplSizingBranch),
		GPUAction:              vmDerefString(r.ExplGPUAction),
		GPURationale:           vmDerefString(r.ExplGPURationale),
	}
}

func vmDerefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func vmDerefInt32(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

func vmDerefBool(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}

func vmDerefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
