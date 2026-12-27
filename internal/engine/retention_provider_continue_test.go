package engine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugintest"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// #1078: §6.3 documents per-plugin retention error collection with the loop
// continuing. The code echoed that shape in the docs but called
// ExecuteInPhases, which returns at the first callback error — every provider
// ordered after a failing one silently skipped its sweep that cycle.

// failingSweepProvider always fails; priority 0 puts it first.
type failingSweepProvider struct {
	plugin.BasePlugin
}

func (p *failingSweepProvider) Name() string              { return "retention-fail-test" }
func (p *failingSweepProvider) Enabled() bool             { return true }
func (p *failingSweepProvider) Priority() int             { return 0 }
func (p *failingSweepProvider) RetentionTables() []string { return nil }
func (p *failingSweepProvider) SweepRetention(context.Context, *pgxpool.Pool, time.Time) error {
	return errors.New("injected sweep failure")
}

// recordingSweepProvider records that its sweep ran; priority 10 puts it
// after the failing provider.
type recordingSweepProvider struct {
	plugin.BasePlugin
	ran *atomic.Bool
}

func (p *recordingSweepProvider) Name() string              { return "retention-record-test" }
func (p *recordingSweepProvider) Enabled() bool             { return true }
func (p *recordingSweepProvider) Priority() int             { return 10 }
func (p *recordingSweepProvider) RetentionTables() []string { return nil }
func (p *recordingSweepProvider) SweepRetention(context.Context, *pgxpool.Pool, time.Time) error {
	p.ran.Store(true)
	return nil
}

func TestRunRetentionSweep_ContinuesAfterProviderFailure(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	plugintest.Register(t, &failingSweepProvider{})
	var ran atomic.Bool
	plugintest.Register(t, &recordingSweepProvider{ran: &ran})

	// Keep this test focused on the injected provider failure; production
	// quota retention failures have their own continuation coverage.
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, pool))
	err := RunRetentionSweep(ctx, pool, 3)

	require.Error(t, err, "the failed provider must still be reported to the caller")
	assert.Contains(t, err.Error(), "retention plugin retention-fail-test",
		"the joined error must name the failing provider")
	assert.True(t, ran.Load(),
		"a provider ordered after the failing one must still sweep (#1078: one failure must not skip the rest)")
}
