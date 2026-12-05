package rbac

import (
	"fmt"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
	"gorm.io/gorm"
)

type ResourceType string

const (
	ResourceContainer ResourceType = "container"
	ResourceProject   ResourceType = "namespace"
	ResourceNode      ResourceType = "node"
)

func AddRBACFilter(query *gorm.DB, userPermissions map[string][]string, resourceType ResourceType) error {
	cfg := config.GetConfig()
	if !cfg.RBACEnabled {
		return nil
	}

	// Validate resource type
	switch resourceType {
	case ResourceContainer, ResourceProject, ResourceNode:
		// valid supported type
	default:
		return fmt.Errorf("unsupported resource type: %s", resourceType)
	}

	// Global wildcard -> full access
	if _, ok := userPermissions["*"]; ok {
		return nil
	}

	// #753: Koku's lattice starts empty — absent OpenShift grants are not
	// unrestricted access. Settings-only identities get a deny-all clause.
	// In-place clause per this function's existing mutation contract (the
	// cluster filters below rely on it too); Session-cloned inputs are not
	// a supported caller shape.
	//
	// #1020: the deny-all predicate is per surface. openshift.node authorizes
	// node-grain data only, so a node-only identity keeps the node path below
	// and is denied on the container/namespace path.
	//
	// No production caller passes ResourceNode today: node surfaces scope
	// themselves through openshiftNodeRBACScope/filterClustersByRBAC. The branch
	// stays because a caller that does pass it must still be node-grain, not
	// silently workload-grain.
	if resourceType == ResourceNode {
		if !OpenShiftDataAccessEligible(userPermissions) {
			query.Where("1 = 0")
			return nil
		}
	} else if !OpenShiftContainerNamespaceEligible(userPermissions) {
		query.Where("1 = 0")
		return nil
	}

	clusterPerms, hasCluster := userPermissions["openshift.cluster"]
	projectPerms, hasProject := userPermissions["openshift.project"]
	nodePerms, hasNode := userPermissions["openshift.node"]

	clusterAll := hasCluster && utils.StringInSlice("*", clusterPerms)
	projectAll := hasProject && utils.StringInSlice("*", projectPerms)
	nodeAll := hasNode && utils.StringInSlice("*", nodePerms)

	// #600: container filters hit denormalized recommendation_sets columns
	// (workloads/clusters JOINs are gone there). Project (namespace compat)
	// and node keep clusters.* — their queries still join clusters.
	applyClusterFilter := func() {
		if resourceType == ResourceContainer {
			query = query.Where("recommendation_sets.cluster_uuid IN (?)", clusterPerms)
			return
		}
		query = query.Where("clusters.cluster_uuid IN (?)", clusterPerms)
	}

	applyProjectFilter := func() {
		switch resourceType {
		case ResourceContainer:
			query = query.Where("recommendation_sets.namespace IN (?)", projectPerms)
		case ResourceProject:
			query = query.Where("namespace_recommendation_sets.namespace_name IN (?)", projectPerms)
		}
	}

	applyNodeFilter := func() {
		if resourceType == ResourceNode {
			query = query.Where("gpu_container_digests.node_name IN (?)", nodePerms)
		}
	}

	if resourceType == ResourceNode {
		if hasCluster && !clusterAll {
			applyClusterFilter()
		}
		if hasNode && !nodeAll {
			applyNodeFilter()
		}
		return nil
	}

	// Container / Project path (unchanged logic)
	if hasCluster && hasProject {
		switch {
		case clusterAll && projectAll:
			return nil
		case clusterAll:
			applyProjectFilter()
			return nil
		case projectAll:
			applyClusterFilter()
			return nil
		default:
			applyClusterFilter()
			applyProjectFilter()
			return nil
		}
	}

	if hasCluster && !hasProject {
		if !clusterAll {
			applyClusterFilter()
		}
		return nil
	}

	if hasProject && !hasCluster {
		if !projectAll {
			applyProjectFilter()
		}
		return nil
	}

	return nil
}
