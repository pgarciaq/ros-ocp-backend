package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugintest"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// historyDeclPlugin is a test HistoryRetentionProvider declaring a scratch
// table, used to pin the #701 contract: a plugin-declared history table is
// swept by the core history sweep at the HistoryRetentionDays cutoff —
// never the digest month cutoff — by construction.
type historyDeclPlugin struct {
	plugin.BasePlugin
	table string
}

func (p *historyDeclPlugin) Name() string  { return "history-decl-test" }
func (p *historyDeclPlugin) Enabled() bool { return true }
func (p *historyDeclPlugin) Priority() int { return 0 }
func (p *historyDeclPlugin) HistoryRetentionTables() []string {
	return []string{p.table}
}

// TestHistoryRetention_PluginDeclarationUsesDaysCutoff (#701 Review Focus 1):
// with NON-DEFAULT config values (retentionMonths=3, historyDays=45 — the
// test pins which CONFIG feeds which class, not the default values), a
// plugin-declared history table drops its fixture-month partition (wholly
// outside 45 days, at/inside 3 months) — the months cutoff would keep it.
func TestHistoryRetention_PluginDeclarationUsesDaysCutoff(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	table := "history_decl_test_tbl"
	declPlugin := &historyDeclPlugin{table: table}
	plugintest.Register(t, declPlugin)

	// The scratch parent, partitioned like the real history tables.
	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s (observed_at timestamptz NOT NULL) PARTITION BY RANGE (observed_at)`, table))
	require.NoError(t, err)

	// Fixture month computed to lie wholly outside historyDays=45 and at/inside
	// retentionMonths=3 on every calendar date (#779; see retentionFixtureMonth —
	// the pre-fix "now minus 2 months" choice can overlap the days cutoff).
	fixtureMonth, err := retentionFixtureMonth(time.Now().UTC(), 45, 3)
	require.NoError(t, err)
	monthStart := fixtureMonth
	monthEnd := monthStart.AddDate(0, 1, 0)
	partName := fmt.Sprintf("%s_%s", table, monthStart.Format("200601"))
	_, err = pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
		partName, table, monthStart.Format("2006-01-02"), monthEnd.Format("2006-01-02")))
	require.NoError(t, err)

	t.Setenv("ROS_HISTORY_RETENTION_DAYS", "45")
	config.ResetForTest()
	// #1233 Task 6: production quota retention is fenced. Activate the real
	// fence so these pre-existing tests can exercise the rest of the sweep.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, RunRetentionSweep(ctx, pool, 3))

	partitions, err := listPartitions(ctx, pool, table)
	require.NoError(t, err)
	for _, p := range partitions {
		assert.NotEqual(t, partName, p,
			"plugin-declared history table must sweep at the days-config cutoff (45d), not the months cutoff (3mo)")
	}
}

// TestHistoryRetention_ZeroPluginFallbackSweepsAllCoreTables (#701 Review
// Focus 2): the core historyRetainedTables list is the plugin-less-binary
// fallback and sweeps unconditionally (the code path is outside the
// len(retProviders) branch). Its contents are pinned so neither a fallback
// removal nor a silent addition can drift. (This package's test binary
// registers production plugins via an integration test's blank import —
// the unconditional core-list sweep is what guarantees plugin-less
// binaries, and that is structural, not registration-dependent.)
func TestHistoryRetention_ZeroPluginFallbackSweepsAllCoreTables(t *testing.T) {
	assert.ElementsMatch(t, []string{
		"recommendation_history",
		"recommendation_quality",
		"pvc_recommendation_quality",
		"vm_recommendation_quality",
		"gpu_mig_recommendation_quality",
		"snapshot_recommendation_quality",
		"hosted_api_bucket_rollups",
		"hosted_worker_pressure",
		"hosted_api_tax_rollups",
		"hosted_nodepool_rollups",
		"hcp_capacity_history",
	}, historyRetainedTables,
		"the core fallback list keeps every entry — plugin declarations ADD to it (overlap harmless), never replace it")
}

// TestHistoryRetention_HcpCapacityHistoryUsesDaysConfig (#701 Review Focus
// 4, the W4 trap fixture): the hcp plugin's declaration sweeps at the
// configured history cutoff under non-default values — the W4 near-miss
// (6-month retention via the month-cutoff trait), now impossible by
// construction.
func TestHistoryRetention_HcpCapacityHistoryUsesDaysConfig(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	// Fixture month computed to lie wholly outside historyDays=45 and at/inside
	// retentionMonths=3 on every calendar date (#779; see retentionFixtureMonth —
	// the pre-fix "now minus 2 months" choice can overlap the days cutoff).
	fixtureMonth, err := retentionFixtureMonth(time.Now().UTC(), 45, 3)
	require.NoError(t, err)
	monthStart := fixtureMonth
	monthEnd := monthStart.AddDate(0, 1, 0)
	partName := fmt.Sprintf("hcp_capacity_history_%s", monthStart.Format("200601"))
	_, err = pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE IF NOT EXISTS %s PARTITION OF hcp_capacity_history FOR VALUES FROM ('%s') TO ('%s')`,
		partName, monthStart.Format("2006-01-02"), monthEnd.Format("2006-01-02")))
	require.NoError(t, err)

	// The hcp plugin registers via the integration test's blank import of
	// internal/plugins in this package's test binary; its declaration must
	// ride the days config.
	t.Setenv("ROS_HISTORY_RETENTION_DAYS", "45")
	config.ResetForTest()
	// #1233 Task 6: production quota retention is fenced. Activate the real
	// fence so these pre-existing tests can exercise the rest of the sweep.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, RunRetentionSweep(ctx, pool, 3))

	partitions, err := listPartitions(ctx, pool, "hcp_capacity_history")
	require.NoError(t, err)
	for _, p := range partitions {
		assert.NotEqual(t, partName, p,
			"hcp_capacity_history sweeps at the days-config cutoff (45d) whether core-listed or plugin-declared")
	}
}

