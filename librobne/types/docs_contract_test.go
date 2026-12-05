package types

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMachinesetPlanningDocDoesNotReclaimTakenCode is the #1058 reserved-code
// guard. The MachineSet plan reserved code 88 for
// MACHINESET_HETEROGENEOUS_CAPACITY and stated "codes 88–90 are not registered
// definitions", but head registered 88 as NODE_USAGE_OVER_CAPACITY (#890).
// Implementing from the plan would collide with a shipped code.
func TestMachinesetPlanningDocDoesNotReclaimTakenCode(t *testing.T) {
	if NotifNodeUsageOverCapacity != 88 {
		t.Fatalf("guard assumes code 88 is NODE_USAGE_OVER_CAPACITY; it is now %d — update the guard and the MachineSet plan", NotifNodeUsageOverCapacity)
	}

	raw, err := os.ReadFile(filepath.Join("..", "..", "docs-site", "planned-features", "machineset-recommendations.md")) //nolint:gosec // G304: fixed docs tree
	if err != nil {
		t.Fatalf("read the MachineSet plan: %v", err)
	}
	doc := string(raw)

	// The claim that made the plan wrong, and the allocation that replaced it.
	if strings.Contains(doc, "| **88** | `MACHINESET_HETEROGENEOUS_CAPACITY`") {
		t.Fatal("the MachineSet plan still allocates code 88 to MACHINESET_HETEROGENEOUS_CAPACITY, but 88 is NODE_USAGE_OVER_CAPACITY")
	}
	if strings.Contains(doc, "Codes 88–90 are not registered definitions") {
		t.Fatal("the MachineSet plan still says codes 88–90 are unregistered; 88 is NODE_USAGE_OVER_CAPACITY")
	}
	if !strings.Contains(doc, "NODE_USAGE_OVER_CAPACITY") {
		t.Fatal("the MachineSet plan must name the code that took 88 so the next implementer does not reclaim it")
	}
}
