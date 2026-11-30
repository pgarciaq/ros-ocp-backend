package csv

import (
	"slices"
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/digest"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

// AttachHourP75Max sets Row.CPUUsageHourP75MaxMC on the off-window legs
// (#835): the maximum, over each container-day's hourly buckets, of that
// hour's nearest-lower-rank p75 of CPU usage. weightFn selects the window
// (samples with weight <= 0 are excluded), exactly as DailyDigestsWeighted
// built the legs.
//
// The hour counts as active when MOST of it is: at the 15-minute production
// cadence four samples per hour make p75 its second-largest value — the
// recorded "at least two of four" — while a 1-sample hour (hourly CSVs) is
// that hour's only observation. It is the offline twin of the server
// writer's maxHourP75MC, so the CSV path and ingestion produce the same
// evidence.
func AttachHourP75Max(legs []types.KeyedDigest, rows []Row, weightFn SampleWeightFunc) {
	if len(legs) == 0 || len(rows) == 0 {
		return
	}
	type groupKey struct {
		container types.ContainerKey
		day       time.Time
	}
	byHour := make(map[groupKey]map[hourKey][]int64, len(legs))
	for _, row := range rows {
		if weightFn != nil && weightFn(row.IntervalStart) <= 0 {
			continue
		}
		gk := groupKey{
			container: types.ContainerKey{
				Namespace:     row.Namespace,
				Workload:      row.WorkloadName,
				WorkloadType:  row.WorkloadType,
				ContainerName: row.ContainerName,
			},
			day: time.Date(row.IntervalStart.Year(), row.IntervalStart.Month(), row.IntervalStart.Day(),
				0, 0, 0, 0, time.UTC),
		}
		group := byHour[gk]
		if group == nil {
			group = make(map[hourKey][]int64, 24)
			byHour[gk] = group
		}
		h := truncateToHour(row.IntervalStart)
		group[h] = append(group[h], row.CPUUsageMC)
	}
	for i := range legs {
		gk := groupKey{container: legs[i].Key, day: legs[i].Row.BucketDate.UTC()}
		hours, ok := byHour[gk]
		if !ok {
			continue
		}
		var max int64
		for _, values := range hours {
			slices.Sort(values)
			if v := digest.PercentileFromSorted(values, 0.75); v > max {
				max = v
			}
		}
		legs[i].Row.CPUUsageHourP75MaxMC = max
	}
}
