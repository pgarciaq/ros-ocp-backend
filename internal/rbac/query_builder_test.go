package rbac

import (
	"path/filepath"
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

// TestAddRBACFilter_ProjectOnlyGrantIsDeniedOnNodeGrain pins the node side
// of the per-surface lattice: a project grant names namespaces, not nodes.
func TestAddRBACFilter_ProjectOnlyGrantIsDeniedOnNodeGrain(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		query := db.Table("gpu_container_digests")
		require.NoError(t, AddRBACFilter(query,
			map[string][]string{"openshift.project": {"ns-a"}}, ResourceNode))
		// Pre-fix the project-only identity passed OpenShiftDataAccessEligible,
		// then the node branch found neither cluster nor node grants and
		// returned no predicate at all — an org-wide node read.
		assert.Contains(t, query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) }), "1 = 0")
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

// TestAddRBACFilter_NodeGrantShapes pins the node branch's grant semantics.
// A cluster grant opens the nodes inside it; a node grant narrows (or, on its
// own, names nodes across the org). A project grant names no node at all.
func TestAddRBACFilter_NodeGrantShapes(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		const clusterA = "11111111-1111-1111-1111-111111111111"
		cases := []struct {
			name    string
			perms   map[string][]string
			want    []string
			notWant []string
			deny    bool
		}{
			{
				name:  "cluster grant opens its nodes",
				perms: map[string][]string{"openshift.cluster": {clusterA}},
				want:  []string{"clusters.cluster_uuid IN"},
			},
			{
				name:  "node grant narrows node names",
				perms: map[string][]string{"openshift.node": {"node-a"}},
				want:  []string{"gpu_container_digests.node_name IN"},
			},
			{
				name: "cluster and node compose",
				perms: map[string][]string{
					"openshift.cluster": {clusterA},
					"openshift.node":    {"node-a"},
				},
				want: []string{"clusters.cluster_uuid IN", "gpu_container_digests.node_name IN"},
			},
			{
				name: "cluster wildcard does not erase a node grant",
				perms: map[string][]string{
					"openshift.cluster": {"*"},
					"openshift.node":    {"node-a"},
				},
				want:    []string{"gpu_container_digests.node_name IN"},
				notWant: []string{"clusters.cluster_uuid"},
			},
			{
				name: "node wildcard does not erase a cluster grant",
				perms: map[string][]string{
					"openshift.cluster": {clusterA},
					"openshift.node":    {"*"},
				},
				want:    []string{"clusters.cluster_uuid IN"},
				notWant: []string{"gpu_container_digests.node_name"},
			},
			{
				name:  "node wildcard alone reads all nodes",
				perms: map[string][]string{"openshift.node": {"*"}},
			},
			{
				name:  "project grant names no node",
				perms: map[string][]string{"openshift.project": {"ns-a"}},
				deny:  true,
			},
			{
				name: "project plus node keeps only the node bound",
				perms: map[string][]string{
					"openshift.project": {"ns-a"},
					"openshift.node":    {"node-a"},
				},
				want:    []string{"gpu_container_digests.node_name IN"},
				notWant: []string{"namespace", "clusters.cluster_uuid"},
			},
			{
				name:  "empty node grant denies",
				perms: map[string][]string{"openshift.node": {}},
				deny:  true,
			},
			{
				name: "empty cluster grant denies despite node grant",
				perms: map[string][]string{
					"openshift.cluster": {},
					"openshift.node":    {"node-a"},
				},
				deny: true,
			},
			{
				name: "cluster grant with empty node grant denies",
				perms: map[string][]string{
					"openshift.cluster": {clusterA},
					"openshift.node":    {},
				},
				deny: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				query := db.Table("gpu_container_digests")
				require.NoError(t, AddRBACFilter(query, tc.perms, ResourceNode))
				sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
				if tc.deny {
					assert.Contains(t, sql, "1 = 0")
					return
				}
				assert.NotContains(t, sql, "1 = 0")
				for _, want := range tc.want {
					assert.Contains(t, sql, want)
				}
				for _, notWant := range tc.notWant {
					assert.NotContains(t, sql, notWant)
				}
			})
		}
	})
}

