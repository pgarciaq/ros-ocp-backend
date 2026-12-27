package csv

import (
	"cmp"
	"slices"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

type quotaDigestKey struct {
	Namespace string
	QuotaName string
	Date      time.Time
}

type quotaDigestAgg struct {
	initialized        bool
	cpuRequestHard     int64
	cpuRequestUsed     quota.UsedValue
	cpuLimitHard       int64
	cpuLimitUsed       quota.UsedValue
	memoryRequestHard  int64
	memoryRequestUsed  quota.UsedValue
	memoryLimitHard    int64
	memoryLimitUsed    quota.UsedValue
	storageRequestHard int64
	storageRequestUsed quota.UsedValue
	podsHard           int64
	podsUsed           quota.UsedValue
	objectCountHard    int64
	objectCountUsed    quota.UsedValue
	usedInput          quota.UsedInputMask
}

// HasQuotaUsedInput reports whether any used input contributed to the
// aggregate.
func (a *quotaDigestAgg) HasQuotaUsedInput() bool {
	return a.usedInput.Any()
}

func (a *quotaDigestAgg) snapshot(key quotaDigestKey) quota.NamespaceQuotaSnapshot {
	return quota.NamespaceQuotaSnapshot{
		Namespace:               key.Namespace,
		QuotaName:               key.QuotaName,
		CPURequestHardMC:        a.cpuRequestHard,
		CPULimitHardMC:          a.cpuLimitHard,
		MemoryRequestHardBytes:  a.memoryRequestHard,
		MemoryLimitHardBytes:    a.memoryLimitHard,
		CPURequestUsedMC:        a.cpuRequestUsed,
		CPULimitUsedMC:          a.cpuLimitUsed,
		MemoryRequestUsedBytes:  a.memoryRequestUsed,
		MemoryLimitUsedBytes:    a.memoryLimitUsed,
		StorageRequestHardBytes: a.storageRequestHard,
		StorageRequestUsedBytes: a.storageRequestUsed,
		PodsHard:                a.podsHard,
		PodsUsed:                a.podsUsed,
		ObjectCountHard:         a.objectCountHard,
		ObjectCountUsed:         a.objectCountUsed,
		// CSV parsing records explicit presence, so these snapshots are
		// presence-v1. Legacy semantics arise only when reading stored rows;
		// no CSV-derived snapshot is intentionally legacy.
		UsedSemantics:  quota.UsedSemanticsPresenceV1,
		UsedInput:      a.usedInput,
		LastObservedAt: key.Date,
	}
}

func aggregateNamespaceQuotaDays(rows []NamespaceRow) map[quotaDigestKey]*quotaDigestAgg {
	daily := make(map[quotaDigestKey]*quotaDigestAgg)
	for _, row := range rows {
		if row.QuotaName == "" {
			continue
		}
		end := row.IntervalEnd
		if end.IsZero() {
			end = row.IntervalStart
		}
		date := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.UTC)
		key := quotaDigestKey{Namespace: row.Namespace, QuotaName: row.QuotaName, Date: date}
		agg, ok := daily[key]
		if !ok {
			// First row is a complete observation, including unknown used
			// values. Initialize directly: merging into a zero-value
			// aggregate would treat unknown as an identity and could
			// fabricate a known value from an all-unknown first row.
			agg = &quotaDigestAgg{
				initialized:        true,
				cpuRequestHard:     row.CPURequestMC,
				cpuLimitHard:       row.CPULimitMC,
				memoryRequestHard:  row.MemRequestKiB * 1024,
				memoryLimitHard:    row.MemLimitKiB * 1024,
				cpuRequestUsed:     row.CPURequestUsedMC,
				cpuLimitUsed:       row.CPULimitUsedMC,
				memoryRequestUsed:  row.MemoryRequestUsedBytes,
				memoryLimitUsed:    row.MemoryLimitUsedBytes,
				storageRequestHard: row.StorageRequestHardBytes,
				storageRequestUsed: row.StorageRequestUsedBytes,
				podsHard:           row.PodsHard,
				podsUsed:           row.PodsUsed,
				objectCountHard:    row.ObjectCountHard,
				objectCountUsed:    row.ObjectCountUsed,
				usedInput:          row.UsedInput,
			}
			daily[key] = agg
			continue
		}
		agg.cpuRequestHard = max(agg.cpuRequestHard, row.CPURequestMC)
		agg.cpuLimitHard = max(agg.cpuLimitHard, row.CPULimitMC)
		agg.memoryRequestHard = max(agg.memoryRequestHard, row.MemRequestKiB*1024)
		agg.memoryLimitHard = max(agg.memoryLimitHard, row.MemLimitKiB*1024)
		agg.cpuRequestUsed = quota.MergeUsed(agg.cpuRequestUsed, row.CPURequestUsedMC)
		agg.cpuLimitUsed = quota.MergeUsed(agg.cpuLimitUsed, row.CPULimitUsedMC)
		agg.memoryRequestUsed = quota.MergeUsed(agg.memoryRequestUsed, row.MemoryRequestUsedBytes)
		agg.memoryLimitUsed = quota.MergeUsed(agg.memoryLimitUsed, row.MemoryLimitUsedBytes)
		agg.storageRequestHard = max(agg.storageRequestHard, row.StorageRequestHardBytes)
		agg.storageRequestUsed = quota.MergeUsed(agg.storageRequestUsed, row.StorageRequestUsedBytes)
		agg.podsHard = max(agg.podsHard, row.PodsHard)
		agg.podsUsed = quota.MergeUsed(agg.podsUsed, row.PodsUsed)
		agg.objectCountHard = max(agg.objectCountHard, row.ObjectCountHard)
		agg.objectCountUsed = quota.MergeUsed(agg.objectCountUsed, row.ObjectCountUsed)
		agg.usedInput |= row.UsedInput
	}
	return daily
}

