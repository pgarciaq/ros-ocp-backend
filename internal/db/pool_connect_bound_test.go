package db

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// The #1122 goleak report showed a pool constructor goroutine parked in
// pgconn.(*MultiResultReader).ReadAll under setStatementTimeout, i.e. after a
// completed startup handshake and before the SET statement_timeout reply.
// These tests reproduce that state deterministically with a fake PostgreSQL
// server and drive it through the production config builder, so the fix is
// proven rather than inferred.

const (
	fakePGStallAtStartup = iota
	fakePGStallAfterStartup
	fakePGAnswer
)

type fakePG struct {
	port uint16
	ln   net.Listener

	mu      sync.Mutex
	queries []string

	closedOnce sync.Once
	closedCh   chan struct{}
}

func startFakePG(t *testing.T, mode int) *fakePG {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	require.True(t, ok, "listener is not TCP: %T", ln.Addr())

	f := &fakePG{
		port:     uint16(tcpAddr.Port), //nolint:gosec // test listener port fits uint16
		ln:       ln,
		closedCh: make(chan struct{}),
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(conn, mode)
		}
	}()

	return f
}

func (f *fakePG) dsn() string {
	return fmt.Sprintf("host=127.0.0.1 port=%d user=ros dbname=ros sslmode=disable", f.port)
}

func (f *fakePG) queryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.queries)
}

func (f *fakePG) lastQuery() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queries) == 0 {
		return ""
	}
	return f.queries[len(f.queries)-1]
}

func (f *fakePG) handle(conn net.Conn, mode int) {
	defer func() {
		_ = conn.Close()
		f.closedOnce.Do(func() { close(f.closedCh) })
	}()

	if err := readStartupMessage(conn); err != nil {
		return
	}

	if mode == fakePGStallAtStartup {
		// Accepted TCP, never answered startup: a black-holed address or a
		// paused proxy. Hold the socket open until the client gives up.
		_, _ = io.Copy(io.Discard, conn) //nolint:errcheck // best-effort drain
		return
	}

	// AuthenticationOk, BackendKeyData, one ParameterStatus, ReadyForQuery.
	if err := writePGMessage(conn, 'R', be32(0)); err != nil {
		return
	}
	if err := writePGMessage(conn, 'K', append(be32(1201), be32(90210)...)); err != nil {
		return
	}
	if err := writePGMessage(conn, 'S', []byte("server_version\x0016.4\x00")); err != nil {
		return
	}
	if err := writePGMessage(conn, 'Z', []byte{'I'}); err != nil {
		return
	}

	for {
		msgType, payload, err := readPGMessage(conn)
		if err != nil {
			return
		}
		if msgType != 'Q' { // only simple-protocol queries matter here
			continue
		}

		f.mu.Lock()
		f.queries = append(f.queries, string(payload[:len(payload)-1]))
		f.mu.Unlock()

		if mode == fakePGStallAfterStartup {
			// The reported shape: the query arrived, the answer never does.
			_, _ = io.Copy(io.Discard, conn) //nolint:errcheck // best-effort drain
			return
		}

		if err := writePGMessage(conn, 'C', []byte("SET\x00")); err != nil {
			return
		}
		if err := writePGMessage(conn, 'Z', []byte{'I'}); err != nil {
			return
		}
	}
}

func readStartupMessage(conn net.Conn) error {
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(hdr[:])
	if length < 8 {
		return fmt.Errorf("invalid startup packet length %d", length)
	}
	_, err := io.ReadFull(conn, make([]byte, length-4))
	return err
}

func readPGMessage(conn net.Conn) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return 0, nil, err
	}
	length := int(binary.BigEndian.Uint32(hdr[1:]))
	if length < 4 {
		return 0, nil, fmt.Errorf("invalid message length %d", length)
	}
	payload := make([]byte, length-4)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

func writePGMessage(w io.Writer, msgType byte, payload []byte) error {
	buf := make([]byte, 0, len(payload)+5)
	buf = append(buf, msgType)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(payload)+4)) //nolint:gosec // small test payloads
	buf = append(buf, payload...)
	_, err := w.Write(buf)
	return err
}

func be32(v uint32) []byte {
	return binary.BigEndian.AppendUint32(nil, v)
}

// testPoolConfig returns the smallest config that still exercises the knobs
// under test. The timeout knob is in seconds, so the bound is 1s.
func testPoolConfig(timeoutSecs int) *config.Config {
	return &config.Config{
		DBMaxConns:            2,
		DBMinConns:            0,
		DBMaxConnLifetimeMins: 30,
		DBMaxConnIdleTimeMins: 5,
		DBStatementCacheMode:  "describe",
		DBConnectTimeoutSecs:  timeoutSecs,
		DBAcquireTimeoutSecs:  5,
	}
}

func buildTestPoolConfig(t *testing.T, srv *fakePG, timeoutSecs int) *pgxpool.Config {
	t.Helper()
	pc, err := buildPoolConfig(srv.dsn(), testPoolConfig(timeoutSecs))
	require.NoError(t, err)
	return pc
}

