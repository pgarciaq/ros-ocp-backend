package api

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
)

func TestFleetHeatmapSQL_NoRHAccountsJoin(t *testing.T) {
	for _, filterClusters := range []bool{false, true} {
		sql := fleetHeatmapSQL(filterClusters)
		lower := strings.ToLower(sql)
		assert.Contains(t, lower, "left join clusters")
		assert.Contains(t, lower, "cluster_alias")
		assert.Contains(t, lower, "c.org_id = $1")
		assert.NotContains(t, lower, "rh_accounts")
		if filterClusters {
			assert.Contains(t, lower, "any($4)")
			assert.Contains(t, lower, "limit $5")
		} else {
			assert.NotContains(t, lower, "any($4)")
			assert.Contains(t, lower, "limit $4")
		}
	}
}

func TestUtilizationBand(t *testing.T) {
	tests := []struct {
		name      string
		utilP95   float32
		idleState string
		want      string
	}{
		{"idle state overrides", 0.50, "idle", "idle"},
		{"zombie state overrides", 0.80, "zombie", "idle"},
		{"very low utilization", 0.05, "active", "idle"},
		{"boundary at 0.10", 0.10, "active", "low"},
		{"low utilization", 0.20, "active", "low"},
		{"boundary at 0.30", 0.30, "active", "moderate"},
		{"moderate utilization", 0.50, "active", "moderate"},
		{"boundary at 0.65", 0.65, "active", "healthy"},
		{"healthy utilization", 0.75, "active", "healthy"},
		{"boundary at 0.85", 0.85, "active", "hot"},
		{"hot utilization", 0.95, "active", "hot"},
		{"zero utilization active", 0.0, "active", "idle"},
		{"full utilization", 1.0, "active", "hot"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := UtilizationBand(tt.utilP95, tt.idleState)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDataWindowLabel(t *testing.T) {
	shipped := engine.DefaultTermsForPlugin("node")
	override := []engine.TermConfig{
		{Name: "short", WindowDays: 3},
		{Name: "medium", WindowDays: 10},
		{Name: "long", WindowDays: 20},
	}

	tests := []struct {
		name  string
		term  string
		terms []engine.TermConfig
		want  string
	}{
		{"short at shipped windows", "short", shipped, "1 day (short term p95)"},
		{"medium at shipped windows", "medium", shipped, "7 days (medium term p95)"},
		{"long at shipped windows", "long", shipped, "15 days (long term p95)"},
		// #1153: the label described a fixed 1/7/15 table, so an org override of
		// /settings/node/terms was reported as the shipped window. Mutation:
		// restore the literal switch and this case reads "7 days".
		{"medium under an org override", "medium", override, "10 days (medium term p95)"},
		{"long under an org override", "long", override, "20 days (long term p95)"},
		// A partial config still states a window: the term is validated upstream
		// and every node config carries all three, so a missing row falls back to
		// the plugin's own table rather than to a literal.
		{"partial config falls back to the plugin table", "medium", override[:1], "7 days (medium term p95)"},
		{"a term in no table says nothing", "extra", shipped, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, dataWindowLabel(tt.term, tt.terms))
		})
	}
}
