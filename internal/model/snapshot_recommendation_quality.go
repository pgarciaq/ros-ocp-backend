package model

import (
	"time"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/rbac"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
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
// narrow nor deny it.
//
// #1026: this used to call ApplyNativeRBAC(query, perms, ""), whose empty
// nsColumn falls through to the default "rs.namespace". The query joins only
// q and c, so every project-scoped caller got PostgreSQL's "missing
// FROM-clause entry for table rs" and the endpoint answered 503. Passing
// "q.namespace" is not possible — that column does not exist — so the scope is
// built here instead of widening ApplyNativeRBAC's default.
func applySnapshotQualityRBAC(query *gorm.DB, userPerms map[string][]string) *gorm.DB {
	if !config.GetConfig().RBACEnabled {
		return query
	}
	if _, ok := userPerms["*"]; ok {
		return query
	}
	// #753: Koku's lattice starts empty — absent OpenShift grants are not
	// unrestricted access. Settings-only identities get a deny-all clause.
	// #1119: node-only names nodes, not clusters — snapshot quality is
	// cluster-grain, so a node-only identity is denied here too (the same
	// per-resource predicate as the container/namespace builders, #1020).
	if !rbac.OpenShiftContainerNamespaceEligible(userPerms) {
		return query.Where("1 = 0")
	}
	clusterPerms, hasCluster := userPerms["openshift.cluster"]
	if !hasCluster || utils.StringInSlice("*", clusterPerms) {
		return query
	}
	// An explicitly empty cluster grant denies, matching
	// snapshotRBACClusterFilter's deny branch (an eligible identity whose
	// cluster list is empty holds no cluster, even with node grants).
	if len(clusterPerms) == 0 {
		return query.Where("1 = 0")
	}
	return query.Where("c.cluster_uuid IN (?)", clusterPerms)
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
