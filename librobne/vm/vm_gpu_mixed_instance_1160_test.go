package vm

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1160. `analyzeVMGPU` picks the *worst* device and lets that device's action
// decide `RequireGPUInstance`. With one idle and one active device the worst
// device is the idle one, so `remove_gpu` turned the flag off while
// `GPUCount` (rewritten to `ActiveGPUCount`) said one GPU is still needed. The
// resize then matched a CPU-only instance: applying the recommendation removes
// the GPU the workload is still using.
//
// The invariant, stated once and asserted below for every device mix:
//
//	GPUs the recommendation keeps == GPUs the recommended instance carries
//
// "Keeps" is `active` for this fixture: `well_utilized` devices are retained,
// `idle` devices are not. Both the MatchInstanceType branch and the equal-size
// shortcut must satisfy it; the shortcut is not exempt (V21-LEG1-S21-02,
// V21-LEG5-ENGINE-02-S21).

// vm1160Shape is one VM: `idle` idle GPUs, `active` well-utilized GPUs, and the
// request/P95 pair that decides current vs recommended size.
type vm1160Shape struct {
	idle, active  int
	cpuRequestMC  int64
	memRequestKiB int64
	cpuP95MC      int64
	memP95KiB     int64
}

func vm1160Digests(base time.Time, s vm1160Shape) []Digest {
	return vmDigestDays(base, 3, func(d *Digest) {
		d.CPURequestMC = s.cpuRequestMC
		d.CPULimitMC = s.cpuRequestMC // current vCPU == request, not the fixture default
		d.CPUUsageP95MC = s.cpuP95MC
		d.MemRequestKiB = s.memRequestKiB
		d.MemUsageP95KiB = s.memP95KiB

		if s.idle+s.active == 0 {
			d.HasGPU = false
			d.GPUCount = 0
			return
		}
		d.HasGPU = true
		d.GPUCount = int32(s.idle + s.active) //nolint:gosec // G115: fixture sizes
		d.GPUModel = "NVIDIA A100-SXM4-80GB"
		for i := 0; i < s.idle; i++ {
			d.Devices = append(d.Devices, GPUDeviceDigest{
				UUID: fmt.Sprintf("idle-%d", i), Model: "NVIDIA A100-SXM4-80GB",
				SMActiveAvgBP: 100, TensorAvgBP: 50, UtilAvgBP: 200,
			})
		}
		for i := 0; i < s.active; i++ {
			d.Devices = append(d.Devices, GPUDeviceDigest{
				UUID: fmt.Sprintf("active-%d", i), Model: "NVIDIA A100-SXM4-80GB",
				SMActiveAvgBP: 5000, TensorAvgBP: 4000, UtilAvgBP: 6000,
			})
		}
	})
}

// vm1160ResizeShape asks for a smaller instance than the current one (8 vCPU,
// 32 GiB requested; ~2 vCPU, ~5 GiB recommended), so the recommendation goes
// through MatchInstanceType rather than the equal-size shortcut.
var vm1160ResizeShape = vm1160Shape{
	cpuRequestMC:  8000,
	memRequestKiB: 32 * 1024 * 1024,
	cpuP95MC:      1000,
	memP95KiB:     4 * 1024 * 1024,
}

// vm1160EqualShape is right-sized at 4 vCPU / 16 GiB, which is where the
// equal-size shortcut lives: 3300MC * 1.15 => 4 vCPU, 13 GiB * 1.20 => 16 GiB.
var vm1160EqualShape = vm1160Shape{
	cpuRequestMC:  4000,
	memRequestKiB: 16 * 1024 * 1024,
	cpuP95MC:      3300,
	memP95KiB:     13 * 1024 * 1024,
}

// vm1160GPUOnlyTypes is a cluster catalog whose only exact 4 vCPU / 16 GiB
// match is a GPU type: the current instance can then be recognized *only* from
// the GPU catalog, which is the V21-LEG1-S21-02 shape.
var vm1160GPUOnlyTypes = []InstanceType{
	{Name: "custom.gpu.4x16", Series: vmSeriesGPU, VCPU: 4, MemoryGiB: 16, GPUs: 1, GPUMemoryGiB: 16, Selectable: true},
}

