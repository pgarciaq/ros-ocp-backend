package testutil

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/fixedpoint"
)

func sevenDaysAgo() time.Time {
	return time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -7)
}

// Deterministic test constants used across all test suites.
const (
	TestOrgID        = "org7654321"
	TestClusterUUID  = "11111111-1111-1111-1111-111111111111"
	TestProviderUUID = "22222222-2222-2222-2222-222222222222"
	TestNamespace    = "test-ns"
	TestWorkload     = "test-deploy"
	TestWorkloadType = "deployment"
	TestContainer    = "main"
)

// BaseDate is a fixed reference point for reproducible test data.
// Set to 7 days ago so that a 7-day digest series ending at BaseDate+6
// (i.e. yesterday) is always within the 3-day staleness window, preventing
// integration tests from producing stale recommendations that the GORM
// query filters out.
var BaseDate = sevenDaysAgo()

// RecentStart returns a start date 7 days ago (UTC, day-truncated). Use this
// instead of BaseDate when seeding data for API integration tests that filter
// on stale=false (staleness threshold is 3 days from the latest digest).
func RecentStart() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -7)
}

// ContainerDigestRow holds the fields for a single daily_container_digests row.
type ContainerDigestRow struct {
	BucketDate       time.Time
	OrgID            string
	ClusterUUID      string
	Namespace        string
	Workload         string
	WorkloadType     string
	ContainerName    string
	CPURequestP50MC  int64
	CPURequestP95MC  int64
	CPUUsageP50MC    int64
	CPUUsageP60MC    int64
	CPUUsageP95MC    int64
	CPUUsageP98MC    int64
	CPUUsageP99MC    int64
	CPUUsageMaxMC    int64
	CPUThrottleP95MC int64
	CPUThrottleMaxMC int64
	MemRequestP50KiB int64
	MemRequestP60KiB int64
	MemRequestP95KiB int64
	MemRequestP98KiB int64
	MemRequestP99KiB int64
	MemUsageP50KiB   int64
	MemUsageP60KiB   int64
	MemUsageP95KiB   int64
	MemUsageP98KiB   int64
	MemUsageP99KiB   int64
	MemUsageMaxKiB   int64
	MemRSSP95KiB     int64
	MemRSSMaxKiB     int64
	OOMCountSum      int64
	RestartCountSum  int64
	CPUUsageMeanMC   int64
	MemUsageMeanKiB  int64
	SampleCount      int64
	CPUUsageCVBP     *int64
	ScheduleType     string // digest_schedule_type; defaults to all_hours
}

func cpuUsageP60(row ContainerDigestRow) int64 {
	if row.CPUUsageP60MC > 0 {
		return row.CPUUsageP60MC
	}
	return row.CPUUsageP95MC
}

