package gpu

import (
	"time"
)

// GPUContainerKey identifies a container for GPU recommendation lookups.
type GPUContainerKey struct {
	Namespace     string
	Workload      string
	ContainerName string
}

// GroupGPURecsByNodeAndModel groups GPU container recommendations by node × GPU model × term.
// nodeGPUCards is the node's GPU card count (from the node digest inventory); nodes
// absent from the map get an unknown inventory (GPUCards 0), which bounds the
// node-level savings to a single card rather than leaving it unbounded.
func GroupGPURecsByNodeAndModel(
	gpuRecs map[GPUContainerKey][]*GPURec,
	nodeMap map[GPUContainerKey]string,
	nodeLastSeen map[string]time.Time,
	nodeGPUCards map[string]int,
	clusterUUID string,
) []NodeGPUGroup {
	type groupKey struct {
		node  string
		model string
		term  string
	}
	grouped := map[groupKey]*NodeGPUGroup{}

	for key, recs := range gpuRecs {
		nodeName := nodeMap[key]
		if nodeName == "" {
			continue
		}

		for _, rec := range recs {
			gk := groupKey{node: nodeName, model: rec.GPUModelName, term: rec.Term}
			g, ok := grouped[gk]
			if !ok {
				g = &NodeGPUGroup{
					NodeName:    nodeName,
					ClusterUUID: clusterUUID,
					GPUModel:    rec.GPUModelName,
					Term:        rec.Term,
					LastSeen:    nodeLastSeen[nodeName],
					GPUCards:    nodeGPUCards[nodeName],
				}
				grouped[gk] = g
			}
			// #1076: the group's data coverage is the containers' observed-day
			// count, not their number. Take the minimum so the group verdict is
			// backed by the weakest container.
			// #1174 / V21-LEG1-S25-03: only measured values participate. The
			// old rule skipped every zero to protect groups built without the
			// field, which conflated "not carried" with "observed nothing" and
			// let a group of [0, 7] report 7. DataDaysKnown carries that
			// distinction, so an unset rec is ignored and a measured zero is
			// the weakest known coverage.
			if rec.DataDaysKnown && (!g.DataDaysKnown || rec.DataDays < g.DataDays) {
				g.DataDays = rec.DataDays
				g.DataDaysKnown = true
			}
			g.Containers = append(g.Containers, NodeGPUContainer{
				Namespace: key.Namespace,
				Workload:  key.Workload,
				Container: key.ContainerName,
				Rec:       rec,
			})
		}
	}

	result := make([]NodeGPUGroup, 0, len(grouped))
	for _, g := range grouped {
		result = append(result, *g)
	}
	return result
}
