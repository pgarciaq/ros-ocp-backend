package container

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/librobne/types"
)

func TestComputeReplicaConfidence_DeploymentAlwaysHigh(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "deployment",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 50,
	}

	assert.Equal(t, "high", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_StatefulSetLowSpread(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 90, // spread = (100-90)/100 = 0.10 < 0.25 → high
	}

	assert.Equal(t, "high", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_StatefulSetMediumSpread(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 70, // spread = 0.30, 0.25 ≤ 0.30 < 0.40 → medium
	}

	assert.Equal(t, "medium", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_StatefulSetHighSpread(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 50, // spread = 0.50 ≥ 0.40 → low
	}

	assert.Equal(t, "low", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_StatefulSetUnstablePodCount(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  2,
		PodCountMax:  5, // unstable
	}
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 90,
	}

	assert.Equal(t, "medium", computeReplicaConfidence(&rec, digest))
}

// --- Phase 2: CV-based confidence tests ---

func TestComputeReplicaConfidence_Phase2_HighCV(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	cv := int64(4000) // > 3000 → low
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 90,
		CPUUsageCVBP:  &cv,
	}

	assert.Equal(t, "low", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_Phase2_MediumCV(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	cv := int64(2000) // 1500 ≤ 2000 < 3000 → medium
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 90,
		CPUUsageCVBP:  &cv,
	}

	assert.Equal(t, "medium", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_Phase2_LowCV(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	cv := int64(800) // < 1500 → high
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 90,
		CPUUsageCVBP:  &cv,
	}

	assert.Equal(t, "high", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_Phase2_Fallback(t *testing.T) {
	// CPUUsageCVBP = nil → uses Phase 1 P50/P95 heuristic
	rec := types.ContainerRec{
		WorkloadType: "statefulset",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 90, // spread = 0.10 < 0.25 → high (Phase 1)
		CPUUsageCVBP:  nil,
	}

	assert.Equal(t, "high", computeReplicaConfidence(&rec, digest))
}

func TestComputeReplicaConfidence_Phase2_DeploymentIgnoresCV(t *testing.T) {
	rec := types.ContainerRec{
		WorkloadType: "deployment",
		PodCountMin:  3,
		PodCountMax:  3,
	}
	cv := int64(9000) // very high CV, but Deployment → still "high"
	digest := types.DigestRow{
		CPUUsageP95MC: 100,
		CPUUsageP50MC: 50,
		CPUUsageCVBP:  &cv,
	}

	assert.Equal(t, "high", computeReplicaConfidence(&rec, digest))
}

// TestComputeRecommendedReplicas_OutOfRangeTargetFallsBackToDefault pins
// #1016: a target utilization outside [Min, Max] (0 is what an omitted YAML
// field produces) must not reach the division as a zero denominator. The
// library falls back to the documented default, the same 70 the product
// config validation uses for an out-of-range ROS_REPLICA_TARGET_UTILIZATION_PCT.
func TestComputeRecommendedReplicas_OutOfRangeTargetFallsBackToDefault(t *testing.T) {
	cases := []struct {
		name string
		pct  int
	}{
		{"zero", 0},
		{"negative", -5},
		{"below min", 5},
		{"above max", 96},
		{"way above max", 100},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := types.ContainerRec{
				WorkloadType:     "deployment",
				PodCountAvg:      2,
				RecCPURequestMC:  100,
				RecMemRequestKiB: 1024,
			}
			digest := types.DigestRow{CPUUsageP95MC: 150, MemUsageP95KiB: 1024}

			require.NotPanics(t, func() { ComputeRecommendedReplicas(&rec, tc.pct, digest) })
			assert.Equal(t, int64(5), rec.RecommendedReplicas,
				"the default 70%% target yields 5 replicas; the raw value would yield a different count")
		})
	}
}
