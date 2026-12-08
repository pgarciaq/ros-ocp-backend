package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var DB *gorm.DB = nil
var Pool *pgxpool.Pool = nil

var poolOnce sync.Once
var dbOnce sync.Once

// testPoolOverride is the atomic test-pool pointer. Tests store a *pgxpool.Pool
// here to override GetPool without resetting sync.Once (which was a data race).
// Production code never touches this; its zero value (nil) means no override.
var testPoolOverride atomic.Pointer[pgxpool.Pool]

// testInitSuppressed prevents poolOnce.Do(initPool) from running when tests have
// explicitly set Pool=nil to exercise error paths. Atomic for safe concurrent reads.
var testInitSuppressed atomic.Bool

// testMu serializes test-only state transitions (SetForceTestPool, SuspendForceTestPool).
// Production code never acquires this lock.
var testMu sync.Mutex

// SetForceTestPool directs GetPool and GetDB to use the integration-test pgxpool.
// Called by internal/testutil when the shared testcontainers Postgres starts.
// Thread-safe: uses atomic store for the override pointer.
func SetForceTestPool(p *pgxpool.Pool) {
	testMu.Lock()
	defer testMu.Unlock()
	testPoolOverride.Store(p)
	testInitSuppressed.Store(false)
	Pool = p
	DB = nil
}

// SuspendForceTestPool clears the integration-test pool override so unit tests can
// exercise nil-pool error paths. Call the returned restore func in cleanup.
// Thread-safe: uses atomic store for the override pointer. Suppresses auto-init
// so that GetPool() returns nil instead of attempting a real database connection.
func SuspendForceTestPool() (restore func()) {
	testMu.Lock()
	defer testMu.Unlock()
	prev := testPoolOverride.Load()
	prevDB := DB
	testPoolOverride.Store(nil)
	testInitSuppressed.Store(true)
	Pool = nil
	DB = nil
	return func() {
		testMu.Lock()
		defer testMu.Unlock()
		testPoolOverride.Store(prev)
		testInitSuppressed.Store(false)
		Pool = prev
		DB = prevDB
	}
}

// setStatementTimeout applies the session-level statement_timeout on a new
// connection. bound is the connection-establishment budget (ROS_DB_CONNECT_TIMEOUT_SECS):
// pgconn applies ConnectTimeout to the dial, TLS and startup handshake, but the
// AfterConnect hook runs afterwards with the caller's context — which for pool
// construction is context.Background(). Without this bound a peer that completes
// startup and stops answering parks the hook's ReadAll forever, leaking the
// constructor goroutine (#1122).
func setStatementTimeout(ctx context.Context, conn *pgconn.PgConn, bound time.Duration) error {
	if bound > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
	}
	ms := APIStatementTimeoutMS()
	_, err := conn.Exec(ctx, fmt.Sprintf("SET statement_timeout = '%dms'", ms)).ReadAll()
	return err
}

// poolAcquireTimeout bounds how long Pool.Acquire may wait when using contexts
// produced by ContextWithAcquireTimeout. Zero disables the helper timeout.
var poolAcquireTimeout time.Duration

// ContextWithAcquireTimeout returns a child context with a deadline for pool
// acquisition when the parent has no deadline. The caller must invoke cancel
// when finished with the returned context. pgxpool respects ctx when acquiring
// connections from the pool.
func ContextWithAcquireTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if poolAcquireTimeout <= 0 || ctx == nil {
		return ctx, func() {}
	}
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, poolAcquireTimeout)
}

// ReadyzDB is the subset of *pgxpool.Pool used by GET /readyz.
type ReadyzDB interface {
	Ping(ctx context.Context) error
}

// ReadyzPoolProvider supplies the database handle for GET /readyz. When nil, GetPool() is used.
// Tests may assign a mock implementation and reset to nil in cleanup.
var ReadyzPoolProvider func() ReadyzDB

func initDB() {
	// ADR-0128: Unified pgxpool via stdlib.OpenDBFromPool (GORM shares pool with pgx paths).
	pool := GetPool()
	log := logging.GetLogger()

	sqlDB := stdlib.OpenDBFromPool(pool)
	sqlDB.SetMaxIdleConns(0)
	sqlDB.SetMaxOpenConns(0)

	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn: sqlDB,
	}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		log.Fatal(err)
	}

	DB = db

	log.Info("DB initialization complete (GORM shares pgxpool)")
}

func GetDB() *gorm.DB {
	dbOnce.Do(func() {
		if DB == nil {
			initDB()
		}
	})
	return DB
}

// quoteKeywordValue renders one PostgreSQL keyword/value connection-string
// value so it cannot break out into extra keyword=value pairs (#549):
// backslash and single-quote are escaped and the value is always quoted.
// Quoting unconditionally (rather than only on special input) keeps one
// code path for all values; pgxpool.ParseConfig stays the parser, so TLS
// semantics are untouched. A quoting bug fails loud at every startup via
// ParseConfig, never as a silent downgrade.
func quoteKeywordValue(v string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), `'`, `\'`) + "'"
}

