package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// displayUnitCPUField matches a JSON tag that expresses a CPU quantity in
// display units (cores) instead of the stored unit (millicores).
var displayUnitCPUField = regexp.MustCompile(`(^|_)cores?(_|$)`)

// storedUnitCoresFields names the fields whose stored unit is cores. See the
// doc comment above for what qualifies.
var storedUnitCoresFields = map[string]bool{
	"../model/node_cpu_mem_recommendation.go recommended_cpu_cores": true,
}

// TestAPI_ServesStoredUnitsNotDisplayUnits is the ratchet for the rule #1224
// established: an API response carries the stored integer unit — CPU in
// millicores, memory and storage in bytes, counts and durations in their stored
// integer — and the consumer converts for display.
//
// The rule exists because converting at the boundary is lossy in one direction
// and irreversible in the other: `cpu_cores_freed` held `millicores / 1000`, so a
// 1,201 mC saving was served as 1 core and a sub-core saving as 0, and the exact
// value was gone from the payload. "Don't break the documented field" caution is
// what kept it there through #1164, which had already replaced the stored column
// with millicores.
//
// A convenience display field is allowed only when the exact stored-unit field
// is served beside it — `total_restore_size_bytes` with `total_restore_size_gib`
// is the intended shape — never instead of it. VM `memory_gib`/`disk_gib` are
// the stored unit for flavours, and GPU frame-buffer MiB is hardware-reported, so
// neither is a conversion of a stored byte count.
//
// storedUnitCoresFields is the one allowlist. Node sizing is cores end to end:
// the column is REAL cores (migration 000072) and the operator payload carries
// cores, so the response echoes the stored unit rather than converting at the
// boundary. Anything added here needs the same proof; a new `*_cores` field
// elsewhere is the bug this test exists to catch.
func TestAPI_ServesStoredUnitsNotDisplayUnits(t *testing.T) {
	tagPattern := regexp.MustCompile(`json:"([^"]+)"`)
	var offenders []string
	scanned := 0

	for _, dir := range []string{".", "../model", "../model/types"} {
		entries, err := os.ReadDir(dir)
		require.NoError(t, err, "read %s", dir)

		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			// #nosec G304 -- the path is built from os.ReadDir entries in the
			// package's own source tree, not from user input.
			body, err := os.ReadFile(filepath.Join(dir, name))
			require.NoError(t, err)
			scanned++

			for _, match := range tagPattern.FindAllStringSubmatch(string(body), -1) {
				for _, part := range strings.Split(match[1], ",") {
					if !displayUnitCPUField.MatchString(part) {
						continue
					}
					where := filepath.Join(dir, name)
					if storedUnitCoresFields[where+" "+part] {
						continue
					}
					offenders = append(offenders, where+": json:\""+match[1]+"\"")
				}
			}
		}
	}

	// A vacuous pass is the failure mode of a source-scanning guard: if the
	// package is reorganised, this number going to zero must fail loudly rather
	// than quietly certifying nothing.
	require.Greater(t, scanned, 30, "the guard must scan the served-type sources, not an empty set")

	require.Empty(t, offenders,
		"CPU quantities are served in millicores; convert to cores in the consumer (#1224). "+
			"Offending fields: %s", strings.Join(offenders, "; "))
}
