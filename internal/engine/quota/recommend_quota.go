package quota

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/librobne/pgrec"
	libquota "github.com/redhatinsights/ros-ocp-backend/librobne/quota"
)

// QuotaRecConfigFromApp builds quota config from application settings.
func QuotaRecConfigFromApp(cfg *config.Config) QuotaRecConfig {
	headroomBP := 10000 + cfg.QuotaHeadroomPercent*100
	if headroomBP < 10000 {
		headroomBP = 10000
	}
	return QuotaRecConfig{
		HeadroomBasisPoints:   headroomBP,
		HighRiskThresholdBP:   cfg.QuotaHighRiskThresholdPercent * 100,
		MediumRiskThresholdBP: cfg.QuotaMediumRiskThresholdPercent * 100,
		Currency:              money.DefaultCurrency,
	}
}

// RecommendQuotas reads quota digests and produces per-namespace recommendations.
func RecommendQuotas(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string, cfg QuotaRecConfig) ([]QuotaRec, error) {
	snapshots, err := QueryLatestNamespaceQuotaSnapshots(ctx, pool, orgID, clusterUUID)
	if err != nil {
		return nil, err
	}
	if len(snapshots) == 0 {
		return nil, nil
	}

	aggregates, err := QueryContainerQuotaAggregates(ctx, pool, orgID, clusterUUID, QuotaContainerTerm, QuotaContainerEngine)
	if err != nil {
		return nil, err
	}

	return libquota.RecommendQuotas(snapshots, aggregates, orgID, clusterUUID, cfg), nil
}

// publicSavingsEligible prices only the independently classified public
// tightening population. The final verdict is not authoritative here: an
// object-count-only unknown keeps the public tighten classification while the
// final verdict is unknown. CapacityComplete remains a separate hard gate.
//
// PublicRecommendationType is transient formula provenance. Rows loaded from
// persistence (and older callers) have only the final type, so fall back to it
// for compatibility; the formula always populates the public classification.
func PublicSavingsEligible(capacityComplete bool, publicType, finalType string) bool {
	return libquota.PublicSavingsEligible(capacityComplete, publicType, finalType)
}

func quotaSavingsRates(costData *costdata.ClusterCostData) libquota.QuotaSavingsRates {
	return libquota.QuotaSavingsRates{
		CPUCoreHourMicroCents:     costdata.CPUCoreHourlyRate(costData),
		MemoryGiBHourMicroCents:   costdata.MemoryGBHourlyRate(costData),
		StorageGiBMonthMicroCents: costdata.StorageRequestPerMonth(costData),
	}
}

// QuotaSavingsRatesForCostData exposes the thin provider-to-shared-rate
// adapter so reconciliation can include the exact evaluated rates in its
// reviewed hash without duplicating the metric mapping.
func QuotaSavingsRatesForCostData(costData *costdata.ClusterCostData) libquota.QuotaSavingsRates {
	return quotaSavingsRates(costData)
}

// ApplyQuotaSavings computes estimated monthly savings in cents from freed capacity.
// hoursPerMonth should be HoursInMonth(year, month) for the target calendar month.
// Nil cost data is an unavailable cost outcome and preserves existing values;
// a valid zero-rate model is applied and therefore clears stale savings.
func ApplyQuotaSavings(recs []QuotaRec, costData *costdata.ClusterCostData, hoursPerMonth int64) {
	if costData == nil {
		return
	}
	libquota.ApplyQuotaSavings(recs, quotaSavingsRates(costData), hoursPerMonth)
}

type rowQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// QueryLatestNamespaceQuotaSnapshots returns the newest digest row per namespace (schedule_type=all).
func QueryLatestNamespaceQuotaSnapshots(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID string) ([]NamespaceQuotaSnapshot, error) {
	return queryLatestNamespaceQuotaSnapshots(ctx, pool, orgID, clusterUUID)
}

