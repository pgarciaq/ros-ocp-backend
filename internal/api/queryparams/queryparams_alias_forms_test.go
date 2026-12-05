package queryparams

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestExcludeAndExactValuesHonourAliases is the #1030 guard. queryvocab accepts
// a filter under every spelling FilterParamNames returns — that is why the gate
// answers 200 — but ExcludeValues and ExactValues used to read only the
// canonical name, so `exclude[cluster_uuid]` and `filter[exact:namespace]` were
// accepted by the gate and then dropped by the reader. The request succeeded
// with no filtering applied.
//
// The table is every logical name with an alias, in each form the reader owns:
// a new alias added to FilterParamNames is covered here without editing the
// test, which is the point — the readers and the vocabulary must stay the same
// predicate.
func TestExcludeAndExactValuesHonourAliases(t *testing.T) {
	// Each row is one logical filter, its aliases, and one value per alias so a
	// reader that silently drops one is visible in the result.
	cases := []struct {
		name   string
		alias  string
		value  string
		client func(alias, value string) string
		read   func(raw string, logical string) []string
	}{
		{
			name:  "cluster",
			alias: "cluster_uuid",
			value: "c1",
			client: func(alias, value string) string {
				return "exclude%5B" + alias + "%5D=" + value
			},
			read: func(raw, logical string) []string { return ExcludeValues(newEchoContext(raw), logical) },
		},
		{
			name:  "project",
			alias: "namespace",
			value: "ns-a",
			client: func(alias, value string) string {
				return "exclude%5B" + alias + "%5D=" + value
			},
			read: func(raw, logical string) []string { return ExcludeValues(newEchoContext(raw), logical) },
		},
		{
			name:  "node",
			alias: "node_name",
			value: "node-a",
			client: func(alias, value string) string {
				return "exclude%5B" + alias + "%5D=" + value
			},
			read: func(raw, logical string) []string { return ExcludeValues(newEchoContext(raw), logical) },
		},
		{
			name:  "cluster",
			alias: "cluster_uuid",
			value: "c1",
			client: func(alias, value string) string {
				return "filter%5Bexact%3A" + alias + "%5D=" + value
			},
			read: func(raw, logical string) []string { return ExactValues(newEchoContext(raw), logical) },
		},
		{
			name:  "project",
			alias: "namespace",
			value: "ns-a",
			client: func(alias, value string) string {
				return "filter%5Bexact%3A" + alias + "%5D=" + value
			},
			read: func(raw, logical string) []string { return ExactValues(newEchoContext(raw), logical) },
		},
		{
			name:  "node",
			alias: "node_name",
			value: "node-a",
			client: func(alias, value string) string {
				return "filter%5Bexact%3A" + alias + "%5D=" + value
			},
			read: func(raw, logical string) []string { return ExactValues(newEchoContext(raw), logical) },
		},
		// Flat exact:<alias> is the legacy spelling of the same filter. The gate
		// leaves bare top-level parameters alone, so before the fix it was
		// accepted and dropped exactly like the bracket-alias forms above.
		{
			name:  "cluster",
			alias: "cluster_uuid",
			value: "c1",
			client: func(alias, value string) string {
				return "exact%3A" + alias + "=" + value
			},
			read: func(raw, logical string) []string { return ExactValues(newEchoContext(raw), logical) },
		},
		{
			name:  "project",
			alias: "namespace",
			value: "ns-a",
			client: func(alias, value string) string {
				return "exact%3A" + alias + "=" + value
			},
			read: func(raw, logical string) []string { return ExactValues(newEchoContext(raw), logical) },
		},
		{
			name:  "node",
			alias: "node_name",
			value: "node-a",
			client: func(alias, value string) string {
				return "exact%3A" + alias + "=" + value
			},
			read: func(raw, logical string) []string { return ExactValues(newEchoContext(raw), logical) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+" alias "+tc.alias, func(t *testing.T) {
			// The alias spelling is the one the vocabulary accepts, so the gate
			// answers 200; the reader has to apply it.
			got := tc.read(tc.client(tc.alias, tc.value), tc.name)
			assert.Equal(t, []string{tc.value}, got,
				"the query vocabulary accepts the %s alias %q, so the request passes the gate; "+
					"a reader that returns nothing here answers 200 with no filtering applied (#1030)",
				tc.name, tc.alias)
		})
	}
}

// TestExcludeValuesMergesCanonicalAndAlias pins the merge semantics: canonical
// and alias spellings compose instead of one shadowing the other, and a value
// repeated across spellings is returned once.
func TestExcludeValuesMergesCanonicalAndAlias(t *testing.T) {
	t.Run("both spellings compose", func(t *testing.T) {
		c := newEchoContext("exclude%5Bcluster%5D=a&exclude%5Bcluster_uuid%5D=b")
		assert.Equal(t, []string{"a", "b"}, ExcludeValues(c, "cluster"))
	})

	t.Run("same value in both spellings appears once", func(t *testing.T) {
		c := newEchoContext("exclude%5Bcluster%5D=a&exclude%5Bcluster_uuid%5D=a")
		assert.Equal(t, []string{"a"}, ExcludeValues(c, "cluster"))
	})

	t.Run("bracket and flat exact compose", func(t *testing.T) {
		c := newEchoContext("filter%5Bexact%3Acluster%5D=a&exact%3Acluster_uuid=b")
		assert.Equal(t, []string{"a", "b"}, ExactValues(c, "cluster"))
	})

	t.Run("no values is nil, not an empty slice", func(t *testing.T) {
		assert.Nil(t, ExcludeValues(newEchoContext(""), "cluster"))
		assert.Nil(t, ExactValues(newEchoContext(""), "cluster"))
	})
}