// DailyNamespaceQuotaDigests aggregates named ResourceQuota rows by day:
// hard fields use max and used fields use unknown-absorbing MergeUsed. One row
// per namespace×quota_name×day. LastObservedAt is that day's date (interval
// end). Rows with empty quota_name are skipped.
func DailyNamespaceQuotaDigests(rows []NamespaceRow) []quota.NamespaceQuotaSnapshot {
	daily := aggregateNamespaceQuotaDays(rows)
	out := make([]quota.NamespaceQuotaSnapshot, 0, len(daily))
	for key, agg := range daily {
		out = append(out, agg.snapshot(key))
	}
	slices.SortFunc(out, func(a, b quota.NamespaceQuotaSnapshot) int {
		if n := cmp.Compare(a.Namespace, b.Namespace); n != 0 {
			return n
		}
		if n := cmp.Compare(a.QuotaName, b.QuotaName); n != 0 {
			return n
		}
		return a.LastObservedAt.Compare(b.LastObservedAt)
	})
	return out
}

// LatestNamespaceQuotaSnapshots keeps the latest day per namespace×quota_name
// from DailyNamespaceQuotaDigests.
func LatestNamespaceQuotaSnapshots(rows []NamespaceRow) []quota.NamespaceQuotaSnapshot {
	return LatestNamespaceQuotaFromDaily(DailyNamespaceQuotaDigests(rows))
}

// LatestNamespaceQuotaFromDaily keeps the latest day per namespace×quota_name.
func LatestNamespaceQuotaFromDaily(daily []quota.NamespaceQuotaSnapshot) []quota.NamespaceQuotaSnapshot {
	latest := make(map[quotaIdentity]quota.NamespaceQuotaSnapshot)
	for _, snap := range daily {
		id := quotaIdentity{Namespace: snap.Namespace, QuotaName: snap.QuotaName}
		prev, ok := latest[id]
		if ok && !snap.LastObservedAt.After(prev.LastObservedAt) {
			continue
		}
		latest[id] = snap
	}
	out := make([]quota.NamespaceQuotaSnapshot, 0, len(latest))
	for _, snap := range latest {
		out = append(out, snap)
	}
	slices.SortFunc(out, func(a, b quota.NamespaceQuotaSnapshot) int {
		if n := cmp.Compare(a.Namespace, b.Namespace); n != 0 {
			return n
		}
		return cmp.Compare(a.QuotaName, b.QuotaName)
	})
	return out
}

type quotaIdentity struct {
	Namespace string
	QuotaName string
}
