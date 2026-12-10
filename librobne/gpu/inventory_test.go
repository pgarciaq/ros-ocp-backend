package gpu

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/node"
)

func digestDay(name string, date string, cards, allocatable *int64) node.DigestRow {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		panic(err)
	}
	return node.DigestRow{
		BucketDate:   d,
		Node:         name,
		NodeGPUCards: cards,
		NodeGPUCount: allocatable,
		// The writer marks the count physical exactly when it counted distinct
		// gpu_uuid values; a fixture with a count is a verified row unless the
		// test says otherwise (see digestDayUnverified).
		NodeGPUCardsPhysical: cards != nil,
	}
}

// digestDayUnverified is a pre-#1163 row: it carries a number the writer never
// classified, so readers may not treat it as a physical card count.
func digestDayUnverified(name string, date string, cards, allocatable *int64) node.DigestRow {
	d := digestDay(name, date, cards, allocatable)
	d.NodeGPUCardsPhysical = false
	return d
}

func int64p(v int64) *int64 { return &v }

// The P1 (V21-LEG5-SVC-A-01-S10): a node that dropped from four cards to one
// mid-window must bound at one card. The larger day is the earlier one, so a
// window MAX — the previous behaviour — cannot pass this.
func TestNodeGPUCardsNow_LatestDayWinsNotMaximum(t *testing.T) {
	digests := []node.DigestRow{
		digestDay("gpu-0", "2026-11-20", int64p(4), int64p(4)),
		digestDay("gpu-0", "2026-11-24", int64p(1), int64p(1)),
	}

	inv := NodeGPUCardsNow(digests)["gpu-0"]

	require.True(t, inv.Known(), "the latest day carries a physical count")
	assert.Equal(t, 1, inv.Cards, "the node has one card now, not the window's four")
	assert.Equal(t, 1, inv.Bound())
	assert.Equal(t, time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC), inv.AsOf)
}

// Q4 of #1163: node_gpu_count is the operator's allocatable count, which on a
// time-sliced node is cards × replicas. A latest day carrying only that number
// is an unknown inventory — never eight cards.
func TestNodeGPUCardsNow_AllocatableIsNotACardCount(t *testing.T) {
	digests := []node.DigestRow{
		digestDay("gpu-0", "2026-11-20", int64p(8), int64p(8)),
		digestDay("gpu-0", "2026-11-21", nil, int64p(64)),
	}

	inv := NodeGPUCardsNow(digests)["gpu-0"]

	assert.False(t, inv.Known(), "an allocatable count is not a physical card count")
	assert.Equal(t, 0, inv.Cards)
	assert.Equal(t, GPUCardSourceUnknown, inv.Source)
	assert.Equal(t, 1, inv.Bound(), "unknown bounds to one card, not to the slot count")
}

// Nodes are answered independently: one dropping to a single card must not
// change another's inventory, and a third with no GPU evidence is absent.
func TestNodeGPUCardsNow_PerNodeIndependence(t *testing.T) {
	digests := []node.DigestRow{
		digestDay("gpu-0", "2026-11-20", int64p(4), int64p(4)),
		digestDay("gpu-1", "2026-11-20", int64p(2), int64p(2)),
		digestDay("gpu-1", "2026-11-22", int64p(3), int64p(3)),
		digestDay("cpu-only", "2026-11-22", nil, nil),
	}

	inv := NodeGPUCardsNow(digests)

	assert.Equal(t, 4, inv["gpu-0"].Cards)
	assert.Equal(t, 3, inv["gpu-1"].Cards, "gpu-1 grew; the rule is latest, not minimum")
	_, present := inv["cpu-only"]
	assert.False(t, present, "a node with no GPU evidence is absent, not unknown-with-GPUs")
}

