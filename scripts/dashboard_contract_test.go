package scripts_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Dashboard contract checks for #1019 and #1081. The general ROS dashboard is
// a hand-maintained JSON document inside a ConfigMap, so these regressions are
// only caught by a reader who knows the exposition split: `${datasource}`
// points at the Prometheus serving rosocp_*/ros_* application metrics, and an
// aws_* series can never resolve there.

type dashboardDatasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type dashboardTarget struct {
	Expr       string               `json:"expr"`
	Datasource *dashboardDatasource `json:"datasource"`
}

type dashboardThresholdStep struct {
	Color string   `json:"color"`
	Value *float64 `json:"value"`
}

type dashboardFieldDefaults struct {
	Unit    string  `json:"unit"`
	NoValue *string `json:"noValue"`
	Custom  struct {
		ThresholdsStyle struct {
			Mode string `json:"mode"`
		} `json:"thresholdsStyle"`
	} `json:"custom"`
	Thresholds *struct {
		Mode  string                   `json:"mode"`
		Steps []dashboardThresholdStep `json:"steps"`
	} `json:"thresholds"`
}

type dashboardPanel struct {
	ID          int                  `json:"id"`
	Type        string               `json:"type"`
	Title       string               `json:"title"`
	Datasource  *dashboardDatasource `json:"datasource"`
	Targets     []dashboardTarget    `json:"targets"`
	Panels      []dashboardPanel     `json:"panels"`
	FieldConfig struct {
		Defaults dashboardFieldDefaults `json:"defaults"`
	} `json:"fieldConfig"`
}

