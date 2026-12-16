package api

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine/vm"
)

type clusterInstanceTypeItem struct {
	Name      string `json:"name"`
	Series    string `json:"series"`
	VCPU      int32  `json:"vcpu"`
	MemoryGiB int32  `json:"memory_gib"`
	GPUs      int32  `json:"gpus"`
}

type clusterPreferencesSummary struct {
	Configured        bool `json:"configured"`
	PreferenceCount   int  `json:"preference_count"`
	VMPreferenceCount int  `json:"vm_preference_count"`
}

type clusterInstanceTypesResponse struct {
	ClusterUUID   string                    `json:"cluster_uuid"`
	CollectedAt   string                    `json:"collected_at"`
	InstanceTypes []clusterInstanceTypeItem `json:"instance_types"`
	Preferences   clusterPreferencesSummary `json:"preferences"`
}

// emptyClusterInstanceTypes is the route's empty outcome: the catalog exists per
// cluster, so a request that resolves to no readable cluster reads the shape
// with nothing in it rather than an error (#1119, #979).
func emptyClusterInstanceTypes(clusterUUID string) clusterInstanceTypesResponse {
	return clusterInstanceTypesResponse{
		ClusterUUID:   clusterUUID,
		InstanceTypes: []clusterInstanceTypeItem{},
		Preferences:   clusterPreferencesSummary{},
	}
}

// requestedClusterUUIDSQLForm returns the request's cluster identity in its
// canonical UUID spelling, or "" when it is not a UUID. It is what the empty
// shape echoes: an alias that resolved to nothing has no canonical UUID to
// report, and echoing the raw alias in a `cluster_uuid` field would be a lie
// about its type.
func requestedClusterUUIDSQLForm(identity string) string {
	parsed, err := uuid.Parse(identity)
	if err != nil {
		return ""
	}
	return parsed.String()
}

// GetClusterInstanceTypes handles GET /recommendations/openshift/instance-types/.
func GetClusterInstanceTypes(c echo.Context) error {
	xrhid, err := requireXRHID(c)
	if err != nil {
		return err
	}
	orgID := xrhid.Identity.OrgID
	userPerms := get_user_permissions(c)
	hlog := requestLogger(c, orgID)

	identity := clusterIdentityValue(c)
	if !clusterNamed(c, identity) {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"error":   "bad_request",
			"message": "cluster_uuid query parameter is required",
		})
	}

	// #1188: deny, not narrow. The catalog is one cluster's inventory — the
	// instance types present on it, when that was collected, and how many
	// recommendation preferences it has configured. It carries no namespace
	// column, so a project grant is not an ordering or narrowing dimension; the
	// #1162 owner decision for cluster-grain rows is to deny, as HCP capacity and
	// advisories do. Three supports agree: this route declares GrainCluster in
	// queryvocab/vocab.go, and Koku's counterpart (resource-types/openshift-
	// clusters) answers an empty list for the same identity class because its
	// lattice never propagates a project grant up to a cluster grant. The answer
	// is the body node-only identities already receive (#1119) — 200 and an empty
	// shape, not a 403 and no new error contract.
	if clusterGrainDenied(userPerms) {
		return c.JSON(http.StatusOK, emptyClusterInstanceTypes(requestedClusterUUIDSQLForm(identity)))
	}

	pool := db.GetPool()
	if pool == nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"error":   "service_unavailable",
			"message": "database connection unavailable",
		})
	}

	ctx := c.Request().Context()

	// #979: the catalog is cluster-grain, so the route is a one-cluster surface
	// of the /vm/hourly-activity kind. It used to read only the flat
	// `cluster_uuid`, so an alias — the value every list surface returns — was a
	// `400 invalid cluster_uuid`, and `filter[cluster]`,
	// `filter[exact:cluster]` and `exclude[cluster]` were rejected by the query
	// gate even though the contract page promises the three modes wherever a
	// cluster filter is accepted. Resolve the identity and the three modes
	// together, then apply the one-cluster rule: several matches is the shared
	// ambiguity 400, no readable match is the empty shape.
	detailScope, scopeErr := detailScopeForRequest(ctx, pool, orgID, userPerms, c)
	if scopeErr != nil {
		hlog.Errorf("GetClusterInstanceTypes: resolve clusters: %v", scopeErr)
		return respondClusterFilterScopeError(c, scopeErr, "unable to resolve clusters for organization")
	}
	if len(detailScope.Clusters) > 1 {
		return c.JSON(http.StatusBadRequest, echo.Map{
			"status":  "error",
			"message": clusterFilterAmbiguousMessage(detailScope.Label, len(detailScope.Clusters)),
		})
	}
	if len(detailScope.Clusters) == 0 {
		// #1119: a node-only identity holds no cluster-grain grant, so the
		// catalog is out of scope and the caller reads the empty shape.
		return c.JSON(http.StatusOK, emptyClusterInstanceTypes(requestedClusterUUIDSQLForm(identity)))
	}
	clusterUUID, parseErr := uuid.Parse(detailScope.Clusters[0])
	if parseErr != nil {
		hlog.Errorf("GetClusterInstanceTypes: resolved cluster %q is not a UUID: %v", detailScope.Clusters[0], parseErr)
		return c.JSON(http.StatusInternalServerError, echo.Map{
			"error":   "internal_error",
			"message": "unable to resolve cluster identity",
		})
	}

	rows, collectedAt, err := vm.ListClusterInstanceTypes(c.Request().Context(), db.GetPool(), orgID, clusterUUID)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"error":   "internal_error",
			"message": err.Error(),
		})
	}

	items := make([]clusterInstanceTypeItem, len(rows))
	for i, row := range rows {
		items[i] = clusterInstanceTypeItem{
			Name:      row.Name,
			Series:    row.Series,
			VCPU:      row.VCPU,
			MemoryGiB: row.MemoryGiB,
			GPUs:      row.GPUs,
		}
	}

	prefSummary, err := vm.QueryClusterVMPreferencesSummary(c.Request().Context(), db.GetPool(), orgID, clusterUUID)
	if err != nil {
		return c.JSON(http.StatusServiceUnavailable, echo.Map{
			"error":   "internal_error",
			"message": err.Error(),
		})
	}

	return c.JSON(http.StatusOK, clusterInstanceTypesResponse{
		ClusterUUID:   clusterUUID.String(),
		CollectedAt:   collectedAt.UTC().Format(time.RFC3339),
		InstanceTypes: items,
		Preferences: clusterPreferencesSummary{
			Configured:        prefSummary.HasPreferences,
			PreferenceCount:   prefSummary.PreferenceCount,
			VMPreferenceCount: prefSummary.VMPreferenceCount,
		},
	})
}