// QueryLatestNamespaceQuotaSnapshotsTx is the transaction-scoped variant used
// by normal runs and reconciliation.
func QueryLatestNamespaceQuotaSnapshotsTx(ctx context.Context, tx pgx.Tx, orgID, clusterUUID string) ([]NamespaceQuotaSnapshot, error) {
	return queryLatestNamespaceQuotaSnapshots(ctx, tx, orgID, clusterUUID)
}

func queryLatestNamespaceQuotaSnapshots(ctx context.Context, q rowQueryer, orgID, clusterUUID string) ([]NamespaceQuotaSnapshot, error) {
	query := `
		SELECT DISTINCT ON (namespace, quota_name)
			namespace, quota_name,
			cpu_request_hard, cpu_limit_hard,
			memory_request_hard, memory_limit_hard,
			cpu_request_used, cpu_limit_used,
			memory_request_used, memory_limit_used,
			storage_request_hard, storage_request_used,
			pods_hard, pods_used,
			object_count_hard, object_count_used,
			used_semantics, used_input_mask, report_date
		FROM daily_namespace_quota_digests
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
		ORDER BY namespace, quota_name, report_date DESC`

	rows, err := q.Query(ctx, query, orgID, clusterUUID)
	if err != nil {
		return nil, fmt.Errorf("query namespace quota snapshots: %w", err)
	}
	defer rows.Close()

	var out []NamespaceQuotaSnapshot
	for rows.Next() {
		s, err := scanNamespaceQuotaSnapshot(rows)
		if err != nil {
			return nil, fmt.Errorf("scan namespace quota snapshot: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanNamespaceQuotaSnapshot(row rowScanner) (NamespaceQuotaSnapshot, error) {
	var s NamespaceQuotaSnapshot
	var bucketDate time.Time
	var cpuReqHard, cpuLimHard, memReqHard, memLimHard *int64
	var cpuReqUsed, cpuLimUsed, memReqUsed, memLimUsed *int64
	var storageHard, storageUsed, podsHard, podsUsed, objHard, objUsed *int64
	var semantics, inputMask int16
	if err := row.Scan(
		&s.Namespace, &s.QuotaName,
		&cpuReqHard, &cpuLimHard, &memReqHard, &memLimHard,
		&cpuReqUsed, &cpuLimUsed, &memReqUsed, &memLimUsed,
		&storageHard, &storageUsed, &podsHard, &podsUsed, &objHard, &objUsed,
		&semantics, &inputMask, &bucketDate,
	); err != nil {
		return s, err
	}
	sem := libquota.UsedSemantics(semantics)
	s.CPURequestHardMC = derefInt64(cpuReqHard)
	s.CPULimitHardMC = derefInt64(cpuLimHard)
	s.MemoryRequestHardBytes = derefInt64(memReqHard)
	s.MemoryLimitHardBytes = derefInt64(memLimHard)
	s.CPURequestUsedMC = libquota.UsedFromStored(cpuReqUsed, sem)
	s.CPULimitUsedMC = libquota.UsedFromStored(cpuLimUsed, sem)
	s.MemoryRequestUsedBytes = libquota.UsedFromStored(memReqUsed, sem)
	s.MemoryLimitUsedBytes = libquota.UsedFromStored(memLimUsed, sem)
	s.StorageRequestHardBytes = derefInt64(storageHard)
	s.StorageRequestUsedBytes = libquota.UsedFromStored(storageUsed, sem)
	s.PodsHard = derefInt64(podsHard)
	s.PodsUsed = libquota.UsedFromStored(podsUsed, sem)
	s.ObjectCountHard = derefInt64(objHard)
	s.ObjectCountUsed = libquota.UsedFromStored(objUsed, sem)
	s.UsedSemantics = sem
	s.UsedInput = libquota.UsedInputMaskFromInt16(inputMask)
	s.LastObservedAt = bucketDate
	return s, nil
}

func derefInt64(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// QueryContainerQuotaAggregates sums container recommendation requests per namespace.
//
// Data comes from recommendation_sets (term=medium, engine=cost), not from in-memory
// container plugin output. Rows are written in processContainerCSVNative after digest
// ingest; the quota plugin runs on namespace CSV ingest and again after container recs
// in the same payload. If a report has only namespace CSV, aggregates reflect the
// previous ingestion cycle until container metrics arrive (one-cycle lag on deploy).
//
// COUNT companions keep completeness independent of SUM: a grouped row is
// initialized, and a resource is exact only when every row in the group had a
// non-NULL recommendation for that resource. An absent namespace is an
// uninitialized zero value, never a known zero.
func QueryContainerQuotaAggregates(ctx context.Context, pool *pgxpool.Pool, orgID, clusterUUID, term, engine string) (map[string]ContainerQuotaAggregate, error) {
	return queryContainerQuotaAggregates(ctx, pool, orgID, clusterUUID, term, engine)
}

// QueryContainerQuotaAggregatesTx is the transaction-scoped variant.
func QueryContainerQuotaAggregatesTx(ctx context.Context, tx pgx.Tx, orgID, clusterUUID, term, engine string) (map[string]ContainerQuotaAggregate, error) {
	return queryContainerQuotaAggregates(ctx, tx, orgID, clusterUUID, term, engine)
}

func queryContainerQuotaAggregates(ctx context.Context, q rowQueryer, orgID, clusterUUID, term, engine string) (map[string]ContainerQuotaAggregate, error) {
	if term == "" {
		term = QuotaContainerTerm
	}
	if engine == "" {
		engine = QuotaContainerEngine
	}
	query := `
		SELECT namespace,
			COUNT(*),
			COUNT(rec_cpu_request_millicores),
			COUNT(rec_cpu_limit_millicores),
			COUNT(rec_memory_request_kib),
			COUNT(rec_memory_limit_kib),
			COALESCE(SUM(rec_cpu_request_millicores), 0),
			COALESCE(SUM(rec_cpu_limit_millicores), 0),
			COALESCE(SUM(rec_memory_request_kib), 0) * 1024,
			COALESCE(SUM(rec_memory_limit_kib), 0) * 1024
		FROM recommendation_sets
		WHERE org_id = $1 AND cluster_uuid = $2::uuid
			AND term = $3 AND engine = $4
		GROUP BY namespace`

	rows, err := q.Query(ctx, query, orgID, clusterUUID, term, engine)
	if err != nil {
		return nil, fmt.Errorf("query container quota aggregates: %w", err)
	}
	defer rows.Close()

	out := make(map[string]ContainerQuotaAggregate)
	for rows.Next() {
		var ns string
		var rowCount, cpuReqCount, cpuLimCount, memReqCount, memLimCount int64
		var agg ContainerQuotaAggregate
		if err := rows.Scan(
			&ns, &rowCount, &cpuReqCount, &cpuLimCount, &memReqCount, &memLimCount,
			&agg.CPURequestSumMC, &agg.CPULimitSumMC,
			&agg.MemoryRequestSumBytes, &agg.MemoryLimitSumBytes,
		); err != nil {
			return nil, fmt.Errorf("scan container quota aggregate: %w", err)
		}
		agg.Initialized = true
		if cpuReqCount == rowCount {
			agg.Known = agg.Known.With(UsedInputCPURequest)
		}
		if cpuLimCount == rowCount {
			agg.Known = agg.Known.With(UsedInputCPULimit)
		}
		if memReqCount == rowCount {
			agg.Known = agg.Known.With(UsedInputMemoryRequest)
		}
		if memLimCount == rowCount {
			agg.Known = agg.Known.With(UsedInputMemoryLimit)
		}
		out[ns] = agg
	}
	return out, rows.Err()
}

// WriteQuotaRecommendations upserts quota recommendations for a cluster.
func WriteQuotaRecommendations(ctx context.Context, pool *pgxpool.Pool, recs []QuotaRec) error {
	return pgrec.WriteQuotaRecommendations(ctx, pool, recs)
}

func nullableInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}
