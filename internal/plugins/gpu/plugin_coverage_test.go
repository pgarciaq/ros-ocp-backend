package gpu

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
)

// #1083: the streaming container path reports per-file coverage, never rows.
// The GPU digest write belongs to the pipeline on that path, so the hook must
// return before touching the database — handing it a nil pool proves it never
// tries. A regression here would double-write GPU digests.
func TestGPUPlugin_AfterIngest_CoverageOnlyDoesNoWork(t *testing.T) {
	coverage := []ingestion.IngestCoverage{
		{Namespace: "ns-1", Workload: "wl-1", WorkloadType: "Deployment"},
	}
	p := &GPUPlugin{}
	err := p.AfterIngest(context.Background(), nil, plugin.IngestResult{Coverage: coverage}, "org-1", "cluster-1")
	assert.NoError(t, err,
		"coverage-only ingest must be a no-op for the GPU hook (#1083); a nil pool must not be reached")
}