type dashboardDoc struct {
	Templating struct {
		List []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"list"`
	} `json:"templating"`
	Panels []dashboardPanel `json:"panels"`
}

type loadedDashboard struct {
	doc         dashboardDoc
	varNames    map[string]bool
	panels      []dashboardPanel
	jsonPayload string
}

func loadDashboard(t *testing.T) loadedDashboard {
	t.Helper()
	path := filepath.Join("..", "dashboards", "grafana-dashboard-insights-rosocp-general.configmap.yaml")
	raw, err := os.ReadFile(path) //nolint:gosec // G304: fixed repository-relative path, not user input
	require.NoError(t, err, "read the general dashboard ConfigMap")

	var cm struct {
		Data map[string]string `yaml:"data"`
	}
	require.NoError(t, yaml.Unmarshal(raw, &cm), "parse the ConfigMap wrapper")

	payload, ok := cm.Data["ROSOCP.json"]
	require.True(t, ok, "ConfigMap must carry the ROSOCP.json dashboard")

	var doc dashboardDoc
	require.NoError(t, json.Unmarshal([]byte(payload), &doc), "dashboard payload must be valid JSON")

	out := loadedDashboard{doc: doc, varNames: map[string]bool{}, jsonPayload: payload}
	for _, v := range doc.Templating.List {
		out.varNames[v.Name] = true
	}
	var walk func([]dashboardPanel)
	walk = func(ps []dashboardPanel) {
		for _, p := range ps {
			out.panels = append(out.panels, p)
			walk(p.Panels)
		}
	}
	walk(doc.Panels)
	require.NotEmpty(t, out.panels)
	return out
}

// effectiveUID is the datasource a query actually runs against: a target-level
// datasource wins, otherwise the panel's.
func effectiveUID(p dashboardPanel, tg dashboardTarget) string {
	if tg.Datasource != nil && tg.Datasource.UID != "" {
		return tg.Datasource.UID
	}
	if p.Datasource != nil {
		return p.Datasource.UID
	}
	return ""
}

var (
	awsSeriesExpr = regexp.MustCompile(`\baws_[a-z]`)
	uidVariable   = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
)

// #1019: the two CloudWatch-only panels must not query the app-metrics
// datasource. Their `aws_*` series never exist there, so the panels show
// "No data" permanently — including the top full-width events panel.
func TestDashboard_AWSSeriesPanelsUseDedicatedDatasource(t *testing.T) {
	d := loadDashboard(t)

	var awsPanels int
	for _, p := range d.panels {
		for _, tg := range p.Targets {
			if !awsSeriesExpr.MatchString(tg.Expr) {
				continue
			}
			awsPanels++
			uid := effectiveUID(p, tg)
			assert.NotEqual(t, "${datasource}", uid,
				"panel %d %q queries aws_* (%s) on the app-metrics datasource; point it at a CloudWatch-only datasource (#1019)",
				p.ID, p.Title, tg.Expr)
			assert.NotEmpty(t, uid,
				"panel %d %q queries aws_* with no datasource; it would inherit the default (#1019)", p.ID, p.Title)
			if m := uidVariable.FindStringSubmatch(uid); m != nil {
				assert.True(t, d.varNames[m[1]],
					"panel %d %q uses datasource variable ${%s}, which the dashboard does not declare (#1019)",
					p.ID, p.Title, m[1])
			}
		}
	}
	require.NotZero(t, awsPanels,
		"expected at least one aws_* panel; if the SaaS-only panels were removed, update this contract test with them")
}

// A dangling variable reference is the other half of #1019: a panel pointed at
// ${cloudwatch} after the variable was deleted renders nothing at all.
func TestDashboard_AllDatasourceVariablesDeclared(t *testing.T) {
	d := loadDashboard(t)

	for _, p := range d.panels {
		uids := []string{}
		if p.Datasource != nil {
			uids = append(uids, p.Datasource.UID)
		}
		for _, tg := range p.Targets {
			if tg.Datasource != nil {
				uids = append(uids, tg.Datasource.UID)
			}
		}
		for _, uid := range uids {
			m := uidVariable.FindStringSubmatch(uid)
			if m == nil {
				continue
			}
			assert.True(t, d.varNames[m[1]],
				"panel %d %q references datasource variable ${%s}, which is not declared (#1019)",
				p.ID, p.Title, m[1])
		}
	}
}

// #1081: threshold steps are in the metric's own units. A percentunit panel
// ranges 0-1, so a red step at 80 can never fire; a percent panel ranges
// 0-100. The check is unit-driven so the next ratio panel cannot repeat it.
func TestDashboard_ThresholdStepsWithinUnitRange(t *testing.T) {
	d := loadDashboard(t)

	maxByUnit := map[string]float64{
		"percentunit": 1, // 0-1 ratio
		"percent":     100,
	}

	var checked int
	for _, p := range d.panels {
		th := p.FieldConfig.Defaults.Thresholds
		if th == nil {
			continue
		}
		max, bounded := maxByUnit[p.FieldConfig.Defaults.Unit]
		if !bounded {
			continue
		}
		checked++
		for _, step := range th.Steps {
			if step.Value == nil {
				continue
			}
			assert.LessOrEqual(t, *step.Value, max,
				"panel %d %q (unit %s) has a red step at %v outside the 0-%v range; the step can never fire (#1081)",
				p.ID, p.Title, p.FieldConfig.Defaults.Unit, *step.Value, max)
			assert.GreaterOrEqual(t, *step.Value, float64(0),
				"panel %d %q (unit %s) has a negative threshold step %v",
				p.ID, p.Title, p.FieldConfig.Defaults.Unit, *step.Value)
		}
	}
	require.NotZero(t, checked,
		"expected at least one bounded-unit panel; without it this range check is vacuous")
}

// dashboardThresholdColorAt resolves a value against absolute threshold steps
// in their configured order. The base step has a nil value and is active for
// every input; each later step takes over at or above its value.
func dashboardThresholdColorAt(steps []dashboardThresholdStep, value float64) string {
	color := ""
	for _, step := range steps {
		if step.Value != nil && *step.Value > value {
			continue
		}
		color = step.Color
	}
	return color
}

// #1184: a success ratio is healthy at the top of its 0-1 range, so red must be
// the lower band. A step-range check cannot catch a green base that paints a
// 75% success ratio healthy; resolve the colour at concrete values instead.
func TestDashboard_SuccessRatioThresholdsResolveFailureRed(t *testing.T) {
	d := loadDashboard(t)

	seen := map[string]bool{
		"Container recommendation success ratio": false,
		"Namespace recommendation success ratio": false,
	}

	for _, p := range d.panels {
		if _, ok := seen[p.Title]; !ok {
			continue
		}
		seen[p.Title] = true

		defaults := p.FieldConfig.Defaults
		if !assert.NotNilf(t, defaults.Thresholds,
			"panel %d %q has no thresholds; a success ratio must resolve to a health colour (#1184)",
			p.ID, p.Title) {
			continue
		}
		assert.Equalf(t, "area", defaults.Custom.ThresholdsStyle.Mode,
			"panel %d %q must shade its red lower band; an absent or off style is invisible (#1184)",
			p.ID, p.Title)
		assert.Equalf(t, "absolute", defaults.Thresholds.Mode,
			"panel %d %q must use absolute thresholds so 0.8 is a ratio, not a percentage (#1184)",
			p.ID, p.Title)
		assert.Equalf(t, "red", dashboardThresholdColorAt(defaults.Thresholds.Steps, 0.75),
			"panel %d %q resolves a 75%% success ratio to the wrong colour (#1184)", p.ID, p.Title)
		assert.Equalf(t, "green", dashboardThresholdColorAt(defaults.Thresholds.Steps, 0.8),
			"panel %d %q must put the 0.8 boundary in the green band (#1184)", p.ID, p.Title)
		assert.Equalf(t, "green", dashboardThresholdColorAt(defaults.Thresholds.Steps, 0.95),
			"panel %d %q resolves a 95%% success ratio to the wrong colour (#1184)", p.ID, p.Title)
		assert.Nilf(t, defaults.NoValue,
			"panel %d %q sets noValue for an absent series; it must stay no-data (#1184)",
			p.ID, p.Title)
	}

	for title, found := range seen {
		assert.Truef(t, found, "success-ratio panel %q is missing; both siblings must be checked (#1184)", title)
	}
}

// #1081: `noValue: "0"` renders a green zero when the series is absent — the
// one state that must never look healthy (ROS pods down, target not scraped,
// wrong datasource). Grafana's "No data" is the honest reading for these stat
// panels. A future panel that genuinely needs a fabricated value has to say so
// here.
func TestDashboard_StatPanelsDoNotFakeZeroForMissingSeries(t *testing.T) {
	d := loadDashboard(t)

	var stats int
	for _, p := range d.panels {
		if p.Type != "stat" {
			continue
		}
		stats++
		if p.FieldConfig.Defaults.NoValue == nil {
			continue
		}
		assert.Fail(t,
			"stat panel %d %q sets noValue=%q; an absent series must read as no-data, not as a measured zero (#1081)",
			p.ID, p.Title, *p.FieldConfig.Defaults.NoValue)
	}
	require.NotZero(t, stats, "expected stat panels; without them this check is vacuous")
}