// TestHistoryRetention_NoCrossClassDrift (#701 Review Focus 3): digest
// tables and history tables are disjoint sets in both paths, and the two
// cutoffs derive from their respective configs — no table can be swept at
// the wrong class's cutoff.
func TestHistoryRetention_NoCrossClassDrift(t *testing.T) {
	assert.Empty(t, intersection(retainedTables, historyRetainedTables),
		"a table must never appear in both the digest-class and history-class core lists")
	for _, hp := range plugin.ByTrait[plugin.HistoryRetentionProvider]() {
		for _, table := range hp.HistoryRetentionTables() {
			assert.NotContains(t, retainedTables, table,
				"%s: a history-class declaration must not also sit in the digest-class list", hp.Name())
		}
	}
}

func intersection(a, b []string) []string {
	var out []string
	for _, x := range a {
		for _, y := range b {
			if x == y {
				out = append(out, x)
			}
		}
	}
	return out
}

// #1240: the fused hcp plugin declares exactly the two real history tables.
// The set is exact — hosted_worker_pressure stays a core-correlator table,
// not an hcp declaration, and hcp_correlation_advisories stays
// correlator-owned with expiry-based self-clean (no retention sweep).
var fusedHistoryTables = []string{
	"hosted_api_bucket_rollups",
	"hcp_capacity_history",
}

func TestFusedHistoryRetention_ExactSet(t *testing.T) {
	t.Parallel()

	hp, ok := registeredPluginNamed(t, "hcp").(plugin.HistoryRetentionProvider)
	require.True(t, ok, "hcp must implement HistoryRetentionProvider")
	assert.Equal(t, fusedHistoryTables, hp.HistoryRetentionTables(),
		"hcp must declare exactly the two fused history tables")
}

// registeredPluginNamed finds a production plugin through the registry.
// This package's test binary registers the production set via the external
// engine_test package's blank import of internal/plugins; importing hcp
// directly here would cycle (hcp → api → engine).
func registeredPluginNamed(t *testing.T, name string) plugin.Plugin {
	t.Helper()
	for _, p := range plugin.All() {
		if p.Name() == name {
			return p
		}
	}
	t.Fatalf("plugin %q is not registered; registered: %v", name, registeredPluginNames())
	return nil
}

func registeredPluginNames() []string {
	all := plugin.All()
	names := make([]string, 0, len(all))
	for _, p := range all {
		names = append(names, p.Name())
	}
	return names
}

// TestFusedRetention_NoRetentionProviderTables pins the owner's ruling that
// the two fused history tables are swept by the history-days sweep only.
// SLO's old RetentionProvider declaration put hosted_api_bucket_rollups on
// the digest-month cutoff; after the fusion no enabled RetentionProvider may
// claim either of them.
func TestFusedRetention_NoRetentionProviderTables(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	_, isDigestProvider := registeredPluginNamed(t, "hcp").(plugin.RetentionProvider)
	assert.False(t, isDigestProvider,
		"hcp must not implement RetentionProvider: its tables are history-days only")

	for _, rp := range plugin.ByTrait[plugin.RetentionProvider]() {
		for _, table := range rp.RetentionTables() {
			assert.NotContains(t, fusedHistoryTables, table,
				"%s declares %s via RetentionProvider; the fused history tables must not ride the digest-month sweep", rp.Name(), table)
		}
	}
}

