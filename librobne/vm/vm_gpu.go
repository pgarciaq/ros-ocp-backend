package vm

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

const (
	vmGPUActionRemoveGPU         = "remove_gpu"
	vmGPUActionSmallerMIGProfile = "smaller_mig_profile"
	vmGPUActionUseMIGProfile     = "use_mig_profile"
	vmGPUActionConsiderVGPUOrMIG = "consider_vgpu_or_mig"
	vmGPUActionEnableTimeSlicing = "enable_time_slicing"
	vmGPUActionLargerGPU         = "larger_gpu"
	vmGPUActionMorePowerfulGPU   = "more_powerful_gpu"
	vmGPUActionNoChange          = "no_change"
)

const (
	GPUActionRemoveGPU         = vmGPUActionRemoveGPU
	GPUActionSmallerMIGProfile = vmGPUActionSmallerMIGProfile
	GPUActionUseMIGProfile     = vmGPUActionUseMIGProfile
	GPUActionConsiderVGPUOrMIG = vmGPUActionConsiderVGPUOrMIG
	GPUActionEnableTimeSlicing = vmGPUActionEnableTimeSlicing
	GPUActionLargerGPU         = vmGPUActionLargerGPU
	GPUActionMorePowerfulGPU   = vmGPUActionMorePowerfulGPU
	GPUActionNoChange          = vmGPUActionNoChange
)

// GPUAnalysis holds GPU classification output for a VM recommendation window.
type GPUAnalysis struct {
	Classification            string
	Action                    string
	Profile                   string
	UtilizationAvgBP          int32
	GPUCount                  int32
	ActiveGPUCount            int32
	GPUModel                  string
	MIGProfile                string
	RecommendedTimeSliceCount int32
	GPUTimeSliceConfidence    string
	GPUTimeSliceRationale     string
	RecommendedVGPUProfile    string
	GPUDevices                []GPUDeviceDigest
	NotificationCodes         []int16
	RequireGPUInstance        bool
	MinGPUMemoryGiB           int32
}

type vmDeviceClassification struct {
	classification      string
	action              string
	profile             string
	timeSlices          int32
	timeSliceConfidence string
	timeSliceRationale  string
	vgpuProfile         string
	fbTimeSliceUnsafe   bool
	severity            int // higher = worse (more resource-hungry)
}

// AnalyzeVMGPU runs GPU classification for API detail enrichment.
// AnalyzeVMGPU runs GPU classification for API detail enrichment.
func AnalyzeVMGPU(digests []Digest, cfg VMRecConfig) GPUAnalysis {
	return analyzeVMGPU(digests, cfg)
}

