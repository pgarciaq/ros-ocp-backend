package tags

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	maxTagKeyLen            = 256
	maxTagValueLen          = 1024
	maxTagKeysPerSync       = 500
	maxNamespaceTagsPerSync = 50_000
	// #941: koku sends the org-wide union of distinct values per enabled
	// key; the old 500-per-key cap 400'd the whole all-or-nothing org sync
	// when one enabled high-cardinality key crossed it, leaving stale tags
	// indefinitely. 10,000 gives that key 20x headroom.
	maxTagValuesPerKey = 10_000
	// maxTotalTagValuesPerSync is the total-values budget across the whole
	// tag_keys catalog (#941): the worst-case payload stays exactly today's
	// — koku bounds enabled keys at 200 (ENABLED_TAG_LIMIT), so the real
	// ceiling was 200 x 500 = 100,000. The budget is the bound that does
	// not depend on the producer's key count: an operator raising koku's
	// ENABLED_TAG_LIMIT still meets the same total.
	maxTotalTagValuesPerSync = 100_000
)

// canonicalClusterUUID parses a cluster UUID into the spelling PostgreSQL
// will store. sync.go casts these values to uuid inside
// unnest($2::uuid[]), which accepts braces, the hyphenless form and any
// case; the duplicate check must therefore compare the parsed value, or two
// spellings of one cluster pass validation and then collapse at the cast
// (#1174, same rule as #951's canonicalClusterUUID in internal/api, which
// this package cannot import).
func canonicalClusterUUID(raw string) (string, error) {
	u, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// ValidateSyncRequest checks the inbound tag sync payload before database work.
func ValidateSyncRequest(req SyncRequest) error {
	orgID := strings.TrimSpace(req.OrgID)
	if orgID == "" {
		return fmt.Errorf("org_id is required")
	}
	if len(orgID) > 64 {
		return fmt.Errorf("org_id exceeds maximum length of 64 characters")
	}

	if _, err := parseSyncedAt(req.SyncedAt); err != nil {
		return err
	}

	if len(req.TagKeys) > maxTagKeysPerSync {
		return fmt.Errorf("tag_keys exceeds maximum of %d entries", maxTagKeysPerSync)
	}
	totalTagValues := 0
	for i, entry := range req.TagKeys {
		key := strings.TrimSpace(entry.Key)
		if key == "" {
			continue
		}
		if err := validateTagKey(key); err != nil {
			return fmt.Errorf("tag_keys[%d]: %w", i, err)
		}
		if len(entry.Values) > maxTagValuesPerKey {
			return fmt.Errorf("tag_keys[%d]: values exceeds maximum of %d entries", i, maxTagValuesPerKey)
		}
		totalTagValues += len(entry.Values)
		for j, value := range entry.Values {
			if err := validateTagValue(value); err != nil {
				return fmt.Errorf("tag_keys[%d].values[%d]: %w", i, j, err)
			}
		}
	}
	if totalTagValues > maxTotalTagValuesPerSync {
		return fmt.Errorf("tag_keys: total values across keys exceeds maximum of %d entries", maxTotalTagValuesPerSync)
	}

	if len(req.NamespaceTags) > maxNamespaceTagsPerSync {
		return fmt.Errorf("namespace_tags exceeds maximum of %d entries", maxNamespaceTagsPerSync)
	}
	// #1067: two entries for the same (cluster_uuid, namespace) with different
	// tag maps are ambiguous — the stored resolved_tags would be whichever
	// row Postgres happened to apply last, so replaying an identical payload
	// could persist different configuration. Reject instead of guessing.
	//
	// #1174: identity is the parsed UUID, not the text. sync.go writes these
	// through unnest($2::uuid[]), which normalises case, braces and the
	// hyphenless form, so comparing raw text let two spellings of one cluster
	// through to compete for a single UPDATE target.
	seenNamespaces := make(map[string]int, len(req.NamespaceTags))
	for i, nt := range req.NamespaceTags {
		cluster := strings.TrimSpace(nt.ClusterUUID)
		namespace := strings.TrimSpace(nt.Namespace)
		if cluster == "" || namespace == "" {
			continue
		}
		canonical, err := canonicalClusterUUID(cluster)
		if err != nil {
			return fmt.Errorf("namespace_tags[%d]: cluster_uuid %q is not a valid UUID", i, cluster)
		}
		key := canonical + "\x00" + namespace
		if prev, ok := seenNamespaces[key]; ok {
			return fmt.Errorf(
				"namespace_tags[%d] duplicates namespace_tags[%d] for cluster_uuid %q namespace %q; send one entry per namespace",
				i, prev, canonical, namespace,
			)
		}
		seenNamespaces[key] = i
	}
	for i, nt := range req.NamespaceTags {
		if strings.TrimSpace(nt.Namespace) == "" && strings.TrimSpace(nt.ClusterUUID) == "" {
			continue
		}
		if strings.TrimSpace(nt.ClusterUUID) == "" {
			return fmt.Errorf("namespace_tags[%d]: cluster_uuid is required when namespace is set", i)
		}
		if strings.TrimSpace(nt.Namespace) == "" {
			return fmt.Errorf("namespace_tags[%d]: namespace is required when cluster_uuid is set", i)
		}
		if len(nt.ClusterUUID) > 64 {
			return fmt.Errorf("namespace_tags[%d]: cluster_uuid exceeds maximum length", i)
		}
		if len(nt.Namespace) > 253 {
			return fmt.Errorf("namespace_tags[%d]: namespace exceeds maximum length", i)
		}
		if len(nt.Tags) > 200 {
			return fmt.Errorf("namespace_tags[%d]: tags exceeds maximum of 200 keys", i)
		}
		for key, values := range nt.Tags {
			if err := validateTagKey(key); err != nil {
				return fmt.Errorf("namespace_tags[%d].tags[%q]: %w", i, key, err)
			}
			for _, value := range values {
				if err := validateTagValue(value); err != nil {
					return fmt.Errorf("namespace_tags[%d].tags[%q]: %w", i, key, err)
				}
			}
		}
	}
	return nil
}

func validateTagKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("tag key is required")
	}
	if utf8.RuneCountInString(key) > maxTagKeyLen {
		return fmt.Errorf("tag key exceeds maximum length of %d characters", maxTagKeyLen)
	}
	return nil
}

func validateTagValue(value string) error {
	if utf8.RuneCountInString(value) > maxTagValueLen {
		return fmt.Errorf("tag value exceeds maximum length of %d characters", maxTagValueLen)
	}
	return nil
}
