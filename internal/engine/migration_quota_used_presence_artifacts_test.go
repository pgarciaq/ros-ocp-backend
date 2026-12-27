package engine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const schema243ExpectedFile = "schema-243-expected.txt"

func schema243ArtifactPath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(filepath.Dir(testutil.MigrationsPath()),
		"scripts", "quota-used-presence", name)
}

// execSchema243Script runs a plain-SQL artifact through PostgreSQL's simple
// protocol. Each Result holds one statement's command tag or row set.
func execSchema243Script(t *testing.T, pool *pgxpool.Pool, name string) []string {
	t.Helper()
	sqlBytes, err := os.ReadFile(schema243ArtifactPath(t, name)) //nolint:gosec // fixed test artifact
	require.NoError(t, err)

	conn, err := pool.Acquire(context.Background())
	require.NoError(t, err)
	defer conn.Release()

	results, err := conn.Conn().PgConn().Exec(context.Background(), string(sqlBytes)).ReadAll()
	require.NoError(t, err, "%s", name)

	var lines []string
	for _, result := range results {
		if len(result.FieldDescriptions) == 0 {
			continue
		}
		for _, row := range result.Rows {
			require.NotEmpty(t, row)
			lines = append(lines, string(row[0]))
		}
	}
	return lines
}

func parseSchema243Catalog(t *testing.T, lines []string) map[string][]string {
	t.Helper()
	sections := make(map[string][]string)
	current := ""
	for _, line := range lines {
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = line
			require.NotContains(t, sections, current, "duplicate catalog section %s", current)
			sections[current] = nil
			continue
		}
		require.NotEmpty(t, current, "catalog row before phase header: %q", line)
		sections[current] = append(sections[current], line)
	}
	require.Len(t, sections, 1, "one catalog invocation must emit exactly one phase")
	return sections
}

func readSchema243Expected(t *testing.T) map[string][]string {
	t.Helper()
	path := schema243ArtifactPath(t, schema243ExpectedFile)
	content, err := os.ReadFile(path) //nolint:gosec // fixed test artifact
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)

	sections := make(map[string][]string)
	current := ""
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = line
			continue
		}
		require.NotEmpty(t, current, "expected row before section: %q", line)
		sections[current] = append(sections[current], line)
	}
	return sections
}

func writeSchema243Expected(t *testing.T, snapshots map[string][]string) {
	t.Helper()
	var out strings.Builder
	for i, phase := range []string{"[expand]", "[validated]"} {
		if i > 0 {
			fmt.Fprintln(&out)
		}
		fmt.Fprintln(&out, phase)
		for _, line := range snapshots[phase] {
			fmt.Fprintln(&out, line)
		}
	}
	path := schema243ArtifactPath(t, schema243ExpectedFile)
	require.NoError(t, os.WriteFile(path, []byte(out.String()), 0o600))
}

func requireSchema243CatalogMatch(t *testing.T, want, got map[string][]string) {
	t.Helper()
	for phase, wantLines := range want {
		require.Contains(t, got, phase)
		assert.Equal(t, wantLines, got[phase], "%s catalog differs", phase)
	}
}

func TestMigration243SchemaArtifacts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}

	type snapshot struct {
		fresh    map[string][]string
		upgraded map[string][]string
	}
	snapshots := map[string]*snapshot{}
	for _, phase := range []string{"[expand]", "[validated]"} {
		snapshots[phase] = &snapshot{fresh: map[string][]string{}, upgraded: map[string][]string{}}
	}

	t.Run("fresh 0 to 243", func(t *testing.T) {
		pool := newQuotaUsedFreshDB(t)
		snapshots["[expand]"].fresh = parseSchema243Catalog(t,
			execSchema243Script(t, pool, "schema-243-catalog.sql"))

		execSchema243Script(t, pool, "validate-schema-243.sql")
		snapshots["[validated]"].fresh = parseSchema243Catalog(t,
			execSchema243Script(t, pool, "schema-243-catalog.sql"))

		// Validation is idempotent and does not activate the fence.
		execSchema243Script(t, pool, "validate-schema-243.sql")
		var active bool
		require.NoError(t, pool.QueryRow(context.Background(),
			`SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id=TRUE`).Scan(&active))
		assert.False(t, active)
	})

	t.Run("upgrade 242 to 243", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		snapshots["[expand]"].upgraded = parseSchema243Catalog(t,
			execSchema243Script(t, pool, "schema-243-catalog.sql"))

		execSchema243Script(t, pool, "validate-schema-243.sql")
		snapshots["[validated]"].upgraded = parseSchema243Catalog(t,
			execSchema243Script(t, pool, "schema-243-catalog.sql"))
	})

	for _, phase := range []string{"[expand]", "[validated]"} {
		require.Contains(t, snapshots[phase].fresh, phase)
		require.Equal(t, snapshots[phase].fresh, snapshots[phase].upgraded,
			"fresh and upgraded %s catalogs must match", phase)
	}

	// WRITE_GOLDEN=1 regenerates only the checked-in expected snapshot. Normal
	// runs are strict comparisons; the fresh/upgraded equality check above
	// always runs, so a golden update cannot hide a catalog divergence.
	if os.Getenv("WRITE_GOLDEN") == "1" {
		writeSchema243Expected(t, map[string][]string{
			"[expand]":    snapshots["[expand]"].fresh["[expand]"],
			"[validated]": snapshots["[validated]"].fresh["[validated]"],
		})
	}
	expected := readSchema243Expected(t)
	require.NotEmpty(t, expected, "missing %s (run once with WRITE_GOLDEN=1)", schema243ExpectedFile)
	for _, phase := range []string{"[expand]", "[validated]"} {
		require.Contains(t, expected, phase)
		requireSchema243CatalogMatch(t, map[string][]string{phase: expected[phase]}, snapshots[phase].fresh)
	}
}

