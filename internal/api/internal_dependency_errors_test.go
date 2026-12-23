package api

import (
	"bytes"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/puddle/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// connectErrorWithLookupFailure builds a real pgconn.ConnectError without
// opening a socket. ConnectError's wrapped error is otherwise private, and
// this is the production path that wraps resolver failures.
func connectErrorWithLookupFailure(t *testing.T, lookupErr error) error {
	t.Helper()

	cfg, err := pgconn.ParseConfig("postgres://user:password@db.example:5432/postgres")
	require.NoError(t, err)
	cfg.LookupFunc = func(context.Context, string) ([]string, error) {
		return nil, lookupErr
	}

	_, err = pgconn.ConnectConfig(context.Background(), cfg)
	require.Error(t, err)
	var connectErr *pgconn.ConnectError
	require.ErrorAs(t, err, &connectErr)
	return err
}

// TestDependencyUnavailable_PGXTruncatedResponse covers the receive path a
// caller actually sees when PostgreSQL or the network drops a connection while
// pgx is reading a response. pgproto3 translates io.EOF to io.ErrUnexpectedEOF
// here, so checking only io.EOF would misclassify the failure as a 500.
func TestDependencyUnavailable_PGXTruncatedResponse(t *testing.T) {
	frontend := pgproto3.NewFrontend(bytes.NewReader(nil), io.Discard)
	_, err := frontend.Receive()
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)

	assert.True(t, dependencyUnavailable(fmt.Errorf("receive: %w", err)),
		"pgx reports a connection dropped mid-response as io.ErrUnexpectedEOF")
}

func TestDependencyUnavailable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil",
			err:  nil,
			want: false,
		},
		{
			name: "context deadline exceeded",
			err:  fmt.Errorf("query: %w", context.DeadlineExceeded),
			want: true,
		},
		{
			name: "EOF",
			err:  fmt.Errorf("read: %w", io.EOF),
			want: true,
		},
		{
			name: "unexpected EOF from a truncated dependency response",
			err:  fmt.Errorf("receive: %w", io.ErrUnexpectedEOF),
			want: true,
		},
		{
			name: "network operation error",
			err:  &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
			want: true,
		},
		{
			name: "wrapped network operation error",
			err:  fmt.Errorf("acquire: %w", &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}),
			want: true,
		},
		{
			name: "pgconn connection closed",
			err:  fmt.Errorf("query: %w", pgconn.ErrConnClosed),
			want: true,
		},
		{
			name: "puddle closed pool",
			err:  puddle.ErrClosedPool,
			want: true,
		},
		{
			name: "database sql bad connection compatibility sentinel",
			err:  fmt.Errorf("acquire: %w", driver.ErrBadConn),
			want: true,
		},
		{
			name: "postgres class 08 connection exception",
			err:  &pgconn.PgError{Code: "08006", Message: "connection failure"},
			want: true,
		},
		{
			name: "postgres class 08 protocol violation",
			err:  &pgconn.PgError{Code: "08P01", Message: "protocol violation"},
			want: true,
		},
		{
			name: "postgres admin shutdown",
			err:  &pgconn.PgError{Code: "57P01", Message: "terminating connection"},
			want: true,
		},
		{
			name: "postgres crash shutdown",
			err:  &pgconn.PgError{Code: "57P02", Message: "crash shutdown"},
			want: true,
		},
		{
			name: "postgres cannot connect now",
			err:  &pgconn.PgError{Code: "57P03", Message: "cannot connect now"},
			want: true,
		},
		{
			name: "postgres too many connections",
			err:  &pgconn.PgError{Code: "53300", Message: "too many connections"},
			want: true,
		},
		{
			name: "postgres query canceled",
			err:  fmt.Errorf("query: %w", &pgconn.PgError{Code: "57014", Message: "canceling statement"}),
			want: true,
		},
		{
			name: "ConnectError wrapping network cause is classified through unwrap",
			err: connectErrorWithLookupFailure(t,
				&net.DNSError{Err: "no such host", Name: "db.example", IsNotFound: true}),
			want: true,
		},
		{
			name: "ConnectError with retryable PostgreSQL cause after a non-retryable cause",
			err: connectErrorWithLookupFailure(t, errors.Join(
				&pgconn.PgError{Code: "XX000", Message: "internal error"},
				&pgconn.PgError{Code: "57P03", Message: "cannot connect now"},
			)),
			want: true,
		},
		{
			name: "ConnectError with retryable PostgreSQL cause before a non-retryable cause",
			err: connectErrorWithLookupFailure(t, errors.Join(
				&pgconn.PgError{Code: "57P03", Message: "cannot connect now"},
				&pgconn.PgError{Code: "XX000", Message: "internal error"},
			)),
			want: true,
		},
		{
			name: "ConnectError joining only non-retryable PostgreSQL causes",
			err: connectErrorWithLookupFailure(t, errors.Join(
				&pgconn.PgError{Code: "XX000", Message: "internal error"},
				&pgconn.PgError{Code: "42P01", Message: "missing relation"},
			)),
			want: false,
		},
		{
			name: "context cancellation",
			err:  fmt.Errorf("query: %w", context.Canceled),
			want: false,
		},
		{
			name: "ConnectError wrapping cancellation is not a dependency failure",
			err: connectErrorWithLookupFailure(t,
				fmt.Errorf("lookup: %w", context.Canceled)),
			want: false,
		},
		{
			name: "cancellation wins over a joined network error",
			err: errors.Join(
				fmt.Errorf("query: %w", context.Canceled),
				&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
			),
			want: false,
		},
		{
			name: "no rows",
			err:  pgx.ErrNoRows,
			want: false,
		},
		{
			name: "generic SQL error",
			err:  &pgconn.PgError{Code: "23505", Message: "duplicate key"},
			want: false,
		},
		{
			name: "missing relation SQL error",
			err:  &pgconn.PgError{Code: "42P01", Message: `relation "clusters" does not exist`},
			want: false,
		},
		{
			name: "authentication SQL error",
			err:  &pgconn.PgError{Code: "28P01", Message: "password authentication failed"},
			want: false,
		},
		{
			name: "ConnectError without a dependency cause is not a blanket match",
			err:  &pgconn.ConnectError{},
			want: false,
		},
		{
			name: "ConnectError wrapping configuration failure is not a blanket match",
			err: connectErrorWithLookupFailure(t,
				errors.New("resolver configuration is invalid")),
			want: false,
		},
		{
			name: "unknown error",
			err:  errors.New("mapping invariant failed"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, dependencyUnavailable(tt.err))
		})
	}
}
