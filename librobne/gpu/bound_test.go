package gpu

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rate(v float32) *float32 { return &v }

func tsRec(node, model, term string, candidates int, perCard *float32) *TimeslicingRec {
	rec := &TimeslicingRec{
		NodeName:      node,
		GPUModel:      model,
		Term:          term,
		SavingsPerGPU: perCard,
	}
	for i := 0; i < candidates; i++ {
		rec.CandidateContainers = append(rec.CandidateContainers, GPUContainerRef{
			Namespace: "ns", Workload: "wl", Container: "c",
		})
	}
	// The per-row cap the compute step applies on its own: min(candidates, cards)
	// is not knowable here, so seed the pre-bound value as if the row had been
	// capped against the full node inventory — the state the post-pass corrects.
	rec.TotalNodeSavings = scaleSavings(perCard, 0)
	return rec
}

func sumSavings(recs []*TimeslicingRec) float32 {
	var sum float32
	for _, rec := range recs {
		if rec.TotalNodeSavings != nil {
			sum += *rec.TotalNodeSavings
		}
	}
	return sum
}

// #1163 (V21-LEG1-S10-02): the node-wide card count used to be copied onto
// every model group, so a two-model one-card node claimed a card's worth of
// savings twice. The model dimension is a grouping.
func TestBoundNodeTimeslicingRecs_TwoModelsOneCard(t *testing.T) {
	perCard := rate(500)
	recs := []*TimeslicingRec{
		tsRec("node-a", "NVIDIA A100", "short", 2, perCard),
		tsRec("node-a", "NVIDIA T4", "short", 2, perCard),
	}

	BoundNodeTimeslicingRecs(recs, map[string]int{"node-a": 1})

	assert.Equal(t, float32(500), sumSavings(recs),
		"two models on a one-card node must claim one card between them, not one each")
	for _, rec := range recs {
		require.NotNil(t, rec.TotalNodeSavings)
		assert.LessOrEqual(t, *rec.TotalNodeSavings, float32(500),
			"no single model row may exceed the node's whole card cost")
	}
}

// #1163 (V21-LEG1-S10-01): the term dimension is a presentation. Each term row
// used to carry the full node cap, and the grouped cluster list sums the rows
// with no term predicate — three terms, three caps.
func TestBoundNodeTimeslicingRecs_TermsShareTheNodeClaim(t *testing.T) {
	perCard := rate(1000)
	recs := []*TimeslicingRec{
		tsRec("node-a", "NVIDIA A100", "short", 1, perCard),
		tsRec("node-a", "NVIDIA A100", "medium", 1, perCard),
		tsRec("node-a", "NVIDIA A100", "long", 1, perCard),
	}

	BoundNodeTimeslicingRecs(recs, map[string]int{"node-a": 1})

	assert.Equal(t, float32(1000), sumSavings(recs),
		"the three term rows must sum to the node's one card, not to three")
}

// The claim is min(demand, cards): a node with spare cards does not gain
// savings it cannot realize, and does not lose the ones it can.
func TestBoundNodeTimeslicingRecs_ClaimIsMinDemandAndCards(t *testing.T) {
	perCard := rate(1000)

	under := []*TimeslicingRec{tsRec("node-a", "NVIDIA A100", "short", 2, perCard)}
	BoundNodeTimeslicingRecs(under, map[string]int{"node-a": 4})
	require.NotNil(t, under[0].TotalNodeSavings)
	assert.Equal(t, float32(2000), *under[0].TotalNodeSavings,
		"two candidates on a four-card node claim two cards, not four")

	over := []*TimeslicingRec{tsRec("node-b", "NVIDIA A100", "short", 6, perCard)}
	BoundNodeTimeslicingRecs(over, map[string]int{"node-b": 2})
	require.NotNil(t, over[0].TotalNodeSavings)
	assert.Equal(t, float32(2000), *over[0].TotalNodeSavings,
		"six candidates on a two-card node claim two cards, not six")
}

// An unknown inventory (node absent from the map) bounds to one card, the same
// conservative fallback the per-row compute and the inventory reader use.
func TestBoundNodeTimeslicingRecs_UnknownInventoryIsOneCard(t *testing.T) {
	perCard := rate(750)
	recs := []*TimeslicingRec{tsRec("node-unknown", "NVIDIA A100", "short", 5, perCard)}

	BoundNodeTimeslicingRecs(recs, nil)

	require.NotNil(t, recs[0].TotalNodeSavings)
	assert.Equal(t, float32(750), *recs[0].TotalNodeSavings,
		"an unknown inventory is one card, never zero (which would hide the recommendation) and never the candidate count")
}