func analyzeVMGPU(digests []Digest, cfg VMRecConfig) GPUAnalysis {
	var out GPUAnalysis
	if !vmWindowHasGPU(digests) {
		return out
	}

	devices := vmAggregateGPUDevices(digests)
	out.GPUDevices = devices
	out.GPUCount = int32(len(devices)) //nolint:gosec // G115: device count fits int32
	if out.GPUCount == 0 {
		out.GPUCount = vmLatestGPUCount(digests)
	}
	out.GPUModel = vmLatestGPUModel(digests)
	out.MIGProfile = vmLatestMIGProfile(digests)

	obsDays := vmGPUObservationDays(digests)

	var (
		worst       vmDeviceClassification
		idleCount   int
		activeCount int
		maxFBUsed   float64
		sumUtilBP   int64
	)
	for i, dev := range devices {
		cls := classifyGPUDevice(dev, cfg, obsDays)
		if cls.classification == "idle" {
			idleCount++
		} else {
			activeCount++
		}
		if dev.FBUsedMaxMiB > maxFBUsed {
			maxFBUsed = dev.FBUsedMaxMiB
		}
		sumUtilBP += int64(dev.UtilAvgBP)
		if i == 0 || cls.severity > worst.severity ||
			(cls.severity == worst.severity && vmGPUActionPriority(cls.action) > vmGPUActionPriority(worst.action)) {
			worst = cls
		}
	}
	out.ActiveGPUCount = int32(activeCount) //nolint:gosec // G115: device count fits int32
	if len(devices) > 0 {
		out.UtilizationAvgBP = int32(sumUtilBP / int64(len(devices))) //nolint:gosec // G115: averaged basis points bounded 0-10000
	} else {
		out.UtilizationAvgBP = vmAverageBP(digests, func(d Digest) int32 { return d.GPUUtilAvgBP })
		maxFBUsed = vmMaxFloat(digests, func(d Digest) float64 { return d.GPUFBUsedMaxMiB })
		worst = classifyGPULegacyAggregate(digests, cfg, maxFBUsed, out.UtilizationAvgBP, obsDays)
	}

	out.Classification = worst.classification
	out.Action = worst.action
	out.Profile = worst.profile
	out.RecommendedTimeSliceCount = worst.timeSlices
	out.GPUTimeSliceConfidence = worst.timeSliceConfidence
	out.GPUTimeSliceRationale = worst.timeSliceRationale
	out.RecommendedVGPUProfile = worst.vgpuProfile
	if out.RecommendedVGPUProfile == "" && len(devices) > 0 && worst.classification == "underutilized" {
		ts := RecommendVMTimeSlicing(devices, obsDays, cfg)
		out.RecommendedVGPUProfile = ts.RecommendedVGPUProfile
		if out.GPUTimeSliceConfidence == "" {
			out.GPUTimeSliceConfidence = ts.Confidence
		}
		if out.GPUTimeSliceRationale == "" {
			out.GPUTimeSliceRationale = ts.Rationale
		}
	}

	if idleCount > 0 && activeCount > 0 {
		out.NotificationCodes = append(out.NotificationCodes, NotifVMGPUMixedIdle)
	}
	out.NotificationCodes = append(out.NotificationCodes, vmGPUClassificationNotificationCodes(worst.classification)...)
	if out.RecommendedVGPUProfile != "" &&
		(worst.action == vmGPUActionEnableTimeSlicing || worst.action == vmGPUActionConsiderVGPUOrMIG) {
		out.NotificationCodes = append(out.NotificationCodes, NotifVMVGPUProfileRecommended)
	}
	if worst.fbTimeSliceUnsafe {
		out.NotificationCodes = append(out.NotificationCodes, NotifVMGPUTimeSliceUnsafeFB)
	}

	// GPUCount is what the recommendation keeps, not what it found: once any
	// device is active, the idle ones are the cards being dropped.
	if activeCount > 0 {
		out.GPUCount = int32(activeCount)
	}

	// #1076: an idle GPU the analysis tells the user to remove must not also
	// demand a GPU instance. Before this, GPUCount > 0 kept RequireGPUInstance
	// true for an all-idle VM, so the resize recommendation named a GPU
	// instance in the same object that recommended removing the GPU.
	//
	// #1160: `worst.action` is not the GPU verdict on its own. With one idle and
	// one active device the worst device is the idle one, so `remove_gpu` speaks
	// for that card only; the flag has to keep a GPU whenever one is still in use.
	out.RequireGPUInstance = out.GPUCount > 0 &&
		(worst.action != vmGPUActionRemoveGPU || activeCount > 0)
	out.MinGPUMemoryGiB = int32(math.Ceil(maxFBUsed / 1024.0))
	if out.MinGPUMemoryGiB < 1 && maxFBUsed > 0 {
		out.MinGPUMemoryGiB = 1
	}
	return out
}

