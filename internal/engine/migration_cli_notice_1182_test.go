package engine

// #1182 C: 000152 raises a PostgreSQL WARNING, but the production
// `rosocp db migrate up` path used golang-migrate's URL driver with no lib/pq
// notice handler. The SQL-level OnNotice test proves the migration raises the
// warning; it cannot prove the operator's command receives it. This test runs
// the real binary against a database at schema version 151 and observes the
// warning on the command's stderr (not stdout) before the rewrite completes.

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const cliNoticeOrg = "org-1182-cli-notice"

func buildRosocpForMigrationTest(t *testing.T) string {
	t.Helper()
	root := filepath.Dir(testutil.MigrationsPath())
	bin := filepath.Join(t.TempDir(), "rosocp")
	cmd := exec.Command("go", "build", "-o", bin, ".") //nolint:gosec // G204: fixed local build target
	cmd.Dir = root
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "build rosocp: %s", out)
	return bin
}

func migrationCLIEnv(t *testing.T, connStr string) []string {
	t.Helper()
	u, err := url.Parse(connStr)
	require.NoError(t, err)
	password, _ := u.User.Password()
	return append(os.Environ(),
		"DB_HOST="+u.Hostname(),
		"DB_PORT="+u.Port(),
		"DB_NAME="+u.Path[1:],
		"DB_USER="+u.User.Username(),
		"DB_PASSWORD="+password,
		"DB_SSL=disable",
	)
}

func runRosocpMigrateUp(t *testing.T, bin, connStr string) (stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(bin, "db", "migrate", "up") //nolint:gosec // G204: test-built repo binary
	cmd.Dir = filepath.Dir(testutil.MigrationsPath())
	cmd.Env = migrationCLIEnv(t, connStr)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	require.NoError(t, err, "rosocp db migrate up\nstdout:\n%s\nstderr:\n%s", outBuf.String(), errBuf.String())
	return outBuf.String(), errBuf.String()
}

func seedOrgContainerKeyWorkloadType(t *testing.T, connStr, org, workloadType string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connStr)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, `
		INSERT INTO org_container_keys (
			org_id, cluster_uuid, namespace, workload, workload_type, container_name
		) VALUES ($1, '11111111-1111-4111-8111-111111111111', 'ns', 'wl', $2, 'ctr')`,
		org, workloadType)
	require.NoError(t, err)
}

func orgContainerKeyWorkloadType(t *testing.T, connStr, org string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connStr)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	var workloadType string
	require.NoError(t, conn.QueryRow(ctx,
		`SELECT workload_type FROM org_container_keys WHERE org_id = $1`, org).Scan(&workloadType))
	return workloadType
}

// createSiblingDatabase gives the negative control its own version-151 schema
// without paying for a second container. The container is discarded at test end.
func createSiblingDatabase(t *testing.T, adminConnStr, name string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminConnStr)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	require.NoError(t, err)
	require.NoError(t, conn.Close(ctx))

	u, err := url.Parse(adminConnStr)
	require.NoError(t, err)
	u.Path = "/" + name
	return u.String()
}

func TestRosocpMigrateUp_SurfacesWorkloadNormalizeWarning(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test (requires testcontainers/Docker)")
	}
	adminConn := setupMigratePostgres(t)
	bin := buildRosocpForMigrationTest(t)

	t.Run("large table warning reaches the CLI and rewrite completes", func(t *testing.T) {
		connStr := createSiblingDatabase(t, adminConn, "cli_notice_large")
		runMigrationsTo(t, connStr, 151)
		seedOrgContainerKeyWorkloadType(t, connStr, cliNoticeOrg, "DaemonSet")
		setRelTuples(t, connStr, "org_container_keys", 100000)

		stdout, stderr := runRosocpMigrateUp(t, bin, connStr)
		assert.Contains(t, stdout, "Forward database migration")
		assert.NotContains(t, stdout, "WARNING:", "notices belong on stderr, not the payload stream")
		assert.Contains(t, stderr, "WARNING:", "the warning must reach the operator's terminal: %s", stderr)
		assert.Contains(t, stderr, "000152 rewrites workload_type", stderr)
		assert.Contains(t, stderr, "org_container_keys (~100000 rows)", stderr)
		assert.Contains(t, stderr, "scripts/pre-normalize-workload-type.sh", stderr)

		assert.Equal(t, latestMigrationVersion, migrationVersion(t, connStr),
			"the warning must not abort or short-circuit the migration")
		assert.Equal(t, "daemonset", orgContainerKeyWorkloadType(t, connStr, cliNoticeOrg))
	})

	t.Run("small table stays silent", func(t *testing.T) {
		connStr := createSiblingDatabase(t, adminConn, "cli_notice_small")
		runMigrationsTo(t, connStr, 151)
		seedOrgContainerKeyWorkloadType(t, connStr, cliNoticeOrg, "DaemonSet")

		stdout, stderr := runRosocpMigrateUp(t, bin, connStr)
		assert.NotContains(t, stderr, "000152 rewrites workload_type",
			"a small install must not be told to run the pre-step: %s", stderr)
		assert.NotContains(t, stdout, "000152 rewrites workload_type",
			"a small install must not be told to run the pre-step: %s", stdout)
		assert.Equal(t, latestMigrationVersion, migrationVersion(t, connStr),
			"the control must prove the command completed")
		assert.Equal(t, "daemonset", orgContainerKeyWorkloadType(t, connStr, cliNoticeOrg))
	})
}
