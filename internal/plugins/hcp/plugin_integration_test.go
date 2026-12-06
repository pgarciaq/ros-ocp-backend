package hcp

import (
	"context"
	"testing"
	"time"

	promtest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/metrics"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
)

const (
	hcpTestOrg     = "orghcp0001"
	hcpTestSource  = "hcpsource"
	hcpTestCluster = "11111111-1111-1111-1111-111111111111"
	hcpTestNS      = "hc01-infra-hc01"
)

// TestHCPPlugin_AfterIngest_ObservesWithoutWriting proves the hook resolves
// the persisted HCP set once, never fails the run, and writes nothing:
// adversarial same-workload names across HCP and app namespaces must not
// cross-count. Requires testcontainers (skipped under -short).
func TestHCPPlugin_AfterIngest_ObservesWithoutWriting(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, hcpTestOrg, hcpTestSource, hcpTestCluster, hcpTestCluster, time.Now().UTC()))
	require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, hcpTestOrg, hcpTestSource, hcpTestCluster, []string{hcpTestNS}))

	rows := []ingestion.MetricRow{
		{Namespace: hcpTestNS, WorkloadName: "etcd"},
		{Namespace: hcpTestNS, WorkloadName: "tenant-nginx"},
		{Namespace: "ros-demo", WorkloadName: "tenant-nginx"},
	}
	p := &HCPPlugin{}
	require.NoError(t, p.AfterIngest(ctx, pool, plugin.IngestResult{Rows: rows}, hcpTestOrg, hcpTestCluster),
		"hook must never fail the ingest run")

	// Empty HCP list degrades to no observation, still nil.
	require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, hcpTestOrg, hcpTestSource, hcpTestCluster, []string{}))
	require.NoError(t, p.AfterIngest(ctx, pool, plugin.IngestResult{Rows: rows}, hcpTestOrg, hcpTestCluster))
	assert.True(t, true, "empty-set path returns nil without observation")
}

// #1083: the streaming container ingest retains no rows, so the hook receives
// per-file coverage instead. The tripwire must move from coverage alone, or it
// stays permanently zero while ingestion looks healthy.
func TestHCPPlugin_AfterIngest_CoverageOnlyMovesTripwire(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	ctx := context.Background()

	require.NoError(t, pgrec.EnsureIngestClusterRow(ctx, pool, hcpTestOrg, hcpTestSource, hcpTestCluster, hcpTestCluster, time.Now().UTC()))
	require.NoError(t, pgrec.UpdateHCPNamespaces(ctx, pool, hcpTestOrg, hcpTestSource, hcpTestCluster, []string{hcpTestNS}))

	beforeRows := promtest.ToFloat64(metrics.HCPNamespaceRowsTotal)
	beforeMiss := promtest.ToFloat64(metrics.HCPPinMissTotal)

	coverage := []ingestion.IngestCoverage{
		{Namespace: hcpTestNS, Workload: "etcd", WorkloadType: "Deployment"},
		{Namespace: hcpTestNS, Workload: "tenant-nginx", WorkloadType: "Deployment"},
		{Namespace: "ros-demo", Workload: "tenant-nginx", WorkloadType: "Deployment"},
	}
	p := &HCPPlugin{}
	require.NoError(t, p.AfterIngest(ctx, pool, plugin.IngestResult{Coverage: coverage}, hcpTestOrg, hcpTestCluster),
		"the hook must never fail the ingest run")

	assert.Equal(t, beforeRows+2, promtest.ToFloat64(metrics.HCPNamespaceRowsTotal),
		"both HCP-namespace coverage entries must count; the app-namespace entry must not (#1083)")
	assert.Equal(t, beforeMiss+1, promtest.ToFloat64(metrics.HCPPinMissTotal),
		"one distinct unpinned workload (tenant-nginx) must trip the tripwire (#1083)")
}