// The table is one row per node-day, but a malformed feed can repeat one. The
// answer must not depend on input order, and must prefer the counted row.
func TestNodeGPUCardsNow_DuplicateDayIsOrderIndependent(t *testing.T) {
	counted := digestDay("gpu-0", "2026-11-24", int64p(2), int64p(8))
	slotsOnly := digestDay("gpu-0", "2026-11-24", nil, int64p(8))

	first := NodeGPUCardsNow([]node.DigestRow{counted, slotsOnly})["gpu-0"]
	second := NodeGPUCardsNow([]node.DigestRow{slotsOnly, counted})["gpu-0"]

	assert.Equal(t, 2, first.Cards)
	assert.Equal(t, first, second, "the same digests in another order must answer the same way")
}

// The CLI and the server both feed this function with their own row order. A
// shuffled input must produce an identical map, which is what lets the parity
// fixture compare the two.
func TestNodeGPUCardsNow_ShuffledInputIsStable(t *testing.T) {
	digests := []node.DigestRow{
		digestDay("gpu-0", "2026-11-20", int64p(4), int64p(4)),
		digestDay("gpu-0", "2026-11-24", int64p(1), int64p(1)),
		digestDay("gpu-1", "2026-11-21", int64p(2), int64p(2)),
		digestDay("gpu-2", "2026-11-22", nil, int64p(8)),
		digestDay("gpu-3", "2026-11-23", int64p(6), int64p(6)),
	}
	want := NodeGPUCardsNow(digests)

	reversed := make([]node.DigestRow, len(digests))
	for i, d := range digests {
		reversed[len(digests)-1-i] = d
	}

	assert.Equal(t, want, NodeGPUCardsNow(reversed))
}

// Q1 of #1163: a number the writer never classified is not a card count. A
// pre-upgrade row carrying 8 could be cards, slots or MIG slices, so it reads
// as unknown and bounds to one card.
func TestNodeGPUCardsNow_UnverifiedCountIsUnknown(t *testing.T) {
	inv := NodeGPUCardsNow([]node.DigestRow{
		digestDayUnverified("gpu-0", "2026-11-24", int64p(8), int64p(8)),
	})["gpu-0"]

	assert.False(t, inv.Known(), "an unmarked count cannot be trusted as physical")
	assert.Equal(t, 0, inv.Cards)
	assert.Equal(t, 1, inv.Bound())
}

// The newest answer wins even when it is "unknown". The alternative — falling
// back to the last verified day — would reintroduce the staleness the
// latest-day rule exists to remove, and would overstate the bound; the repair
// has to fail towards understating it.
func TestNodeGPUCardsNow_UnverifiedLatestDayBeatsVerifiedOlderDay(t *testing.T) {
	inv := NodeGPUCardsNow([]node.DigestRow{
		digestDay("gpu-0", "2026-11-20", int64p(4), int64p(4)),
		digestDayUnverified("gpu-0", "2026-11-24", int64p(4), int64p(4)),
	})["gpu-0"]

	assert.False(t, inv.Known())
	assert.Equal(t, 1, inv.Bound(), "the stale four-card day must not bound today's saving")
}

// An absent entry is the zero value at the call site, and it has to bound to
// one card rather than to zero, which would erase the saving entirely.
func TestNodeGPUCardInventory_ZeroValueBound(t *testing.T) {
	var unknown NodeGPUCardInventory

	assert.False(t, unknown.Known())
	assert.Equal(t, 1, unknown.Bound())
	assert.Equal(t, 1, NodeGPUCardInventory{Cards: 0, Source: GPUCardSourceUUID}.Bound(),
		"a zero count is unknown regardless of the claimed source")
	assert.Equal(t, 3, NodeGPUCardInventory{Cards: 3, Source: GPUCardSourceUUID}.Bound())
}

// An empty node name is a malformed row, not a node called "". It must not
// create an entry that bounds something invisible.
func TestNodeGPUCardsNow_SkipsUnnamedRows(t *testing.T) {
	inv := NodeGPUCardsNow([]node.DigestRow{
		digestDay("", "2026-11-24", int64p(4), int64p(4)),
	})

	assert.Empty(t, inv)
}