// TestAddRBACFilter_NodeUsesCallerQualifiers is the caller-shaped regression:
// a ResourceNode caller need not use the legacy gpu_container_digests/clusters
// names, and reaches the parameterized path through the generic entry point.
func TestAddRBACFilter_NodeUsesCallerQualifiers(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		qualifiers := NodeRBACQualifiers{
			ClusterUUID: "nr.cluster_uuid",
			NodeName:    "nr.node_name",
		}
		cases := []struct {
			name  string
			perms map[string][]string
			want  []string
		}{
			{
				name:  "node only uses the node qualifier",
				perms: map[string][]string{"openshift.node": {"node-a"}},
				want:  []string{"nr.node_name IN"},
			},
			{
				name:  "cluster only uses the cluster qualifier",
				perms: map[string][]string{"openshift.cluster": {"c1"}},
				want:  []string{"nr.cluster_uuid IN"},
			},
			{
				name: "cluster plus node uses both caller qualifiers",
				perms: map[string][]string{
					"openshift.cluster": {"c1"},
					"openshift.node":    {"node-a"},
				},
				want: []string{"nr.cluster_uuid IN", "nr.node_name IN"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				query := db.Table("node_recommendations AS nr")
				require.NoError(t, AddRBACFilter(query, tc.perms, ResourceNode, qualifiers))
				sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
				for _, want := range tc.want {
					assert.Contains(t, sql, want)
				}
				assert.NotContains(t, sql, "clusters.cluster_uuid",
					"the caller's cluster qualifier must replace the legacy default")
				assert.NotContains(t, sql, "gpu_container_digests.node_name",
					"the caller's node qualifier must replace the legacy default")
			})
		}
	})
}

// TestAddRBACFilter_NodeJoinedQueryUsesCallerQualifiers executes the query
// through the generic entry point. DryRun substring checks alone would not
// catch a qualifier that names a table absent from the caller's FROM/JOIN shape.
func TestAddRBACFilter_NodeJoinedQueryUsesCallerQualifiers(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "node-rbac.db")), &gorm.Config{})
		require.NoError(t, err)
		require.NoError(t, db.Exec("CREATE TABLE clusters (cluster_uuid text PRIMARY KEY)").Error)
		require.NoError(t, db.Exec("CREATE TABLE node_recommendations (cluster_uuid text, node_name text)").Error)
		require.NoError(t, db.Exec("INSERT INTO clusters (cluster_uuid) VALUES ('c1'), ('c2')").Error)
		require.NoError(t, db.Exec(`INSERT INTO node_recommendations (cluster_uuid, node_name)
			VALUES ('c1', 'node-a'), ('c1', 'node-b'), ('c2', 'node-b')`).Error)

		qualifiers := NodeRBACQualifiers{
			ClusterUUID: "c.cluster_uuid",
			NodeName:    "nr.node_name",
		}
		newQuery := func() *gorm.DB {
			return db.Table("node_recommendations AS nr").
				Select("nr.node_name").
				Joins("JOIN clusters AS c ON c.cluster_uuid = nr.cluster_uuid").
				Order("nr.node_name")
		}
		cases := []struct {
			name  string
			perms map[string][]string
			want  []string
		}{
			{
				name: "cluster and node predicates both reach the joined tables",
				perms: map[string][]string{
					"openshift.cluster": {"c1"},
					"openshift.node":    {"node-b"},
				},
				want: []string{"node-b"},
			},
			{
				name:  "cluster-only predicate uses the joined cluster alias",
				perms: map[string][]string{"openshift.cluster": {"c1"}},
				want:  []string{"node-a", "node-b"},
			},
			{
				name:  "node-only predicate is not cluster-qualified",
				perms: map[string][]string{"openshift.node": {"node-b"}},
				want:  []string{"node-b", "node-b"},
			},
			{
				name:  "project-only denial executes as an empty result",
				perms: map[string][]string{"openshift.project": {"ns-a"}},
				want:  nil,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				query := newQuery()
				require.NoError(t, AddRBACFilter(query, tc.perms, ResourceNode, qualifiers))
				var got []string
				require.NoError(t, query.Scan(&got).Error)
				assert.Equal(t, tc.want, got)
			})
		}
	})
}