// vmInstanceSatisfiesGPU reports whether an instance type can host the GPUs a
// recommendation keeps. Only an observed GPU verdict can reject a type: with no
// GPU data there is nothing to contradict, so the size-only equal-size shortcut
// keeps the current type (unchanged behavior). When a GPU is still required the
// type must carry at least gpuCount cards and the observed frame-buffer floor;
// when the verdict removes every GPU, the target must not carry one. Both
// instance-selection branches share this test (#1160).
func vmInstanceSatisfiesGPU(t *InstanceType, a GPUAnalysis, gpuCount int32) bool {
	if t == nil {
		return true
	}
	if !a.RequireGPUInstance {
		return a.GPUCount == 0 || t.GPUs == 0
	}
	if gpuCount < 1 {
		gpuCount = 1
	}
	return t.GPUs >= gpuCount && t.GPUMemoryGiB >= a.MinGPUMemoryGiB
}

func vmWindowHasGPU(digests []Digest) bool {
	for _, d := range digests {
		if d.HasGPU && d.GPUCount > 0 {
			return true
		}
		if len(d.Devices) > 0 {
			return true
		}
	}
	return false
}

func vmAggregateGPUDevices(digests []Digest) []GPUDeviceDigest {
	type acc struct {
		GPUDeviceDigest
		utilAvg   []int32
		smAvg     []int32
		tensorAvg []int32
		dramAvg   []int32
	}
	byUUID := make(map[string]*acc)

	for _, d := range digests {
		devs := vmParseGPUDevices(d)
		for _, dev := range devs {
			uuid := strings.TrimSpace(dev.UUID)
			if uuid == "" {
				continue
			}
			a, ok := byUUID[uuid]
			if !ok {
				a = &acc{GPUDeviceDigest: dev}
				byUUID[uuid] = a
			}
			if dev.Model != "" {
				a.Model = dev.Model
			}
			if dev.MIGProfile != "" {
				a.MIGProfile = dev.MIGProfile
			}
			if dev.MaxSlices > a.MaxSlices {
				a.MaxSlices = dev.MaxSlices
			}
			a.utilAvg = append(a.utilAvg, dev.UtilAvgBP)
			a.smAvg = append(a.smAvg, dev.SMActiveAvgBP)
			a.tensorAvg = append(a.tensorAvg, dev.TensorAvgBP)
			a.dramAvg = append(a.dramAvg, dev.DRAMAvgBP)
			if dev.UtilMaxBP > a.UtilMaxBP {
				a.UtilMaxBP = dev.UtilMaxBP
			}
			if dev.FBUsedMaxMiB > a.FBUsedMaxMiB {
				a.FBUsedMaxMiB = dev.FBUsedMaxMiB
			}
			if dev.FBUsedAvgMiB > 0 {
				a.FBUsedAvgMiB = dev.FBUsedAvgMiB
			}
		}
	}

	out := make([]GPUDeviceDigest, 0, len(byUUID))
	for _, a := range byUUID {
		if len(a.utilAvg) > 0 {
			var sum int64
			for _, v := range a.utilAvg {
				sum += int64(v)
			}
			a.UtilAvgBP = int32(sum / int64(len(a.utilAvg))) //nolint:gosec // G115: averaged basis points bounded 0-10000
		}
		if len(a.smAvg) > 0 {
			var sum int64
			for _, v := range a.smAvg {
				sum += int64(v)
			}
			a.SMActiveAvgBP = int32(sum / int64(len(a.smAvg))) //nolint:gosec // G115: averaged basis points bounded 0-10000
		}
		if len(a.tensorAvg) > 0 {
			var sum int64
			for _, v := range a.tensorAvg {
				sum += int64(v)
			}
			a.TensorAvgBP = int32(sum / int64(len(a.tensorAvg))) //nolint:gosec // G115: averaged basis points bounded 0-10000
		}
		if len(a.dramAvg) > 0 {
			var sum int64
			for _, v := range a.dramAvg {
				sum += int64(v)
			}
			a.DRAMAvgBP = int32(sum / int64(len(a.dramAvg))) //nolint:gosec // G115: averaged basis points bounded 0-10000
		}
		out = append(out, a.GPUDeviceDigest)
	}
	return out
}

