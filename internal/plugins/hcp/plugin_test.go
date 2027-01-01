package hcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	rosapi "github.com/redhatinsights/ros-ocp-backend/internal/api"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/ingestion"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugins/hcp"
	"github.com/redhatinsights/ros-ocp-backend/internal/types"

	// The external test package is what makes the real production registry
	// available: it can blank-import the aggregator without the hcp→plugins→hcp
	// cycle an internal hcp test would create. Pre-fusion this registers both
	// slo and hcp; post-fusion it registers exactly the surviving set.
	_ "github.com/redhatinsights/ros-ocp-backend/internal/plugins"
)

func TestHCPPlugin_traitAssertions(t *testing.T) {
	t.Parallel()

	var (
		_ plugin.Plugin      = (*hcp.HCPPlugin)(nil)
		_ plugin.IngestHook  = (*hcp.HCPPlugin)(nil)
		_ plugin.APIProvider = (*hcp.HCPPlugin)(nil)
		_ plugin.CSVIngestor = (*hcp.HCPPlugin)(nil)
	)

	// #638 owns the routes. CSV claims are pinned by
	// TestHCPPlugin_ClaimsBothCSVTYPES (#1240).
	p := &hcp.HCPPlugin{}

	// #793: the HCP plugin is term-less by design (ADR-0346) — the
	// scaffold's stray TermProvider was removed. The negative assertion
	// pins it: re-adding the trait would re-open the inert knob.
	assert.NotImplements(t, (*plugin.TermProvider)(nil), p,
		"hcp must not implement TermProvider — term-less by design (ADR-0346, #793)")
	_, ok := any(p).(plugin.RetentionProvider)
	assert.False(t, ok, "hcp owns no RetentionProvider: the fused tables are history-days only (#701, #1240)")
}

// #1240: the fused hcp plugin owns both CSV claims. The slo payload type
// stays (KMO keys on its prefix); only the plugin name retires.
func TestHCPPlugin_ClaimsBothCSVTYPES(t *testing.T) {
	t.Parallel()

	p := &hcp.HCPPlugin{}
	assert.Equal(t,
		[]string{string(types.PayloadTypeSLO), string(types.PayloadTypeHCPCapacity)},
		p.SupportedCSVTypes(),
		"hcp must claim exactly the slo and hcp-capacity payload types")
}

func TestHCPPlugin_RequiresContainer(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"container"}, (&hcp.HCPPlugin{}).Requires(),
		"the fusion must not drop the container dependency: hcp's hook reads container rows")
}

type capabilityRow struct {
	Name string `json:"name"`
	// SupportsTerms is a pointer so an omitted field cannot pass as false.
	SupportsTerms *bool `json:"supports_terms"`
	Enabled       bool  `json:"enabled"`
}

type capabilitiesPayload struct {
	RecommendationTypes []capabilityRow `json:"recommendation_types"`
	BusinessHours       bool            `json:"business_hours"`
}

// #1240: /settings/capabilities loses exactly the slo row. hcp stays and
// remains term-less (supports_terms:false, ADR-0346). The registry under test
// is the real production set from the blank-imported internal/plugins
// aggregator, so the pre-fusion response really does contain both slo and hcp.
func TestCapabilities_NoSloRow(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	e := echo.New()
	v1 := e.Group("/api/cost-management/v1")
	v1.GET("/recommendations/openshift/settings/capabilities", rosapi.GetCapabilities)

	req := httptest.NewRequest(http.MethodGet,
		"/api/cost-management/v1/recommendations/openshift/settings/capabilities", nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	var resp capabilitiesPayload
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))

	rows := make(map[string]capabilityRow, len(resp.RecommendationTypes))
	gotNames := make([]string, 0, len(resp.RecommendationTypes))
	for _, row := range resp.RecommendationTypes {
		rows[row.Name] = row
		gotNames = append(gotNames, row.Name)
	}

	// The full post-fusion registry is part of the contract: exactly these
	// names survive, so a missing/extra plugin cannot hide behind the
	// slo-specific assertion.
	assert.ElementsMatch(t, []string{
		"cluster-quota",
		"container",
		"gpu",
		"hcp",
		"namespace",
		"node",
		"pvc",
		"quota",
		"snapshot",
		"vm",
	}, gotNames, "capabilities must serve the full post-fusion plugin set: %s", rec.Body.String())

	hcpRow, ok := rows["hcp"]
	require.True(t, ok, "capabilities must contain hcp: %s", rec.Body.String())
	require.NotNil(t, hcpRow.SupportsTerms,
		"hcp must serialize supports_terms explicitly: %s", rec.Body.String())
	assert.False(t, *hcpRow.SupportsTerms, "hcp is term-less by design (ADR-0346)")
	_, hasSLO := rows["slo"]
	assert.False(t, hasSLO,
		"the retired slo plugin name must not appear in capabilities: %s", rec.Body.String())
}

