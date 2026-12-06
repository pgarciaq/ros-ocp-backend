package csv

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/gpu"
)

// #1129: the persisted MIG row carries the container's workload kind so its id
// matches the container recommendation id. On the CSV path the kind is only on
// the source rows, so the GPU dataset must surface it with the same rule the
// digest reader uses.

func gpuKindRow(day time.Time, workload, kind string) Row {
	return Row{
		IntervalStart: day,
		Namespace:     "ml",
		WorkloadName:  workload,
		WorkloadType:  kind,
		ContainerName: "worker",
		Node:          "gpu-1",
		GPUModel:      "NVIDIA A100-SXM4-40GB",
		FBUsageAvgMiB: 800,
		SMActiveAvg:   0.12,
		DRAMActiveAvg: 0.12,
		TensorPipeAvg: 0.08,
	}
}

func TestDailyGPUDigests_KindsFollowLatestNonEmpty(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	trainKey := gpu.GPUContainerKey{Namespace: "ml", Workload: "train", ContainerName: "worker"}
	serveKey := gpu.GPUContainerKey{Namespace: "ml", Workload: "serve", ContainerName: "worker"}

	rows := []Row{
		gpuKindRow(day, "train", "statefulset"),
		gpuKindRow(day.AddDate(0, 0, 1), "train", "deployment"),
		// A later row with no recorded kind must not erase the known one.
		gpuKindRow(day.AddDate(0, 0, 2), "train", ""),
		gpuKindRow(day, "serve", "daemonset"),
	}

	ds := DailyGPUDigests(rows)
	require.Len(t, ds.Grouped[trainKey], 3, "all three days stay in the group")
	assert.Equal(t, "deployment", ds.Kinds[trainKey],
		"the latest non-empty kind wins and an empty one never overwrites it")
	assert.Equal(t, "daemonset", ds.Kinds[serveKey],
		"the kind is per container, not per dataset")
}

func TestDailyGPUDigests_KindTieIsOrderIndependent(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	key := gpu.GPUContainerKey{Namespace: "ml", Workload: "train", ContainerName: "worker"}

	// Two kinds on the same day: the pick must not depend on row order, so the
	// smaller kind wins in both orders.
	orders := [][]Row{
		{gpuKindRow(day, "train", "zeta"), gpuKindRow(day, "train", "alpha")},
		{gpuKindRow(day, "train", "alpha"), gpuKindRow(day, "train", "zeta")},
	}
	for _, rows := range orders {
		ds := DailyGPUDigests(rows)
		assert.Equal(t, "alpha", ds.Kinds[key], "a same-day tie resolves to the smaller kind")
	}
}
