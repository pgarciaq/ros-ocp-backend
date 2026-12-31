package housekeeper

import (
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// #1008: experiment names live on the `workloads` rows, and the analytics
// cleanup's last step deletes exactly those rows. The names must therefore be
// read before the cleanup runs; reading after yields an empty list and Kruize
// keeps the destroyed source's experiments forever.
func TestCleanupDestroyedCluster_ReadsExperimentNamesBeforeCleanupDeletesWorkloads(t *testing.T) {
	// The Kruize leg is gated on plugin enablement (#65 prep); without this
	// pin the test would silently skip the leg it exists to measure.
	t.Setenv("ROS_ENABLED_PLUGINS", "kruize")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()
	require.True(t, plugin.EnabledFor(plugin.KruizePluginName),
		"fixture precondition: the kruize leg must be enabled for this test to mean anything")

	origDB := database.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	database.DB = db
	defer func() { database.DB = origDB }()

	createKruizeDeletionStagingTable(t, db)

	require.NoError(t, db.Exec(`CREATE TABLE workloads (
		id INTEGER PRIMARY KEY,
		org_id TEXT,
		cluster_id INTEGER,
		experiment_name TEXT,
		namespace TEXT,
		workload_type TEXT,
		workload_name TEXT,
		containers TEXT,
		metrics_upload_at DATETIME
	)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO workloads (id, org_id, cluster_id, experiment_name, namespace)
		VALUES (11, '1234567', 3, 'exp-ns-a', 'ns-a'), (12, '1234567', 3, 'exp-ns-b', 'ns-b')`).Error)

	var (
		mu      sync.Mutex
		deleted []string
	)
	// The real cleanup ends by deleting the cluster's workloads rows; the fake
	// reproduces that one step so the ordering is what the test measures.
	err = cleanupDestroyedCluster(db, "1234567", "5f8b8a8e-0000-0000-0000-000000000001", 3,
		func(db *gorm.DB, _, _ string) error {
			return db.Exec(`DELETE FROM workloads WHERE cluster_id = ?`, 3).Error
		},
		func(name string) {
			mu.Lock()
			deleted = append(deleted, name)
			mu.Unlock()
		})
	require.NoError(t, err)

	mu.Lock()
	got := append([]string(nil), deleted...)
	mu.Unlock()
	assert.ElementsMatch(t, []string{"exp-ns-a", "exp-ns-b"}, got,
		"the destroyed cluster's Kruize experiments must be deleted; experiment_name lives on the workloads rows, "+
			"which the analytics cleanup deletes, so missing deletes mean the names were read after the cleanup (#1008)")

	var remaining int64
	require.NoError(t, db.Table("workloads").Count(&remaining).Error)
	assert.Zero(t, remaining, "the cleanup fake deletes the rows, so the deletes above can only come from the earlier read")
}

// TestCleanupDestroyedCluster_CleanupFailureKeepsExperiments pins the failure
// ordering: when the analytics cleanup fails the source destroy is retried, so
// no experiment may be deleted for a cleanup that did not finish.
func TestCleanupDestroyedCluster_CleanupFailureKeepsExperiments(t *testing.T) {
	// The Kruize leg is gated on plugin enablement (#65 prep); without this
	// pin the test would silently skip the leg it exists to measure.
	t.Setenv("ROS_ENABLED_PLUGINS", "kruize")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()
	require.True(t, plugin.EnabledFor(plugin.KruizePluginName),
		"fixture precondition: the kruize leg must be enabled for this test to mean anything")

	origDB := database.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	database.DB = db
	defer func() { database.DB = origDB }()

	createKruizeDeletionStagingTable(t, db)

	require.NoError(t, db.Exec(`CREATE TABLE workloads (id INTEGER PRIMARY KEY, cluster_id INTEGER, experiment_name TEXT)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO workloads (id, cluster_id, experiment_name) VALUES (11, 3, 'exp-ns-a')`).Error)

	var deleted []string
	err = cleanupDestroyedCluster(db, "1234567", "5f8b8a8e-0000-0000-0000-000000000001", 3,
		func(*gorm.DB, string, string) error { return assert.AnError },
		func(name string) { deleted = append(deleted, name) })
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "analytics cleanup failed"), "error must name the failing step: %v", err)
	assert.Empty(t, deleted, "a failed cleanup is retried; deleting experiments first would leave the retry with no names")
}