// EnsureMonthlyPartition creates a RANGE partition for bucket_date/interval_start parents.
func EnsureMonthlyPartition(t *testing.T, pool *pgxpool.Pool, parentTable string, bucketDate time.Time) {
	t.Helper()
	ctx := context.Background()
	monthStart := time.Date(bucketDate.Year(), bucketDate.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthEnd := monthStart.AddDate(0, 1, 0)
	partName := parentTable + "_" + monthStart.Format("200601")
	_, err := pool.Exec(ctx,
		"CREATE TABLE IF NOT EXISTS "+partName+
			" PARTITION OF "+parentTable+
			" FOR VALUES FROM ('"+monthStart.Format("2006-01-02")+
			"') TO ('"+monthEnd.Format("2006-01-02")+"')",
	)
	if err != nil {
		t.Fatalf("ensureMonthlyPartition %s: %v", partName, err)
	}
}

// SeedContainerDigest inserts a single row into daily_container_digests.
func SeedContainerDigest(t *testing.T, pool *pgxpool.Pool, row ContainerDigestRow) {
	t.Helper()
	EnsureMonthlyPartition(t, pool, "daily_container_digests", row.BucketDate)
	scheduleType := row.ScheduleType
	if scheduleType == "" {
		scheduleType = "all_hours"
	}
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_container_digests (
			bucket_date, org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			schedule_type,
			cpu_request_p50_mc, cpu_request_p95_mc,
			cpu_usage_p50_mc, cpu_usage_p60_mc, cpu_usage_p95_mc, cpu_usage_p98_mc, cpu_usage_p99_mc, cpu_usage_max_mc,
			cpu_throttle_p95_mc, cpu_throttle_max_mc,
			memory_request_p50_kib, memory_request_p60_kib, memory_request_p95_kib, memory_request_p98_kib, memory_request_p99_kib,
			memory_usage_p50_kib, memory_usage_p60_kib, memory_usage_p95_kib, memory_usage_p98_kib, memory_usage_p99_kib, memory_usage_max_kib,
			memory_rss_p95_kib, memory_rss_max_kib,
			oom_count_sum, cpu_usage_mean_mc, memory_usage_mean_kib, sample_count,
			cpu_usage_cv_bp, restart_count_sum
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8::digest_schedule_type,
			$9, $10,
			$11, $12, $13, $14, $15, $16,
			$17, $18,
			$19, $20, $21, $22, $23,
			$24, $25, $26, $27, $28, $29,
			$30, $31,
			$32, $33, $34, $35,
			$36, $37
		)
		ON CONFLICT (org_id, cluster_uuid, namespace, workload, workload_type, container_name, bucket_date, schedule_type)
		DO UPDATE SET
			cpu_usage_p50_mc = EXCLUDED.cpu_usage_p50_mc,
			cpu_usage_p95_mc = EXCLUDED.cpu_usage_p95_mc,
			cpu_usage_max_mc = EXCLUDED.cpu_usage_max_mc,
			memory_usage_p50_kib = EXCLUDED.memory_usage_p50_kib,
			memory_usage_p60_kib = EXCLUDED.memory_usage_p60_kib,
			memory_usage_p95_kib = EXCLUDED.memory_usage_p95_kib,
			memory_usage_max_kib = EXCLUDED.memory_usage_max_kib,
			sample_count = EXCLUDED.sample_count,
			cpu_usage_cv_bp = EXCLUDED.cpu_usage_cv_bp`,
		row.BucketDate, row.OrgID, row.ClusterUUID, row.Namespace, row.Workload, row.WorkloadType, row.ContainerName,
		scheduleType,
		row.CPURequestP50MC, row.CPURequestP95MC,
		row.CPUUsageP50MC, cpuUsageP60(row), row.CPUUsageP95MC, row.CPUUsageP98MC, row.CPUUsageP99MC, row.CPUUsageMaxMC,
		row.CPUThrottleP95MC, row.CPUThrottleMaxMC,
		row.MemRequestP50KiB, row.MemRequestP60KiB, row.MemRequestP95KiB, row.MemRequestP98KiB, row.MemRequestP99KiB,
		row.MemUsageP50KiB, row.MemUsageP60KiB, row.MemUsageP95KiB, row.MemUsageP98KiB, row.MemUsageP99KiB, row.MemUsageMaxKiB,
		row.MemRSSP95KiB, row.MemRSSMaxKiB,
		row.OOMCountSum, row.CPUUsageMeanMC, row.MemUsageMeanKiB, row.SampleCount,
		row.CPUUsageCVBP, row.RestartCountSum,
	)
	if err != nil {
		t.Fatalf("SeedContainerDigest: %v", err)
	}
}

// SeedDigestSeries inserts N daily digest rows starting from BaseDate.
// For API integration tests that filter on stale=false, use SeedDigestSeriesFrom
// with RecentStart() instead.
func SeedDigestSeries(t *testing.T, pool *pgxpool.Pool, days int, baseCPU, cpuStep, baseMem, memStep int64) {
	t.Helper()
	for i := 0; i < days; i++ {
		cpuVal := baseCPU + int64(i)*cpuStep
		memVal := baseMem + int64(i)*memStep
		SeedContainerDigest(t, pool, ContainerDigestRow{
			BucketDate:       BaseDate.AddDate(0, 0, i),
			OrgID:            TestOrgID,
			ClusterUUID:      TestClusterUUID,
			Namespace:        TestNamespace,
			Workload:         TestWorkload,
			WorkloadType:     TestWorkloadType,
			ContainerName:    TestContainer,
			CPURequestP50MC:  cpuVal - 20,
			CPURequestP95MC:  cpuVal + 10,
			CPUUsageP50MC:    cpuVal - 10,
			CPUUsageP95MC:    cpuVal,
			CPUUsageP98MC:    cpuVal + 5,
			CPUUsageP99MC:    cpuVal + 8,
			CPUUsageMaxMC:    cpuVal + 15,
			CPUThrottleP95MC: 5,
			CPUThrottleMaxMC: 10,
			MemRequestP50KiB: memVal - 1024,
			MemRequestP60KiB: memVal - 512,
			MemRequestP95KiB: memVal + 512,
			MemRequestP98KiB: memVal + 768,
			MemRequestP99KiB: memVal + 900,
			MemUsageP50KiB:   memVal - 512,
			MemUsageP60KiB:   memVal,
			MemUsageP95KiB:   memVal + 512,
			MemUsageP98KiB:   memVal + 768,
			MemUsageP99KiB:   memVal + 900,
			MemUsageMaxKiB:   memVal + 1024,
			MemRSSP95KiB:     memVal - 256,
			MemRSSMaxKiB:     memVal + 512,
			OOMCountSum:      0,
			CPUUsageMeanMC:   cpuVal - 5,
			MemUsageMeanKiB:  memVal - 256,
			SampleCount:      96,
		})
	}
}

// SeedNamespaceDigestSeries inserts N daily namespace digest rows starting
// from BaseDate for the given namespace.
func SeedNamespaceDigestSeries(t *testing.T, pool *pgxpool.Pool, namespace string, days int, baseCPU, cpuStep, baseMem, memStep int64) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < days; i++ {
		bucketDate := BaseDate.AddDate(0, 0, i)
		EnsureMonthlyPartition(t, pool, "daily_namespace_digests", bucketDate)
		cpuVal := baseCPU + int64(i)*cpuStep
		memVal := baseMem + int64(i)*memStep
		_, err := pool.Exec(ctx, `
			INSERT INTO daily_namespace_digests (
				bucket_date, org_id, cluster_uuid, namespace,
				cpu_request_p50_mc, cpu_request_p95_mc,
				cpu_usage_p50_mc, cpu_usage_p95_mc, cpu_usage_max_mc,
				memory_request_p50_kib, memory_request_p95_kib,
				memory_usage_p50_kib, memory_usage_p95_kib, memory_usage_max_kib,
				cpu_usage_mean_mc, memory_usage_mean_kib, sample_count
			) VALUES (
				$1, $2, $3, $4,
				$5, $6, $7, $8, $9,
				$10, $11, $12, $13, $14,
				$15, $16, $17
			)
			ON CONFLICT (org_id, cluster_uuid, namespace, bucket_date, schedule_type)
			DO UPDATE SET cpu_usage_p50_mc = EXCLUDED.cpu_usage_p50_mc`,
			bucketDate, TestOrgID, TestClusterUUID, namespace,
			cpuVal-20, cpuVal+10,
			cpuVal-10, cpuVal, cpuVal+15,
			memVal-1024, memVal+512,
			memVal-512, memVal, memVal+1024,
			cpuVal-5, memVal-256, int64(96),
		)
		if err != nil {
			t.Fatalf("SeedNamespaceDigestSeries: %v", err)
		}
	}
}

// SeedNamespaceDigestSeriesFull inserts N daily namespace digest rows including
// all P60/P98/P99 percentile columns. Use for tests that exercise exact
// percentile selection (SelectMemUsagePercentile, SelectCPUUsagePercentile).
func SeedNamespaceDigestSeriesFull(t *testing.T, pool *pgxpool.Pool, namespace string, days int, baseCPU, cpuStep, baseMem, memStep int64) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < days; i++ {
		bucketDate := BaseDate.AddDate(0, 0, i)
		EnsureMonthlyPartition(t, pool, "daily_namespace_digests", bucketDate)
		cpuVal := baseCPU + int64(i)*cpuStep
		memVal := baseMem + int64(i)*memStep
		_, err := pool.Exec(ctx, `
			INSERT INTO daily_namespace_digests (
				bucket_date, org_id, cluster_uuid, namespace,
				cpu_request_p50_mc, cpu_request_p60_mc, cpu_request_p95_mc, cpu_request_p99_mc,
				cpu_usage_p50_mc, cpu_usage_p60_mc, cpu_usage_p95_mc, cpu_usage_p98_mc, cpu_usage_p99_mc, cpu_usage_max_mc,
				memory_request_p50_kib, memory_request_p60_kib, memory_request_p95_kib,
				memory_usage_p50_kib, memory_usage_p60_kib, memory_usage_p95_kib, memory_usage_p98_kib, memory_usage_p99_kib, memory_usage_max_kib,
				cpu_usage_mean_mc, memory_usage_mean_kib, sample_count
			) VALUES (
				$1, $2, $3, $4,
				$5, $6, $7, $8,
				$9, $10, $11, $12, $13, $14,
				$15, $16, $17,
				$18, $19, $20, $21, $22, $23,
				$24, $25, $26
			)
			ON CONFLICT (org_id, cluster_uuid, namespace, bucket_date, schedule_type)
			DO UPDATE SET cpu_usage_p50_mc = EXCLUDED.cpu_usage_p50_mc`,
			bucketDate, TestOrgID, TestClusterUUID, namespace,
			cpuVal-20, cpuVal-10, cpuVal+10, cpuVal+20,
			cpuVal-10, cpuVal, cpuVal+10, cpuVal+15, cpuVal+18, cpuVal+25,
			memVal-1024, memVal-512, memVal+512,
			memVal-512, memVal, memVal+512, memVal+768, memVal+900, memVal+1024,
			cpuVal-5, memVal-256, int64(96),
		)
		if err != nil {
			t.Fatalf("SeedNamespaceDigestSeriesFull: %v", err)
		}
	}
}

// gpuDigestMiB rounds frame-buffer sizes to integer MiB for gpu_container_digests.
func gpuDigestMiB(v float64) int32 {
	return int32(math.Round(v))
}

// gpuDigestBasisPoints converts 0.0-1.0 utilization fractions to basis points (0-10000).
func gpuDigestBasisPoints(v float64) int32 {
	return fixedpoint.FloatToBasisPoints(v)
}

// GPUDigestRow holds the fields for a single gpu_container_digests row.
// Utilization metrics (tensor/DRAM/SM) are 0.0-1.0 fractions; SeedGPUDigest stores them as basis points.
type GPUDigestRow struct {
	IntervalStart       time.Time
	OrgID               string
	ClusterUUID         string
	Namespace           string
	Workload            string
	WorkloadType        string
	ContainerName       string
	GPUModelName        string
	GPUProfileName      string
	NodeName            string
	FBUsageMinMiB       float64
	FBUsageMaxMiB       float64
	FBUsageAvgMiB       float64
	TensorPipeActiveMin float64
	TensorPipeActiveMax float64
	TensorPipeActiveAvg float64
	DRAMActiveMin       float64
	DRAMActiveMax       float64
	DRAMActiveAvg       float64
	SMActiveMin         float64
	SMActiveMax         float64
	SMActiveAvg         float64
	ScheduleType        string
}

// SeedGPUDigest inserts a single row into gpu_container_digests.
// OrgID is required (gpu_container_digests.org_id is NOT NULL after #512 PR-2).
// Unique key includes org_id (#512 PR-3).
func SeedGPUDigest(t *testing.T, pool *pgxpool.Pool, row GPUDigestRow) {
	t.Helper()
	ctx := context.Background()
	monthStart := time.Date(row.IntervalStart.Year(), row.IntervalStart.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthEnd := monthStart.AddDate(0, 1, 0)
	partName := "gpu_container_digests_" + monthStart.Format("200601")
	_, _ = pool.Exec(ctx, "CREATE TABLE IF NOT EXISTS "+partName+
		" PARTITION OF gpu_container_digests FOR VALUES FROM ('"+monthStart.Format("2006-01-02")+
		"') TO ('"+monthEnd.Format("2006-01-02")+"')")

	st := row.ScheduleType
	if st == "" {
		st = "all_hours"
	}
	if row.OrgID == "" {
		t.Fatalf("SeedGPUDigest: OrgID is required")
	}

	_, err := pool.Exec(ctx, `
		INSERT INTO gpu_container_digests (
			interval_start, org_id, cluster_uuid, namespace, workload, workload_type, container_name,
			gpu_model_name, gpu_profile_name, node_name,
			fb_usage_min_mib, fb_usage_max_mib, fb_usage_avg_mib,
			tensor_pipe_active_min, tensor_pipe_active_max, tensor_pipe_active_avg,
			dram_active_min, dram_active_max, dram_active_avg,
			sm_active_min, sm_active_max, sm_active_avg,
			schedule_type
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
		ON CONFLICT (org_id, cluster_uuid, namespace, workload, container_name, gpu_model_name, interval_start, schedule_type)
		DO UPDATE SET
			node_name = EXCLUDED.node_name`,
		row.IntervalStart, row.OrgID, row.ClusterUUID, row.Namespace, row.Workload, row.WorkloadType, row.ContainerName,
		row.GPUModelName, row.GPUProfileName, row.NodeName,
		gpuDigestMiB(row.FBUsageMinMiB), gpuDigestMiB(row.FBUsageMaxMiB), gpuDigestMiB(row.FBUsageAvgMiB),
		gpuDigestBasisPoints(row.TensorPipeActiveMin), gpuDigestBasisPoints(row.TensorPipeActiveMax), gpuDigestBasisPoints(row.TensorPipeActiveAvg),
		gpuDigestBasisPoints(row.DRAMActiveMin), gpuDigestBasisPoints(row.DRAMActiveMax), gpuDigestBasisPoints(row.DRAMActiveAvg),
		gpuDigestBasisPoints(row.SMActiveMin), gpuDigestBasisPoints(row.SMActiveMax), gpuDigestBasisPoints(row.SMActiveAvg),
		st,
	)
	if err != nil {
		t.Fatalf("SeedGPUDigest: %v", err)
	}
}

// SeedGPURecommendationSet inserts a minimal recommendation_sets row for GPU pipeline tests.
func SeedGPURecommendationSet(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace, workload, container, term string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO recommendation_sets (
			org_id, cluster_uuid, namespace, workload, workload_type,
			container_name, term, engine, stale, updated_at
		) VALUES ($1, $2, $3, $4, 'deployment', $5, $6, 'cost', false, now())
		ON CONFLICT (org_id, cluster_uuid, namespace, workload, workload_type, container_name, term, engine) DO NOTHING`,
		orgID, clusterUUID, namespace, workload, container, term,
	)
	if err != nil {
		t.Fatalf("SeedGPURecommendationSet: %v", err)
	}
}

// SeedOrgContainerKey inserts a row into org_container_keys for list API pagination.
func SeedOrgContainerKey(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID, namespace, workload, workloadType, container string) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO org_container_keys (org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
		VALUES ($1, $2, $3, $4, $5, $6, '{}'::jsonb)
		ON CONFLICT (org_id, namespace, workload, container_name)
		DO UPDATE SET cluster_uuid = EXCLUDED.cluster_uuid, workload_type = EXCLUDED.workload_type`,
		orgID, clusterUUID, namespace, workload, workloadType, container,
	)
	if err != nil {
		t.Fatalf("SeedOrgContainerKey: %v", err)
	}
}

// NamespaceQuotaDigestRow holds the fields for a single daily_namespace_quota_digests row.
// UsedSemantics/UsedInputMask are honored only by the presence-v1 fixture;
// SeedNamespaceQuotaDigest always pins legacy marker/mask 0.
type NamespaceQuotaDigestRow struct {
	ReportDate         time.Time
	OrgID              string
	ClusterUUID        string
	Namespace          string
	QuotaName          string
	CPURequestHard     *int64
	CPURequestUsed     *int64
	CPULimitHard       *int64
	CPULimitUsed       *int64
	MemoryRequestHard  *int64
	MemoryRequestUsed  *int64
	MemoryLimitHard    *int64
	MemoryLimitUsed    *int64
	StorageRequestHard *int64
	StorageRequestUsed *int64
	PodsHard           *int64
	PodsUsed           *int64
	ObjectCountHard    *int64
	ObjectCountUsed    *int64
	UsedSemantics      int16
	UsedInputMask      int16
}

// SeedNamespaceQuotaDigest inserts a legacy (marker 0, mask 0) row into
// daily_namespace_quota_digests. It intentionally ignores UsedSemantics and
// UsedInputMask so an ordinary test cannot accidentally mint presence-v1
// state; use SeedNamespaceQuotaDigestPresenceV1 for that.
func SeedNamespaceQuotaDigest(t *testing.T, pool *pgxpool.Pool, row NamespaceQuotaDigestRow) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		INSERT INTO daily_namespace_quota_digests (
			org_id, cluster_uuid, namespace, quota_name, report_date,
			cpu_request_hard, cpu_request_used,
			cpu_limit_hard, cpu_limit_used,
			memory_request_hard, memory_request_used,
			memory_limit_hard, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18, $19, 0, 0
		)
		ON CONFLICT (org_id, cluster_uuid, namespace, quota_name, report_date)
		DO UPDATE SET
			cpu_request_hard = EXCLUDED.cpu_request_hard,
			cpu_request_used = EXCLUDED.cpu_request_used,
			cpu_limit_hard = EXCLUDED.cpu_limit_hard,
			cpu_limit_used = EXCLUDED.cpu_limit_used,
			memory_request_hard = EXCLUDED.memory_request_hard,
			memory_request_used = EXCLUDED.memory_request_used,
			memory_limit_hard = EXCLUDED.memory_limit_hard,
			memory_limit_used = EXCLUDED.memory_limit_used,
			storage_request_hard = EXCLUDED.storage_request_hard,
			storage_request_used = EXCLUDED.storage_request_used,
			pods_hard = EXCLUDED.pods_hard,
			pods_used = EXCLUDED.pods_used,
			object_count_hard = EXCLUDED.object_count_hard,
			object_count_used = EXCLUDED.object_count_used,
			used_semantics = 0,
			used_input_mask = 0`,
		row.OrgID, row.ClusterUUID, row.Namespace, row.QuotaName, row.ReportDate,
		row.CPURequestHard, row.CPURequestUsed,
		row.CPULimitHard, row.CPULimitUsed,
		row.MemoryRequestHard, row.MemoryRequestUsed,
		row.MemoryLimitHard, row.MemoryLimitUsed,
		row.StorageRequestHard, row.StorageRequestUsed,
		row.PodsHard, row.PodsUsed,
		row.ObjectCountHard, row.ObjectCountUsed,
	)
	if err != nil {
		t.Fatalf("SeedNamespaceQuotaDigest: %v", err)
	}
}