func initPool() {
	cfg := config.GetConfig()
	log := logging.GetLogger()

	// The password is set on the parsed config, never interpolated into the
	// DSN string, so it cannot leak through error/logging paths (#533).
	// All other values are quoted so spaces/quotes cannot inject extra
	// keywords (e.g. silently downgrading sslmode) (#549).
	dsn := fmt.Sprintf("user=%s dbname=%s host=%s port=%s sslmode=%s",
		quoteKeywordValue(cfg.DBUser), quoteKeywordValue(cfg.DBName), quoteKeywordValue(cfg.DBHost), quoteKeywordValue(cfg.DBPort), quoteKeywordValue(cfg.DBssl))

	if cfg.DBssl != "disable" {
		rdsCA := CreateCACertFile(cfg.DBCACert)
		dsn = fmt.Sprintf("%s sslrootcert=%s", dsn, quoteKeywordValue(rdsCA))
	}

	poolCfg, err := buildPoolConfig(dsn, cfg)
	if err != nil {
		log.Fatalf("failed to parse pgxpool config: %v", err)
	}

	timeoutSecs := cfg.DBAcquireTimeoutSecs
	if timeoutSecs < 0 {
		timeoutSecs = 0
	}
	poolAcquireTimeout = time.Duration(timeoutSecs) * time.Second

	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		log.Fatalf("failed to create pgxpool: %v", err)
	}

	Pool = pool
	metrics.RegisterPoolCollector(func() *pgxpool.Pool { return Pool })
	log.Info("pgxpool initialization complete")
}

// buildPoolConfig applies the ROS tuning knobs to a parsed pgxpool config.
// Extracted from initPool so the connection-setup bounds can be asserted
// without a live database (#1122).
func buildPoolConfig(dsn string, cfg *config.Config) (*pgxpool.Config, error) {
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	poolCfg.ConnConfig.Password = cfg.DBPassword

	maxConns := int32(cfg.DBMaxConns) //nolint:gosec // G115: pool size from operator config, small by construction
	if maxConns <= 0 {
		maxConns = 5
	}
	poolCfg.MaxConns = maxConns
	minConns := int32(cfg.DBMinConns) //nolint:gosec // G115: pool size from operator config, small by construction
	if minConns > 0 {
		poolCfg.MinConns = minConns
	}
	poolCfg.MaxConnLifetime = time.Duration(cfg.DBMaxConnLifetimeMins) * time.Minute
	poolCfg.MaxConnIdleTime = time.Duration(cfg.DBMaxConnIdleTimeMins) * time.Minute
	poolCfg.ConnConfig.DefaultQueryExecMode = parseQueryExecMode(cfg.DBStatementCacheMode)
	// Bounds dial + TLS + startup + auth. pgconn applies ConnectTimeout to the
	// whole connection process but not to AfterConnect, so the hook carries the
	// same budget explicitly (see setStatementTimeout).
	connectTimeout := time.Duration(cfg.DBConnectTimeoutSecs) * time.Second
	poolCfg.ConnConfig.ConnectTimeout = connectTimeout
	poolCfg.ConnConfig.AfterConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
		return setStatementTimeout(ctx, conn, connectTimeout)
	}

	return poolCfg, nil
}

// GetPool returns the pgxpool.Pool singleton, initializing it if needed.
// Test overrides (via SetForceTestPool) take priority and are read atomically.
// When testInitSuppressed is set (by SuspendForceTestPool), initialization is
// skipped so tests can exercise nil-pool error handling without triggering real
// database connections.
func GetPool() *pgxpool.Pool {
	if p := testPoolOverride.Load(); p != nil {
		return p
	}
	if !testInitSuppressed.Load() {
		poolOnce.Do(func() {
			if Pool == nil {
				initPool()
			}
		})
	}
	return Pool
}

// parseQueryExecMode maps ROS_DB_STATEMENT_CACHE_MODE to pgx DefaultQueryExecMode.
// Accepts pgx names and shorthand "describe" (cache_describe).
func parseQueryExecMode(mode string) pgx.QueryExecMode {
	switch mode {
	case "describe", "cache_describe":
		return pgx.QueryExecModeCacheDescribe
	case "cache_statement", "statement":
		return pgx.QueryExecModeCacheStatement
	case "describe_exec":
		return pgx.QueryExecModeDescribeExec
	case "exec":
		return pgx.QueryExecModeExec
	case "simple_protocol":
		return pgx.QueryExecModeSimpleProtocol
	default:
		return pgx.QueryExecModeCacheDescribe
	}
}

// caCertFilePath derives a deterministic temp path from the cert content so
// repeated calls reuse one file instead of accumulating temp files (#533).
// Distinct certs get distinct paths, so co-located processes with different
// CA bundles cannot clobber each other.
func caCertFilePath(certString string) string {
	sum := sha256.Sum256([]byte(certString))
	return filepath.Join(os.TempDir(), "rosocp-rds-ca-"+hex.EncodeToString(sum[:])[:16]+".pem")
}

func CreateCACertFile(certString string) string {
	path := caCertFilePath(certString)
	// #544: write to a uniquely-named temp file and rename over the
	// deterministic path. rename(2) replaces a pre-planted symlink itself
	// instead of following it, so a symlink at path cannot redirect the
	// write into a victim file. Bare O_EXCL on the final path would be
	// wrong here: #533's deterministic reuse means the second call with the
	// same cert would EEXIST. Same-dir temp keeps the rename atomic.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rosocp-rds-ca-*.tmp")
	if err != nil {
		log.Fatalf("db: unable to create temp RdsCa.pem: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write([]byte(certString)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		log.Fatalf("db: unable to write to RdsCa.pem: %v", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		log.Fatalf("db: unable to close RdsCa.pem: %v", err)
	}
	// Enforce 0600 on what we created (umask can only remove bits, so this
	// is belt-and-braces) before it becomes visible at path.
	if err := os.Chmod(tmpName, 0o600); err != nil {
		_ = os.Remove(tmpName)
		log.Fatalf("db: unable to chmod RdsCa.pem: %v", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		log.Fatalf("db: unable to install RdsCa.pem: %v", err)
	}
	return path
}
