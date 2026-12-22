// Package migratedb builds golang-migrate database drivers for the
// command-line migration paths.
package migratedb

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/lib/pq"
)

// NewPostgresDriver is the notice-aware equivalent of golang-migrate's
// postgres URL driver. It preserves the URL driver's DatabaseName and custom
// x-* options: DatabaseName feeds GenerateAdvisoryLockId, so replacing it with
// CURRENT_DATABASE() would change the lock identity during a rolling upgrade.
//
// The caller owns the returned driver. migrate.Close closes the underlying
// *sql.DB; callers must not close it separately after a successful return.
func NewPostgresDriver(dsn string, noticeHandler func(*pq.Error)) (database.Driver, error) {
	cfg, err := postgresConfigFromDSN(dsn)
	if err != nil {
		return nil, err
	}

	parsed, err := url.Parse(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres DSN: %w", err)
	}
	// postgres.Open strips x-* options before handing the DSN to lib/pq;
	// otherwise PostgreSQL rejects them as unknown runtime parameters.
	connector, err := pq.NewConnector(migrate.FilterCustomQuery(parsed).String())
	if err != nil {
		return nil, fmt.Errorf("postgres connector: %w", err)
	}
	var varConnector driver.Connector = connector
	if noticeHandler != nil {
		varConnector = pq.ConnectorWithNoticeHandler(varConnector, noticeHandler)
	}

	sqlDB := sql.OpenDB(varConnector)
	drv, err := postgres.WithInstance(sqlDB, cfg)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("postgres migration driver: %w", err)
	}
	return drv, nil
}

// WarningNoticeHandler forwards PostgreSQL WARNING and above to w as
// operator-facing text. Routine NOTICE/INFO messages stay quiet. lib/pq invokes
// the callback synchronously per connection, so writes are serialized to keep
// concurrent migration connections from interleaving lines.
func WarningNoticeHandler(w io.Writer) func(*pq.Error) {
	if w == nil {
		w = io.Discard
	}
	var mu sync.Mutex
	return func(notice *pq.Error) {
		if notice == nil || !warningOrAbove(notice.Severity) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = fmt.Fprintf(w, "%s: %s\n", strings.ToUpper(notice.Severity), notice.Message)
		if notice.Detail != "" {
			_, _ = fmt.Fprintf(w, "DETAIL:  %s\n", notice.Detail)
		}
		if notice.Hint != "" {
			_, _ = fmt.Fprintf(w, "HINT:    %s\n", notice.Hint)
		}
	}
}

func warningOrAbove(severity string) bool {
	switch strings.ToUpper(severity) {
	case "WARNING", "ERROR", "FATAL", "PANIC":
		return true
	default:
		return false
	}
}

// postgresConfigFromDSN mirrors the Config construction in
// migrate/v4/database/postgres.Open. Keep the two behaviors aligned: these
// options affect migration locking, table placement, timeouts and parsing.
func postgresConfigFromDSN(dsn string) (*postgres.Config, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres DSN: %w", err)
	}

	migrationsTable := u.Query().Get("x-migrations-table")
	migrationsTableQuoted := false
	if s := u.Query().Get("x-migrations-table-quoted"); s != "" {
		migrationsTableQuoted, err = strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("parse x-migrations-table-quoted: %w", err)
		}
	}
	if migrationsTable != "" && migrationsTableQuoted &&
		(migrationsTable[0] != '"' || migrationsTable[len(migrationsTable)-1] != '"') {
		return nil, fmt.Errorf("x-migrations-table must be quoted when x-migrations-table-quoted is enabled")
	}

	statementTimeout := 0
	if s := u.Query().Get("x-statement-timeout"); s != "" {
		statementTimeout, err = strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("parse x-statement-timeout: %w", err)
		}
	}

	multiStatementMaxSize := postgres.DefaultMultiStatementMaxSize
	if s := u.Query().Get("x-multi-statement-max-size"); s != "" {
		multiStatementMaxSize, err = strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("parse x-multi-statement-max-size: %w", err)
		}
		if multiStatementMaxSize <= 0 {
			multiStatementMaxSize = postgres.DefaultMultiStatementMaxSize
		}
	}

	multiStatementEnabled := false
	if s := u.Query().Get("x-multi-statement"); s != "" {
		multiStatementEnabled, err = strconv.ParseBool(s)
		if err != nil {
			return nil, fmt.Errorf("parse x-multi-statement: %w", err)
		}
	}

	return &postgres.Config{
		DatabaseName:          u.Path,
		MigrationsTable:       migrationsTable,
		MigrationsTableQuoted: migrationsTableQuoted,
		StatementTimeout:      time.Duration(statementTimeout) * time.Millisecond,
		MultiStatementEnabled: multiStatementEnabled,
		MultiStatementMaxSize: multiStatementMaxSize,
	}, nil
}