// SeedDigestSeriesFrom is like SeedDigestSeries but starts from the given date
// instead of BaseDate. Use with RecentStart() for API integration tests.
func SeedDigestSeriesFrom(t *testing.T, pool *pgxpool.Pool, start time.Time, days int, baseCPU, cpuStep, baseMem, memStep int64) {
	t.Helper()
	SeedDigestSeriesForContainer(t, pool, start, days, TestContainer, baseCPU, cpuStep, baseMem, memStep)
}

// SeedDigestSeriesForContainer is SeedDigestSeriesFrom for an explicit container
// name, so a fixture can hold a second container with the same realistic
// distributions (e.g. one without GPU digests).
func SeedDigestSeriesForContainer(t *testing.T, pool *pgxpool.Pool, start time.Time, days int, containerName string, baseCPU, cpuStep, baseMem, memStep int64) {
	t.Helper()
	for i := 0; i < days; i++ {
		cpuVal := baseCPU + int64(i)*cpuStep
		memVal := baseMem + int64(i)*memStep
		SeedContainerDigest(t, pool, ContainerDigestRow{
			BucketDate:       start.AddDate(0, 0, i),
			OrgID:            TestOrgID,
			ClusterUUID:      TestClusterUUID,
			Namespace:        TestNamespace,
			Workload:         TestWorkload,
			WorkloadType:     TestWorkloadType,
			ContainerName:    containerName,
			CPURequestP50MC:  cpuVal - 20,
			CPURequestP95MC:  cpuVal + 10,
			CPUUsageP50MC:    cpuVal - 10,
			CPUUsageP95MC:    cpuVal,
			CPUUsageP98MC:    cpuVal + 5,
			CPUUsageP99MC:    cpuVal + 8,
			CPUUsageMaxMC:    cpuVal + 15,
			CPUThrottleP95MC: 5,
			CPUThrottleMaxMC: 10,
			MemRequestP50KiB: memVal - 1024,
			MemRequestP60KiB: memVal - 512,
			MemRequestP95KiB: memVal + 512,
			MemRequestP98KiB: memVal + 768,
			MemRequestP99KiB: memVal + 900,
			MemUsageP50KiB:   memVal - 512,
			MemUsageP60KiB:   memVal,
			MemUsageP95KiB:   memVal + 512,
			MemUsageP98KiB:   memVal + 768,
			MemUsageP99KiB:   memVal + 900,
			MemUsageMaxKiB:   memVal + 1024,
			MemRSSP95KiB:     memVal - 256,
			MemRSSMaxKiB:     memVal + 512,
			OOMCountSum:      0,
			CPUUsageMeanMC:   cpuVal - 5,
			MemUsageMeanKiB:  memVal - 256,
			SampleCount:      96,
		})
	}
}

