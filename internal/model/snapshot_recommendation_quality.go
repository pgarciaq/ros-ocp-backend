package model

import (
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
	"gorm.io/gorm"
)

// SnapshotQualityRow maps to a row from snapshot_recommendation_quality joined with clusters.
type SnapshotQualityRow struct {
	MeasuredAt           time.Time `gorm:"column:measured_at" json:"measured_at"`
	ClusterUUID          string    `gorm:"column:cluster_uuid" json:"cluster_uuid"`
	ClusterAlias         string    `gorm:"column:cluster_alias" json:"cluster_alias"`
	SnapshotName         string    `gorm:"column:snapshot_name" json:"snapshot_name"`
	AdoptionDetected     bool      `gorm:"column:adoption_detected" json:"adoption_detected"`
	RecommendationAgeHrs *int64    `gorm:"column:recommendation_age_hours" json:"recommendation_age_hours"`
}

// GetSnapshotRecommendationQuality queries snapshot_recommendation_quality with filtering,
// RBAC, and pagination. Returns rows, total count, and error.
// qualitySnapshotSelect lists the positional columns read by the matching scan
// function in quality_pgx_scan.go: order and count must match (#567).
const qualitySnapshotSelect = `q.measured_at, q.cluster_uuid, c.cluster_alias,
			q.snapshot_name,
			q.adoption_detected, q.recommendation_age_hours`

// applySnapshotQualityRBAC scopes snapshot recommendation-quality rows to the
// caller's cluster grants, mirroring the snapshot list handler's
// snapshotRBACClusterFilter (internal/api/handlers_snapshot.go). Snapshot
// quality is cluster-grain: migration 000162 stores one row per cluster x
// snapshot and carries NO namespace column (the namespace lives only in
// snapshot_recommendation_sets, which reconciliation deletes at adoption —
// exactly the rows this table records), so openshift.project grants neither
// narrow nor deny it (#1162, owner decision: deny).
//
// The scope is Scope.ClusterGrain, the lattice answer to "may this caller read
// rows that describe a whole cluster": ModeNone for project-only,
// project-wildcard, node-only, settings-only and an explicitly empty cluster
// grant. Before #1162 a project-only identity was unrestricted here, because
// an absent openshift.cluster key read as "no filter" and the eligibility
// check below passed on the project grant alone.
func applySnapshotQualityRBAC(query *gorm.DB, userPerms map[string][]string) *gorm.DB {
	grain := rbac.ResolveScope(userPerms).ClusterGrain
	switch grain.Mode {
	case rbac.ModeAll:
		return query
	case rbac.ModeSome:
		// The grant list compares against a uuid column, so PostgreSQL casts
		// the text values and an uppercase grant still matches (#951 without
		// a text-level canonicalisation).
		return query.Where("c.cluster_uuid IN (?)", grain.Values)
	default:
		return query.Where("1 = 0")
	}
}

func GetSnapshotRecommendationQuality(
	orgID string,
	opts listoptions.ListOptions,
	queryParams map[string]interface{},
	userPerms map[string][]string,
) ([]SnapshotQualityRow, int, error) {
	db := database.GetDB()

	baseQuery := db.Table("snapshot_recommendation_quality q").
		Select(qualitySnapshotSelect).
		Joins(`JOIN clusters c ON c.cluster_uuid = q.cluster_uuid AND c.org_id = ?`, orgID).
		Where("q.org_id = ?", orgID)

	baseQuery = applySnapshotQualityRBAC(baseQuery, userPerms)
	baseQuery = ApplyQueryParams(baseQuery, queryParams)

	var totalCount int64
	countQuery := db.Table("snapshot_recommendation_quality q").
		Select("COUNT(*)").
		Joins(`JOIN clusters c ON c.cluster_uuid = q.cluster_uuid AND c.org_id = ?`, orgID).
		Where("q.org_id = ?", orgID)
	countQuery = applySnapshotQualityRBAC(countQuery, userPerms)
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

	rows, err := scanSnapshotQualityRows(sqlRows, opts.Limit)
	if err != nil {
		return nil, 0, err
	}

	return rows, int(totalCount), nil
}
