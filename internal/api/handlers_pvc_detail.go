package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/ros-ocp-backend/internal/api/queryparams"
	"github.com/redhatinsights/ros-ocp-backend/internal/costdata"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// PVCHistoricalUsagePoint is a daily usage sample for a PVC.
type PVCHistoricalUsagePoint struct {
	Date          string `json:"date"`
	CapacityBytes int64  `json:"capacity_bytes"`
	UsageBytesMin int64  `json:"usage_bytes_min"`
	UsageBytesMax int64  `json:"usage_bytes_max"`
	UsageBytesAvg int64  `json:"usage_bytes_avg"`
}

// PVCRecommendationDetailResponse returns all recommendation terms and usage history for one PVC.
type PVCRecommendationDetailResponse struct {
	ID                    string                               `json:"id,omitempty"`
	ClusterUUID           string                               `json:"cluster_uuid"`
	ClusterAlias          string                               `json:"cluster_alias,omitempty"`
	Namespace             string                               `json:"namespace"`
	PersistentVolumeClaim string                               `json:"persistentvolumeclaim"`
	MountedBy             string                               `json:"mounted_by,omitempty"`
	VMName                string                               `json:"vm_name,omitempty"`
	PersistentVolume      string                               `json:"persistentvolume,omitempty"`
	StorageClass          string                               `json:"storageclass,omitempty"`
	CapacityBytes         int64                                `json:"capacity_bytes"`
	Terms                 map[string]PVCRecommendationResponse `json:"terms"`
	HistoricalUsage       []PVCHistoricalUsagePoint            `json:"historical_usage,omitempty"`
}

type pvcDetailIdentity struct {
	clusterUUID string
	namespace   string
	pvcName     string
}

func parsePVCDetailIdentity(c echo.Context) pvcDetailIdentity {
	cluster := clusterIdentityValue(c)
	namespace := strings.TrimSpace(c.QueryParam("namespace"))
	if namespace == "" {
		namespace = queryparams.FirstFilter(c, "project")
	}
	pvcName := strings.TrimSpace(c.QueryParam("persistentvolumeclaim"))
	if pvcName == "" {
		pvcName = strings.TrimSpace(c.QueryParam("pvc_name"))
	}
	return pvcDetailIdentity{clusterUUID: cluster, namespace: namespace, pvcName: pvcName}
}