// The headline defect: one idle GPU and one active GPU. Dropping the idle card
// is right; dropping every card is not.
func TestRecommendVM_MixedIdleActiveGPU_KeepsOneGPUInstance(t *testing.T) {
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	shape := vm1160ResizeShape
	shape.idle, shape.active = 1, 1
	digests := vm1160Digests(base, shape)

	rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost,
		nil, nil, nil, nil, vmAsOf(digests))
	require.NoError(t, err)
	require.NotNil(t, rec)

	require.Equal(t, vmGPUActionRemoveGPU, rec.RecommendedGPUAction,
		"fixture must still tell the user to drop the idle card")
	require.Equal(t, int32(1), rec.GPUCount,
		"the recommendation object reports one GPU retained (active count)")
	notifs := vmUnmarshalNotifications(t, rec.Notifications)
	require.NotNil(t, vmHasNotificationCode(notifs, NotifVMGPUMixedIdle),
		"the fix must not suppress the mixed-idle advice")

	require.NotNil(t, rec.RecommendedInstanceType,
		"a mixed idle+active GPU VM must still name a resize target")
	inst := LookupInstanceTypeByName(*rec.RecommendedInstanceType, nil)
	require.NotNil(t, inst, "the recommended name must be a catalog entry")
	assert.Equal(t, int32(1), inst.GPUs,
		"RequireGPUInstance must consult activeCount: remove_gpu speaks for the idle "+
			"device, not for every device — this VM keeps one GPU")
}

// Every device mix, through both branches. The assertion is the invariant in
// the file comment, so a fix that special-cases one mix cannot satisfy it.
func TestRecommendVM_GPUMix_InstanceInvariant(t *testing.T) {
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)

	mixes := []struct{ idle, active int }{
		{0, 0}, // no GPU at all
		{1, 0}, // all idle (the #1076 case)
		{0, 1}, // all active
		{1, 1}, // the #1160 headline mix
		{2, 0}, // more than one idle
		{2, 1}, // two idle, one active
		{0, 2}, // more than one active
	}
	branches := []struct {
		name         string
		shape        vm1160Shape
		clusterTypes []InstanceType
	}{
		{"resize", vm1160ResizeShape, nil},
		{"equal", vm1160EqualShape, vm1160GPUOnlyTypes},
	}

	for _, m := range mixes {
		for _, b := range branches {
			name := fmt.Sprintf("idle%d_active%d_%s", m.idle, m.active, b.name)
			t.Run(name, func(t *testing.T) {
				shape := b.shape
				shape.idle, shape.active = m.idle, m.active
				digests := vm1160Digests(base, shape)

				rec, err := RecommendVM(digests, DefaultVMRecConfig(), vmTestTerm(), vmEngineCost,
					b.clusterTypes, nil, nil, nil, vmAsOf(digests))
				require.NoError(t, err)
				require.NotNil(t, rec)

				// The wording the object uses for what it keeps: any idle device is
				// dropped, every well-utilized device is retained.
				wantKeep := int32(m.active) //nolint:gosec // G115: fixture sizes
				if m.idle > 0 {
					assert.Equal(t, vmGPUActionRemoveGPU, rec.RecommendedGPUAction,
						"an idle device is the worst device here: the action drops it")
				} else if m.active > 0 {
					assert.NotEqual(t, vmGPUActionRemoveGPU, rec.RecommendedGPUAction,
						"no idle device: nothing is removed")
				}
				if m.active > 0 {
					assert.Equal(t, wantKeep, rec.GPUCount,
						"gpu_count and the retained GPU count must agree (V21-LEG1-S21-01)")
				}

				require.NotNil(t, rec.RecommendedInstanceType,
					"every case here names a %s target", b.name)
				inst := LookupInstanceTypeByName(*rec.RecommendedInstanceType, b.clusterTypes)
				require.NotNil(t, inst, "the recommended name must resolve in the catalog")

				// A VM with no GPU data carries no verdict: there is nothing for the
				// type to contradict, so the size-only shortcut keeps the current
				// type (unchanged behavior) and the invariant does not apply.
				if m.idle+m.active > 0 {
					assert.Equal(t, wantKeep, inst.GPUs,
						"the target instance must carry exactly the GPUs the recommendation "+
							"keeps (action=%q, gpu_count=%d, active=%d)",
						rec.RecommendedGPUAction, rec.GPUCount, m.active)
				}
			})
		}
	}
}
