package model

import (
	"strings"
	"testing"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/stretchr/testify/assert"
)

const containerRSTie = "(rs.cluster_uuid, rs.namespace, rs.workload, rs.workload_type, rs.container_name)"

func TestNativeContainerSeekClause_NilSortValue(t *testing.T) {
	clause, args := nativeContainerSeekClause(
		"rs.estimated_savings_cents", containerRSTie, listoptions.OrderAsc,
		nil,
		"c1", "ns-a", "wl-a", "Deployment", "ctr-a",
	)

	assert.True(t, strings.HasPrefix(clause, "((rs.estimated_savings_cents) IS NULL AND"),
		"nil sort value should restrict to NULL region: got %s", clause)
	assert.Contains(t, clause, "(rs.cluster_uuid, rs.namespace, rs.workload, rs.workload_type, rs.container_name) > (?, ?, ?, ?, ?)")
	assert.Equal(t, []interface{}{"c1", "ns-a", "wl-a", "Deployment", "ctr-a"}, args)
}

func TestNativeContainerSeekClause_NonNilASC(t *testing.T) {
	clause, args := nativeContainerSeekClause(
		"rs.estimated_savings_cents", containerRSTie, listoptions.OrderAsc,
		int64(500),
		"c1", "ns-a", "wl-a", "Deployment", "ctr-a",
	)

	assert.Contains(t, clause, "(rs.estimated_savings_cents) > ?")
	assert.Contains(t, clause, "(rs.estimated_savings_cents) IS NULL")
	assert.Contains(t, clause, "IS NOT DISTINCT FROM ?")
	assert.Len(t, args, 7)
	assert.Equal(t, int64(500), args[0])
	assert.Equal(t, int64(500), args[1])
}

func TestNativeContainerSeekClause_NonNilDESC(t *testing.T) {
	clause, args := nativeContainerSeekClause(
		"rs.estimated_savings_cents", containerRSTie, listoptions.OrderDesc,
		int64(1000),
		"c2", "ns-b", "wl-b", "StatefulSet", "ctr-b",
	)

	assert.Contains(t, clause, "(rs.estimated_savings_cents) < ?")
	assert.Contains(t, clause, "(rs.estimated_savings_cents) IS NULL")
	assert.Contains(t, clause, "IS NOT DISTINCT FROM ?")
	assert.Len(t, args, 7)
	assert.Equal(t, int64(1000), args[0])
	assert.Equal(t, int64(1000), args[1])
}

func TestNativeContainerKeysSeekAfter_NilSortValue(t *testing.T) {
	clause, args := nativeContainerKeysSeekAfter(
		"rs.estimated_savings_cents", listoptions.OrderDesc,
		nil,
		"c3", "ns-c", "wl-c", "DaemonSet", "ctr-c",
	)

	assert.True(t, strings.HasPrefix(clause, "((rs.estimated_savings_cents) IS NULL AND"),
		"nil sort value should restrict to NULL region: got %s", clause)
	assert.Contains(t, clause, "(ock.cluster_uuid, ock.namespace, ock.workload, ock.workload_type, ock.container_name) > (?, ?, ?, ?, ?)")
	assert.Equal(t, []interface{}{"c3", "ns-c", "wl-c", "DaemonSet", "ctr-c"}, args)
}

func TestNativeContainerKeysSeekAfter_NonNilASC(t *testing.T) {
	clause, args := nativeContainerKeysSeekAfter(
		"rs.estimated_savings_cents", listoptions.OrderAsc,
		int64(250),
		"c4", "ns-d", "wl-d", "Job", "ctr-d",
	)

	assert.Contains(t, clause, "(rs.estimated_savings_cents) > ?")
	assert.Contains(t, clause, "(rs.estimated_savings_cents) IS NULL")
	assert.Contains(t, clause, "IS NOT DISTINCT FROM ?")
	assert.Len(t, args, 7)
}

func TestNativeContainerDistinctOnOrder_NullsLast(t *testing.T) {
	order := nativeContainerDistinctOnOrder("rs.estimated_savings_cents", "ASC")
	assert.Contains(t, order, "ASC NULLS LAST")

	order = nativeContainerDistinctOnOrder("rs.estimated_savings_cents", "DESC")
	assert.Contains(t, order, "DESC NULLS LAST")
}

func TestNativeContainerKeysPageOrder_NullsLast(t *testing.T) {
	order := nativeContainerKeysPageOrder("rs.estimated_savings_cents", "ASC")
	assert.Contains(t, order, "ASC NULLS LAST")

	order = nativeContainerKeysPageOrder("rs.estimated_savings_cents", "DESC")
	assert.Contains(t, order, "DESC NULLS LAST")
}

func TestNativeContainerPageOrder_NullsLast(t *testing.T) {
	order := nativeContainerPageOrder("ASC", false)
	assert.Contains(t, order, "ASC NULLS LAST")
	assert.Contains(t, order, "page.ros_container_page_sort")
	assert.NotContains(t, order, "::bigint")

	order = nativeContainerPageOrder("DESC", false)
	assert.Contains(t, order, "DESC NULLS LAST")
}

func TestNativeContainerPageOrder_NumericCast(t *testing.T) {
	order := nativeContainerPageOrder("DESC", true)
	assert.Contains(t, order, "::bigint")
	assert.Contains(t, order, "DESC NULLS LAST")

	order = nativeContainerPageOrder("ASC", true)
	assert.Contains(t, order, "::bigint")
	assert.Contains(t, order, "ASC NULLS LAST")
}

func TestNativeContainerDetailOrder_NullsLast(t *testing.T) {
	order := nativeContainerDetailOrder("ASC", false)
	assert.Contains(t, order, "ASC NULLS LAST")
	assert.NotContains(t, order, "::bigint")

	order = nativeContainerDetailOrder("DESC", false)
	assert.Contains(t, order, "DESC NULLS LAST")
}

func TestNativeContainerDetailOrder_NumericCast(t *testing.T) {
	order := nativeContainerDetailOrder("DESC", true)
	assert.Contains(t, order, "::bigint")
	assert.Contains(t, order, "DESC NULLS LAST")
}

func TestIsNumericPageSort(t *testing.T) {
	assert.True(t, isNumericPageSort("rs.estimated_waste_cents"))
	assert.True(t, isNumericPageSort("rs.estimated_savings_cents"))
	assert.True(t, isNumericPageSort("rs.idle_duration_days"))
	assert.True(t, isNumericPageSort("rs.current_cpu_request_millicores"))
	assert.True(t, isNumericPageSort("rs.current_memory_request_kib"))
	assert.True(t, isNumericPageSort("rs.peak_cpu_millicores"))
	assert.True(t, isNumericPageSort("rs.peak_memory_bytes"))
	assert.True(t, isNumericPageSort("rs.variation_cpu_request_pct"))
	assert.False(t, isNumericPageSort("c.last_reported_at"))
	assert.False(t, isNumericPageSort("rs.container_name"))
	assert.False(t, isNumericPageSort("c.cluster_alias"))
	assert.False(t, isNumericPageSort("rs.idle_state"))
}