func vmParseGPUDevices(d Digest) []GPUDeviceDigest {
	if len(d.Devices) > 0 {
		return d.Devices
	}
	if !d.HasGPU || d.GPUCount <= 0 {
		return nil
	}
	return []GPUDeviceDigest{{
		UUID:          "gpu-0",
		Model:         d.GPUModel,
		UtilAvgBP:     d.GPUUtilAvgBP,
		UtilMaxBP:     d.GPUUtilMaxBP,
		FBUsedAvgMiB:  d.GPUFBUsedAvgMiB,
		FBUsedMaxMiB:  d.GPUFBUsedMaxMiB,
		SMActiveAvgBP: d.GPUSMActiveAvgBP,
		TensorAvgBP:   d.GPUTensorAvgBP,
		DRAMAvgBP:     d.GPUDRAMAvgBP,
		MIGProfile:    d.GPUMIGProfile,
		MaxSlices:     d.GPUMaxSlices,
	}}
}

func vmCanonicalGPUModel(modelName string) string {
	if spec := gpu.MatchGPUModel(modelName); spec != nil {
		return spec.Name
	}
	return modelName
}

func classifyGPUDevice(dev GPUDeviceDigest, cfg VMRecConfig, observationDays int) vmDeviceClassification {
	dev.Model = vmCanonicalGPUModel(dev.Model)
	idleThresholdBP := int32(cfg.GPUIdleThreshold * 10000)
	underutilBP := int32(cfg.GPUUnderutilThreshold * 10000)
	computeSatBP := int32(cfg.GPUComputeSaturationThreshold * 10000)

	fbSatMiB := cfg.GPUFBSaturationMiB
	if fbSatMiB <= 0 {
		if spec := gpu.MatchGPUModel(dev.Model); spec != nil {
			fbSatMiB = float64(spec.TotalFBMiB) * 0.90
		}
	}

	migProfile := strings.TrimSpace(dev.MIGProfile)
	isMIG := migProfile != ""

	switch {
	case dev.SMActiveAvgBP < idleThresholdBP && dev.TensorAvgBP < idleThresholdBP:
		return vmDeviceClassification{classification: "idle", action: vmGPUActionRemoveGPU, severity: 1}
	case dev.SMActiveAvgBP < underutilBP:
		spec := gpu.MatchGPUModel(dev.Model)
		migCapable := isMIG || dev.MaxSlices > 0 || (spec != nil && spec.MIGSupported)
		if migCapable {
			profile := OptimalMIGProfile(dev.Model, migProfile, dev.FBUsedMaxMiB, dev.UtilAvgBP)
			if profile == "" && dev.MaxSlices > 0 {
				profile = migProfileForSliceCount(dev.Model, recommendedMIGSliceCount(dev.UtilAvgBP, dev.MaxSlices))
			}
			return vmDeviceClassification{
				classification: "underutilized",
				action:         vmGPUActionUseMIGProfile,
				profile:        profile,
				severity:       2,
			}
		}
		ts := RecommendVMTimeSlicingForDevice(dev, observationDays, cfg)
		if ts.EnableTimeSlicing && ts.RecommendedSliceCount >= cfg.GPUTimeSliceMinReplicas {
			return vmDeviceClassification{
				classification:      "underutilized",
				action:              vmGPUActionEnableTimeSlicing,
				timeSlices:          ts.RecommendedSliceCount,
				timeSliceConfidence: ts.Confidence,
				timeSliceRationale:  ts.Rationale,
				vgpuProfile:         ts.RecommendedVGPUProfile,
				severity:            2,
			}
		}
		action := vmGPUActionConsiderVGPUOrMIG
		if ts.FBUnsafe {
			action = vmGPUActionConsiderVGPUOrMIG
		}
		return vmDeviceClassification{
			classification:      "underutilized",
			action:              action,
			profile:             ts.RecommendedVGPUProfile,
			timeSliceConfidence: ts.Confidence,
			timeSliceRationale:  ts.Rationale,
			vgpuProfile:         ts.RecommendedVGPUProfile,
			fbTimeSliceUnsafe:   ts.FBUnsafe,
			severity:            2,
		}
	case fbSatMiB > 0 && dev.FBUsedMaxMiB >= fbSatMiB:
		return vmDeviceClassification{classification: "memory_saturated", action: vmGPUActionLargerGPU, severity: 4}
	case dev.UtilAvgBP > computeSatBP:
		return vmDeviceClassification{classification: "compute_saturated", action: vmGPUActionMorePowerfulGPU, severity: 3}
	default:
		return vmDeviceClassification{classification: "well_utilized", action: vmGPUActionNoChange, severity: 0}
	}
}

