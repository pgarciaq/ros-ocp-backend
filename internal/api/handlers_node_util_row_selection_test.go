package api_test

// #1105: the node list must order by the row it displays. The keys CTE used to
// bind the request's term/engine pair in every sort aggregate, so a node with
// no row for that pair got NULL for every key while the response showed a
// fallback row's values — and a node with the requested term but not the
// engine disagreed the same way. These walks page through every allowlisted
// sort key in both directions with a one-row-per-node fixture whose displayed
// row is unambiguous (and one node whose tie-break is not): each key must
// serve every node once, in the order of the value the response carries.
//
// The fixture also pins the tie-break. delta has long/cost and short/cost and
// neither matches the requested medium/cost term, so both score 1 (engine
// match) and the displayed row is long/cost (term ASC, the strings' own
// order). Its short/cost row carries the extreme in every numeric column, so
// sorting on it — or storing its value in the cursor — changes the served
// order or drops delta from the walk.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
	"github.com/redhatinsights/ros-ocp-backend/internal/money"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

type nodeRowSpec struct {
	node           string
	term           string
	engine         string
	category       string
	savingsCents   int64
	cpuUtilP95     float64
	memUtilP95     float64
	podCount       int64
	fleetReduction int
}

// seedNodeRowSelectionFixture writes rh_accounts, the cluster, and one row per
// spec. The cluster row is required for RBAC resolution; the account row is
// what its org_id trigger reads.
func seedNodeRowSelectionFixture(t *testing.T, pool *pgxpool.Pool, orgID, clusterUUID string, specs []nodeRowSpec) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO rh_accounts (id, org_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, 1105, orgID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO clusters (tenant_id, org_id, cluster_uuid, cluster_alias, source_id, last_reported_at)
		VALUES ($1, $2, $3::uuid, 'row-selection', 'row-selection-src', NOW())
		ON CONFLICT DO NOTHING`, 1105, orgID, clusterUUID)
	require.NoError(t, err)
	for _, s := range specs {
		_, err = pool.Exec(ctx, `
			INSERT INTO node_recommendations (
				org_id, cluster_uuid, node, term, engine,
				category, estimated_savings_cents, cpu_util_p95, mem_util_p95,
				pod_count, node_count_reduction, notification_codes, updated_at
			) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10, $11, '{}', NOW())`,
			orgID, clusterUUID, s.node, s.term, s.engine,
			s.category, s.savingsCents, s.cpuUtilP95, s.memUtilP95,
			s.podCount, s.fleetReduction)
		require.NoError(t, err)
	}
}

// walkNodeRowSelection pages the node list two rows at a time and returns the
// served nodes with the record each page carried.
func walkNodeRowSelection(t *testing.T, app *echo.Echo, orgID, orderBy, orderHow string) []model.NodeUtilizationRec {
	t.Helper()
	after := ""
	var out []model.NodeUtilizationRec
	for pages := 0; pages < 20; pages++ {
		target := "/api/cost-management/v1/recommendations/openshift/nodes?limit=2&order_by=" +
			url.QueryEscape(orderBy) + "&order_how=" + url.QueryEscape(orderHow)
		if after != "" {
			target += "&after=" + url.QueryEscape(after)
		}
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set("X-Rh-Identity", makeIdentityHeader(orgID))
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "page %d body: %s", pages+1, rec.Body.String())

		var page model.NodeUtilizationListResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &page))
		out = append(out, page.Data...)
		if !page.Meta.HasNext {
			return out
		}
		require.NotEmpty(t, page.Meta.NextCursor, "page %d has_next=true but carries no cursor", pages+1)
		after = page.Meta.NextCursor
	}
	t.Fatalf("cursor walk did not terminate after 20 pages (%d rows served)", len(out))
	return nil
}

// displayedNodeRow is the (term, engine) block the response displays for each
// fixture node. alpha and bravo have no medium/cost row at all; charlie has
// exactly the requested pair; delta has two non-matching terms and the tie
// goes to long_term (term ASC).
var displayedNodeRow = map[string]struct{ termKey, engine string }{
	"alpha":   {"short_term", "cost"},
	"bravo":   {"medium_term", "performance"},
	"charlie": {"medium_term", "cost"},
	"delta":   {"long_term", "cost"},
}

func displayedNodeEngine(t *testing.T, rec model.NodeUtilizationRec) model.NodeUtilizationEngineRec {
	t.Helper()
	row, ok := displayedNodeRow[rec.Node]
	require.True(t, ok, "unexpected node %q in the fixture", rec.Node)
	termRec, ok := rec.RecommendationTerms[row.termKey]
	require.True(t, ok, "%s is missing the displayed term block %q it should show", rec.Node, row.termKey)
	require.NotNil(t, termRec.RecommendationEngines)
	eng := termRec.RecommendationEngines.Cost
	if row.engine == "performance" {
		eng = termRec.RecommendationEngines.Performance
	}
	require.NotNil(t, eng, "%s is missing the displayed %s block", rec.Node, row.engine)
	return *eng
}

func TestNodeUtilizationList_SortsOnTheRowItDisplays(t *testing.T) {
	config.ResetForTest()
	pool := testutil.SetupTestDB(t)
	database.Pool = pool

	orgID := testutil.TestOrgID
	clusterUUID := testutil.TestClusterUUID
	seedNodeRowSelectionFixture(t, pool, orgID, clusterUUID, []nodeRowSpec{
		// No medium/cost row: displays short/cost, the engine-matching fallback.
		{"alpha", "short", "cost", "idle", 90000, 11, 12, 13, 14},
		// Requested term, wrong engine: displays medium/performance.
		{"bravo", "medium", "performance", "underutilized", 5000, 21, 22, 23, 24},
		// The requested pair.
		{"charlie", "medium", "cost", "optimized", 1000, 31, 32, 33, 34},
		// Two non-matching terms; long/cost is displayed (term ASC) and
		// short/cost carries the numeric extreme.
		{"delta", "long", "cost", "stranded_cpu", 70000, 41, 42, 43, 44},
		{"delta", "short", "cost", "overcommitted", 20000, 5, 6, 7, 8},
	})

	app := setupNodeUtilEcho()

	type sortCase struct {
		key    string
		how    string
		want   []string
		values []string
		value  func(model.NodeUtilizationRec) string
	}
	cases := []sortCase{
		{
			key: "category", how: "asc",
			want:   []string{"alpha", "charlie", "delta", "bravo"},
			values: []string{"idle", "optimized", "stranded_cpu", "underutilized"},
			value:  func(r model.NodeUtilizationRec) string { return r.Classification.Category },
		},
		{
			key: "category", how: "desc",
			want:   []string{"bravo", "delta", "charlie", "alpha"},
			values: []string{"underutilized", "stranded_cpu", "optimized", "idle"},
			value:  func(r model.NodeUtilizationRec) string { return r.Classification.Category },
		},
		{
			key: "estimated_monthly_savings", how: "desc",
			want:   []string{"alpha", "delta", "bravo", "charlie"},
			values: []string{"90000", "70000", "5000", "1000"},
			value: func(r model.NodeUtilizationRec) string {
				eng := displayedNodeEngine(t, r)
				require.NotNil(t, eng.EstimatedMonthlySavings)
				return fmt.Sprintf("%d", money.ParseCentsFromAmount(eng.EstimatedMonthlySavings))
			},
		},
		{
			key: "estimated_monthly_savings", how: "asc",
			want:   []string{"charlie", "bravo", "delta", "alpha"},
			values: []string{"1000", "5000", "70000", "90000"},
			value: func(r model.NodeUtilizationRec) string {
				eng := displayedNodeEngine(t, r)
				require.NotNil(t, eng.EstimatedMonthlySavings)
				return fmt.Sprintf("%d", money.ParseCentsFromAmount(eng.EstimatedMonthlySavings))
			},
		},
		{
			key: "cpu_util_p95", how: "asc",
			want:   []string{"alpha", "bravo", "charlie", "delta"},
			values: []string{"11.0", "21.0", "31.0", "41.0"},
			value:  func(r model.NodeUtilizationRec) string { return fmt.Sprintf("%.1f", r.Metrics.CPUUtilP95) },
		},
		{
			key: "cpu_util_p95", how: "desc",
			want:   []string{"delta", "charlie", "bravo", "alpha"},
			values: []string{"41.0", "31.0", "21.0", "11.0"},
			value:  func(r model.NodeUtilizationRec) string { return fmt.Sprintf("%.1f", r.Metrics.CPUUtilP95) },
		},
		{
			key: "mem_util_p95", how: "asc",
			want:   []string{"alpha", "bravo", "charlie", "delta"},
			values: []string{"12.0", "22.0", "32.0", "42.0"},
			value:  func(r model.NodeUtilizationRec) string { return fmt.Sprintf("%.1f", r.Metrics.MemUtilP95) },
		},
		{
			key: "mem_util_p95", how: "desc",
			want:   []string{"delta", "charlie", "bravo", "alpha"},
			values: []string{"42.0", "32.0", "22.0", "12.0"},
			value:  func(r model.NodeUtilizationRec) string { return fmt.Sprintf("%.1f", r.Metrics.MemUtilP95) },
		},
		{
			key: "pod_count", how: "asc",
			want:   []string{"alpha", "bravo", "charlie", "delta"},
			values: []string{"13", "23", "33", "43"},
			value:  func(r model.NodeUtilizationRec) string { return fmt.Sprintf("%d", r.PodCount) },
		},
		{
			key: "pod_count", how: "desc",
			want:   []string{"delta", "charlie", "bravo", "alpha"},
			values: []string{"43", "33", "23", "13"},
			value:  func(r model.NodeUtilizationRec) string { return fmt.Sprintf("%d", r.PodCount) },
		},
		{
			key: "fleet_reduction", how: "asc",
			want:   []string{"alpha", "bravo", "charlie", "delta"},
			values: []string{"14", "24", "34", "44"},
			value: func(r model.NodeUtilizationRec) string {
				return fmt.Sprintf("%d", displayedNodeEngine(t, r).NodeCountReduction)
			},
		},
		{
			key: "fleet_reduction", how: "desc",
			want:   []string{"delta", "charlie", "bravo", "alpha"},
			values: []string{"44", "34", "24", "14"},
			value: func(r model.NodeUtilizationRec) string {
				return fmt.Sprintf("%d", displayedNodeEngine(t, r).NodeCountReduction)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.key+"_"+tc.how, func(t *testing.T) {
			served := walkNodeRowSelection(t, app, orgID, tc.key, tc.how)
			require.Len(t, served, len(tc.want),
				"a two-row cursor walk must serve every node exactly once; a missing node means the cursor's sort value disagreed with the page order (#1105)")

			nodes := make([]string, 0, len(served))
			values := make([]string, 0, len(served))
			for _, r := range served {
				nodes = append(nodes, r.Node)
				values = append(values, tc.value(r))
			}
			assert.Equal(t, tc.want, nodes,
				"order_by=%s %s must follow the value each response displays (#1105)", tc.key, tc.how)
			assert.Equal(t, tc.values, values,
				"order_by=%s %s served a node whose displayed value is out of order (#1105)", tc.key, tc.how)
		})
	}
}
