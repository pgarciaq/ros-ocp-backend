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

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
)

// #1008: experiment names live on the `workloads` rows, and the analytics
// cleanup's last step deletes exactly those rows. The names must therefore be
// read before the cleanup runs; reading after yields an empty list and Kruize
// keeps the destroyed source's experiments forever.
func TestCleanupDestroyedCluster_ReadsExperimentNamesBeforeCleanupDeletesWorkloads(t *testing.T) {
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
