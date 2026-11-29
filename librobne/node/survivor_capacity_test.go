package node

import (
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/librobne/topology"
	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fleetDigest builds one day of a fleet-group node. Pod capacity and pod count
// are first-class here because the survivor capacity screen (#981) turns on
// them; the shared helpers leave PodCapacity at zero, which is the "unknown"
// state the screen must not read as infeasible.
// Every fleet fixture uses the same node capacity; what varies is how much of it
// the requests and pods occupy, which is the quantity the screen reasons about.
const (
	fleetNodeAllocCPUMC  int64 = 16000
	fleetNodeAllocMemKiB int64 = 65536
)

func fleetDigest(node, machineSet string, cpuP95, memP95, cpuReqs, memReqs, pods, podCap int64) DigestRow {
	d := makeDigestRowWithType(
		node, "m5.xlarge", 1,
		cpuP95/2, cpuP95, memP95/2, memP95,
		cpuReqs, memReqs,
		ptr64(fleetNodeAllocCPUMC), ptr64(fleetNodeAllocMemKiB),
	)
	d.MaxPodCount = pods
	d.PodCapacity = podCap
	d.MachineSetName = machineSet
	return d
}

func fleetDigests(nodes map[string]DigestRow) []DigestRow {
	out := make([]DigestRow, 0, 3*len(nodes))
	for day := 1; day <= 3; day++ {
		for _, row := range nodes {
			r := row
			r.BucketDate = r.BucketDate.AddDate(0, 0, day-1)
			out = append(out, r)
		}
	}
	return out
}

func countCode(codes []int16, want int16) int {
	n := 0
	for _, c := range codes {
		if c == want {
			n++
		}
	}
	return n
}

// nodesWithCode lists the cost/medium nodes carrying the consolidation-blocked
// code, which is the only code these fixtures assert on.
func nodesWithCode(recs []Rec) []string {
	var out []string
	for _, r := range recs {
		if r.Engine != "cost" || r.Term != "medium" {
			continue
		}
		if countCode(r.NotificationCodes, types.NotifNodeConsolidationBlocked) > 0 {
			out = append(out, r.Node)
		}
	}
	return out
}

// #981 scenario 2: three candidates pass the per-node pod-headroom gate (90 of
// 110 slots, 18% headroom) while the only survivor sits at 110/110. The
// aggregate P95 math says two nodes can go; the 180 pods that then move have 20
// free slots to land in. Before the screen the group reduction was 2 — the
// recommendation's own inputs prove it impossible.
func TestRecommendNodes_WithholdConsolidationWhenSurvivorPodSlotsFull(t *testing.T) {
	cfg := relaxedUnderutilConfig()

	digests := fleetDigests(map[string]DigestRow{
		"cand-1": fleetDigest("cand-1", "worker-slots", 2000, 12000, 4000, 16000, 90, 110),
		"cand-2": fleetDigest("cand-2", "worker-slots", 2000, 12000, 4000, 16000, 90, 110),
		"cand-3": fleetDigest("cand-3", "worker-slots", 2000, 12000, 4000, 16000, 90, 110),
		"busy":   fleetDigest("busy", "worker-slots", 14000, 55000, 14000, 60000, 110, 110),
	})

	results := RecommendNodes(digests, cfg, defaultThresholdSettings, singleMediumTerm(), topology.TopologyUnknown)

	assert.Equal(t, 0, totalReduction(results),
		"survivor has no free pod slots, so no candidate's pods can be placed")
	blocked := nodesWithCode(results)
	assert.Len(t, blocked, 2, "the two nodes whose reduction was withheld must say so")
	for _, node := range blocked {
		assert.NotEqual(t, "busy", node, "the survivor was never a candidate")
	}
}

// #981 scenario 3: the survivors have pod slots but no free CPU requests. The
// slot dimension passes and the request dimension is what withholds — so this
// also proves the two bounds are independent.
func TestRecommendNodes_WithholdConsolidationWhenSurvivorRequestsFull(t *testing.T) {
	cfg := relaxedUnderutilConfig()

	digests := fleetDigests(map[string]DigestRow{
		"cand-1": fleetDigest("cand-1", "worker-reqs", 2000, 12000, 15500, 16000, 10, 110),
		"cand-2": fleetDigest("cand-2", "worker-reqs", 2000, 12000, 15500, 16000, 10, 110),
		"cand-3": fleetDigest("cand-3", "worker-reqs", 2000, 12000, 15500, 16000, 10, 110),
		"busy":   fleetDigest("busy", "worker-reqs", 14000, 55000, 15500, 60000, 10, 110),
	})

	results := RecommendNodes(digests, cfg, defaultThresholdSettings, singleMediumTerm(), topology.TopologyUnknown)

	assert.Equal(t, 0, totalReduction(results),
		"900 mc of free requests cannot absorb a candidate's 15.5 cores of peak requests")
	assert.NotEmpty(t, nodesWithCode(results))
}

// The screen must stay silent when it cannot evaluate a dimension: an old
// producer that omits pod capacity leaves the slot question unanswerable, and
// withholding on "unknown" would delete valid recommendations cluster-wide. The
// fixture is otherwise scenario 2 — full survivor slots — so a screen that
// treated a missing capacity as zero free slots would land at 0 instead of 2.
func TestRecommendNodes_ConsolidationNotWithheldWhenPodCapacityUnknown(t *testing.T) {
	cfg := relaxedUnderutilConfig()

	digests := fleetDigests(map[string]DigestRow{
		"cand-1": fleetDigest("cand-1", "worker-unknown", 2000, 12000, 4000, 16000, 10, 0),
		"cand-2": fleetDigest("cand-2", "worker-unknown", 2000, 12000, 4000, 16000, 10, 0),
		"cand-3": fleetDigest("cand-3", "worker-unknown", 2000, 12000, 4000, 16000, 10, 0),
		"busy":   fleetDigest("busy", "worker-unknown", 14000, 55000, 14000, 60000, 110, 0),
	})

	results := RecommendNodes(digests, cfg, defaultThresholdSettings, singleMediumTerm(), topology.TopologyUnknown)

	assert.Equal(t, 2, totalReduction(results),
		"without pod capacity the slot screen is unevaluable and must not block")
	assert.Empty(t, nodesWithCode(results))
}

// A partial cap: four candidates, one tight survivor. The aggregate math allows
// three removals; only one fits. The reduction must land on the largest provable
// value, not on all-or-nothing, and exactly the nodes that lost their reduction
// carry the code.
func TestRecommendNodes_PartiallyWithheldConsolidationKeepsProvableReduction(t *testing.T) {
	cfg := relaxedUnderutilConfig()

	digests := fleetDigests(map[string]DigestRow{
		"cand-1": fleetDigest("cand-1", "worker-partial", 2000, 12000, 12000, 16000, 10, 110),
		"cand-2": fleetDigest("cand-2", "worker-partial", 2000, 12000, 12000, 16000, 10, 110),
		"cand-3": fleetDigest("cand-3", "worker-partial", 2000, 12000, 12000, 16000, 10, 110),
		"cand-4": fleetDigest("cand-4", "worker-partial", 2000, 12000, 12000, 16000, 10, 110),
		"busy":   fleetDigest("busy", "worker-partial", 14000, 55000, 15500, 60000, 10, 110),
	})

	results := RecommendNodes(digests, cfg, defaultThresholdSettings, singleMediumTerm(), topology.TopologyUnknown)

	// r=3 → 36 cores moved onto 4.5 cores free; r=2 → 24 onto 8.5; r=1 → 12 onto 12.5.
	assert.Equal(t, 1, totalReduction(results), "only one removal is provable")
	blocked := nodesWithCode(results)
	assert.Len(t, blocked, 2, "the two withheld candidates carry the code; the removed one does not")
	for _, node := range blocked {
		assert.NotEqual(t, "busy", node)
	}
}

// The healthy case must be untouched: room on both bounds, reduction unchanged,
// and no blocked code anywhere.
func TestRecommendNodes_HealthyFleetConsolidationEmitsNoBlockedCode(t *testing.T) {
	cfg := relaxedUnderutilConfig()

	nodes := map[string]DigestRow{}
	for _, name := range []string{"h-1", "h-2", "h-3", "h-4", "h-5"} {
		nodes[name] = fleetDigest(name, "worker-healthy", 6000, 12000, 4000, 16000, 10, 110)
	}

	results := RecommendNodes(fleetDigests(nodes), cfg, defaultThresholdSettings, singleMediumTerm(), topology.TopologyUnknown)

	require.Equal(t, 2, totalReduction(results), "five underutilized nodes with room still remove two")
	assert.Empty(t, nodesWithCode(results))
}