func classifyGPULegacyAggregate(digests []Digest, cfg VMRecConfig, maxFB float64, avgUtil int32, observationDays int) vmDeviceClassification {
	dev := GPUDeviceDigest{
		UUID:          "gpu-0",
		Model:         vmLatestGPUModel(digests),
		UtilAvgBP:     avgUtil,
		FBUsedMaxMiB:  maxFB,
		SMActiveAvgBP: vmAverageBP(digests, func(d Digest) int32 { return d.GPUSMActiveAvgBP }),
		TensorAvgBP:   vmAverageBP(digests, func(d Digest) int32 { return d.GPUTensorAvgBP }),
		DRAMAvgBP:     vmAverageBP(digests, func(d Digest) int32 { return d.GPUDRAMAvgBP }),
		MIGProfile:    vmLatestMIGProfile(digests),
		MaxSlices:     vmLatestMaxSlices(digests),
	}
	return classifyGPUDevice(dev, cfg, observationDays)
}

func migProfileForSliceCount(modelName string, slices int32) string {
	spec := gpu.MatchGPUModel(modelName)
	if spec == nil {
		return ""
	}
	for _, p := range spec.Profiles {
		if int32(p.Slices) == slices { //nolint:gosec // G115: GPU slice counts are single digits
			return p.Name
		}
	}
	if len(spec.Profiles) > 0 && slices > 0 {
		best := spec.Profiles[0]
		for _, p := range spec.Profiles {
			if int32(p.Slices) <= slices && p.Slices > best.Slices { //nolint:gosec // G115: GPU slice counts are single digits
				best = p
			}
		}
		return best.Name
	}
	return ""
}

func vmGPUActionPriority(action string) int {
	switch action {
	case vmGPUActionMorePowerfulGPU, vmGPUActionLargerGPU:
		return 4
	case vmGPUActionUseMIGProfile, vmGPUActionSmallerMIGProfile:
		return 3
	case vmGPUActionEnableTimeSlicing, vmGPUActionConsiderVGPUOrMIG:
		return 2
	case vmGPUActionRemoveGPU:
		return 1
	default:
		return 0
	}
}

func vmGPUClassificationNotificationCodes(classification string) []int16 {
	switch classification {
	case "idle":
		return []int16{NotifVMGPUIdle}
	case "underutilized":
		return []int16{NotifVMGPUUnderutilized}
	case "memory_saturated":
		return []int16{NotifVMGPUMemorySaturated}
	case "compute_saturated":
		return []int16{NotifVMGPUComputeSaturated}
	default:
		return nil
	}
}

func vmAverageBP(digests []Digest, pick func(Digest) int32) int32 {
	var sum int64
	var n int
	for _, d := range digests {
		if !d.HasGPU {
			continue
		}
		sum += int64(pick(d))
		n++
	}
	if n == 0 {
		return 0
	}
	return int32(sum / int64(n)) //nolint:gosec // G115: averaged basis points bounded 0-10000
}

