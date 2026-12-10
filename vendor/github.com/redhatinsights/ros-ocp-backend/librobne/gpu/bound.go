package gpu

import "sort"

// BoundNodeTimeslicingRecs applies a node's card inventory to that node's
// time-slicing recommendations once, across both remaining dimensions (#1163).
//
// Before this, each (node, model, term) row was bounded independently: two
// models on a one-card node could claim a card each, and the three term rows of
// a single group each claimed the full node cap, so the grouped cluster list —
// which sums the rows with no term predicate — could report roughly
// 6 × the node's card cost. The model dimension is a grouping and the term
// dimension is a presentation; neither is a second multiplier.
//
// The allocation, per node:
//
//   - the node's claim is min(Σ candidate containers, cards) — candidate demand
//     is the number of cards' worth of workload the node wants to cover, and a
//     node cannot claim more cards than it has;
//   - the claim is apportioned across the node's terms by their demand
//     (largest remainder, so Σ_terms == node claim exactly), then each term's
//     share across that term's models by the same rule, so
//     Σ_models × Σ_terms ≤ cards by construction.
//
// cards is the node's current physical card count; a node missing from the map
// has an unknown inventory and is bounded to one card, matching the per-row
// fallback in computeTimeslicingSavings and the inventory reader's Bound().
//
// Every row stays a valid recommendation — only TotalNodeSavings (the monetary
// claim) moves. SavingsPerGPU is a per-card rate and is unchanged.
func BoundNodeTimeslicingRecs(recs []*TimeslicingRec, nodeCards map[string]int) {
	byNode := make(map[string][]*TimeslicingRec, len(recs))
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		byNode[rec.NodeName] = append(byNode[rec.NodeName], rec)
	}

	nodes := make([]string, 0, len(byNode))
	for node := range byNode {
		nodes = append(nodes, node)
	}
	sort.Strings(nodes)

	for _, node := range nodes {
		rows := byNode[node]
		cards := nodeCards[node]
		if cards < 1 {
			cards = 1
		}

		termRows := make(map[string][]*TimeslicingRec, 3)
		termDemand := make(map[string]int, 3)
		termOrder := orderedTerms(rows)
		for _, rec := range rows {
			termRows[rec.Term] = append(termRows[rec.Term], rec)
			termDemand[rec.Term] += len(rec.CandidateContainers)
		}

		for term, share := range apportion(cards, termDemand, termOrder) {
			models := termRows[term]
			modelDemand := make(map[string]int, len(models))
			modelOrder := orderedModels(models)
			for _, rec := range models {
				modelDemand[rec.GPUModel] += len(rec.CandidateContainers)
			}
			for model, claimed := range apportion(share, modelDemand, modelOrder) {
				for _, rec := range models {
					if rec.GPUModel != model {
						continue
					}
					rec.TotalNodeSavings = scaleSavings(rec.SavingsPerGPU, claimed)
				}
			}
		}
	}
}

// orderedTerms returns the node's terms in a stable order, so apportionment and
// its rounding are reproducible run to run.
func orderedTerms(rows []*TimeslicingRec) []string {
	seen := make(map[string]struct{}, 3)
	order := make([]string, 0, 3)
	for _, rec := range rows {
		if _, ok := seen[rec.Term]; ok {
			continue
		}
		seen[rec.Term] = struct{}{}
		order = append(order, rec.Term)
	}
	return order
}

func orderedModels(rows []*TimeslicingRec) []string {
	seen := make(map[string]struct{}, len(rows))
	order := make([]string, 0, len(rows))
	for _, rec := range rows {
		if _, ok := seen[rec.GPUModel]; ok {
			continue
		}
		seen[rec.GPUModel] = struct{}{}
		order = append(order, rec.GPUModel)
	}
	return order
}

// apportion splits limit units across keys in proportion to demand, using
// largest-remainder rounding so the parts sum to min(limit, Σ demand). A key
// never receives more than its own demand. Ties break by the given order, which
// keeps the result deterministic.
func apportion(limit int, demand map[string]int, order []string) map[string]int {
	shares := make(map[string]int, len(order))
	if limit <= 0 {
		return shares
	}

	// A row with no candidates claims nothing, so it must not take part in the
	// rounding: a zero-demand key would otherwise be eligible for the leftover
	// unit when its remainder ties with a real one.
	keys := make([]string, 0, len(order))
	total := 0
	for _, key := range order {
		if demand[key] <= 0 {
			continue
		}
		keys = append(keys, key)
		total += demand[key]
	}
	if total == 0 {
		return shares
	}
	if limit >= total {
		// Every row can claim its whole demand; no card is over-committed
		// because the node claim never exceeds its inventory.
		for _, key := range keys {
			shares[key] = demand[key]
		}
		return shares
	}

	type remainder struct {
		key   string
		value int
		index int
	}
	remainders := make([]remainder, 0, len(keys))
	assigned := 0
	for i, key := range keys {
		base := demand[key] * limit / total
		shares[key] = base
		assigned += base
		remainders = append(remainders, remainder{key: key, value: demand[key] * limit % total, index: i})
	}

	left := limit - assigned
	sort.SliceStable(remainders, func(i, j int) bool {
		if remainders[i].value != remainders[j].value {
			return remainders[i].value > remainders[j].value
		}
		return remainders[i].index < remainders[j].index
	})
	for i := 0; i < left && i < len(remainders); i++ {
		// left < number of keys when limit < total, and each base is strictly
		// below its demand, so a +1 never exceeds a key's demand.
		shares[remainders[i].key]++
	}
	return shares
}

// scaleSavings returns the monthly saving a claim of cards is worth at the
// row's per-card rate. nil stays nil: no known rate means no money claim.
func scaleSavings(perCard *float32, cards int) *float32 {
	if perCard == nil {
		return nil
	}
	if cards < 0 {
		cards = 0
	}
	total := *perCard * float32(cards)
	return &total
}
