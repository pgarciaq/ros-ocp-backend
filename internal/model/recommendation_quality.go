package model

import (
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
)

// QualityRow maps to a row from recommendation_quality joined with clusters.
type QualityRow struct {
	MeasuredAt           time.Time `gorm:"column:measured_at" json:"measured_at"`
	ClusterUUID          string    `gorm:"column:cluster_uuid" json:"cluster_uuid"`
	ClusterAlias         string    `gorm:"column:cluster_alias" json:"cluster_alias"`
	Namespace            string    `gorm:"column:namespace" json:"namespace"`
	Workload             string    `gorm:"column:workload" json:"workload"`
	ContainerName        string    `gorm:"column:container_name" json:"container_name"`
	Engine               string    `gorm:"column:engine" json:"engine"`
	StabilityPct         *float32  `gorm:"column:stability_pct" json:"stability_pct"`
	AdoptionDetected     bool      `gorm:"column:adoption_detected" json:"adoption_detected"`
	OOMEventsAfterRec    *int64    `gorm:"column:oom_events_after_rec" json:"oom_events_after_rec"`
	RecommendationAgeHrs *int64    `gorm:"column:recommendation_age_hours" json:"recommendation_age_hours"`
}

// GetRecommendationQuality queries recommendation_quality with filtering,
// RBAC, and pagination. Returns rows, total count, and error.
// qualityContainerSelect lists the positional columns read by the matching scan
// function in quality_pgx_scan.go: order and count must match (#567).
const qualityContainerSelect = `q.measured_at, q.cluster_uuid, c.cluster_alias,
			q.namespace, q.workload, q.container_name, q.engine,
			q.stability_pct, q.adoption_detected,
			q.oom_events_after_rec, q.recommendation_age_hours`

// QualitySummary is the fleet-wide aggregate for
// GET /recommendations/openshift/quality/summary (#1039).
//
// Every field describes the same population the container quality list would
// page through for these filters, RBAC grants and date range — not one page of
// it. stability_pct is the mean over rows that carry a score (null when none
// do), adoption_pct is adopted rows over all rows (null when the population is
// empty), and oom_events_total is the sum over the range.
type QualitySummary struct {
	RecommendationCount int64              `gorm:"column:recommendation_count" json:"recommendation_count"`
	StabilityPct        *float64           `gorm:"column:stability_pct" json:"stability_pct"`
	AdoptionPct         *float64           `gorm:"column:adoption_pct" json:"adoption_pct"`
	OOMEventsTotal      int64              `gorm:"column:oom_events_total" json:"oom_events_total"`
	Buckets             []QualityDayBucket `gorm:"-" json:"buckets"`
}

// QualityDayBucket is one UTC day of a QualitySummary population. The dashboard
// trend lines read these, so they describe the period instead of whatever page
// the table happens to show (#1039).
type QualityDayBucket struct {
	Date                string   `gorm:"column:day" json:"date"`
	RecommendationCount int64    `gorm:"column:recommendation_count" json:"recommendation_count"`
	StabilityPct        *float64 `gorm:"column:stability_pct" json:"stability_pct"`
	AdoptionPct         *float64 `gorm:"column:adoption_pct" json:"adoption_pct"`
	OOMEventsTotal      int64    `gorm:"column:oom_events_total" json:"oom_events_total"`
}

// qualityAggregateSelect is the aggregate projection shared by the summary row
// and the per-day buckets. The population (JOIN, org, RBAC, filters) is applied
// by the caller, so both numbers describe exactly what the list endpoint would
// return. adoption_pct divides by NULLIF so an empty population is null rather
// than a division error; the ::bigint cast keeps SUM(bigint) — numeric in
// Postgres — scannable as int64.
const qualityAggregateSelect = `COUNT(*) AS recommendation_count,
	AVG(q.stability_pct) AS stability_pct,
	COUNT(*) FILTER (WHERE q.adoption_detected IS TRUE)::float8 / NULLIF(COUNT(*), 0) AS adoption_pct,
	COALESCE(SUM(q.oom_events_after_rec), 0)::bigint AS oom_events_total`