// No known rate means no money claim; the bound must not invent one.
func TestBoundNodeTimeslicingRecs_NoRateStaysNil(t *testing.T) {
	recs := []*TimeslicingRec{tsRec("node-a", "NVIDIA A100", "short", 3, nil)}

	BoundNodeTimeslicingRecs(recs, map[string]int{"node-a": 2})

	assert.Nil(t, recs[0].TotalNodeSavings)
}

// The invariant the issue states, at node, model, term and cluster grain: for
// any mix of models, terms, candidates and inventories, the claimed money never
// exceeds the node's cards at the per-card rate, and the term rows sum to the
// node claim exactly. Fixtures are deliberately non-round (2, 3, 5 candidates;
// 1, 3 cards) so an allocation that silently rounds each row up cannot pass.
func TestBoundNodeTimeslicingRecs_InvariantAcrossGrains(t *testing.T) {
	perCard := rate(400)

	nodes := map[string]int{"node-1": 1, "node-2": 3}
	recs := []*TimeslicingRec{
		tsRec("node-1", "NVIDIA A100", "short", 2, perCard),
		tsRec("node-1", "NVIDIA A100", "medium", 3, perCard),
		tsRec("node-1", "NVIDIA T4", "short", 2, perCard),
		tsRec("node-2", "NVIDIA A100", "short", 5, perCard),
		tsRec("node-2", "NVIDIA T4", "medium", 3, perCard),
		tsRec("node-3", "NVIDIA T4", "long", 2, perCard),
	}

	BoundNodeTimeslicingRecs(recs, nodes)

	perNode := map[string]float32{}
	perNodeModel := map[string]float32{}
	perNodeTerm := map[string]float32{}
	for _, rec := range recs {
		require.NotNil(t, rec.TotalNodeSavings, "%s/%s/%s lost its money claim", rec.NodeName, rec.GPUModel, rec.Term)
		perNode[rec.NodeName] += *rec.TotalNodeSavings
		perNodeModel[rec.NodeName+"/"+rec.GPUModel] += *rec.TotalNodeSavings
		perNodeTerm[rec.NodeName+"/"+rec.Term] += *rec.TotalNodeSavings
	}

	assert.Equal(t, map[string]float32{"node-1": 400, "node-2": 1200, "node-3": 400}, perNode,
		"each node claims min(demand, cards) × rate; node-3 has no inventory and claims one card")
	for key, got := range perNodeModel {
		assert.LessOrEqual(t, got, perNode[nodeOf(key)], "no model group may exceed its node's claim (%s)", key)
	}
	for key, got := range perNodeTerm {
		assert.LessOrEqual(t, got, perNode[nodeOf(key)], "no term row may exceed its node's claim (%s)", key)
	}
	byModel := map[string]float32{}
	for key, got := range perNodeModel {
		byModel[nodeOf(key)] += got
	}
	byTerm := map[string]float32{}
	for key, got := range perNodeTerm {
		byTerm[nodeOf(key)] += got
	}
	assert.Equal(t, perNode, byModel, "per-node totals are the same whether summed by model or by term")
	assert.Equal(t, perNode, byTerm, "per-node totals are the same whether summed by model or by term")
}

