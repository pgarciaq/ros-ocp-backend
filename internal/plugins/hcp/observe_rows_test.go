package hcp

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
)

// TestObserveRows_CountsHCPOnly pins the pure counting core with adversarial
// values: distinct namespaces/workloads so a name join or ordering coincidence
// cannot green it, plus a blank workload (CSV owner-join gap) that must count
// but never trip.
func TestObserveRows_CountsHCPOnly(t *testing.T) {
	t.Parallel()

	set := map[string]bool{"hc01-infra-hc01": true}
	rows := []ingestion.MetricRow{
		{Namespace: "hc01-infra-hc01", WorkloadName: "etcd"},
		{Namespace: "hc01-infra-hc01", WorkloadName: "kube-apiserver"},
		{Namespace: "hc01-infra-hc01", WorkloadName: ""},
		{Namespace: "hc01-infra-hc01", WorkloadName: "tenant-nginx"},
		{Namespace: "ros-demo", WorkloadName: "tenant-nginx"},
		{Namespace: "openshift-etcd", WorkloadName: "etcd"},
	}

	hcpRows, unknown := observeRows(rows, set)
	assert.Equal(t, 4, hcpRows, "only HCP-namespace rows count, including blank-owner and tenant rows")
	assert.Equal(t, []string{"tenant-nginx"}, unknown, "only the unknown HCP workload trips; blanks skip by design")
}

func TestObserveRows_NilSetExcludesAll(t *testing.T) {
	t.Parallel()

	rows := []ingestion.MetricRow{{Namespace: "hc01-infra-hc01", WorkloadName: "etcd"}}
	hcpRows, unknown := observeRows(rows, nil)
	assert.Equal(t, 0, hcpRows)
	assert.Empty(t, unknown)
}