// TestConnectBoundedWhenAfterConnectStalls is the reported #1122 shape: the
// server completes startup, receives SET statement_timeout, and never answers.
// Setup must give up within the bound instead of parking forever.
func TestConnectBoundedWhenAfterConnectStalls(t *testing.T) {
	srv := startFakePG(t, fakePGStallAfterStartup)
	pc := buildTestPoolConfig(t, srv, 1)

	done := make(chan error, 1)
	go func() {
		conn, err := pgconn.ConnectConfig(context.Background(), &pc.ConnConfig.Config)
		if conn != nil {
			_ = conn.Close(context.Background())
		}
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err, "setup must fail once the AfterConnect bound expires")
		require.Contains(t, err.Error(), "AfterConnect error",
			"failure must come from the bounded hook, not from an unrelated dial error")
	case <-time.After(10 * time.Second):
		t.Fatalf("connection setup still blocked after 10s: setStatementTimeout ran its "+
			"SET statement_timeout exec with no deadline, so a peer that completes startup "+
			"and stops answering parks pool construction forever (#1122). Server saw %d quer(ies).",
			srv.queryCount())
	}

	require.Equal(t, 1, srv.queryCount(),
		"setup must send exactly one statement_timeout query; the bound must not add a round trip")
}

// TestConnectBoundedWhenStartupStalls covers the other unbounded phase: a peer
// that accepts TCP and never answers the startup packet. pgconn applies
// ConnectTimeout to the whole connection process, so this aborts before
// reaching AfterConnect.
func TestConnectBoundedWhenStartupStalls(t *testing.T) {
	srv := startFakePG(t, fakePGStallAtStartup)
	pc := buildTestPoolConfig(t, srv, 1)

	done := make(chan error, 1)
	go func() {
		conn, err := pgconn.ConnectConfig(context.Background(), &pc.ConnConfig.Config)
		if conn != nil {
			_ = conn.Close(context.Background())
		}
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err, "setup must fail once the startup bound expires")
	case <-time.After(10 * time.Second):
		t.Fatalf("startup still blocked after 10s: ConnConfig.ConnectTimeout is unset, so a " +
			"peer that accepts TCP and never handshakes parks connectOne forever (#1122)")
	}
}

// TestPoolInitReleasesStalledConnection is the pool-level shape from the goleak
// report: MinConns makes NewWithConfig spawn createIdleResources goroutines, and
// a stalled peer must not leave them holding sockets after the bound expires.
func TestPoolInitReleasesStalledConnection(t *testing.T) {
	srv := startFakePG(t, fakePGStallAfterStartup)
	pc := buildTestPoolConfig(t, srv, 1)
	pc.MinConns = 1

	// Snapshot before creating the pool so only goroutines this test starts are
	// checked; the pool's health-check goroutine is expected to stop on Close.
	defer goleak.VerifyNone(t,
		goleak.IgnoreCurrent(),
		goleak.IgnoreTopFunction("github.com/jackc/pgx/v5/pgxpool.(*Pool).backgroundHealthCheck"),
	)

	pool, err := pgxpool.NewWithConfig(context.Background(), pc)
	require.NoError(t, err)

	// Wait until the constructor has actually connected and sent its setup
	// query; otherwise a Close here would cancel the constructor before the
	// stalled phase is reached and the test would prove nothing.
	require.Eventually(t, func() bool { return srv.queryCount() >= 1 }, 5*time.Second, 10*time.Millisecond,
		"pool constructor never reached the statement_timeout query")

	select {
	case <-srv.closedCh:
		// The constructor released its socket after the bound expired.
	case <-time.After(10 * time.Second):
		t.Fatalf("pool constructor still holds its connection after 10s (bound is 1s): "+
			"the AfterConnect exec is unbounded, so createIdleResources parks on a stalled "+
			"peer and survives pool.Close() (#1122). Server saw %d quer(ies).", srv.queryCount())
	}

	pool.Close()
}

// TestConnectionSetupSendsOneRoundTrip pins the cost of the fix: bounding the
// hook must not add a query. The fake server answers, so setup succeeds.
func TestConnectionSetupSendsOneRoundTrip(t *testing.T) {
	srv := startFakePG(t, fakePGAnswer)
	pc := buildTestPoolConfig(t, srv, 2)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := pgconn.ConnectConfig(ctx, &pc.ConnConfig.Config)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	require.Equal(t, 1, srv.queryCount(), "session setup must stay at one round trip")
	require.Contains(t, srv.lastQuery(), "SET statement_timeout",
		"the single setup query is the session timeout, unchanged by the bound")
}

// TestBuildPoolConfigCarriesConnectBound is the wiring check: the knob must
// reach pgxpool, and the hook must be installed at all.
func TestBuildPoolConfigCarriesConnectBound(t *testing.T) {
	pc, err := buildPoolConfig("host=127.0.0.1 user=ros dbname=ros sslmode=disable", testPoolConfig(7))
	require.NoError(t, err)

	require.Equal(t, 7*time.Second, pc.ConnConfig.ConnectTimeout,
		"ROS_DB_CONNECT_TIMEOUT_SECS must set pgxpool's connection bound")
	require.NotNil(t, pc.ConnConfig.AfterConnect,
		"the session statement_timeout hook must stay installed")
}
