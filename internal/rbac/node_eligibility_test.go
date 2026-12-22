package rbac

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// TestOpenShiftNodeEligible pins the node-grain entry rule. The node surface
// accepts cluster and node grants only: a project grant names namespaces, not
// nodes, so it must not make a node query eligible.
func TestOpenShiftNodeEligible(t *testing.T) {
	withRBAC(t, func() {
		cases := []struct {
			name    string
			perms   map[string][]string
			want    bool
			ruleOut string
		}{
			{
				name:    "node grant",
				perms:   map[string][]string{"openshift.node": {"node-a"}},
				want:    true,
				ruleOut: "a node grant is the node surface's direct grant",
			},
			{
				name:    "node wildcard",
				perms:   map[string][]string{"openshift.node": {"*"}},
				want:    true,
				ruleOut: "a wildcard node grant reads every node",
			},
			{
				name:    "cluster grant",
				perms:   map[string][]string{"openshift.cluster": {"c1"}},
				want:    true,
				ruleOut: "an absent node child inherits the cluster's node scope",
			},
			{
				name:    "cluster and node grants",
				perms:   map[string][]string{"openshift.cluster": {"c1"}, "openshift.node": {"node-a"}},
				want:    true,
				ruleOut: "a node grant narrows within the cluster bound",
			},
			{
				name:    "project only grant",
				perms:   map[string][]string{"openshift.project": {"ns-a"}},
				want:    false,
				ruleOut: "a namespace grant names no node (pre-fix: the node branch passed the broad eligibility check and emitted no predicate)",
			},
			{
				name:    "project wildcard",
				perms:   map[string][]string{"openshift.project": {"*"}},
				want:    false,
				ruleOut: "every namespace still names no node",
			},
			{
				name:    "empty node grant",
				perms:   map[string][]string{"openshift.node": {}},
				want:    false,
				ruleOut: "an explicitly empty node grant is no access",
			},
			{
				name:    "empty cluster grant with node grant",
				perms:   map[string][]string{"openshift.cluster": {}, "openshift.node": {"node-a"}},
				want:    false,
				ruleOut: "an empty cluster grant matches no row at any grain, so a node child cannot widen it",
			},
			{
				name:    "cluster grant with empty node child",
				perms:   map[string][]string{"openshift.cluster": {"c1"}, "openshift.node": {}},
				want:    false,
				ruleOut: "an explicitly empty child narrows the cluster inheritance to nothing",
			},
			{
				name:    "settings only",
				perms:   map[string][]string{"settings.read": {"*"}},
				want:    false,
				ruleOut: "settings grants name no node",
			},
			{
				name:    "no permissions",
				perms:   map[string][]string{},
				want:    false,
				ruleOut: "no grant means no data",
			},
			{
				name:    "global wildcard",
				perms:   map[string][]string{"*": {}},
				want:    true,
				ruleOut: "the pass-through wildcard stays unrestricted",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				assert.Equal(t, tc.want, OpenShiftNodeEligible(tc.perms), tc.ruleOut)
			})
		}
	})

	t.Run("rbac disabled", func(t *testing.T) {
		cfg := config.GetConfig()
		orig := cfg.RBACEnabled
		cfg.RBACEnabled = false
		defer func() { cfg.RBACEnabled = orig }()
		assert.True(t, OpenShiftNodeEligible(map[string][]string{}),
			"RBAC disabled: nothing restricts (dev/test mode)")
	})
}
