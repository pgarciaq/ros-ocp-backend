package engine

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	gormPostgres "gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const latestMigrationVersion uint = 243

// openDedicatedTestGORMHandle opens a GORM handle bound to a private pool
// without touching process-global database state. Callers own the returned
// SQL handle and must close it.
func openDedicatedTestGORMHandle(t *testing.T, pool *pgxpool.Pool) (*gorm.DB, *sql.DB) {
	t.Helper()
	sqlDB := stdlib.OpenDBFromPool(pool)
	db, err := gorm.Open(gormPostgres.New(gormPostgres.Config{Conn: sqlDB}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		_ = sqlDB.Close()
		require.NoError(t, err)
		return nil, nil
	}
	return db, sqlDB
}

// openDedicatedTestGORM gives migration tests a GORM handle bound to their
// private container pool. OpenTestGORM is intentionally process-singleton and
// may already point at a different database (or be closed by another test).
func openDedicatedTestGORM(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	db, sqlDB := openDedicatedTestGORMHandle(t, pool)
	if db == nil {
		return
	}
	previousDB := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = previousDB
		require.NoError(t, sqlDB.Close())
	})
}

// bindPrivateMigrationDB routes the process-global production GetPool/GetDB
// handles to a migration test's private container. A private DSN alone is not
// enough: database.GetPool() honors the force-test override, and GetDB() may
// already have consumed its sync.Once. The single cleanup restores the prior
// override, database.Pool, and database.DB exactly. Never use with SetupTestDB,
// OpenTestGORM, or t.Parallel().
func bindPrivateMigrationDB(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	restorePool := database.SuspendForceTestPool()
	database.SetForceTestPool(pool)
	db, sqlDB := openDedicatedTestGORMHandle(t, pool)
	if db == nil {
		database.SetForceTestPool(nil)
		restorePool()
		return
	}
	database.DB = db
	t.Cleanup(func() {
		database.SetForceTestPool(nil)
		restorePool()
		require.NoError(t, sqlDB.Close())
	})
}

// setupMigratePostgres starts PostgreSQL and returns a connection string. Migrations are not applied.
func setupMigratePostgres(tb testing.TB) string {
	tb.Helper()
	ctx := context.Background()

	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("migrate_test"),
		postgres.WithUsername("postgres"),
		postgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = pgContainer.Terminate(ctx) })

	connStr, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(tb, err)
	return connStr
}

func runMigrationsTo(tb testing.TB, connStr string, version uint) {
	tb.Helper()
	require.NoError(tb, migrateTo(tb, connStr, version))
}

func migrateTo(tb testing.TB, connStr string, version uint) error {
	tb.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(tb, err)
	migErr := m.Migrate(version)
	srcErr, dbErr := m.Close()
	require.NoError(tb, srcErr)
	require.NoError(tb, dbErr)
	return migErr
}

// forceMigrationVersion clears golang-migrate's dirty flag after a migration
// script raised an exception (golang-migrate marks the target version dirty
// even though the failed script's transaction rolled back).
func forceMigrationVersion(t *testing.T, connStr string, version int) {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	require.NoError(t, m.Force(version))
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
}

func runMigrationsUp(t *testing.T, connStr string) {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	require.NoError(t, m.Up())
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
}

func migrationVersion(t *testing.T, connStr string) uint {
	t.Helper()
	m, err := migrate.New("file://"+testutil.MigrationsPath(), connStr)
	require.NoError(t, err)
	ver, dirty, err := m.Version()
	require.NoError(t, err)
	require.False(t, dirty)
	srcErr, dbErr := m.Close()
	require.NoError(t, srcErr)
	require.NoError(t, dbErr)
	return ver
}
