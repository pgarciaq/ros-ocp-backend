package types

// Notification codes matching notification_code_definitions seed data.
const (
	NotifLowConfidence           int16 = 1
	NotifStaleData               int16 = 2
	NotifOOMDetected             int16 = 3
	NotifPDBCaveat               int16 = 4
	NotifIdleWorkload            int16 = 5
	NotifRecApplied              int16 = 6
	NotifNewWorkload             int16 = 7
	NotifMemoryTrendingUp        int16 = 9
	NotifGPUUnderutilized        int16 = 10
	NotifNodeUnderutilized       int16 = 11
	NotifNodeOvercommitted       int16 = 12
	NotifStrandedResources       int16 = 13
	NotifASaturated              int16 = 14
	NotifNodeIdle                int16 = 15
	NotifAFlapping               int16 = 16
	NotifARecommended            int16 = 17
	NotifVMIdle                  int16 = 18
	NotifVMOversized             int16 = 19
	NotifPVCOrphaned             int16 = 20
	NotifHPASaturated            int16 = 21
	NotifHPAActive               int16 = 22
	NotifInstanceNotInCat        int16 = 23
	NotifInstanceDeprecated      int16 = 24
	NotifNoCostData              int16 = 25
	NotifGPUIdle                 int16 = 26
	NotifGPUMemBound             int16 = 27
	NotifGPUNoProfilingData      int16 = 28
	NotifPVCOversized            int16 = 29
	NotifPVCNearFull             int16 = 30
	NotifSnapshotOrphaned        int16 = 31
	NotifSnapshotNeverUsed       int16 = 32
	NotifSnapshotRedundant       int16 = 33
	NotifSnapshotStale           int16 = 34
	NotifSnapshotManaged         int16 = 35
	NotifGPUTimeSharingCandidate int16 = 36
	NotifQuotaNearCapacity       int16 = 70
	NotifQuotaOversized          int16 = 71
	NotifQuotaBlocking           int16 = 72
	NotifClusterQuotaAtCapacity  int16 = 73
	NotifNodePodSchedulingLimit  int16 = 74
	NotifNodeFleetConsolidation  int16 = 76
	NotifSparseData              int16 = 77
	NotifGPUMultiDevice          int16 = 78
	NotifNodeBHNotPeakSafe       int16 = 79
	NotifGPUBHOfficeWindow       int16 = 80
	NotifGPUTSBHClusterWindow    int16 = 81
	NotifVMBHOfficeWindow        int16 = 82
	NotifNodeHostedScope         int16 = 83
	NotifNodeInfraScope          int16 = 84
	NotifNodeCPScope             int16 = 85
	// NotifUnstableContainer is 86: 48 was already taken by VM_CRASH_LOOP
	// and every other code below 70 by the VM series, so 86 (next free
	// overall) carries the container crash-loop quality gate.
	NotifUnstableContainer int16 = 86
	// NotifNodePressure is 87 (next free): node-pressure conditions observed
	// in window — consolidation withheld, usage baselines untrustworthy.
	NotifNodePressure int16 = 87
	// NotifNodeUsageOverCapacity is 88 (#890): the node's summed p95 usage
	// exceeds its stored allocatable capacity by more than the 1% measurement
	// tolerance — physically impossible for an honest producer, so the data
	// is implausible (double-counted or misattributed pods upstream). The
	// code self-clears: node notification codes are recomputed and replaced
	// each run, so it disappears once sane data replaces the window.
	// Threshold rationale: docs-site/architecture/notification-codes.md (#890).
	NotifNodeUsageOverCapacity int16 = 88
	// NotifNodeConsolidationBlocked is 91 (#981): the node was a fleet-reduction
	// candidate, but the nodes that would remain cannot absorb its pods' daily
	// peak requests or pod slots, so node_count_reduction is withheld. A daily
	// maximum is an upper bound and a daily minimum a lower bound, so the screen
	// proves a fit when it passes; a failure only means the fit is unproven
	// (#710), which is why this withholds instead of asserting infeasibility.
	// 89 and 90 are skipped: they are reserved for Tier 2's MachineSet
	// notifications (machineset-recommendations.md), which were never registered.
	NotifNodeConsolidationBlocked int16 = 91
)

// NotificationThresholds holds notification evaluation thresholds derived from sizing settings.
type NotificationThresholds struct {
	LowConfidenceThreshold float32
	SparseDataThreshold    int
	MemTrendSlopeThreshold float64
	// CrashLoopRestartThreshold is reserved / always 3 in production until
	// wired to settings (zero value means 3 via the effective fallback).
	CrashLoopRestartThreshold int32
}

// DefaultCrashLoopRestartThreshold mirrors the VM CrashLoopRestartThreshold
// default: a zero-value threshold input means 3.
const DefaultCrashLoopRestartThreshold int32 = 3

// EffectiveCrashLoopRestartThreshold returns th.CrashLoopRestartThreshold with
// the zero-means-3 fallback applied, so engine gating and notification
// evaluation share one threshold source.
func (th NotificationThresholds) EffectiveCrashLoopRestartThreshold() int32 {
	if th.CrashLoopRestartThreshold < 1 {
		return DefaultCrashLoopRestartThreshold
	}
	return th.CrashLoopRestartThreshold
}

// NotificationThresholdsFromSizing extracts notification thresholds from sizing settings.
func NotificationThresholdsFromSizing(th SizingThresholdSettings) NotificationThresholds {
	return NotificationThresholds{
		LowConfidenceThreshold: th.LowConfidenceThreshold,
		SparseDataThreshold:    th.SparseDataThreshold,
		MemTrendSlopeThreshold: th.MemTrendSlopeThreshold,
	}
}