// #65 prep: EnabledFor defaults kruize to DISABLED (registry.go), but the
// Kruize leg of cleanupDestroyedCluster ran unconditionally — a native-only
// destroy with experiment names staged them, attempted a real DELETE against
// the default http://localhost:8080 Kruize URL, and let a staging failure
// abort the analytics cleanup. With the plugin disabled the whole leg must be
// skipped.
//
// The staging table is deliberately NOT created: with the gate working, the
// leg never touches it, so any accidental Stage/List/Clear fails this test at
// the named step instead of silently passing.
func TestCleanupDestroyedCluster_SkipsKruizeLegWhenPluginDisabled(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()
	require.False(t, plugin.EnabledFor(plugin.KruizePluginName),
		"fixture precondition: the kruize plugin must be disabled for this test to mean anything")

	origDB := database.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	database.DB = db
	t.Cleanup(func() { database.DB = origDB })

	// No kruize_experiment_deletions table on purpose — see the comment above.
	require.NoError(t, db.Exec(`CREATE TABLE workloads (
		id INTEGER PRIMARY KEY,
		org_id TEXT,
		cluster_id INTEGER,
		experiment_name TEXT,
		namespace TEXT,
		workload_type TEXT,
		workload_name TEXT,
		containers TEXT,
		metrics_upload_at DATETIME
	)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO workloads (id, org_id, cluster_id, experiment_name, namespace)
		VALUES (11, '1234567', 3, 'exp-ns-a', 'ns-a'), (12, '1234567', 3, 'exp-ns-b', 'ns-b')`).Error)

	var (
		mu      sync.Mutex
		deleted []string
	)
	err = cleanupDestroyedCluster(db, "1234567", "5f8b8a8e-0000-0000-0000-000000000002", 3,
		func(db *gorm.DB, _, _ string) error {
			return db.Exec(`DELETE FROM workloads WHERE cluster_id = ?`, 3).Error
		},
		func(name string) {
			mu.Lock()
			deleted = append(deleted, name)
			mu.Unlock()
		})
	require.NoError(t, err,
		"with kruize disabled the Kruize leg must be skipped entirely; an error here means the leg still ran "+
			"(an ungated Stage/List/Clear fails on the deliberately missing staging table)")

	mu.Lock()
	got := append([]string(nil), deleted...)
	mu.Unlock()
	assert.Empty(t, got, "no experiment delete may be attempted while the kruize plugin is disabled")

	var remaining int64
	require.NoError(t, db.Table("workloads").Count(&remaining).Error)
	assert.Zero(t, remaining, "the analytics cleanup is NOT gated and must still run")
}

// Pre-existing staged rows survive a disabled-mode destroy untouched (owner
// ruling 2026-12-31): the cluster row is deleted after the cleanup, so a
// replay can never reach these rows again — they are orphaned until Phase 2
// drops the table (#65). Clearing them here would destroy the only durable
// record without deleting the experiments; skipping the whole leg keeps it.
//
// The workloads table exists so an ungated baseline reaches the Kruize leg
// instead of failing at workload lookup: the seeded row is what the ungated
// code would list and delete, which is the failure this test must show.
func TestCleanupDestroyedCluster_PreStagedRowsSurviveWhenPluginDisabled(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()
	require.False(t, plugin.EnabledFor(plugin.KruizePluginName),
		"fixture precondition: the kruize plugin must be disabled for this test to mean anything")

	db := newKruizeCleanupFixture(t)
	const (
		orgID       = "org-65"
		clusterUUID = "5f8b8a8e-0000-0000-0000-000000000065"
	)
	require.NoError(t, db.Exec(`CREATE TABLE workloads (
		id INTEGER PRIMARY KEY,
		org_id TEXT,
		cluster_id INTEGER,
		experiment_name TEXT
	)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO kruize_experiment_deletions
		(org_id, cluster_uuid, experiment_name, staged_at)
		VALUES (?, ?, 'exp-orphaned', CURRENT_TIMESTAMP)`, orgID, clusterUUID).Error)

	var deleted []string
	err := cleanupDestroyedCluster(db, orgID, clusterUUID, 3,
		func(*gorm.DB, string, string) error { return nil },
		func(name string) { deleted = append(deleted, name) })
	require.NoError(t, err)

	assert.Empty(t, deleted, "no experiment delete may be attempted while the kruize plugin is disabled")
	assert.Equal(t, []string{"exp-orphaned"}, stagedExperimentNames(t, db, orgID, clusterUUID),
		"pre-existing staged rows are orphaned until Phase 2 drops the table; the disabled-mode skip must not clear them")
}
