package api_test

import (
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/plugin"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

// TestTermSettingsPluginEnumMatchesValidator is the runtime half of #1191: the
// served recommendation_type enum claims that its values answer 200 and that a
// disabled plugin is absent and answers the documented 400. This drives the
// real validator through the real router, so the plugin state that narrows the
// served spec (/settings/terms' x-plugin-enum) is the same state the handler
// reads.
func TestTermSettingsPluginEnumMatchesValidator(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	orgID := "org-openapi-term-vocab"

	enabledTermPlugins := func() []string {
		var names []string
		for _, p := range plugin.ByTrait[plugin.TermProvider]() {
			names = append(names, p.Name())
		}
		sort.Strings(names)
		require.NotEmpty(t, names, "no registered plugin implements plugin.TermProvider")
		return names
	}

	allEnabled := enabledTermPlugins()
	e := setupContractTestEcho(t, pool, orgID)
	for _, name := range allEnabled {
		rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/terms?recommendation_type="+name)
		assert.Equal(t, http.StatusOK, rec.Code,
			"the authored enum lists %q, so the route must answer 200 (body: %s)", name, rec.Body.String())
	}

	// vm is the value #1191 added to the enum; disabling it must turn the enum's
	// omission into the documented 400 rather than a 200. The router is built
	// with every plugin enabled; only the plugin state the validator reads is
	// changed, which is exactly the state the served enum is narrowed from.
	t.Setenv("ROS_DISABLED_PLUGINS", "vm")
	config.ResetForTest()
	_ = config.GetConfig()
	require.NotContains(t, enabledTermPlugins(), "vm",
		"the disabled plugin must be gone from plugin.ByTrait[plugin.TermProvider]() or this test proves nothing")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/terms?recommendation_type=vm")
	require.Equal(t, http.StatusBadRequest, rec.Code,
		"a disabled TermProvider plugin is absent from the served enum and must answer 400 (body: %s)", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "recommendation_type must be a plugin that supports terms",
		"the 400 must be the documented validator message (body: %s)", rec.Body.String())

	for _, name := range allEnabled {
		if name == "vm" {
			continue
		}
		rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/terms?recommendation_type="+name)
		assert.Equal(t, http.StatusOK, rec.Code,
			"disabling vm must not narrow the enum for %q (body: %s)", name, rec.Body.String())
	}
}

// TestTermSettingsRejectsUnknownRecommendationType pins the other side of the
// same contract: a value that is not a plugin name at all is the documented
// 400, so a client can tell "this plugin is off" from "this is not a plugin".
func TestTermSettingsRejectsUnknownRecommendationType(t *testing.T) {
	if testing.Short() {
		t.Skip("requires PostgreSQL")
	}
	pool := testutil.SetupTestDB(t)
	e := setupContractTestEcho(t, pool, "org-openapi-term-vocab-unknown")

	rec := makeContractRequest(t, e, apiV1Prefix+"/recommendations/openshift/settings/terms?recommendation_type=bogus")
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, strings.ToLower(rec.Body.String()), "recommendation_type must be a plugin that supports terms")
}
