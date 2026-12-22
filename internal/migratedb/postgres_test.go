package migratedb

import (
	"bytes"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A notice-aware WithInstance driver must not quietly change the database
// identity golang-migrate feeds to GenerateAdvisoryLockId. postgres.Open uses
// the parsed URL path (including its leading slash), so /rosdb must stay /rosdb
// rather than becoming CURRENT_DATABASE()'s rosdb.
func TestPostgresConfigPreservesURLDriverContract(t *testing.T) {
	t.Run("database name and custom options", func(t *testing.T) {
		cfg, err := postgresConfigFromDSN("postgres://dbhost:5432/rosdb?" +
			"sslmode=require&sslrootcert=%2Ftmp%2Fca.pem&" +
			"x-migrations-table=custom_migrations&" +
			"x-migrations-table-quoted=false&" +
			"x-statement-timeout=2500&" +
			"x-multi-statement=true&" +
			"x-multi-statement-max-size=1234")
		require.NoError(t, err)
		assert.Equal(t, "/rosdb", cfg.DatabaseName,
			"the URL-driver path is the advisory-lock database identity")
		assert.Equal(t, "custom_migrations", cfg.MigrationsTable)
		assert.False(t, cfg.MigrationsTableQuoted)
		assert.Equal(t, 2500*time.Millisecond, cfg.StatementTimeout)
		assert.True(t, cfg.MultiStatementEnabled)
		assert.Equal(t, 1234, cfg.MultiStatementMaxSize)
	})

	t.Run("defaults match postgres.Open", func(t *testing.T) {
		cfg, err := postgresConfigFromDSN("postgres://dbhost:5432/ros%20db?sslmode=disable")
		require.NoError(t, err)
		assert.Equal(t, "/ros db", cfg.DatabaseName)
		assert.Empty(t, cfg.MigrationsTable)
		assert.False(t, cfg.MigrationsTableQuoted)
		assert.Zero(t, cfg.StatementTimeout)
		assert.False(t, cfg.MultiStatementEnabled)
		assert.Equal(t, 10*1<<20, cfg.MultiStatementMaxSize)
	})

	for _, tc := range []struct {
		name string
		dsn  string
	}{
		{name: "quoted flag", dsn: "postgres://host/db?x-migrations-table-quoted=not-bool"},
		{name: "statement timeout", dsn: "postgres://host/db?x-statement-timeout=soon"},
		{name: "multi statement", dsn: "postgres://host/db?x-multi-statement=maybe"},
		{name: "multi statement max", dsn: "postgres://host/db?x-multi-statement-max-size=lots"},
	} {
		t.Run("invalid "+tc.name, func(t *testing.T) {
			_, err := postgresConfigFromDSN(tc.dsn)
			require.Error(t, err)
		})
	}
}

func TestWarningNoticeHandlerFiltersAndFormats(t *testing.T) {
	var buf bytes.Buffer
	handler := WarningNoticeHandler(&buf)

	handler(&pq.Error{Severity: "NOTICE", Message: "routine notice"})
	handler(&pq.Error{Severity: "INFO", Message: "routine info"})
	handler(nil)
	assert.Empty(t, buf.String(), "routine notices must not flood migration output")

	handler(&pq.Error{
		Severity: "WARNING",
		Message:  "000152 rewrites workload_type",
		Detail:   "large table detail",
		Hint:     "run the pre-step",
	})
	handler(&pq.Error{Severity: "ERROR", Message: "error-shaped notice"})
	out := buf.String()
	assert.Contains(t, out, "WARNING: 000152 rewrites workload_type")
	assert.Contains(t, out, "DETAIL:  large table detail")
	assert.Contains(t, out, "HINT:    run the pre-step")
	assert.Contains(t, out, "ERROR: error-shaped notice")
}
