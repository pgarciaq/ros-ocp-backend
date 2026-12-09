package api

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

// TestEffectiveTermDurationHours pins the name translation #1155 depends on:
// the detail response keys terms as short_term/medium_term/long_term, while a
// family's resolved TermConfig carries the plugin's own vocabulary — bare
// "short" for the container family (librobne/engine/defaults.go) and
// "short_term" for VM (librobne/vm). Both must land on the same keys, or every
// container-family detail silently falls back to the shipped 168/360 defaults.
func TestEffectiveTermDurationHours(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		terms []engine.TermConfig
		want  map[string]float64
	}{
		{
			name: "container family names are bare",
			terms: []engine.TermConfig{
				{Name: "short", WindowDays: 1},
				{Name: "medium", WindowDays: 10},
				{Name: "long", WindowDays: 21},
			},
			want: map[string]float64{"short_term": 24, "medium_term": 240, "long_term": 504},
		},
		{
			// #1155 acceptance: with no org override the production path
			// (LoadTermConfigCached -> DefaultTermsForPlugin) must reproduce the
			// shipped table exactly, so default payloads stay byte-identical.
			name:  "container family shipped defaults",
			terms: engine.DefaultTermsForPlugin("container"),
			want:  map[string]float64{"short_term": 24, "medium_term": 168, "long_term": 360},
		},
		{
			name: "vm names already carry the suffix",
			terms: []engine.TermConfig{
				{Name: "short_term", WindowDays: 7},
				{Name: "medium_term", WindowDays: 15},
				{Name: "long_term", WindowDays: 30},
			},
			want: map[string]float64{"short_term": 168, "medium_term": 360, "long_term": 720},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, effectiveTermDurationHours(tc.terms))
		})
	}
}
