package housekeeper

import (
	"strings"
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

// createKruizeDeletionStagingTable mirrors migrations/000241 for the sqlite
// fixtures. The cleanup stages resolved experiment names before deleting, so
// every fixture that runs cleanupDestroyedCluster needs the table (#1183).
func createKruizeDeletionStagingTable(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Exec(`CREATE TABLE kruize_experiment_deletions (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		org_id TEXT NOT NULL,
		cluster_uuid TEXT NOT NULL,
		experiment_name TEXT NOT NULL,
		staged_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`).Error)
	require.NoError(t, db.Exec(`CREATE UNIQUE INDEX kruize_experiment_deletions_scope_idx
		ON kruize_experiment_deletions (org_id, cluster_uuid, experiment_name)`).Error)
}

func newKruizeCleanupFixture(t *testing.T) *gorm.DB {
	t.Helper()
	origDB := database.DB
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	database.DB = db
	t.Cleanup(func() { database.DB = origDB })
	createKruizeDeletionStagingTable(t, db)
	return db
}

func stagedExperimentNames(t *testing.T, db *gorm.DB, orgID, clusterUUID string) []string {
	t.Helper()
	rows := []struct {
		ExperimentName string
	}{}
	require.NoError(t, db.Table("kruize_experiment_deletions").
		Where("org_id = ? AND cluster_uuid = ?", orgID, clusterUUID).
		Order("id").Find(&rows).Error)
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.ExperimentName)
	}
	return names
}

// #1183: each cleanup batch commits on its own, and the Sources consumer does
// not commit its offset, so a destroy event whose cleanup fails partway IS
// replayed. The workloads rows that name the experiments are deleted by the
// cleanup itself, so the replayed attempt could not resolve the names again and
// the experiments stayed in Kruize forever. Staging the names before the cleanup
// is what makes the replay able to finish the deletes.
func TestCleanupDestroyedCluster_ReplayDeletesExperimentsWhoseWorkloadsAreGone_1183(t *testing.T) {
	// The Kruize leg is gated on plugin enablement (#65 prep); without this
	// pin the test would silently skip the leg it exists to measure.
	t.Setenv("ROS_ENABLED_PLUGINS", "kruize")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()
	require.True(t, plugin.EnabledFor(plugin.KruizePluginName),
		"fixture precondition: the kruize leg must be enabled for this test to mean anything")

	db := newKruizeCleanupFixture(t)
	const (
		orgID       = "org-1183"
		clusterUUID = "5f8b8a8e-0000-0000-0000-000000000118"
		clusterID   = 3
	)

	require.NoError(t, db.Exec(`CREATE TABLE workloads (
		id INTEGER PRIMARY KEY,
		org_id TEXT,
		cluster_id INTEGER,
		experiment_name TEXT
	)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO workloads (id, org_id, cluster_id, experiment_name) VALUES
		(11, 'org-1183', 3, 'exp-alpha'),
		(12, 'org-1183', 3, 'exp-beta'),
		(13, 'org-1183', 3, 'exp-gamma')`).Error)

	var deleted []string
	record := func(name string) { deleted = append(deleted, name) }

	// First attempt: two workloads rows are deleted (their batches committed),
	// then the cleanup fails — what a mid-batch failure looks like.
	err := cleanupDestroyedCluster(db, orgID, clusterUUID, clusterID,
		func(db *gorm.DB, _, _ string) error {
			if delErr := db.Exec(`DELETE FROM workloads WHERE id IN (11, 12)`).Error; delErr != nil {
				return delErr
			}
			return assert.AnError
		},
		record)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "analytics cleanup failed")
	assert.Empty(t, deleted, "no experiment may be deleted for a cleanup that did not finish (#1008)")
	assert.ElementsMatch(t, []string{"exp-alpha", "exp-beta", "exp-gamma"},
		stagedExperimentNames(t, db, orgID, clusterUUID),
		"the resolved names must be staged before the cleanup deletes the workloads rows that hold them")

	// Replay of the same destroy event: only exp-gamma's workload row survives,
	// so re-resolving names now yields one of three.
	err = cleanupDestroyedCluster(db, orgID, clusterUUID, clusterID,
		func(db *gorm.DB, _, _ string) error {
			return db.Exec(`DELETE FROM workloads WHERE cluster_id = ?`, clusterID).Error
		},
		record)
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"exp-alpha", "exp-beta", "exp-gamma"}, deleted,
		"the replayed destroy must delete every staged experiment, including those whose workloads rows "+
			"the interrupted attempt already deleted — resolving them again is impossible (#1183)")

	var remaining int64
	require.NoError(t, db.Table("kruize_experiment_deletions").Count(&remaining).Error)
	assert.Zero(t, remaining, "staged rows are cleared once the experiment deletes have run")
}

// The staging write is what makes the replay possible, so it must happen before
// the cleanup runs and must fail the attempt rather than be skipped. The destroy
// event is replayed when the handler returns an error, so failing closed loses
// nothing.
func TestCleanupDestroyedCluster_StageFailureRunsNoCleanup_1183(t *testing.T) {
	// The Kruize leg is gated on plugin enablement (#65 prep); without this
	// pin the test would never reach the staging step it exists to measure.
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
	t.Cleanup(func() { database.DB = origDB })

	require.NoError(t, db.Exec(`CREATE TABLE workloads (id INTEGER PRIMARY KEY, cluster_id INTEGER, experiment_name TEXT)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO workloads (id, cluster_id, experiment_name) VALUES (11, 3, 'exp-alpha')`).Error)

	cleanupRan := false
	var deleted []string
	err = cleanupDestroyedCluster(db, "org-1183", "5f8b8a8e-0000-0000-0000-000000000118", 3,
		func(*gorm.DB, string, string) error {
			cleanupRan = true
			return nil
		},
		func(name string) { deleted = append(deleted, name) })
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "unable to stage Kruize experiment deletions"),
		"the failure must name the staging step: %v", err)
	assert.False(t, cleanupRan, "the cleanup must not run when the names could not be staged")
	assert.Empty(t, deleted)
}