// GetPVCRecommendationDetail handles GET /recommendations/openshift/pvcs/detail.
func GetPVCRecommendationDetail(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	hlog := requestLogger(c, orgID)

	id := parsePVCDetailIdentity(c)
	if !clusterNamed(c, id.clusterUUID) || id.namespace == "" || id.pvcName == "" {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": "cluster_uuid, namespace, and persistentvolumeclaim are required",
		})
	}

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()

	// #752 + #967 + #977: an out-of-scope cluster is indistinguishable from
	// not-found (after parameter validation — 400s keep precedence), a
	// lookup failure is a 503, and an alias naming several readable clusters is
	// the shared 400 rather than one cluster's object picked for the caller.
	// The identity and the three filter modes resolve together, so
	// filter[exact:cluster] and exclude[cluster] are no longer accepted and
	// ignored on this route.
	detailScope, scopeErr := detailScopeForRequest(ctx, pool, orgID, get_user_permissions(c), c)
	if scopeErr != nil {
		hlog.Errorf("GetPVCRecommendationDetail: resolve cluster filter: %v", scopeErr)
		return respondClusterFilterScopeError(c, scopeErr, "unable to resolve clusters for organization")
	}
	if len(detailScope.Clusters) > 1 {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": clusterFilterAmbiguousMessage(detailScope.Label, len(detailScope.Clusters)),
		})
	}
	if len(detailScope.Clusters) == 0 {
		return c.JSON(http.StatusNotFound, echo.Map{
			"status":  "not_found",
			"message": "PVC recommendation not found",
		})
	}
	id.clusterUUID = detailScope.Clusters[0]

	// #1162: PVC recommendations are namespace-grain, so the requested
	// namespace must also be inside the caller's project scope. Without this a
	// project-only caller resolved its own cluster (the cluster half is
	// unqualified for a project grant) and then read any namespace's PVC by
	// naming it. Out-of-scope stays indistinguishable from not-found, the
	// #752 convention the quota detail route already follows
	// (V21-LEG1-S01-02).
	if !readerProjectAllowed(c, id.namespace) {
		return c.JSON(http.StatusNotFound, echo.Map{
			"status":  "not_found",
			"message": "PVC recommendation not found",
		})
	}

	termQuery := pvcRecommendationSelectSQL + `
		FROM pvc_recommendation_sets` + model.ClusterAliasJoin("pvc_recommendation_sets.org_id", "pvc_recommendation_sets.cluster_uuid", "ca") + `
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND persistentvolumeclaim = $4
		ORDER BY term`

	rows, err := pool.Query(ctx, termQuery, orgID, id.clusterUUID, id.namespace, id.pvcName)
	if err != nil {
		hlog.Errorf("PVC detail term query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC recommendation detail",
		})
	}
	defer rows.Close()

	terms := make(map[string]PVCRecommendationResponse)
	var summary PVCRecommendationDetailResponse
	summary.ClusterUUID = id.clusterUUID
	summary.Namespace = id.namespace
	summary.PersistentVolumeClaim = id.pvcName
	summary.ID = model.NativePvcID(id.clusterUUID, id.namespace, id.pvcName)

	storedCurrency := resolveClusterCurrency(ctx, orgID, id.clusterUUID)
	userCurrency := resolveUserCurrency(ctx, orgID, storedCurrency)
	rate := fetchExchangeRate(ctx, orgID, storedCurrency, userCurrency)
	displayCurrency := userCurrency
	if rate == costdata.PPBIdentity && storedCurrency != userCurrency {
		displayCurrency = storedCurrency
	}

	includeExplanation := RequestIncludesExplanation(c.QueryParam("include"))
	for rows.Next() {
		rec, scanErr := scanPVCRecommendationRow(rows, includeExplanation, storedCurrency)
		if scanErr != nil {
			hlog.Errorf("PVC detail scan failed: %v", scanErr)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to read PVC recommendation rows",
			})
		}
		terms[rec.Term] = rec
		if summary.ClusterAlias == "" {
			summary.ClusterAlias = rec.ClusterAlias
		}
		if rec.Term == "medium" || summary.CapacityBytes == 0 {
			summary.PersistentVolume = rec.PersistentVolume
			summary.StorageClass = rec.StorageClass
			summary.CapacityBytes = rec.CapacityBytes
			if rec.MountedBy != "" {
				summary.MountedBy = rec.MountedBy
			}
			if rec.VMName != "" {
				summary.VMName = rec.VMName
			}
		}
	}
	if err := rows.Err(); err != nil {
		hlog.Errorf("PVC detail row iteration failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC recommendation detail",
		})
	}
	for termKey, rec := range terms {
		convertAndPatchAmount(rec.EstimatedMonthlySavings, rate, displayCurrency)
		terms[termKey] = rec
	}

	if len(terms) == 0 {
		return c.JSON(http.StatusNotFound, echo.Map{
			"status":  "not_found",
			"message": "PVC recommendation not found",
		})
	}

	histRows, err := pool.Query(ctx, `
		SELECT bucket_date, capacity_bytes, usage_bytes_min, usage_bytes_max, usage_bytes_avg
		FROM daily_pvc_digests
		WHERE org_id = $1 AND cluster_uuid = $2 AND namespace = $3 AND persistentvolumeclaim = $4
		ORDER BY bucket_date ASC`,
		orgID, id.clusterUUID, id.namespace, id.pvcName,
	)
	if err != nil {
		hlog.Errorf("PVC detail historical query failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC usage history",
		})
	}
	defer histRows.Close()

	var history []PVCHistoricalUsagePoint
	for histRows.Next() {
		var bucket time.Time
		var point PVCHistoricalUsagePoint
		if err := histRows.Scan(&bucket, &point.CapacityBytes, &point.UsageBytesMin, &point.UsageBytesMax, &point.UsageBytesAvg); err != nil {
			hlog.Errorf("PVC detail historical scan failed: %v", err)
			return c.JSON(http.StatusServiceUnavailable, echo.Map{
				"status":  "error",
				"message": "unable to read PVC usage history",
			})
		}
		point.Date = bucket.Format("2006-01-02")
		history = append(history, point)
	}
	if err := histRows.Err(); err != nil {
		hlog.Errorf("PVC detail historical iteration failed: %v", err)
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"status":  "error",
			"message": "unable to fetch PVC usage history",
		})
	}

	summary.Terms = terms
	if len(history) > 0 {
		summary.HistoricalUsage = history
	}

	setRecommendationNoStore(c)
	return c.JSON(http.StatusOK, summary)
}
