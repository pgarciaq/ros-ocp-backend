package pgfence

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeRow struct {
	active bool
	err    error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != 1 {
		return errors.New("fakeRow: expected one destination")
	}
	ptr, ok := dest[0].(*bool)
	if !ok {
		return errors.New("fakeRow: destination is not *bool")
	}
	*ptr = r.active
	return nil
}

type fakeTx struct {
	pgx.Tx
	row      pgx.Row
	queryErr error
	execErr  error
	execSQL  []string
}

func (f *fakeTx) QueryRow(context.Context, string, ...any) pgx.Row {
	if f.queryErr != nil {
		return fakeRow{err: f.queryErr}
	}
	return f.row
}

func (f *fakeTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	f.execSQL = append(f.execSQL, sql)
	return pgconn.CommandTag{}, f.execErr
}

func TestRequireActiveTxAttestsOnlyWhenActive(t *testing.T) {
	t.Run("active fence sets transaction-local attestation", func(t *testing.T) {
		tx := &fakeTx{row: fakeRow{active: true}}
		require.NoError(t, RequireActiveTx(context.Background(), tx))
		require.Len(t, tx.execSQL, 1)
		assert.Contains(t, tx.execSQL[0], "set_config('ros.quota_used_writer', 'v1', TRUE)")
	})

	t.Run("inactive fence returns ErrFenceInactive without attesting", func(t *testing.T) {
		tx := &fakeTx{row: fakeRow{active: false}}
		err := RequireActiveTx(context.Background(), tx)
		require.ErrorIs(t, err, ErrFenceInactive, "inactive fence must return ErrFenceInactive")
		assert.Empty(t, tx.execSQL, "an inactive writer must not receive attestation")
	})

	t.Run("missing singleton is an error and not an inactive result", func(t *testing.T) {
		tx := &fakeTx{row: fakeRow{err: pgx.ErrNoRows}}
		err := RequireActiveTx(context.Background(), tx)
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrFenceInactive)
		assert.Contains(t, err.Error(), "read quota used writer fence")
		assert.Empty(t, tx.execSQL)
	})

	t.Run("fence read error is wrapped", func(t *testing.T) {
		tx := &fakeTx{queryErr: errors.New("boom")}
		err := RequireActiveTx(context.Background(), tx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read quota used writer fence")
		assert.Empty(t, tx.execSQL)
	})

	t.Run("attestation exec error is propagated", func(t *testing.T) {
		tx := &fakeTx{row: fakeRow{active: true}, execErr: errors.New("exec failed")}
		err := RequireActiveTx(context.Background(), tx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exec failed")
	})
}

// TestPgFenceExportsOnlyWriterAPI pins the intended surface: there is no
// exported Attest/AttestPool helper. A compile-time reference to one would
// fail here only if a future change adds it and updates this test, so the
// real guard is the package API review; this test documents the intent.
func TestPgFenceExportsOnlyWriterAPI(t *testing.T) {
	// RequireActiveTx and ErrFenceInactive are the two exported symbols.
	assert.NotNil(t, RequireActiveTx)
	assert.True(t, strings.Contains(ErrFenceInactive.Error(), "inactive"))
}
