package tags_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/tags"
)

// #1174 / V21-LEG5-API-B-06, V21-LEG3-S06-01, V21-LEG3-S06-02: cluster
// identity is compared as text here and persisted as uuid (sync.go's
// unnest($2::uuid[])), which normalises case, braces and hyphenless forms.
// Two spellings of one UUID passed the duplicate check, collapsed at the
// cast, and competed for one UPDATE target; a value that is not a UUID at
// all passed validation and killed the whole org sync after the reset.
func baseRequest() tags.SyncRequest {
	return tags.SyncRequest{
		OrgID: "1234567",
		TagKeys: []tags.TagKeyCatalog{
			{Key: "environment", Values: []string{"prod"}},
		},
	}
}

func TestValidateSyncRequest_ClusterUUIDCanonicalIdentity(t *testing.T) {
	const lower = "550e8400-e29b-41d4-a716-446655440000"

	t.Run("two spellings of one UUID are one cluster", func(t *testing.T) {
		req := baseRequest()
		req.NamespaceTags = []tags.NamespaceTags{
			{ClusterUUID: lower, Namespace: "payments"},
			{ClusterUUID: "550E8400-E29B-41D4-A716-446655440000", Namespace: "payments"},
		}
		err := tags.ValidateSyncRequest(req)
		require.Error(t, err, "case-only spelling difference must not pass as two clusters")
		assert.Contains(t, err.Error(), "duplicates")
	})

	t.Run("hyphenless spelling is the same cluster", func(t *testing.T) {
		req := baseRequest()
		req.NamespaceTags = []tags.NamespaceTags{
			{ClusterUUID: lower, Namespace: "payments"},
			{ClusterUUID: "550e8400e29b41d4a716446655440000", Namespace: "payments"},
		}
		err := tags.ValidateSyncRequest(req)
		require.Error(t, err, "the hyphenless form casts to the same uuid")
		assert.Contains(t, err.Error(), "duplicates")
	})

	t.Run("braced spelling is the same cluster", func(t *testing.T) {
		req := baseRequest()
		req.NamespaceTags = []tags.NamespaceTags{
			{ClusterUUID: lower, Namespace: "payments"},
			{ClusterUUID: "{550e8400-e29b-41d4-a716-446655440000}", Namespace: "payments"},
		}
		err := tags.ValidateSyncRequest(req)
		require.Error(t, err, "PostgreSQL accepts the braced form")
		assert.Contains(t, err.Error(), "duplicates")
	})

	t.Run("distinct clusters stay distinct", func(t *testing.T) {
		req := baseRequest()
		req.NamespaceTags = []tags.NamespaceTags{
			{ClusterUUID: lower, Namespace: "payments"},
			{ClusterUUID: "6ba7b810-9dad-11d1-80b4-00c04fd430c8", Namespace: "payments"},
		}
		require.NoError(t, tags.ValidateSyncRequest(req))
	})

	t.Run("non-UUID cluster_uuid is a 400, not a cast failure", func(t *testing.T) {
		for _, bad := range []string{"not-a-uuid", "550e8400", "  ", "550e8400-e29b-41d4-a716-44665544000z"} {
			req := baseRequest()
			req.NamespaceTags = []tags.NamespaceTags{
				{ClusterUUID: bad, Namespace: "payments"},
			}
			err := tags.ValidateSyncRequest(req)
			require.Errorf(t, err, "cluster_uuid %q must be rejected before the uuid cast", bad)
			if bad == "  " {
				// Empty-after-trim keeps its existing, more specific message.
				continue
			}
			assert.Contains(t, err.Error(), "namespace_tags[0]")
			assert.Contains(t, err.Error(), "cluster_uuid")
		}
	})

	t.Run("padded but valid UUID is accepted", func(t *testing.T) {
		req := baseRequest()
		req.NamespaceTags = []tags.NamespaceTags{
			{ClusterUUID: "  " + lower + " ", Namespace: " payments "},
		}
		require.NoError(t, tags.ValidateSyncRequest(req), "surrounding whitespace is trimmed, not a format error")
	})

	t.Run("same UUID in different namespaces is not a duplicate", func(t *testing.T) {
		req := baseRequest()
		req.NamespaceTags = []tags.NamespaceTags{
			{ClusterUUID: lower, Namespace: "payments"},
			{ClusterUUID: lower, Namespace: "orders"},
		}
		require.NoError(t, tags.ValidateSyncRequest(req))
	})
}
