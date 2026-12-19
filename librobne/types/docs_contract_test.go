package types

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	notificationCodeRE = regexp.MustCompile(`(?m)^\s*Notif[A-Za-z0-9_]+\s+int16\s*=\s*([0-9]+)\b`)
	// Scope to numeric MACHINESET_* rows. A generic "|**NN**|" parser would
	// also match the shipped NODE_FLEET_CONSOLIDATION row (76) and false-fail.
	machineSetReservationRE = regexp.MustCompile("(?m)^\\|\\s*\\*\\*([0-9]+)\\*\\*\\s*\\|\\s*`MACHINESET_[A-Z0-9_]+`")
)

// registeredNotificationCodes parses the int16 constants in notifications.go.
func registeredNotificationCodes(t *testing.T, path string) map[int]struct{} {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: test-controlled path
	if err != nil {
		t.Fatalf("read notification constants: %v", err)
	}
	out := map[int]struct{}{}
	for _, m := range notificationCodeRE.FindAllSubmatch(raw, -1) {
		n, err := strconv.Atoi(string(m[1]))
		if err != nil {
			t.Fatalf("parse notification code %q: %v", m[1], err)
		}
		out[n] = struct{}{}
	}
	return out
}

// machinesetReservedCodes extracts numeric MACHINESET_* reservation rows
// from the Tier 2a notification-candidate section only. The whole-document
// scope is unsafe: tier rows 1/3 and shipped code 76 are also numeric rows.
func machinesetReservedCodes(doc string) []int {
	const heading = "#### Notification candidates (Tier 2a)"
	start := strings.Index(doc, heading)
	if start < 0 {
		return nil
	}
	section := doc[start+len(heading):]
	if end := strings.Index(section, "\n#### "); end >= 0 {
		section = section[:end]
	}
	var out []int
	for _, m := range machineSetReservationRE.FindAllStringSubmatch(section, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// reservedCodeCollisions returns reserved codes that are now registered.
func reservedCodeCollisions(reserved []int, registered map[int]struct{}) []int {
	var out []int
	for _, n := range reserved {
		if _, taken := registered[n]; taken {
			out = append(out, n)
		}
	}
	return out
}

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
	if NotifNodeConsolidationBlocked != 91 {
		t.Fatalf("guard assumes code 91 is NODE_CONSOLIDATION_BLOCKED; it is now %d — update the guard and the MachineSet plan", NotifNodeConsolidationBlocked)
	}

	registered := registeredNotificationCodes(t, "notifications.go")
	for _, code := range []int{88, 91} {
		if _, ok := registered[code]; !ok {
			t.Fatalf("notification parser positive control: code %d not parsed from notifications.go", code)
		}
	}
	reserved := machinesetReservedCodes(doc)
	if !reflect.DeepEqual(reserved, []int{89, 90}) {
		t.Fatalf("reserved MACHINESET codes = %v, want [89 90] — update the guard if the plan changed", reserved)
	}
	if collisions := reservedCodeCollisions(reserved, registered); len(collisions) > 0 {
		t.Fatalf("reserved MACHINESET codes now registered in notifications.go: %v — reclaim/update the plan and the guard", collisions)
	}
}

func TestReservedCodeGuardDetectsNewCollision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notifications.go")
	if err := os.WriteFile(path, []byte("package types\nconst (\n\tNotifFake int16 = 89\n)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const snippet = `#### Notification candidates (Tier 2a)
| **89** | ` + "`MACHINESET_SCALE_DOWN_RECOMMENDED`" + `
#### API surface (Tier 2a)
`

	registered := registeredNotificationCodes(t, path)
	reserved := machinesetReservedCodes(snippet)
	if !reflect.DeepEqual(reserved, []int{89}) {
		t.Fatalf("reserved = %v, want [89]", reserved)
	}
	if got := reservedCodeCollisions(reserved, registered); !reflect.DeepEqual(got, []int{89}) {
		t.Fatalf("collisions = %v, want [89]", got)
	}
}