// qualityDaySelect groups the same aggregates by the UTC calendar day of
// measured_at. to_char is used instead of a date cast so the value scans as text
// and cannot pick up a server timezone.
const qualityDaySelect = `to_char(q.measured_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day,
	` + qualityAggregateSelect

// GetRecommendationQualitySummary returns the aggregate KPIs and daily buckets
// for the whole filtered container-quality population.
//
// Pagination is deliberately absent: the caller's page must not define the
// numbers, which is the defect this replaces (#1039). Two queries run so the
// totals are fleet-weighted — a mean of daily means would weight a quiet day as
// heavily as a busy one.
func GetRecommendationQualitySummary(
	orgID string,
	queryParams map[string]interface{},
	userPerms map[string][]string,
) (QualitySummary, error) {
	db := database.GetDB()
	var summary QualitySummary

	summaryQuery := db.Table("recommendation_quality q").
		Select(qualityAggregateSelect).
		Joins(`JOIN clusters c ON c.cluster_uuid = q.cluster_uuid AND c.org_id = ?`, orgID).
		Where("q.org_id = ?", orgID)
	summaryQuery = ApplyNativeRBAC(summaryQuery, userPerms, "q.namespace")
	summaryQuery = ApplyQueryParams(summaryQuery, queryParams)

	if err := summaryQuery.Scan(&summary).Error; err != nil {
		return summary, err
	}

	bucketQuery := db.Table("recommendation_quality q").
		Select(qualityDaySelect).
		Joins(`JOIN clusters c ON c.cluster_uuid = q.cluster_uuid AND c.org_id = ?`, orgID).
		Where("q.org_id = ?", orgID)
	bucketQuery = ApplyNativeRBAC(bucketQuery, userPerms, "q.namespace")
	bucketQuery = ApplyQueryParams(bucketQuery, queryParams)

	if err := bucketQuery.Group("day").Order("day").Scan(&summary.Buckets).Error; err != nil {
		return summary, err
	}
	if summary.Buckets == nil {
		summary.Buckets = []QualityDayBucket{}
	}

	return summary, nil
}

func GetRecommendationQuality(
	orgID string,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	userPerms map[string][]string,
) ([]QualityRow, int, error) {
	db := database.GetDB()

	baseQuery := db.Table("recommendation_quality q").
		Select(qualityContainerSelect).
		Joins(`JOIN clusters c ON c.cluster_uuid = q.cluster_uuid AND c.org_id = ?`, orgID).
		Where("q.org_id = ?", orgID)

	baseQuery = ApplyNativeRBAC(baseQuery, userPerms, "q.namespace")
	baseQuery = ApplyQueryParams(baseQuery, queryParams)

	var totalCount int64
	countQuery := db.Table("recommendation_quality q").
		Select("COUNT(*)").
		Joins(`JOIN clusters c ON c.cluster_uuid = q.cluster_uuid AND c.org_id = ?`, orgID).
		Where("q.org_id = ?", orgID)
	countQuery = ApplyNativeRBAC(countQuery, userPerms, "q.namespace")
	countQuery = ApplyQueryParams(countQuery, queryParams)

	if err := countQuery.Scan(&totalCount).Error; err != nil {
		return nil, 0, err
	}

	orderClause := listoptions.SQLOrderByFragment(opts.OrderBy, opts.OrderHow)

	sqlRows, err := baseQuery.
		Order(orderClause).
		Offset(opts.Offset).
		Limit(opts.Limit).
		Rows()
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = sqlRows.Close() }()

	rows, err := scanQualityRows(sqlRows, opts.Limit)
	if err != nil {
		return nil, 0, err
	}

	return rows, int(totalCount), nil
}
