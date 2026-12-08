package model_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
	"github.com/redhatinsights/ros-ocp-backend/librobne/tags/tagstest"
)

// #975: the shared parity matrix runs here as well as in librobne/tags. The Go
// predicate (tags.Match) and the SQL predicate the server pushes down
// (TagFilterExistsClause, api mode) read the same fixtures, so the two
// implementations cannot drift without one of the two suites failing.
//
// Each row is seeded alone in its own namespace: org_container_keys' primary
// key is (org_id, namespace, workload, container_name), so a shared namespace
// would collide instead of testing the predicate.
const (
	parityClusterUUID = "71510a09-0000-0000-0000-000000000009"
	parityWorkload    = "w-parity"
	parityContainer   = "c-parity"
)

func parityNamespace(caseName string) string {
	return "parity-" + strings.ReplaceAll(caseName, "_", "-")
}

func TestTagFilterParityMatrix_API(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	useTagSource(t, "api")
	ctx := context.Background()

	for _, c := range tagstest.Matrix() {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			namespace := parityNamespace(c.Name)
			_, err := pool.Exec(ctx, `DELETE FROM org_container_keys
				WHERE org_id = $1 AND namespace = $2`, testutil.TestOrgID, namespace)
			require.NoError(t, err)

			// json.Marshal(nil) is "null", which is the JSONB scalar the
			// decode-shaped fixture means: the key is absent, not an empty
			// object. That is also what a NULL-ish pushed row yields for `?`
			// and `@>`.
			payload, err := json.Marshal(c.Labels)
			require.NoError(t, err)
			_, err = pool.Exec(ctx, `INSERT INTO org_container_keys
				(org_id, cluster_uuid, namespace, workload, workload_type, container_name, resolved_tags)
				VALUES ($1, $2::uuid, $3, $4, 'Deployment', $5, $6::jsonb)`,
				testutil.TestOrgID, parityClusterUUID, namespace, parityWorkload, parityContainer, string(payload))
			require.NoError(t, err)

			clause, args, _ := model.TagFilterExistsClause(
				testutil.TestOrgID, "'"+parityClusterUUID+"'", "'"+namespace+"'", c.Filters, 1)

			var matched bool
			if clause == "" {
				// TagFilterExistsClause returns "" when the feature gate or the
				// filter list is empty; an unfiltered list matches every row.
				matched = true
			} else {
				require.NoError(t, pool.QueryRow(ctx, `SELECT `+clause, args...).Scan(&matched))
			}

			assert.Equal(t, c.Want, matched,
				"the SQL predicate disagrees with librobne/tags.Match for %q: labels %s, filters %+v",
				c.Name, payload, c.Filters)
		})
	}
}