func TestMigration243ValidationPreconditions(t *testing.T) {
	t.Run("refuses a dirty migration ledger", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		ctx := context.Background()
		_, err := pool.Exec(ctx, `UPDATE schema_migrations SET dirty=TRUE WHERE version=243`)
		require.NoError(t, err)

		err = execSchema243ScriptErr(t, pool, "validate-schema-243.sql")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected clean migration 243")

		_, err = pool.Exec(ctx, `UPDATE schema_migrations SET dirty=FALSE WHERE version=243`)
		require.NoError(t, err)
		execSchema243Script(t, pool, "validate-schema-243.sql")
	})

	t.Run("refuses an active fence without validating", func(t *testing.T) {
		_, pool := newQuotaUsedMigrationDB(t)
		require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

		err := execSchema243ScriptErr(t, pool, "validate-schema-243.sql")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pristine inactive state")
		assertExpandChecksNotValidated(t, pool)
	})
}

func execSchema243ScriptErr(t *testing.T, pool *pgxpool.Pool, name string) error {
	t.Helper()
	sqlBytes, err := os.ReadFile(schema243ArtifactPath(t, name)) //nolint:gosec // fixed test artifact
	require.NoError(t, err)
	conn, err := pool.Acquire(context.Background())
	require.NoError(t, err)
	defer conn.Release()
	_, err = conn.Conn().PgConn().Exec(context.Background(), string(sqlBytes)).ReadAll()
	return err
}

// TestMigration243PsqlArtifactInvocation is the explicit command-line proof
// required for the operational artifacts. The ordinary artifact test above
// uses pgx so PostgreSQL CI does not gain a psql-client dependency; this test
// additionally exercises psql's ON_ERROR_STOP path when requested.
func TestMigration243PsqlArtifactInvocation(t *testing.T) {
	if os.Getenv("SCHEMA243_PSQL") != "1" {
		t.Skip("set SCHEMA243_PSQL=1 to execute the artifacts through psql")
	}
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql is not installed")
	}
	_, pool := newQuotaUsedMigrationDB(t)
	connStr := pool.Config().ConnString()

	runPsql := func(name string, extra ...string) string {
		t.Helper()
		args := []string{"-X", "-q", "-v", "ON_ERROR_STOP=1"}
		args = append(args, extra...)
		args = append(args, "-f", schema243ArtifactPath(t, name), connStr)
		cmd := exec.Command("psql", args...)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "psql %s:\n%s", name, output)
		return string(output)
	}

	runPsql("validate-schema-243.sql")
	validated := parseSchema243Catalog(t, strings.Split(strings.TrimSpace(
		runPsql("schema-243-catalog.sql", "-A", "-t")), "\n"))
	expected := readSchema243Expected(t)
	require.Contains(t, validated, "[validated]")
	requireSchema243CatalogMatch(t,
		map[string][]string{"[validated]": expected["[validated]"]}, validated)
}

func TestSchema243ExpectedSectionsAreSorted(t *testing.T) {
	expected := readSchema243Expected(t)
	if len(expected) == 0 {
		t.Skip("golden has not been generated yet")
	}
	keys := make([]string, 0, len(expected))
	for key := range expected {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	assert.Equal(t, []string{"[expand]", "[validated]"}, keys)
}
