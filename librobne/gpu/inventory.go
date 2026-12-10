package gpu

import (
	"time"

	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
)

// GPU card-inventory provenance. A count is only as good as the column it came
// from, and the node digest stores more than one unit, so the provenance
// travels with the number instead of being inferred from its shape (#1163).
const (
	// GPUCardSourceUUID is a physical card count: the number of distinct
	// gpu_uuid values observed on the node-day (#1094).
	GPUCardSourceUUID = "uuid"
	// GPUCardSourceUnknown means no physical count was available. Cards stays 0
	// and Bound applies the one-card floor.
	GPUCardSourceUnknown = "unknown"
)

// unknownGPUCards is the floor for a node whose inventory is unknown. It
// understates a multi-card node but never leaves a savings calculation open.
const unknownGPUCards = 1

// NodeGPUCardInventory is what the system knows about one node's physical GPU
// count, and how it knows it. It is the single definition of "how many cards
// does this node have": the time-slicing savings bound (#1002), the Tier-B
// per-card rate (#942) and the robne CLI all read it (#1163).
type NodeGPUCardInventory struct {
	// Cards is the physical card count on the node's latest digest. 0 means
	// unknown — never "this node has no GPUs", which is expressed by the node
	// being absent from the map.
	Cards int
	// Source is GPUCardSourceUUID or GPUCardSourceUnknown.
	Source string
	// AsOf is the bucket_date the count came from. Zero when unknown.
	AsOf time.Time
}

// Known reports whether Cards is a physical count rather than the floor.
func (i NodeGPUCardInventory) Known() bool {
	return i.Source == GPUCardSourceUUID && i.Cards > 0
}

// Bound is the card count a savings calculation may not exceed. An unknown
// inventory bounds to one card rather than to zero (which would erase the
// saving) or to the operator's allocatable count (which is a slot count on the
// nodes this bound exists for).
func (i NodeGPUCardInventory) Bound() int {
	if i.Cards > 0 {
		return i.Cards
	}
	return unknownGPUCards
}

// NodeGPUCardsNow answers "how many physical GPU cards does this node have now"
// from the node digests. It is the one owner of that definition; callers must
// not re-derive it.
//
// Two rules make it that owner:
//
//   - Latest, not maximum. A node that dropped from four cards to one mid-window
//     has one card. Taking MAX over the window let an earlier four-card digest
//     bound the savings of a node that no longer has the cards
//     (V21-LEG5-SVC-A-01-S10).
//   - Physical, not allocatable. node_gpu_count is the operator's advertised
//     allocatable count, which on a time-sliced node is cards × replicas — so
//     as a card count it is wrong by exactly the factor this bound controls.
//     A day carrying only that number yields an unknown inventory, never a card
//     count (decision Q4 of #1163).
//
// A node appears in the result when any day reported GPU evidence, either a
// physical count or an allocatable one. Nodes with no GPU evidence are absent,
// which is a different fact from "GPUs present, card count unknown" (present
// with Cards 0). On a node-day carrying both, the physical count wins.
func NodeGPUCardsNow(digests []node.DigestRow) map[string]NodeGPUCardInventory {
	type mark struct {
		evidence bool // some day reported GPU evidence: the node has GPUs
		latest   time.Time
		cards    int64
	}
	marks := make(map[string]*mark, 8)
	for _, d := range digests {
		if d.Node == "" {
			continue
		}
		m := marks[d.Node]
		if m == nil {
			m = &mark{}
			marks[d.Node] = m
		}

		var cards int64
		if d.NodeGPUCards != nil && *d.NodeGPUCards > 0 {
			cards = *d.NodeGPUCards
		}
		if cards > 0 || (d.NodeGPUCount != nil && *d.NodeGPUCount > 0) {
			m.evidence = true
		}

		switch {
		case m.latest.IsZero() || d.BucketDate.After(m.latest):
			// A later day replaces the count outright, including with an
			// unknown one: the inventory is what the node has now.
			m.latest = d.BucketDate
			m.cards = cards
		case d.BucketDate.Equal(m.latest) && cards > m.cards:
			// The table is one row per node-day; a duplicate can only come from
			// a malformed feed. Prefer the counted row so the result does not
			// depend on input order.
			m.cards = cards
		}
	}

	out := make(map[string]NodeGPUCardInventory, len(marks))
	for name, m := range marks {
		if !m.evidence {
			continue
		}
		inv := NodeGPUCardInventory{Source: GPUCardSourceUnknown}
		if m.cards > 0 {
			inv = NodeGPUCardInventory{
				Cards:  int(m.cards),
				Source: GPUCardSourceUUID,
				AsOf:   m.latest,
			}
		}
		out[name] = inv
	}
	return out
}
