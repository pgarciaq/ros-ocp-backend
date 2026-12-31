package api

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/puddle/v2"
)

// dependencyUnavailable reports whether err represents a retryable failure of
// a backing dependency rather than a defect in the request or handler.
//
// It deliberately inspects wrapped causes rather than error text. In
// particular, a pgconn.ConnectError is not automatically a dependency failure:
// it can wrap authentication, configuration, or AfterConnect defects that
// must remain 500.
func dependencyUnavailable(err error) bool {
	if err == nil {
		return false
	}

	// A caller-cancelled operation is not a dependency outage. Check this
	// first because a joined cancellation can also carry a network error.
	if errors.Is(err, context.Canceled) {
		return false
	}

	if errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, pgconn.ErrConnClosed) ||
		errors.Is(err, puddle.ErrClosedPool) ||
		errors.Is(err, driver.ErrBadConn) {
		return true
	}

	if hasRetryablePostgresError(err) {
		return true
	}

	var netErr net.Error
	return errors.As(err, &netErr)
}

// hasRetryablePostgresError inspects every branch of an errors.Join tree.
// pgx joins per-host connection failures, so errors.As alone would let the
// first SQLSTATE hide a retryable failure from another host.
func hasRetryablePostgresError(err error) bool {
	if err == nil {
		return false
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && retryablePostgresCode(pgErr.Code) {
		return true
	}

	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, child := range e.Unwrap() {
			if hasRetryablePostgresError(child) {
				return true
			}
		}
	case interface{ Unwrap() error }:
		return hasRetryablePostgresError(e.Unwrap())
	}
	return false
}

func retryablePostgresCode(code string) bool {
	if strings.HasPrefix(code, "08") {
		return true
	}
	switch code {
	case "57P01", "57P02", "57P03", "53300", "57014":
		return true
	}
	return false
}

// dbFamilyError reports whether err came from the database driver rather
// than the handler or engine logic: server errors (pgconn.PgError, which
// carry SQLSTATE codes, schema and relation names) and connection-level
// failures that dependencyUnavailable deliberately leaves as 500 (a
// pgconn.ConnectError can wrap authentication or configuration defects).
//
// Per #1252, DB-family errors answer with a fixed generic message — the
// repo's #1233 activation rule ("never return connection errors that may
// contain DSN values") extends conservatively to anything the driver can
// put in the chain — while non-DB errors keep koku's wrapped-message
// pattern (operation prefix + cause) for the trusted operator audience.
// The specific error is logged in both cases.
func dbFamilyError(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return true
	}
	var connErr *pgconn.ConnectError
	return errors.As(err, &connErr)
}
