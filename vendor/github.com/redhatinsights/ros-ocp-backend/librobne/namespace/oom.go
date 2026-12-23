package namespace

import (
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// MergeOOMCounts overlays daily namespace OOM evidence onto existing digest
// rows in place. counts is keyed by namespace and the same UTC bucket-date
// value carried by DigestRow.BucketDate.
//
// A matching count (including a present zero) replaces the row's OOMCountSum.
// Rows without a matching daily count keep their pre-existing OOMCountSum, and
// counts without a matching digest row are ignored: the merge never creates
// namespace rows or days. Callers that need absence to mean "no OOM evidence"
// must therefore pass freshly read/zero-OOM digest rows, not a slice that was
// already merged with another count map.
func MergeOOMCounts(grouped map[NamespaceKey][]types.DigestRow, counts map[NamespaceKey]map[time.Time]int64) {
	for key, rows := range grouped {
		daily := counts[key]
		if len(daily) == 0 {
			continue
		}
		for i := range rows {
			if count, ok := daily[rows[i].BucketDate]; ok {
				rows[i].OOMCountSum = count
			}
		}
		grouped[key] = rows
	}
}