// TestAddRBACFilter_NodeRejectsInvalidQualifiers prevents the custom shape
// from becoming a SQL-text injection point or silently falling back to the
// legacy defaults. Validation runs before RBAC/wildcard early returns.
func TestAddRBACFilter_NodeRejectsInvalidQualifiers(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		valid := NodeRBACQualifiers{ClusterUUID: "nr.cluster_uuid", NodeName: "nr.node_name"}
		cases := []struct {
			name string
			q    NodeRBACQualifiers
		}{
			{name: "both absent", q: NodeRBACQualifiers{}},
			{name: "cluster absent", q: NodeRBACQualifiers{NodeName: valid.NodeName}},
			{name: "node absent", q: NodeRBACQualifiers{ClusterUUID: valid.ClusterUUID}},
			{name: "cluster unqualified", q: NodeRBACQualifiers{ClusterUUID: "cluster_uuid", NodeName: valid.NodeName}},
			{name: "node unqualified", q: NodeRBACQualifiers{ClusterUUID: valid.ClusterUUID, NodeName: "node_name"}},
			{name: "cluster wildcard", q: NodeRBACQualifiers{ClusterUUID: "nr.*", NodeName: valid.NodeName}},
			{name: "node wildcard", q: NodeRBACQualifiers{ClusterUUID: valid.ClusterUUID, NodeName: "nr.*"}},
			{name: "quoted identifiers", q: NodeRBACQualifiers{ClusterUUID: `"nr"."cluster_uuid"`, NodeName: valid.NodeName}},
			{name: "three-part name", q: NodeRBACQualifiers{ClusterUUID: "public.nr.cluster_uuid", NodeName: valid.NodeName}},
			{name: "cluster SQL text", q: NodeRBACQualifiers{ClusterUUID: "nr.cluster_uuid) OR 1=1 --", NodeName: valid.NodeName}},
			{name: "node SQL text", q: NodeRBACQualifiers{ClusterUUID: valid.ClusterUUID, NodeName: "nr.node_name) OR 1=1 --"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				query := db.Table("node_recommendations AS nr")
				err := AddRBACFilter(query, map[string][]string{"*": {"*"}}, ResourceNode, tc.q)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid node RBAC qualifier")
				sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
				assert.NotContains(t, sql, "WHERE",
					"an invalid qualifier must not fall back to a default predicate")
			})
		}
	})
}

// TestAddRBACFilter_NodeQualifierArguments keeps the optional parameter from
// accepting a shape its callers cannot mean: more than one qualifier set, or a
// node-only qualifier on a workload resource.
func TestAddRBACFilter_NodeQualifierArguments(t *testing.T) {
	withRBAC(t, func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{DryRun: true})
		require.NoError(t, err)

		valid := NodeRBACQualifiers{ClusterUUID: "nr.cluster_uuid", NodeName: "nr.node_name"}
		cases := []struct {
			name         string
			resourceType ResourceType
			qualifiers   []NodeRBACQualifiers
			want         string
		}{
			{
				name:         "two qualifier sets",
				resourceType: ResourceNode,
				qualifiers:   []NodeRBACQualifiers{valid, valid},
				want:         "at most one qualifier set",
			},
			{
				name:         "container resource",
				resourceType: ResourceContainer,
				qualifiers:   []NodeRBACQualifiers{valid},
				want:         "only valid for node resources",
			},
			{
				name:         "project resource",
				resourceType: ResourceProject,
				qualifiers:   []NodeRBACQualifiers{valid},
				want:         "only valid for node resources",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				query := db.Table("recommendation_sets")
				err := AddRBACFilter(query, map[string][]string{}, tc.resourceType, tc.qualifiers...)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
				sql := query.ToSQL(func(tx *gorm.DB) *gorm.DB { return tx.Find(nil) })
				assert.NotContains(t, sql, "WHERE",
					"an invalid optional argument must not add a predicate")
			})
		}
	})
}

// TestAddNodeRBACFilter_ValidatesQualifiersWhenRBACDisabled keeps a custom
// caller's programmer error visible in dev/test mode too.
func TestAddNodeRBACFilter_ValidatesQualifiersWhenRBACDisabled(t *testing.T) {
	cfg := config.GetConfig()
	orig := cfg.RBACEnabled
	cfg.RBACEnabled = false
	t.Cleanup(func() { cfg.RBACEnabled = orig })

	err := AddNodeRBACFilter(nil, map[string][]string{}, NodeRBACQualifiers{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid node RBAC qualifier")

	valid := NodeRBACQualifiers{ClusterUUID: "nr.cluster_uuid", NodeName: "nr.node_name"}
	require.NoError(t, AddNodeRBACFilter(nil, map[string][]string{}, valid))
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