// TestFusedHistoryRetention_DigestSweepDoesNotSatisfy uses disagreeing
// cutoffs to prove the two fused tables are history-class, not digest-class.
// (a) gapMonth is older than the 1-month digest cutoff but inside the 90-day
// history window: it survives the digest sweep precisely because nothing
// claims these tables through RetentionProvider. (b) sweptMonth is older
// than the history cutoff: the history-days sweep drops it. Both tables are
// core-listed, so these assertions exercise the core fallback sweep; the
// plugin declaration adds the same two names on top (overlap harmless).
func TestFusedHistoryRetention_DigestSweepDoesNotSatisfy(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	const (
		historyDays  = 90
		digestMonths = 1
	)

	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_HISTORY_RETENTION_DAYS", "90")
	config.ResetForTest()
	_ = config.GetConfig()

	now := time.Now().UTC()
	histCutoff := now.AddDate(0, 0, -historyDays)
	digestCutoff := now.AddDate(0, -digestMonths, 0)

	// gapMonth: older than the digest cutoff (the digest sweep would drop it)
	// but inside the 90-day history window (the history sweep must keep it).
	gapMonth := time.Date(digestCutoff.Year(), digestCutoff.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	// sweptMonth: older than the history cutoff (the history sweep must drop it).
	sweptMonth := time.Date(histCutoff.Year(), histCutoff.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)

	require.Less(t, gapMonth.Format("200601"), digestCutoff.Format("200601"),
		"the gap fixture must sit where the digest-month cutoff would sweep it")
	require.GreaterOrEqual(t, gapMonth.Format("200601"), histCutoff.Format("200601"),
		"the gap fixture must sit inside the history-days window")
	require.Less(t, sweptMonth.Format("200601"), histCutoff.Format("200601"),
		"the old fixture must sit outside the history-days window")

	gapPartitions := make(map[string]string, len(fusedHistoryTables))
	sweptPartitions := make(map[string]string, len(fusedHistoryTables))
	for _, table := range fusedHistoryTables {
		ensurePartitionedParent(t, ctx, pool, table)
		gapPartitions[table] = ensureMonthPartition(t, ctx, pool, table, gapMonth)
		sweptPartitions[table] = ensureMonthPartition(t, ctx, pool, table, sweptMonth)
	}

	// #1233 Task 6: production quota retention is fenced. Activate the real
	// fence so the rest of the sweep runs.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	require.NoError(t, RunRetentionSweep(ctx, pool, digestMonths))

	for _, table := range fusedHistoryTables {
		partitions, err := listPartitions(ctx, pool, table)
		require.NoError(t, err)
		assert.Contains(t, partitions, gapPartitions[table],
			"%s: a partition inside the %d-day history window must survive the %d-month digest sweep",
			table, historyDays, digestMonths)
		assert.NotContains(t, partitions, sweptPartitions[table],
			"%s: a partition older than %d days must be swept by the history-days sweep",
			table, historyDays)
	}
}

// ensurePartitionedParent creates a minimal partitioned parent only when the
// schema does not provide one. Both fused tables are migration-owned
// partitioned parents, so this is a fixture-drift guard that should never
// fire; a parent created here is dropped on cleanup, and a
// production/migration-owned table is left alone.
func ensurePartitionedParent(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table string) {
	t.Helper()

	var exists bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, "public."+table).Scan(&exists))
	if exists {
		return
	}

	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE %s (observed_at timestamptz NOT NULL) PARTITION BY RANGE (observed_at)`, table))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table+" CASCADE")
	})
}

// ensureMonthPartition creates the table's YYYYMM partition if absent and
// returns its name. Only a partition created here is dropped on cleanup.
func ensureMonthPartition(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table string, month time.Time) string {
	t.Helper()

	monthStart := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthEnd := monthStart.AddDate(0, 1, 0)
	partName := fmt.Sprintf("%s_%s", table, monthStart.Format("200601"))

	var exists bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, "public."+partName).Scan(&exists))
	if exists {
		return partName
	}

	_, err := pool.Exec(ctx, fmt.Sprintf(
		`CREATE TABLE %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
		partName, table, monthStart.Format("2006-01-02"), monthEnd.Format("2006-01-02")))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+partName)
	})
	return partName
}