// The property test's arithmetic, on generated shapes: for every node and every
// model, Σ_terms is at most the node's claim, and the cluster total is at most
// Σ cards_now × rate. This is the mechanical form of "Σ min(candidates,
// cards_now) × rate ≤ Σ cards_now × rate".
func TestBoundNodeTimeslicingRecs_ClusterTotalNeverExceedsCardCost(t *testing.T) {
	perCard := rate(100)
	terms := []string{"short", "medium", "long"}
	models := []string{"NVIDIA A100", "NVIDIA T4", "NVIDIA L40S"}

	var recs []*TimeslicingRec
	cards := map[string]int{"node-1": 1, "node-2": 2, "node-3": 3, "node-4": 5}
	for node := range cards {
		for _, model := range models {
			for i, term := range terms {
				// candidate counts: 1..3, deliberately different per (model, term)
				recs = append(recs, tsRec(node, model, term, 1+((i+len(model))%3), perCard))
			}
		}
	}
	// One node with no inventory at all: it must still be bounded to one card.
	for _, model := range models {
		recs = append(recs, tsRec("node-unknown", model, "short", 3, perCard))
	}
	cards["node-unknown"] = 1

	BoundNodeTimeslicingRecs(recs, cards)

	var clusterTotal float32
	perNode := map[string]float32{}
	perNodeModel := map[string]float32{}
	for _, rec := range recs {
		require.NotNil(t, rec.TotalNodeSavings)
		clusterTotal += *rec.TotalNodeSavings
		perNode[rec.NodeName] += *rec.TotalNodeSavings
		perNodeModel[rec.NodeName+"/"+rec.GPUModel] += *rec.TotalNodeSavings
	}

	var cardCost float32
	for node, n := range cards {
		cardCost += float32(n) * *perCard
		if got := perNode[node]; got > float32(n)**perCard {
			t.Errorf("node %s claims %v, above its %d-card cost %v", node, got, n, float32(n)**perCard)
		}
	}
	assert.LessOrEqual(t, clusterTotal, cardCost,
		"cluster total must stay within Σ cards_now × rate, however many models and terms exist")

	for key, got := range perNodeModel {
		assert.LessOrEqual(t, got, perNode[nodeOf(key)],
			"model group %s may not exceed its node's claim", key)
	}
}

// nodeOf reads the node name out of a "node/model" aggregation key.
func nodeOf(key string) string {
	for i := 0; i < len(key); i++ {
		if key[i] == '/' {
			return key[:i]
		}
	}
	return key
}

// #1163 / V21-LEG1-S25-02, permanent regression: the per-row cap used to be
// taken against the group's card number, which the readers filled from a window
// maximum — so a node that now has one card could still be priced for four. The
// composition is what this test exercises: the compute step caps against the
// number it was handed, and the node bound corrects it against the inventory the
// node has now.
func TestTimeslicingSavings_StaleWindowMaxNeverExceedsCurrentCardCost(t *testing.T) {
	staleCards := 4 // what a window MAX hands to the group for a node that has 1 now
	perCard := rate(1000)

	group := NodeGPUGroup{
		NodeName:    "node-shrunk",
		ClusterUUID: "cluster-a",
		GPUModel:    "NVIDIA A100-SXM4-40GB",
		Term:        "short",
		GPUCards:    staleCards,
		DataDays:    7,
	}
	for i := 0; i < 4; i++ {
		group.Containers = append(group.Containers, NodeGPUContainer{
			Namespace: "ns", Workload: "wl", Container: "c",
			Rec: &GPURec{
				Classification:      GPUClassUnderutilized,
				SMActiveAvg:         0.02,
				DRAMActiveAvg:       0.05,
				TensorPipeActiveAvg: 0.02,
				FBUsageMaxMiB:       2048,
				GPUModelName:        "NVIDIA A100-SXM4-40GB",
				Confidence:          0.9,
			},
		})
	}

	rec := ComputeNodeTimeslicingRecWithSettings(group, perCard, time.Now().UTC(), DefaultGPUThresholdSettings())
	require.NotNil(t, rec, "the fixture must produce a time-slicing recommendation, or the test proves nothing")
	require.NotNil(t, rec.TotalNodeSavings)
	require.NotNil(t, rec.SavingsPerGPU)
	assert.Equal(t, *rec.SavingsPerGPU*float32(staleCards), *rec.TotalNodeSavings,
		"the per-row compute step prices all four cards it was told about — the stale-max input")
	assert.Greater(t, *rec.TotalNodeSavings, *rec.SavingsPerGPU,
		"the fixture must actually over-claim before the bound, or the test proves nothing")

	BoundNodeTimeslicingRecs([]*TimeslicingRec{rec}, map[string]int{"node-shrunk": 1})

	require.NotNil(t, rec.TotalNodeSavings)
	assert.LessOrEqual(t, *rec.TotalNodeSavings, float32(1000),
		"the node has one card now, so its saving cannot exceed one card's cost")
	assert.Equal(t, *rec.SavingsPerGPU, *rec.TotalNodeSavings,
		"with one card claimed the total is exactly the per-card rate")
}
