package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLintMigrations_FlagsNonConcurrentIndexOnLargeTable(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "lint-migrations.sh")
	require.NoError(t, os.Chmod(script, 0o755)) //nolint:gosec // G302: test fixture script must be executable

	fixture := filepath.Join(t.TempDir(), "bad.up.sql")
	badSQL := "CREATE INDEX IF NOT EXISTS idx_bad ON node_recommendations (org_id, cluster_uuid);\n"
	require.NoError(t, os.WriteFile(fixture, []byte(badSQL), 0o644)) //nolint:gosec // G306: test fixture file mode

	cmd := exec.Command(script, fixture) //nolint:gosec // G204: test harness runs the repo lint script on fixtures
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "expected lint failure, output: %s", out)
	require.Contains(t, string(out), "node_recommendations")
}

func TestLintMigrations_AllowsConcurrentIndex(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "lint-migrations.sh")

	fixture := filepath.Join(t.TempDir(), "good.up.sql")
	goodSQL := "-- documented for K8s Job; migration uses IF NOT EXISTS no-op\n-- CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ok ON node_recommendations (org_id);\nSELECT 1;\n"
	require.NoError(t, os.WriteFile(fixture, []byte(goodSQL), 0o644)) //nolint:gosec // G306: test fixture file mode

	cmd := exec.Command(script, fixture) //nolint:gosec // G204: test harness runs the repo lint script on fixtures
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "output: %s", out)
}

// #1033: the quoted-table branch compared the uppercase statement against the
// lowercase name, so it was dead — a quoted large-table index shipped
// unflagged. Each shape a migration actually uses is pinned here; the last
// case keeps a *suffix* of a large-table name from matching.
func TestLintMigrations_FlagsQuotedAndQualifiedLargeTables(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "lint-migrations.sh")

	cases := []struct {
		name string
		sql  string
	}{
		{
			name: "quoted",
			sql:  "CREATE INDEX IF NOT EXISTS idx_bad ON \"node_recommendations\" (org_id);\n",
		},
		{
			name: "uppercase quoted",
			sql:  "CREATE INDEX idx_bad ON \"NODE_RECOMMENDATIONS\" (org_id);\n",
		},
		{
			name: "schema-qualified quoted",
			sql:  "CREATE INDEX idx_bad ON public.\"node_recommendations\" (org_id);\n",
		},
		{
			name: "schema and table quoted",
			sql:  "CREATE INDEX idx_bad ON \"public\".\"node_recommendations\" (org_id);\n",
		},
		{
			name: "unquoted schema and table with spaces around dot",
			sql:  "CREATE INDEX idx_bad ON public . node_recommendations (org_id);\n",
		},
		{
			name: "unquoted schema quoted table with spaces around dot",
			sql:  "CREATE INDEX idx_bad ON public . \"node_recommendations\" (org_id);\n",
		},
		{
			name: "quoted schema unquoted table with spaces around dot",
			sql:  "CREATE INDEX idx_bad ON \"public\" . node_recommendations (org_id);\n",
		},
		{
			name: "quoted schema and table with spaces around dot",
			sql:  "CREATE INDEX idx_bad ON \"public\" . \"node_recommendations\" (org_id);\n",
		},
		{
			name: "space after dot",
			sql:  "CREATE INDEX idx_bad ON public. \"node_recommendations\" (org_id);\n",
		},
		{
			name: "space before dot",
			sql:  "CREATE INDEX idx_bad ON public .\"node_recommendations\" (org_id);\n",
		},
		{
			name: "on only quoted",
			sql:  "CREATE UNIQUE INDEX idx_bad ON ONLY \"node_recommendations\" (org_id);\n",
		},
		{
			name: "on only schema-qualified with spaces around dot",
			sql:  "CREATE UNIQUE INDEX idx_bad ON ONLY \"public\" . \"node_recommendations\" (org_id);\n",
		},
		{
			name: "multiline quoted",
			sql:  "CREATE INDEX idx_bad\n    ON\n    \"node_recommendations\"\n    (org_id, cluster_uuid);\n",
		},
		{
			name: "multiline whitespace around schema dot",
			sql:  "CREATE INDEX idx_bad ON \"public\"\n    .\n    \"node_recommendations\" (org_id);\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := filepath.Join(t.TempDir(), "bad.up.sql")
			require.NoError(t, os.WriteFile(fixture, []byte(tc.sql), 0o644)) //nolint:gosec // G306: test fixture file mode

			cmd := exec.Command(script, fixture) //nolint:gosec // G204: test harness runs the repo lint script on fixtures
			cmd.Dir = root
			out, runErr := cmd.CombinedOutput()
			require.Error(t, runErr,
				"a quoted/qualified non-CONCURRENT index on a large table must fail the lint, output: %s", out)
			require.Contains(t, string(out), "node_recommendations")
		})
	}
}

func TestLintMigrations_AllowsQuotedIndexOnSmallTable(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "lint-migrations.sh")

	fixture := filepath.Join(t.TempDir(), "small.up.sql")
	sql := "CREATE INDEX idx_ok ON \"recommendation_settings\" (org_id);\n"
	require.NoError(t, os.WriteFile(fixture, []byte(sql), 0o644)) //nolint:gosec // G306: test fixture file mode

	cmd := exec.Command(script, fixture) //nolint:gosec // G204: test harness runs the repo lint script on fixtures
	cmd.Dir = root
	out, runErr := cmd.CombinedOutput()
	require.NoError(t, runErr, "a quoted index on a small table must pass, output: %s", out)
}

func TestLintMigrations_LargeTableNamePrefixDoesNotMatch(t *testing.T) {
	root, err := filepath.Abs(filepath.Join(".."))
	require.NoError(t, err)
	script := filepath.Join(root, "scripts", "lint-migrations.sh")

	cases := []struct {
		name string
		sql  string
	}{
		{
			name: "quoted suffix",
			sql:  "CREATE INDEX idx_ok ON \"node_recommendations_archive\" (org_id);\n",
		},
		{
			name: "schema-qualified suffix with spaces around dot",
			sql:  "CREATE INDEX idx_ok ON public . \"node_recommendations_archive\" (org_id);\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := filepath.Join(t.TempDir(), "prefix.up.sql")
			require.NoError(t, os.WriteFile(fixture, []byte(tc.sql), 0o644)) //nolint:gosec // G306: test fixture file mode

			cmd := exec.Command(script, fixture) //nolint:gosec // G204: test harness runs the repo lint script on fixtures
			cmd.Dir = root
			out, runErr := cmd.CombinedOutput()
			require.NoError(t, runErr,
				"node_recommendations_archive is a different table and must not be flagged, output: %s", out)
		})
	}
}
