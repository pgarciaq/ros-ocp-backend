package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

func runQuotaUsedCLI(t *testing.T, bin, dsn, activationDSN string, args ...string) ([]byte, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append([]string{"db"}, args...)...) //nolint:gosec // test-built local binary
	cmd.Dir = filepath.Dir(testutil.MigrationsPath())
	cmd.Env = append(migrationCLIEnv(t, dsn),
		"ROS_QUOTA_ACTIVATION_DSN="+activationDSN)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.String(), err
}

func TestRosocpQuotaUsedPresenceCommands_RealBinaryPrivateDB(t *testing.T) {
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "false")
	dsn, pool := newQuotaUsedMigrationDB(t)
	bin := buildRosocpForMigrationTest(t)
	ctx := context.Background()
	activation := []string{"activate-quota-used-writer", "--confirm=activate-quota-used-presence", "--format=json"}
	requireInactive := func() {
		t.Helper()
		var active bool
		require.NoError(t, pool.QueryRow(ctx, "SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id").Scan(&active))
		require.False(t, active, "a rejected invocation must not commit activation")
	}

	stdout, stderr, err := runQuotaUsedCLI(t, bin, dsn, "", activation...)
	require.Error(t, err)
	require.Contains(t, stderr, "ROS_QUOTA_ACTIVATION_DSN", "activation must not fall back to the runtime pool")
	require.Empty(t, stdout)
	requireInactive()

	stdout, stderr, err = runQuotaUsedCLI(t, bin, dsn, dsn, activation...)
	require.Error(t, err)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "validated", "inactive migration 243 must be fully validated before activation")
	requireInactive()

	execSchema243Script(t, pool, "validate-schema-243.sql")
	requireInactive()
	otherDSN := createSiblingDatabase(t, dsn, "quota_cli_wrong_target")
	stdout, stderr, err = runQuotaUsedCLI(t, bin, dsn, otherDSN, activation...)
	require.Error(t, err)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "does not match the configured database")
	requireInactive()

	// Another PostgreSQL endpoint can have the same database and role names.
	otherEndpoint, err := url.Parse(dsn)
	require.NoError(t, err)
	otherEndpoint.Host = net.JoinHostPort(otherEndpoint.Hostname(), "1")
	stdout, stderr, err = runQuotaUsedCLI(t, bin, dsn, otherEndpoint.String(), activation...)
	require.Error(t, err)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "does not match the configured database endpoint")
	requireInactive()

	t.Run("runtime schema mismatch", func(t *testing.T) {
		_, err := pool.Exec(ctx, `CREATE SCHEMA operator_fixture;
			CREATE TABLE operator_fixture.quota_recommendation_sets (id int)`)
		require.NoError(t, err)
		database := pgx.Identifier{pool.Config().ConnConfig.Database}.Sanitize()
		_, err = pool.Exec(ctx, "ALTER DATABASE "+database+" SET search_path TO operator_fixture, public")
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := pool.Exec(ctx, "ALTER DATABASE "+database+" RESET search_path")
			require.NoError(t, err)
		})
		// An activation-specific search_path must not hide the runtime mismatch.
		override, err := url.Parse(dsn)
		require.NoError(t, err)
		values := override.Query()
		values.Set("search_path", "public")
		override.RawQuery = values.Encode()
		out, log, err := runQuotaUsedCLI(t, bin, dsn, override.String(), activation...)
		require.Error(t, err, "a singleton must not flip when the runtime would resolve other quota tables")
		require.Empty(t, out)
		require.Contains(t, log, "runtime application schema")
		requireInactive()
	})

	// The database default must not let both CLI transactions pin the same
	// preactivation snapshot while they wait for the lock.
	database := pgx.Identifier{pool.Config().ConnConfig.Database}.Sanitize()
	_, err = pool.Exec(ctx, "ALTER DATABASE "+database+" SET default_transaction_isolation TO 'repeatable read'")
	require.NoError(t, err)
	blocker, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback(ctx) }()
	_, err = blocker.Exec(ctx, "SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id FOR UPDATE")
	require.NoError(t, err)

	const org = "org-t10-cli"
	const cluster = "b8372429-602a-4f12-98ee-92829fac9f51"
	t4InsertLegacyNamespaceCurrent(t, pool, org, cluster, "ns-a", 1000, 100)
	type activationResult struct {
		Active        bool `json:"active"`
		Activated     bool `json:"activated"`
		AlreadyActive bool `json:"already_active"`
	}
	type invocation struct {
		stdout []byte
		stderr string
		err    error
	}
	results := make(chan invocation, 2)
	for range 2 {
		go func() {
			out, diagnostic, runErr := runQuotaUsedCLI(t, bin, dsn, dsn, activation...)
			results <- invocation{out, diagnostic, runErr}
		}()
	}
	require.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'
			  AND query LIKE 'SELECT %activate_quota_used_writer_fence%'`).Scan(&waiting)
		return err == nil && waiting == 2
	}, 4*time.Second, 25*time.Millisecond, "both callers must reach activation before the control lock is released")
	require.NoError(t, blocker.Rollback(ctx))
	winners := 0
	for range 2 {
		run := <-results
		require.NoError(t, run.err, "%s", run.stderr)
		var result activationResult
		require.NoError(t, json.Unmarshal(run.stdout, &result), "stdout must be one JSON document")
		require.True(t, result.Active)
		require.NotEqual(t, result.Activated, result.AlreadyActive)
		if result.Activated {
			winners++
		}
	}
	require.Equal(t, 1, winners, "concurrent activation must have one committed winner")

	// A missing authoritative digest exercises stale repair without Koku.
	filter := []string{"reconcile-quota-used-presence", "--org-id=" + org, "--cluster-uuid=" + cluster}
	asOf := "--as-of=2026-12-24T02:00:00+02:00"
	stdout, stderr, err = runQuotaUsedCLI(t, bin, dsn, "", append(filter, "--dry-run", asOf)...)
	require.NoError(t, err, "%s", stderr)
	var preview ReconcileReport
	require.NoError(t, json.Unmarshal(stdout, &preview))
	require.Equal(t, "2026-12-24T00:00:00Z", preview.AsOf.Format(time.RFC3339Nano))
	require.Len(t, preview.Targets, 1)
	require.Equal(t, ReconcileTargetStatusPreviewed, preview.Targets[0].Status)
	require.True(t, strings.HasPrefix(preview.Targets[0].ResultSHA256, "v1:"))
	marker, _, _, _ := t7NamespaceCurrentState(t, pool, org, cluster, "ns-a")
	require.Zero(t, marker, "dry-run must leave current rows untouched")
	plan := filepath.Join(t.TempDir(), "reviewed.json")
	require.NoError(t, os.WriteFile(plan, stdout, 0o600))
	missingCount := filepath.Join(t.TempDir(), "missing-count.json")
	withoutClusterCount := bytes.ReplaceAll(stdout, []byte(`"cluster_rows":0,`), nil)
	require.NotEqual(t, stdout, withoutClusterCount, "fixture must remove the explicit zero count")
	require.NoError(t, os.WriteFile(missingCount, withoutClusterCount, 0o600))
	for _, test := range []struct {
		name, want string
		args       []string
	}{
		{"conflicting modes", "exactly one", append(filter, "--dry-run", "--apply")},
		{"missing reviewed file", "--reviewed-plan", append(filter, "--apply", asOf)},
		{"mismatched as-of", "matching as_of", append(filter, "--apply", "--as-of=2026-12-25T00:00:00Z", "--reviewed-plan="+plan)},
		{"mismatched selector", "selector does not match", append(filter, "--apply", asOf, "--org-id=other", "--reviewed-plan="+plan)},
		{"missing zero count", "explicit row counts", append(filter, "--apply", asOf, "--reviewed-plan="+missingCount)},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, diagnostic, runErr := runQuotaUsedCLI(t, bin, dsn, "", test.args...)
			require.Error(t, runErr)
			require.Empty(t, out)
			require.Contains(t, diagnostic, test.want)
			marker, _, _, _ := t7NamespaceCurrentState(t, pool, org, cluster, "ns-a")
			require.Zero(t, marker, "invalid apply must leave the legacy row untouched")
		})
	}

	checkApply := func(expectedChanged int) {
		t.Helper()
		out, diagnostic, runErr := runQuotaUsedCLI(t, bin, dsn, "", append(filter,
			"--apply", asOf, "--reviewed-plan="+plan)...)
		require.NoError(t, runErr, "%s", diagnostic)
		var applied ReconcileReport
		require.NoError(t, json.Unmarshal(out, &applied))
		require.Len(t, applied.Targets, 1)
		target := applied.Targets[0]
		require.Equal(t, ReconcileTargetStatusCommitted, target.Status)
		require.Equal(t, preview.Targets[0].ResultSHA256, target.ResultSHA256)
		require.Equal(t, expectedChanged, target.NamespaceChangedRows)
		require.Equal(t, new(int), target.NamespaceMarker0Residual)
		require.Equal(t, new(int), target.ClusterMarker0Residual)
	}
	checkApply(1)
	checkApply(0)

	// A refused down marks the target version dirty, but the committed
	// installation and its reconciled data must survive bookkeeping recovery.
	require.ErrorContains(t, migrateTo(t, dsn, 242), "downgrade 000243 blocked:")
	var version int
	var dirty bool
	require.NoError(t, pool.QueryRow(ctx, "SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
	require.Equal(t, 242, version)
	require.True(t, dirty)
	marker, _, _, _ = t7NamespaceCurrentState(t, pool, org, cluster, "ns-a")
	require.EqualValues(t, 1, marker)
	forceMigrationVersion(t, dsn, 243)
	require.Equal(t, uint(243), migrationVersion(t, dsn))
	assertMigrationObjectsPresent(t, pool)
	checkApply(0)
}

func TestRosocpQuotaReconcileReportsPartialCostFailureAndResumes(t *testing.T) {
	dsn, pool := newQuotaUsedMigrationDB(t)
	bin := buildRosocpForMigrationTest(t)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))

	const org = "org-t10-cost"
	const first = "00000000-0000-0000-0000-0000000000a1"
	const failed = "00000000-0000-0000-0000-0000000000a2"
	const pending = "00000000-0000-0000-0000-0000000000a3"
	const asOf = "--as-of=2026-12-24T12:00:00Z"
	for _, cluster := range []string{first, failed, pending} {
		t7InsertLegacyClusterCurrent(t, pool, org, cluster, "crq-a", 2000, 200)
	}
	// Only the middle target needs Koku. The other two rebuild stale rows.
	day := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	t7SeedClusterStorageDigest(t, pool, org, failed, "crq-a", day, t4Int64(100<<30), t4Int64(10<<30), 1)
	var unavailable atomic.Bool
	koku := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if unavailable.Load() {
			http.Error(w, "provider unavailable", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(t7CostJSON("")))
	}))
	t.Cleanup(koku.Close)
	t.Setenv("ROS_SAVINGS_ESTIMATES_ENABLED", "true")
	t.Setenv("KOKU_MASU_URL", koku.URL)
	t.Setenv("LOG_LEVEL", "ERROR")

	cmd := []string{"reconcile-quota-used-presence", "--org-id=" + org, asOf}
	plan := filepath.Join(t.TempDir(), "reviewed.json")
	review := func() {
		t.Helper()
		out, log, err := runQuotaUsedCLI(t, bin, dsn, "", append(cmd, "--dry-run")...)
		require.NoError(t, err, "%s", log)
		require.NoError(t, os.WriteFile(plan, out, 0o600))
	}
	review()
	unavailable.Store(true)
	apply := append(cmd, "--apply", "--reviewed-plan="+plan)
	out, log, err := runQuotaUsedCLI(t, bin, dsn, "", apply...)
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "%s", log)
	require.NotZero(t, exit.ExitCode())
	var report ReconcileReport
	require.NoError(t, json.Unmarshal(out, &report), "failure must still emit one JSON report")
	require.Len(t, report.Targets, 3)
	require.Equal(t, first, report.Targets[0].ClusterUUID)
	require.Equal(t, ReconcileTargetStatusCommitted, report.Targets[0].Status)
	require.Equal(t, failed, report.Targets[1].ClusterUUID)
	require.Equal(t, ReconcileTargetStatusFailed, report.Targets[1].Status)
	require.Equal(t, "not_found", report.Targets[1].FailureClass)
	require.Equal(t, pending, report.Targets[2].ClusterUUID)
	require.Equal(t, ReconcileTargetStatusNotAttempted, report.Targets[2].Status)
	require.Contains(t, log, `"failure_class":"not_found"`, "progress reports survive LOG_LEVEL=ERROR")
	require.Contains(t, log, `"cluster_unknown_written":1`, "committed unknown verdicts are visible in this one-shot command")
	require.Contains(t, string(out), `"cluster_marker0_residual":null`, "unmeasured residuals must not look like zero")
	require.Nil(t, report.Targets[1].ClusterMarker0Residual)
	require.Nil(t, report.Targets[2].ClusterMarker0Residual)
	require.NotNil(t, report.Targets[1].Reviewed, "a failed target retains its reviewed plan")
	require.NotNil(t, report.Targets[2].Reviewed, "a pending target retains its reviewed plan")
	require.NotEmpty(t, report.Targets[2].Reviewed.ResultSHA256)
	require.Equal(t, 2, t7ClusterMarker0Count(t, pool, org))
	marker, cents, _ := t7ClusterCurrentState(t, pool, org, failed, "crq-a")
	require.Zero(t, marker, "a 404 must leave the failed current row untouched")
	require.NotNil(t, cents)
	require.EqualValues(t, 4321, *cents, "a 404 must not erase savings")

	unavailable.Store(false)
	review()
	out, log, err = runQuotaUsedCLI(t, bin, dsn, "", apply...)
	require.NoError(t, err, "%s", log)
	require.NoError(t, json.Unmarshal(out, &report))
	require.Zero(t, report.Targets[0].ClusterChangedRows, "the previously committed target replays without writes")
	require.Zero(t, t7ClusterMarker0Count(t, pool, org), "the full inventory converges only after resume")
}