func vmMaxFloat(digests []Digest, pick func(Digest) float64) float64 {
	var max float64
	for _, d := range digests {
		if !d.HasGPU {
			continue
		}
		if v := pick(d); v > max {
			max = v
		}
	}
	return max
}

func vmLatestMIGProfile(digests []Digest) string {
	latest := latestVMDigest(digests)
	return strings.TrimSpace(latest.GPUMIGProfile)
}

func vmLatestGPUModel(digests []Digest) string {
	latest := latestVMDigest(digests)
	return strings.TrimSpace(latest.GPUModel)
}

func vmLatestGPUCount(digests []Digest) int32 {
	latest := latestVMDigest(digests)
	return latest.GPUCount
}

func vmLatestMaxSlices(digests []Digest) int32 {
	latest := latestVMDigest(digests)
	return latest.GPUMaxSlices
}

func appendVMGPUNotifications(existing []byte, codes []int16) []byte {
	if len(codes) == 0 {
		return existing
	}
	var notifs []VMNotification
	if len(existing) > 0 {
		// Keep-going on corrupt stored JSON (#538): decode into a temp
		// and use empty on error, so a partial decode can never leak
		// through. New codes below still append.
		var decoded []VMNotification
		if err := json.Unmarshal(existing, &decoded); err != nil {
			types.ReportMalformedJSON(types.SiteVMGPUNotifications)
		} else {
			notifs = decoded
		}
	}
	seen := make(map[int16]struct{}, len(notifs))
	for _, n := range notifs {
		seen[n.Code] = struct{}{}
	}
	for _, code := range codes {
		if _, ok := seen[code]; ok {
			continue
		}
		notifs = append(notifs, vmNotificationForGPUCode(code))
	}
	b, err := json.Marshal(notifs)
	if err != nil {
		return existing
	}
	return b
}

func vmNotificationForGPUCode(code int16) VMNotification {
	switch code {
	case NotifVMGPUIdle:
		return VMNotification{
			Code:    NotifVMGPUIdle,
			Type:    vmNotifTypeWarning,
			Message: "GPU is idle — consider removing GPU passthrough/vGPU assignment",
		}
	case NotifVMGPUUnderutilized:
		return VMNotification{
			Code:    NotifVMGPUUnderutilized,
			Type:    vmNotifTypeWarning,
			Message: "GPU underutilized — see recommended_gpu_action and recommended_gpu_profile for MIG or time-slicing guidance",
		}
	case NotifVMGPUMemorySaturated:
		return VMNotification{
			Code:    NotifVMGPUMemorySaturated,
			Type:    vmNotifTypeWarning,
			Message: "GPU memory saturated — consider a larger GPU or additional GPU",
		}
	case NotifVMGPUComputeSaturated:
		return VMNotification{
			Code:    NotifVMGPUComputeSaturated,
			Type:    vmNotifTypeWarning,
			Message: "GPU compute saturated — workload may benefit from a more powerful GPU",
		}
	case NotifVMGPUMixedIdle:
		return VMNotification{
			Code:    NotifVMGPUMixedIdle,
			Type:    vmNotifTypeWarning,
			Message: "One or more GPUs are idle while others are active — consider reducing GPU count",
		}
	case NotifVMVGPUProfileRecommended:
		return VMNotification{
			Code:    NotifVMVGPUProfileRecommended,
			Type:    vmNotifTypeInfo,
			Message: "vGPU profile recommended — see recommended_vgpu_profile in GPU details",
		}
	case NotifVMGPUTimeSliceUnsafeFB:
		return VMNotification{
			Code:    NotifVMGPUTimeSliceUnsafeFB,
			Type:    vmNotifTypeWarning,
			Message: "GPU time-slicing not safe — frame-buffer usage too high for shared vGPU",
		}
	default:
		return VMNotification{Code: code, Type: vmNotifTypeInfo, Message: "GPU recommendation"}
	}
}
