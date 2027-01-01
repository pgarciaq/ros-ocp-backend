package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

var migrationFileRE = regexp.MustCompile(`^(\d+)_(.+)\.(up|down)\.sql$`)

// TestMigrationSequence_NoGapsAndPairedFiles ensures golang-migrate files are numbered
// contiguously from 1..latest and each version has matching up/down SQL with the same stem.
func TestMigrationSequence_NoGapsAndPairedFiles(t *testing.T) {
	dir := testutil.MigrationsPath()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	type stemPair struct {
		up, down bool
		stem     string
	}
	byVersion := make(map[int]stemPair)

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := migrationFileRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		var ver int
		_, scanErr := fmt.Sscanf(m[1], "%d", &ver)
		require.NoError(t, scanErr, "version in %s", e.Name())
		p := byVersion[ver]
		if p.stem == "" {
			p.stem = m[2]
		} else {
			assert.Equal(t, p.stem, m[2], "version %06d up/down stem mismatch", ver)
		}
		switch m[3] {
		case "up":
			p.up = true
		case "down":
			p.down = true
		}
		byVersion[ver] = p
	}

	require.NotEmpty(t, byVersion, "no migration SQL files found under %s", dir)

	versions := make([]int, 0, len(byVersion))
	for v := range byVersion {
		versions = append(versions, v)
	}
	sort.Ints(versions)

	// #65 phase 2 (owner ruling, 2026-12-31): 000241_kruize_experiment_deletions
	// was deleted outright with the fresh-database model — the new repo line
	// never has the table, and a DB that already applied 241 keeps the orphan
	// harmlessly (accepted). 241 is retired and never reused, mirroring the
	// ADR numbers convention. The guard enforces exactly that retirement: the
	// number may not reappear as a file, and it is the ONLY hole allowed —
	// the version after a retired slot must be exactly slot+1 of the next
	// existing file, so deleting any other migration still fails here.
	retiredVersions := map[int]bool{241: true}

	assert.Equal(t, 1, versions[0], "migrations must start at version 1")
	for v := range retiredVersions {
		_, reused := byVersion[v]
		assert.False(t, reused,
			"version %06d is retired (#65 phase 2); its number must never be reused", v)
	}
	for i := 1; i < len(versions); i++ {
		expected := versions[i-1] + 1
		if retiredVersions[expected] {
			expected++
		}
		assert.Equal(t, expected, versions[i],
			"gap in migration sequence after %06d (next file is %06d)", versions[i-1], versions[i])
	}

	maxVer := versions[len(versions)-1]
	assert.Equal(t, int(latestMigrationVersion), maxVer,
		"latestMigrationVersion constant must match highest migration file number")

	for _, ver := range versions {
		p := byVersion[ver]
		assert.True(t, p.up, "missing .up.sql for version %06d (%s)", ver, p.stem)
		assert.True(t, p.down, "missing .down.sql for version %06d (%s)", ver, p.stem)
		assert.NotEmpty(t, p.stem)
	}

	// Sanity: VM feature migrations present (059 node-term scope through 109 storage tiering).
	for _, want := range []string{
		"000059_scope_partition_function.up.sql",
		"000089_vm_recommendations.up.sql",
		"000109_vm_storage_tiering.up.sql",
	} {
		_, statErr := os.Stat(filepath.Join(dir, want))
		assert.NoError(t, statErr, "expected migration file %s", want)
	}
}

// TestDocsMigrationCeilingIsDerived is the #1055 guard. Two operator surfaces
// stated a ceiling 87–93 migrations behind head (a changelog "run through
// 000140" and a runbook "version=193"), so an operator who followed the docs
// and landed on the head read a correct upgrade as a failure. `migrations/`
// owns the number; the docs must derive it or not state it.
func TestDocsMigrationCeilingIsDerived(t *testing.T) {
	root := filepath.Join("..", "..")

	runbookPath := filepath.Join(root, "docs-site", "operations", "upgrade-runbook.md")
	runbook, err := os.ReadFile(runbookPath) //nolint:gosec // G304: fixed docs tree
	require.NoError(t, err)
	runbookText := string(runbook)

	// A copy-paste expectation pins a release and rots the moment head moves.
	literalVersion := regexp.MustCompile(`Expected:\s*version\s*=\s*\d+`)
	assert.Empty(t, literalVersion.FindAllString(runbookText, -1),
		"the upgrade runbook must not publish a literal expected schema version; it goes stale every release")

	// The derivation is what replaces the literal.
	assert.Contains(t, runbookText, "ls migrations/*.up.sql",
		"the upgrade runbook must derive the expected version from migrations/*.up.sql")
	assert.Contains(t, runbookText, "tail -1",
		"the derivation must take the highest migration id (sort -n | tail -1)")

	// The changelog's standing Migration Reference must not name a ceiling.
	changelog, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md")) //nolint:gosec // G304
	require.NoError(t, err)
	changelogCeiling := regexp.MustCompile(`run all migrations through \*\*\d{6}\*\*`)
	assert.Empty(t, changelogCeiling.FindAllString(string(changelog), -1),
		"the changelog must not state a migration ceiling; migrations/ owns it")

	// Both closing pointers must resolve. The changelog says docs-site/... (the
	// generator rewrites it site-relative); the old docs/operations/ path never
	// existed.
	assert.Contains(t, string(changelog), "docs-site/operations/upgrade-runbook.md",
		"the changelog must point at the page that exists")
	assert.NotContains(t, string(changelog), "docs/operations/upgrade-runbook.md",
		"docs/operations/upgrade-runbook.md does not exist")
}
