package rbac

import (
	"fmt"
	"regexp"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/utils"
	"gorm.io/gorm"
)

// NodeRBACQualifiers names the SQL columns a node-grain query exposes for the
// cluster and node predicates. Callers pass compile-time column references
// (for example "nr.cluster_uuid"), never request-derived SQL text.
type NodeRBACQualifiers struct {
	ClusterUUID string
	NodeName    string
}

var qualifiedSQLIdentifier = regexp.MustCompile(`^[a-z_][a-z0-9_]*\.[a-z_][a-z0-9_]*$`)

func (q NodeRBACQualifiers) validate() error {
	if !qualifiedSQLIdentifier.MatchString(q.ClusterUUID) {
		return fmt.Errorf("invalid node RBAC qualifier cluster column %q: want table.column with lowercase SQL identifiers", q.ClusterUUID)
	}
	if !qualifiedSQLIdentifier.MatchString(q.NodeName) {
		return fmt.Errorf("invalid node RBAC qualifier node column %q: want table.column with lowercase SQL identifiers", q.NodeName)
	}
	return nil
}

type ResourceType string

const (
	ResourceContainer ResourceType = "container"
	ResourceProject   ResourceType = "namespace"
	ResourceNode      ResourceType = "node"
)

func AddRBACFilter(query *gorm.DB, userPermissions map[string][]string, resourceType ResourceType, nodeQualifiers ...NodeRBACQualifiers) error {
	if len(nodeQualifiers) > 1 {
		return fmt.Errorf("node RBAC qualifiers accept at most one qualifier set, got %d", len(nodeQualifiers))
	}
	if len(nodeQualifiers) == 1 && resourceType != ResourceNode {
		return fmt.Errorf("node RBAC qualifiers are only valid for %s resources", ResourceNode)
	}

	// #1020: the node surface is a distinct grain. The production node APIs
	// scope through openshiftNodeRBACScope/filterClustersByRBAC because their
	// queries do not share one table shape. The generic entry point accepts an
	// optional qualifier set so a ResourceNode caller can name its own tables;
	// existing three-argument callers keep the legacy defaults.
	if resourceType == ResourceNode {
		qualifiers := NodeRBACQualifiers{
			ClusterUUID: "clusters.cluster_uuid",
			NodeName:    "gpu_container_digests.node_name",
		}
		if len(nodeQualifiers) == 1 {
			qualifiers = nodeQualifiers[0]
		}
		return AddNodeRBACFilter(query, userPermissions, qualifiers)
	}

	cfg := config.GetConfig()
	if !cfg.RBACEnabled {
		return nil
	}

	// Validate resource type
	switch resourceType {
	case ResourceContainer, ResourceProject:
		// valid supported type
	default:
		return fmt.Errorf("unsupported resource type: %s", resourceType)
	}

	// #753: Koku's lattice starts empty — absent OpenShift grants are not
	// unrestricted access. Settings-only identities get a deny-all clause.
	// In-place clause per this function's existing mutation contract (the
	// cluster filters below rely on it too); Session-cloned inputs are not
	// a supported caller shape.
	//
	// #1020: the deny-all predicate is per surface. openshift.node authorizes
	// node-grain data only, so a node-only identity is denied on the
	// container/namespace path.
	if !OpenShiftContainerNamespaceEligible(userPermissions) {
		query.Where("1 = 0")
		return nil
	}

	clusterPerms, hasCluster := userPermissions["openshift.cluster"]
	projectPerms, hasProject := userPermissions["openshift.project"]

	clusterAll := hasCluster && utils.StringInSlice("*", clusterPerms)
	projectAll := hasProject && utils.StringInSlice("*", projectPerms)

	// #600: container filters hit denormalized recommendation_sets columns
	// (workloads/clusters JOINs are gone there). Project (namespace compat)
	// keeps clusters.* — its queries still join clusters.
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

// AddNodeRBACFilter applies the node-grain RBAC scope using the caller's own
// cluster and node column qualifiers. Both qualifiers are validated before any
// RBAC/wildcard early return, so a caller cannot silently fall back to the
// legacy gpu_container_digests/clusters shape.
//
// Node eligibility and inheritance come from ResolveScope: cluster grants open
// their nodes, node grants narrow them, and project-only or explicitly empty
// node grants are denied.
func AddNodeRBACFilter(query *gorm.DB, userPermissions map[string][]string, qualifiers NodeRBACQualifiers) error {
	if err := qualifiers.validate(); err != nil {
		return err
	}

	cfg := config.GetConfig()
	if !cfg.RBACEnabled {
		return nil
	}

	if !OpenShiftNodeEligible(userPermissions) {
		query.Where("1 = 0")
		return nil
	}

	scope := ResolveScope(userPermissions)
	if scope.Clusters.Mode == ModeSome {
		query = query.Where(qualifiers.ClusterUUID+" IN (?)", scope.Clusters.Values)
	}
	if scope.Nodes.Mode == ModeSome {
		query.Where(qualifiers.NodeName+" IN (?)", scope.Nodes.Values)
	}
	return nil
}