// TestHCPPluginReferenceDoesNotClaimTerms is the doc half of #1058's hcp row.
// The plugin reference published "Terms: short 1d / medium 7d / long 15d" and
// "TermProvider: Yes" for a plugin that is term-less by design (ADR-0346,
// #793), so a reader tuned term windows that nothing reads. The interface
// assertion above pins the code; this pins the page, which drifted on its own.
func TestHCPPluginReferenceDoesNotClaimTerms(t *testing.T) {
	path := filepath.Join("..", "..", "..", "docs-site", "plugin-reference", "hcp.md")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed docs site inside the repo
	require.NoError(t, err, "read %s", path)
	doc := string(raw)

	for _, stale := range []string{
		"| TermProvider | Yes",
		"short 1d / medium 7d / long 15d",
	} {
		assert.NotContains(t, doc, stale,
			"docs-site/plugin-reference/hcp.md claims %q, but hcp is term-less by design (ADR-0346, #793)", stale)
	}
	assert.Contains(t, doc, "term-less",
		"the page must say hcp is term-less so a reader does not configure term windows that nothing reads")
}

func TestHCPPlugin_identity(t *testing.T) {
	t.Parallel()

	p := &hcp.HCPPlugin{}
	assert.Equal(t, "hcp", p.Name())
	assert.Equal(t, []string{"container"}, p.HookAfterCSVTypes())
	// #793: the term-table assertions (MaxWindowDays 90, DefaultTerms
	// 1/7/15) were removed with the trait — the plugin is term-less by
	// design (ADR-0346); the negative NotImplements assertion in
	// TestHCPPlugin_traitAssertions pins it.
}

func TestHCPPlugin_enabledByDefault(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	assert.True(t, (&hcp.HCPPlugin{}).Enabled(), "hcp is default-on with empty allowlist")

	t.Setenv("ROS_DISABLED_PLUGINS", "hcp")
	config.ResetForTest()
	_ = config.GetConfig()
	assert.False(t, (&hcp.HCPPlugin{}).Enabled(), "hcp honors the denylist")
}

func TestHCPPlugin_AfterIngest_NilPoolDegrades(t *testing.T) {
	t.Parallel()

	p := &hcp.HCPPlugin{}
	rows := []ingestion.MetricRow{{Namespace: "hc01-infra-hc01", WorkloadName: "etcd"}}
	assert.NoError(t, p.AfterIngest(context.Background(), nil, plugin.IngestResult{Rows: rows}, "org1", "cluster1"),
		"nil pool must degrade to no observation, never fail")
	assert.NoError(t, p.AfterIngest(context.Background(), nil, plugin.IngestResult{}, "org1", "cluster1"))
}
func TestHCPPlugin_RegistersRoutes(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	config.ResetForTest()
	_ = config.GetConfig()

	// #630's no-route guard retired in #638: the plugin now owns its surface.
	var found bool
	for _, ap := range plugin.APIProviders() {
		if ap.Name() == "hcp" {
			found = true
		}
	}
	assert.True(t, found, "hcp must register API routes once #638 lands")

	var _ plugin.APIProvider = (*hcp.HCPPlugin)(nil)
}
