package vm

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

var DefaultVMRecConfigVar = DefaultVMRecConfig()

// InitVMRecDefaults copies VM recommendation thresholds from the central config.
// Call once after config load (e.g. alongside InitGPUEngine).
func InitVMRecDefaults(cfg *config.Config) {
	if cfg == nil {
		return
	}
	DefaultVMRecConfigVar = applyVMEnvLocks(DefaultVMRecConfig(), cfg)
}

// VMRecConfigResolved returns the process-wide VM recommendation config.
func VMRecConfigResolved() VMRecConfig {
	return DefaultVMRecConfigVar
}

func applyVMEnvLocks(base VMRecConfig, cfg *config.Config) VMRecConfig {
	if config.EnvPinned("ROS_VM_CPU_PERCENTILE_COST") {
		base.CPUPercentileCost = cfg.VMCPUPercentileCost
	}
	if config.EnvPinned("ROS_VM_CPU_PERCENTILE_PERF") {
		base.CPUPercentilePerf = cfg.VMCPUPercentilePerf
	}
	if config.EnvPinned("ROS_VM_CPU_MARGIN_MIN") {
		base.CPUMarginMin = cfg.VMCPUMarginMin
	}
	if config.EnvPinned("ROS_VM_CPU_MARGIN_MAX") {
		base.CPUMarginMax = cfg.VMCPUMarginMax
	}
	if config.EnvPinned("ROS_VM_CPU_ADAPTIVE_MARGIN_ENABLED") {
		base.CPUAdaptiveMarginEnabled = cfg.VMCPUAdaptiveMarginEnabled
	}
	if config.EnvPinned("ROS_VM_MEM_MARGIN_MIN") {
		base.MemMarginMin = cfg.VMMemMarginMin
	}
	if config.EnvPinned("ROS_VM_DOWNSIZE_HYSTERESIS_RATIO") {
		base.DownsizeHysteresisRatio = cfg.VMDownsizeHysteresisRatio
	}
	if config.EnvPinned("ROS_VM_MIN_VCPU_CHANGE") {
		base.MinVCPUChange = cfg.VMMinVCPUChange
	}
	if config.EnvPinned("ROS_VM_MIN_GIB_CHANGE") {
		base.MinGiBChange = cfg.VMMinGiBChange
	}
	if config.EnvPinned("ROS_VM_IDLE_CPU_MC") {
		base.IdleCPUMC = cfg.VMIdleCPUMC
	}
	if config.EnvPinned("ROS_VM_IDLE_MEMORY_MIB") {
		base.IdleMemoryMiB = cfg.VMIdleMemoryMiB
	}
	if config.EnvPinned("ROS_VM_IDLE_CPU_MC_WINDOWS") {
		base.IdleCPUMCWindows = cfg.VMIdleCPUMCWindows
	}
	if config.EnvPinned("ROS_VM_IDLE_MEMORY_MIB_WINDOWS") {
		base.IdleMemoryMiBWindows = cfg.VMIdleMemoryMiBWindows
	}
	if config.EnvPinned("ROS_VM_LINUX_MEMORY_FLOOR_GIB") {
		base.LinuxMemoryFloorGiB = cfg.VMLinuxMemoryFloorGiB
	}
	if config.EnvPinned("ROS_VM_WINDOWS_MEMORY_FLOOR_GIB") {
		base.WindowsMemoryFloorGiB = cfg.VMWindowsMemoryFloorGiB
	}
	if config.EnvPinned("ROS_VM_DISK_PROJECTION_DAYS") {
		base.DiskProjectionWindowDays = cfg.VMDiskProjectionDays
	}
	if config.EnvPinned("ROS_VM_DISK_HEADROOM_PCT") {
		base.DiskHeadroomPct = cfg.VMDiskHeadroomPct
	}
	if config.EnvPinned("ROS_VM_DISK_ROUND_STEP_GIB") {
		base.DiskRoundStepGiB = cfg.VMDiskRoundStepGiB
	}
	if config.EnvPinned("ROS_VM_DISK_MIN_GROWTH_MIB_PER_DAY") {
		base.DiskMinGrowthMiBPerDay = cfg.VMDiskMinGrowthMiBPerDay
	}
	if config.EnvPinned("ROS_VM_HIGH_IOPS_THRESHOLD") {
		base.HighIOPSThreshold = cfg.VMHighIOPSThreshold
	}
	if config.EnvPinned("ROS_VM_IO_SEQUENTIAL_THRESHOLD_BYTES") {
		base.IOSequentialThresholdBytes = cfg.VMIOSequentialThresholdBytes
	}
	if config.EnvPinned("ROS_VM_IO_RANDOM_THRESHOLD_BYTES") {
		base.IORandomThresholdBytes = cfg.VMIORandomThresholdBytes
	}
	if config.EnvPinned("ROS_VM_IO_MIN_IOPS_CLASSIFICATION") {
		base.IOMinIOPSForClassification = cfg.VMIOMinIOPSClassification
	}
	if config.EnvPinned("ROS_VM_ENABLE_INSTANCE_TYPE_MATCHING") {
		base.EnableInstanceTypeMatching = cfg.VMEnableInstanceTypeMatching
	}
	if config.EnvPinned("ROS_VM_ABANDONED_MIN_DAYS") {
		base.AbandonedMinDays = cfg.VMAbandonedMinDays
	}
	if config.EnvPinned("ROS_VM_WINDOWS_KERNEL_RESERVE_GIB") {
		base.WindowsKernelReserveGiB = cfg.VMWindowsKernelReserveGiB
	}
	if config.EnvPinned("ROS_VM_DOWNSIZE_STABILITY_DAYS") {
		base.DownsizeStabilityDays = cfg.VMDownsizeStabilityDays
	}
	if config.EnvPinned("ROS_VM_CRASH_LOOP_RESTART_THRESHOLD") {
		base.CrashLoopRestartThreshold = cfg.VMCrashLoopRestartThreshold
	}
	if config.EnvPinned("ROS_VM_GPU_IDLE_THRESHOLD") {
		base.GPUIdleThreshold = cfg.VMGPUIdleThreshold
	}
	if config.EnvPinned("ROS_VM_GPU_UNDERUTIL_THRESHOLD") {
		base.GPUUnderutilThreshold = cfg.VMGPUUnderutilThreshold
	}
	if config.EnvPinned("ROS_VM_GPU_COMPUTE_SATURATION_THRESHOLD") {
		base.GPUComputeSaturationThreshold = cfg.VMGPUComputeSaturationThreshold
	}
	if config.EnvPinned("ROS_VM_GPU_FB_SATURATION_MIB") {
		base.GPUFBSaturationMiB = cfg.VMGPUFBSaturationMiB
	}
	if config.EnvPinned("ROS_VM_GPU_TIMESLICE_MIN_REPLICAS") {
		base.GPUTimeSliceMinReplicas = cfg.VMGPUTimeSliceMinReplicas
	}
	if config.EnvPinned("ROS_VM_GPU_TIMESLICE_MAX_REPLICAS") {
		base.GPUTimeSliceMaxReplicas = cfg.VMGPUTimeSliceMaxReplicas
	}
	if config.EnvPinned("ROS_VM_GPU_TIMESLICE_FB_SAFETY_BP") {
		base.GPUTimeSliceFBSafetyThresholdBP = cfg.VMGPUTimeSliceFBSafetyBP
	}
	if config.EnvPinned("ROS_VM_GPU_TIMESLICE_DRAM_PENALTY_BP") {
		base.GPUTimeSliceDRAMPenaltyThresholdBP = cfg.VMGPUTimeSliceDRAMPenaltyBP
	}
	if config.EnvPinned("ROS_VM_NETWORK_THROUGHPUT_THRESHOLD_BPS") {
		base.NetworkThroughputThresholdBPS = cfg.VMNetworkThroughputThresholdBPS
	}
	if config.EnvPinned("ROS_VM_NETWORK_PPS_THRESHOLD") {
		base.NetworkPPSThreshold = cfg.VMNetworkPPSThreshold
	}
	if config.EnvPinned("ROS_VM_NETWORK_DROP_RATIO_BP") {
		base.NetworkDropRatioBP = cfg.VMNetworkDropRatioBP
	}
	if config.EnvPinned("ROS_VM_NETWORK_SUSTAINED_DAYS") {
		base.NetworkSustainedDays = cfg.VMNetworkSustainedDays
	}
	if config.EnvPinned("ROS_VM_ENABLE_NETWORK_SERIES") {
		base.EnableNetworkSeries = cfg.VMEnableNetworkSeries
	}
	if config.EnvPinned("ROS_VM_NETWORK_QOS_ENABLED") {
		base.NetworkQoSEnabled = cfg.VMNetworkQoSEnabled
	}
	if config.EnvPinned("ROS_VM_NETWORK_QOS_SRIOV_DROP_THRESHOLD") {
		base.NetworkQoSSRIOVDropThreshold = cfg.VMNetworkQoSSRIOVDropThreshold
	}
	if config.EnvPinned("ROS_VM_NETWORK_QOS_SRIOV_THROUGHPUT_BPS") {
		base.NetworkQoSSRIOVThroughputBPS = cfg.VMNetworkQoSSRIOVThroughputBPS
	}
	if config.EnvPinned("ROS_VM_NETWORK_QOS_DPDK_PPS_THRESHOLD") {
		base.NetworkQoSDPDKPPSThreshold = cfg.VMNetworkQoSDPDKPPSThreshold
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_ENABLED") {
		base.StorageTieringEnabled = cfg.VMStorageTieringEnabled
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_MIN_DAYS") {
		base.StorageTieringMinDays = cfg.VMStorageTieringMinDays
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_COLD_MIN_DAYS") {
		base.StorageTieringColdMinDays = cfg.VMStorageTieringColdMinDays
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_IOPS_MIN_DAYS") {
		base.StorageTieringIOPSMinDays = cfg.VMStorageTieringIOPSMinDays
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_THROUGHPUT_MIN_DAYS") {
		base.StorageTieringThroughputMinDays = cfg.VMStorageTieringThroughputMinDays
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_HIGH_IOPS_THRESHOLD") {
		base.StorageTieringHighIOPSThreshold = cfg.VMStorageTieringHighIOPSThreshold
	}
	if config.EnvPinned("ROS_VM_STORAGE_TIERING_HIGH_THROUGHPUT_BPS") {
		base.StorageTieringHighThroughputBPS = cfg.VMStorageTieringHighThroughputBPS
	}
	if config.EnvPinned("ROS_VM_ENABLE_PLACEMENT_CHECKS") {
		base.EnablePlacementChecks = cfg.VMEnablePlacementChecks
	}
	if config.EnvPinned("ROS_VM_PLACEMENT_SKEW_RATIO") {
		base.PlacementSkewRatio = cfg.VMPlacementSkewRatio
	}
	if config.EnvPinned("ROS_VM_ENABLE_SHARED_PVC_CORRELATION") {
		base.EnableSharedPVCCorrelation = cfg.VMEnableSharedPVCCorrelation
	}
	if config.EnvPinned("ROS_VM_NUMA_NODE_MEMORY_GIB") {
		base.NUMANodeMemoryGiB = cfg.VMNUMANodeMemoryGiB
	}
	if config.EnvPinned("ROS_VM_NUMA_ASSUMED_SOCKETS") {
		base.NUMAAssumedSockets = cfg.VMNUMAAssumedSockets
	}
	if config.EnvPinned("ROS_VM_ENABLE_POWER_SCHEDULE") {
		base.EnablePowerSchedule = cfg.VMEnablePowerSchedule
	}
	if config.EnvPinned("ROS_VM_POWER_OFF_MIN_IDLE_DAYS") {
		base.PowerOffMinIdleDays = cfg.VMPowerOffMinIdleDays
	}
	if config.EnvPinned("ROS_VM_POWER_OFF_IDLE_RATIO_THRESHOLD") {
		base.PowerOffIdleRatioThreshold = cfg.VMPowerOffIdleRatioThreshold
	}
	return base
}
