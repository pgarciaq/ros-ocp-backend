package rbac

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

func withRBAC(t *testing.T, fn func()) {
	t.Helper()
	cfg := config.GetConfig()
	orig := cfg.RBACEnabled
	cfg.RBACEnabled = true
	t.Cleanup(func() { cfg.RBACEnabled = orig })
	fn()
}

func TestAddRBACFilter_UnsupportedResourceType(t *testing.T) {
	withRBAC(t, func() {
		err := AddRBACFilter(nil, map[string][]string{}, "unknown")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported resource type")
	})
}

func TestAddRBACFilter_NodeResourceTypeAccepted(t *testing.T) {
	withRBAC(t, func() {
		err := AddRBACFilter(nil, map[string][]string{"*": {"*"}}, ResourceNode)
		require.NoError(t, err)
	})
}

func TestAddRBACFilter_DisabledDoesNothing(t *testing.T) {
	cfg := config.GetConfig()
	orig := cfg.RBACEnabled
	cfg.RBACEnabled = false
	defer func() { cfg.RBACEnabled = orig }()

	err := AddRBACFilter(nil, map[string][]string{}, ResourceNode)
	require.NoError(t, err)
}

func TestAddRBACFilter_GlobalWildcardAllowsAll(t *testing.T) {
	withRBAC(t, func() {
		perms := map[string][]string{"*": {"*"}}
		err := AddRBACFilter(nil, perms, ResourceContainer)
		require.NoError(t, err)
		err = AddRBACFilter(nil, perms, ResourceProject)
		require.NoError(t, err)
		err = AddRBACFilter(nil, perms, ResourceNode)
		require.NoError(t, err)
	})
}

// TestAddRBACFilter_ContainerUsesDenormalizedColumns pins #600: container
// RBAC predicates must hit recommendation_sets (the compat query's
// workloads/clusters JOINs are gone). Project/node keep clusters.* —
// their queries still join clusters.
func TestAddRBACFilter_ContainerUsesDenormalizedColumns(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)
		perms := map[string][]string{
			"openshift.cluster": {"11111111-1111-1111-1111-111111111111"},
			"openshift.project": {"test-ns"},
		}
		query := db.Table("recommendation_sets")
		require.NoError(t, AddRBACFilter(query, perms, ResourceContainer))
		sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
		assert.Contains(t, sql, "recommendation_sets.cluster_uuid")
		assert.Contains(t, sql, "recommendation_sets.namespace")
		assert.NotContains(t, sql, "workloads.")
		assert.NotContains(t, sql, "clusters.")
	})
}

// TestAddRBACFilter_NodeOnlyGrantIsDeniedOnWorkloadSurfaces pins #1020.
//
// openshift.node names node-grain data. It names no workload and no namespace,
// so a node-only identity is a legitimate caller of the node surfaces and has
// no grant that authorizes a container or namespace row. Before the fix the
// container/project branches consulted OpenShiftDataAccessEligible — which is
// true for ANY affirmative openshift grant — found neither
// openshift.cluster nor openshift.project, and returned NO clause at all:
// the node-only identity read every container and namespace in the org.
func TestAddRBACFilter_NodeOnlyGrantIsDeniedOnWorkloadSurfaces(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		nodeOnly := map[string][]string{"openshift.node": {"node-a"}}
		for _, resourceType := range []ResourceType{ResourceContainer, ResourceProject} {
			query := db.Table("recommendation_sets")
			require.NoError(t, AddRBACFilter(query, nodeOnly, resourceType))
			sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
			assert.Contains(t, sql, "1 = 0",
				"%s: a node-only identity holds no grant naming a workload or namespace, "+
					"so the surface must answer empty (pre-fix: no clause at all — full org read)",
				resourceType)
		}
	})
}

// TestAddRBACFilter_NodeGrantDoesNotNarrowNodeGrain pins the other half of
// #1020: the node surface keeps its own predicate and never inherits the
// workload-surface denial.
func TestAddRBACFilter_NodeGrantDoesNotNarrowNodeGrain(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		query := db.Table("gpu_container_digests")
		require.NoError(t, AddRBACFilter(query,
			map[string][]string{"openshift.node": {"node-a", "node-b"}}, ResourceNode))
		sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
		assert.NotContains(t, sql, "1 = 0",
			"the node surface must keep admitting a node-only identity")
		assert.Contains(t, sql, "gpu_container_digests.node_name IN",
			"the node surface must keep narrowing to the granted node names")
	})
}

// TestAddRBACFilter_WorkloadGrantUnchangedByNodeGrant keeps #1020 from
// over-reaching: a node grant added to an identity that already holds a
// cluster or project grant changes nothing on the workload surfaces.
func TestAddRBACFilter_WorkloadGrantUnchangedByNodeGrant(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		const clusterA = "11111111-1111-1111-1111-111111111111"
		perms := map[string][]string{
			"openshift.cluster": {clusterA},
			"openshift.node":    {"node-a"},
		}

		query := db.Table("recommendation_sets")
		require.NoError(t, AddRBACFilter(query, perms, ResourceContainer))
		sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
		assert.NotContains(t, sql, "1 = 0",
			"a cluster grant authorizes container rows; the extra node grant must not deny them")
		assert.Contains(t, sql, "recommendation_sets.cluster_uuid IN",
			"the cluster grant still scopes the container rows")
		assert.NotContains(t, sql, "node_name",
			"a node grant must not narrow a workload-grain query")
	})
}

// TestAddRBACFilter_ClusterAllWinsWithNodeGrant keeps the precedence the
// container/project branch already had: a cluster wildcard short-circuits, so
// an accompanying node grant cannot reintroduce a filter.
func TestAddRBACFilter_ClusterAllWinsWithNodeGrant(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		perms := map[string][]string{
			"openshift.cluster": {"*"},
			"openshift.node":    {"node-a"},
		}
		for _, resourceType := range []ResourceType{ResourceContainer, ResourceProject} {
			query := db.Table("recommendation_sets")
			require.NoError(t, AddRBACFilter(query, perms, resourceType))
			sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
			assert.NotContains(t, sql, "1 = 0", "%s: cluster wildcard stays unrestricted", resourceType)
			assert.NotContains(t, sql, "node_name",
				"%s: cluster wildcard wins, so no node predicate is added", resourceType)
		}

		// The node surface is unaffected by the workload branch's precedence:
		// its own grant still narrows.
		query := db.Table("gpu_container_digests")
		require.NoError(t, AddRBACFilter(query, perms, ResourceNode))
		sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
		assert.NotContains(t, sql, "1 = 0", "node surface: cluster wildcard stays unrestricted")
		assert.Contains(t, sql, "gpu_container_digests.node_name IN",
			"node surface: the node grant still narrows to its names")
	})
}

// TestAddRBACFilter_NonContainerKeepsClusterJoin pins the #600 scope
// boundary: project and node predicates still use clusters.* (their
// queries join clusters — untouched).
func TestAddRBACFilter_NonContainerKeepsClusterJoin(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)
		perms := map[string][]string{"openshift.cluster": {"11111111-1111-1111-1111-111111111111"}}
		query := db.Table("namespace_recommendation_sets")
		require.NoError(t, AddRBACFilter(query, perms, ResourceProject))
		sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
		assert.Contains(t, sql, "clusters.cluster_uuid")
	})
}