// RejectTableWritesFor makes every write to table for one cluster fail with a
// CHECK violation, dropped again at the end of the test. It injects an
// auxiliary-domain write failure without touching the domain it must not
// affect (#1009): the production write path runs unchanged, only the target
// table rejects this cluster's rows, and the cluster scope keeps other rows in
// the shared test database valid. table is a test-supplied literal identifier,
// never tenant input.
func RejectTableWritesFor(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table, clusterUUID string) {
	t.Helper()
	constraint := "ck_reject_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	_, err := pool.Exec(ctx, fmt.Sprintf(
		`ALTER TABLE %s ADD CONSTRAINT %s CHECK (cluster_uuid <> '%s'::uuid)`,
		table, constraint, clusterUUID))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(),
			fmt.Sprintf(`ALTER TABLE %s DROP CONSTRAINT IF EXISTS %s`, table, constraint))
	})
}

// RejectTableDeletesFor makes every DELETE of one cluster's rows from table
// fail, dropped again at the end of the test. A CHECK constraint cannot reject
// a DELETE, so this is a row-scoped BEFORE DELETE trigger. It exists to prove
// the #1171 cleanup paths: a best-effort prune or a staged-run delete that
// fails must not be silent, and must not be mistaken for a digest failure.
// table is a test-supplied literal identifier, never tenant input.
func RejectTableDeletesFor(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table, clusterUUID string) {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	fn := "fn_reject_delete_" + suffix
	trigger := "tr_reject_delete_" + suffix
	_, err := pool.Exec(ctx, fmt.Sprintf(`
		CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			IF OLD.cluster_uuid = '%s'::uuid THEN
				RAISE EXCEPTION 'delete rejected for cluster %s (test injection)';
			END IF;
			RETURN OLD;
		END
		$fn$`, fn, clusterUUID, clusterUUID))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, fmt.Sprintf(
		`CREATE TRIGGER %s BEFORE DELETE ON %s FOR EACH ROW EXECUTE FUNCTION %s()`,
		trigger, table, fn))
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, trigger, table))
		_, _ = pool.Exec(bg, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
	})
}
