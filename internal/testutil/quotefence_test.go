package testutil

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSetupTestDBResetsQuotaUsedWriterFence proves the shared reset path
// restores exactly one inactive fence row with no activation metadata after
// the truncate step has removed it. Without the restore, every fenced writer
// would fail closed on a missing singleton and migration tests could pass for
// the wrong reason.
func TestSetupTestDBResetsQuotaUsedWriterFence(t *testing.T) {
	pool := SetupTestDB(t)
	ctx := context.Background()

	assertFence := func() {
		t.Helper()
		var rows int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM ros_quota_control.quota_used_writer_fence`).Scan(&rows))
		assert.Equal(t, 1, rows)
		var active bool
		var activatedAt, activatedBy *string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT active, activated_at::text, activated_by
			FROM ros_quota_control.quota_used_writer_fence WHERE id = TRUE
		`).Scan(&active, &activatedAt, &activatedBy))
		assert.False(t, active)
		assert.Nil(t, activatedAt)
		assert.Nil(t, activatedBy)
	}

	assertFence()
	require.True(t, ActivateQuotaUsedWriterFenceForTest(t, pool))
	var active bool
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT active FROM ros_quota_control.quota_used_writer_fence WHERE id = TRUE`).Scan(&active))
	require.True(t, active)

	resetSharedTestState(t, pool)
	assertFence()
}
