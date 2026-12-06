package plugin

import (
	"context"
	"io"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
)

// noRowsIngestor is a CSVIngestor whose IngestCSV retains no rows, the shape
// every production ingestor has (the streaming container path writes as it
// parses). It claims "container" and reports per-file coverage instead.
type noRowsIngestor struct {
	BasePlugin
	coverage []ingestion.IngestCoverage
}

func (n *noRowsIngestor) Name() string                { return "test-no-rows" }
func (n *noRowsIngestor) Enabled() bool               { return true }
func (n *noRowsIngestor) SupportedCSVTypes() []string { return []string{"container"} }
func (n *noRowsIngestor) IngestCSV(context.Context, *pgxpool.Pool, io.Reader, string, string) (IngestResult, error) {
	return IngestResult{Coverage: n.coverage}, nil
}

// rowsIngestor retains full rows, the shape a non-streaming ingestor has.
type rowsIngestor struct {
	BasePlugin
	rows []ingestion.MetricRow
}

func (r *rowsIngestor) Name() string                { return "test-rows" }
func (r *rowsIngestor) Enabled() bool               { return true }
func (r *rowsIngestor) SupportedCSVTypes() []string { return []string{"container"} }
func (r *rowsIngestor) IngestCSV(context.Context, *pgxpool.Pool, io.Reader, string, string) (IngestResult, error) {
	return IngestResult{Rows: r.rows}, nil
}

// recordingHook records what the dispatcher handed it.
type recordingHook struct {
	BasePlugin
	calls    int
	got      IngestResult
	failWith error
}

func (h *recordingHook) Name() string                { return "test-recorder" }
func (h *recordingHook) Enabled() bool               { return true }
func (h *recordingHook) HookAfterCSVTypes() []string { return []string{"container"} }
func (h *recordingHook) AfterIngest(_ context.Context, _ *pgxpool.Pool, result IngestResult, _, _ string) error {
	h.calls++
	h.got = result
	return h.failWith
}

// #1083: hooks are per-FILE. The gate used to be `len(rows) > 0`, but every
// production ingestor returns no rows (the streaming container path writes as
// it parses), so no hook ever fired and the HCP tripwire was permanently zero.
// A hook must run for a successfully processed CSV even when the ingestor
// retained nothing.
func TestDispatchCSV_HookFiresWhenIngestorReturnsNoRows(t *testing.T) {
	coverage := []ingestion.IngestCoverage{
		{Namespace: "hc01-infra-hc01", Workload: "etcd", WorkloadType: "Deployment"},
	}
	ingestor := &noRowsIngestor{coverage: coverage}
	rec := &recordingHook{}

	handled, result, hookErrs, err := dispatchCSVWith(
		context.Background(), nil, nil, "org-1083", "cluster-1083", "container",
		func(string) CSVIngestor { return ingestor },
		[]IngestHook{rec},
	)

	require.NoError(t, err)
	assert.True(t, handled, "the ingestor claims the CSV type")
	assert.Empty(t, result.Rows, "the fixture models the streaming no-rows shape")
	require.Empty(t, hookErrs, "a healthy hook reports no error")
	require.Equal(t, 1, rec.calls,
		"hook must fire for a processed CSV even when the ingestor returns no rows (#1083)")
	assert.Equal(t, coverage, rec.got.Coverage,
		"the hook receives the per-file coverage the ingestor reported")
}

// The row path stays intact for ingestors that do retain rows.
func TestDispatchCSV_HookReceivesRetainedRows(t *testing.T) {
	rows := []ingestion.MetricRow{{Namespace: "ns", WorkloadName: "wl"}}
	ingestor := &rowsIngestor{rows: rows}
	rec := &recordingHook{}

	_, _, _, err := dispatchCSVWith(
		context.Background(), nil, nil, "org-1083", "cluster-1083", "container",
		func(string) CSVIngestor { return ingestor },
		[]IngestHook{rec},
	)

	require.NoError(t, err)
	require.Equal(t, 1, rec.calls)
	assert.Equal(t, rows, rec.got.Rows)
}

// An unmatched CSV type still reports handled=false and fires nothing.
func TestDispatchCSV_UnclaimedTypeFiresNoHooks(t *testing.T) {
	rec := &recordingHook{}
	handled, _, _, err := dispatchCSVWith(
		context.Background(), nil, nil, "org-1083", "cluster-1083", "namespace",
		func(string) CSVIngestor { return nil },
		[]IngestHook{rec},
	)
	require.NoError(t, err)
	assert.False(t, handled)
	assert.Zero(t, rec.calls)
}

// Hook errors stay non-fatal and are reported per hook.
func TestDispatchCSV_HookErrorIsReportedNotFatal(t *testing.T) {
	rec := &recordingHook{failWith: assert.AnError}
	ingestor := &noRowsIngestor{coverage: []ingestion.IngestCoverage{{Namespace: "ns", Workload: "wl"}}}

	handled, _, hookErrs, err := dispatchCSVWith(
		context.Background(), nil, nil, "org-1083", "cluster-1083", "container",
		func(string) CSVIngestor { return ingestor },
		[]IngestHook{rec},
	)

	require.NoError(t, err, "a hook failure never fails the ingest")
	assert.True(t, handled)
	require.Len(t, hookErrs, 1)
	assert.Equal(t, "test-recorder", hookErrs[0].HookName)
}
