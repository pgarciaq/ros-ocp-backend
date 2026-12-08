package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"

	"github.com/redhatinsights/platform-go-middlewares/identity"

	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/model"
)

// #978: the cluster list is one Go-side total order over the org's clusters.
// These tests pin the order per key with fixtures whose values are all
// distinct, the keyset walk, and the request parsing, so a comparator or
// placeholder change fails here rather than as a duplicated row in a page.

func clusterTestCtx(t *testing.T, target string) echo.Context {
	t.Helper()
	e := echo.New()
	return e.NewContext(httptest.NewRequest(http.MethodGet, target, nil), httptest.NewRecorder())
}

func clusterTestTime(t *testing.T, value string) *time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("fixture time %q: %v", value, err)
	}
	return &parsed
}

// clusterTestRows returns six clusters distinct on every sort key, so an
// implementation that compares the wrong field (or accidentally relies on the
// fixture order) cannot produce the expected sequence.
//
//	uuid alias    cents stale noCost idle rollup   category      lastReported
//	u1   alpha     500     1     4    zombie      zombie        t1
//	u2   bravo     200     3     2    idle        idle          t2
//	u3   charlie   700     2     1    active      undersized    t3
//	u4   delta     100     5     5    zombie      oversized     nil
//	u5   echo      400     4     3    idle        optimized     t4
//	u6   foxtrot   300    6      6    active      zombie        nil
func clusterTestRows(t *testing.T) []ClusterListItem {
	t.Helper()
	rows := []ClusterListItem{
		{ClusterUUID: "00000000-0000-0000-0000-000000000001", ClusterAlias: "alpha", savingsCents: 500, StaleCount: 1, NoCostCount: 4, costRecCount: 10, zombieNS: 1, catZombie: 1},
		{ClusterUUID: "00000000-0000-0000-0000-000000000002", ClusterAlias: "bravo", savingsCents: 200, StaleCount: 3, NoCostCount: 2, costRecCount: 10, idleNS: 1, catIdle: 1},
		{ClusterUUID: "00000000-0000-0000-0000-000000000003", ClusterAlias: "charlie", savingsCents: 700, StaleCount: 2, NoCostCount: 1, costRecCount: 10, activeNS: 1, catUndersize: 1},
		{ClusterUUID: "00000000-0000-0000-0000-000000000004", ClusterAlias: "delta", savingsCents: 100, StaleCount: 5, NoCostCount: 5, costRecCount: 10, zombieNS: 2, catOversize: 1},
		{ClusterUUID: "00000000-0000-0000-0000-000000000005", ClusterAlias: "echo", savingsCents: 400, StaleCount: 4, NoCostCount: 3, costRecCount: 10, idleNS: 2, catOptimized: 1},
		{ClusterUUID: "00000000-0000-0000-0000-000000000006", ClusterAlias: "foxtrot", savingsCents: 300, StaleCount: 6, NoCostCount: 6, costRecCount: 10, activeNS: 2, catZombie: 1},
	}
	rows[0].lastReportedAt = clusterTestTime(t, "2026-11-01T00:00:00Z")
	rows[0].LastReported = strPtr("2026-11-01T00:00:00Z")
	rows[1].lastReportedAt = clusterTestTime(t, "2026-11-02T00:00:00Z")
	rows[1].LastReported = strPtr("2026-11-02T00:00:00Z")
	rows[2].lastReportedAt = clusterTestTime(t, "2026-11-03T00:00:00Z")
	rows[2].LastReported = strPtr("2026-11-03T00:00:00Z")
	rows[4].lastReportedAt = clusterTestTime(t, "2026-11-04T00:00:00Z")
	rows[4].LastReported = strPtr("2026-11-04T00:00:00Z")
	return rows
}

func strPtr(v string) *string { return &v }

func shortUUIDs(rows []ClusterListItem) []string {
	out := make([]string, len(rows))
	for i := range rows {
		out[i] = string(rune('u'))
		out[i] += strings.TrimPrefix(rows[i].ClusterUUID, "00000000-0000-0000-0000-00000000000")
	}
	return out
}

func assertOrder(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestFinalizeClusterList_OrderPerKey(t *testing.T) {
	cases := []struct {
		key     string
		asc     []string
		desc    []string
		comment string
	}{
		{
			key:  "cluster",
			asc:  []string{"u1", "u2", "u3", "u4", "u5", "u6"},
			desc: []string{"u6", "u5", "u4", "u3", "u2", "u1"},
		},
		{
			key:  "estimated_monthly_savings",
			asc:  []string{"u4", "u2", "u6", "u5", "u1", "u3"},
			desc: []string{"u3", "u1", "u5", "u6", "u2", "u4"},
		},
		{
			key:  "stale",
			asc:  []string{"u1", "u3", "u2", "u5", "u4", "u6"},
			desc: []string{"u6", "u4", "u5", "u2", "u3", "u1"},
		},
		{
			// active < idle < zombie; ties broken by cluster_uuid ASC in both
			// directions (the unconditional final tiebreak).
			key:  "idle_state",
			asc:  []string{"u3", "u6", "u2", "u5", "u1", "u4"},
			desc: []string{"u1", "u4", "u2", "u5", "u3", "u6"},
		},
		{
			// category is the raw text column, matching the namespace list's
			// order_by[category] (no severity rank is applied there either).
			key:  "category",
			asc:  []string{"u2", "u5", "u4", "u3", "u1", "u6"},
			desc: []string{"u1", "u6", "u3", "u4", "u5", "u2"},
		},
		{
			key:  "no_cost",
			asc:  []string{"u3", "u2", "u5", "u1", "u4", "u6"},
			desc: []string{"u6", "u4", "u1", "u5", "u2", "u3"},
		},
		{
			// A nil last_reported sorts last in both directions (SQL NULLS
			// LAST), then by cluster_uuid.
			key:  "last_reported",
			asc:  []string{"u1", "u2", "u3", "u5", "u4", "u6"},
			desc: []string{"u5", "u3", "u2", "u1", "u4", "u6"},
		},
	}

	for _, tc := range cases {
		for _, how := range []string{listoptions.OrderAsc, listoptions.OrderDesc} {
			t.Run(tc.key+"/"+how, func(t *testing.T) {
				opts := listoptions.ListOptions{Limit: 100, OrderBy: tc.key, OrderHow: how}
				page := finalizeClusterList(clusterTestRows(t), opts, nil, nil)
				want := tc.asc
				if how == listoptions.OrderDesc {
					want = tc.desc
				}
				assertOrder(t, shortUUIDs(page.Results), want...)
				if page.Count != 6 {
					t.Fatalf("count = %d, want 6 (count is the filtered set size)", page.Count)
				}
			})
		}
	}
}

// TestFinalizeClusterList_SortIsNotFixtureOrder guards the fixtures themselves:
// each key's ascending order must differ from u1..u6, or a comparator that
// returns false for every pair would pass.
func TestFinalizeClusterList_SortIsNotFixtureOrder(t *testing.T) {
	rows := clusterTestRows(t)
	base := shortUUIDs(rows)
	for key := range listoptions.ClustersAllowedOrderBy {
		if key == "cluster" {
			continue // alias order intentionally matches the fixture order
		}
		page := finalizeClusterList(clusterTestRows(t), listoptions.ListOptions{Limit: 100, OrderBy: key, OrderHow: listoptions.OrderAsc}, nil, nil)
		if strings.Join(shortUUIDs(page.Results), ",") == strings.Join(base, ",") {
			t.Fatalf("fixtures are already sorted by %s; the order test cannot detect a broken comparator", key)
		}
	}
}

func TestFinalizeClusterList_CursorWalkDeliversEveryRowOnce(t *testing.T) {
	for key := range listoptions.ClustersAllowedOrderBy {
		t.Run(key, func(t *testing.T) {
			opts := listoptions.ListOptions{Limit: 2, OrderBy: key, OrderHow: listoptions.OrderAsc}
			full := finalizeClusterList(clusterTestRows(t), listoptions.ListOptions{Limit: 100, OrderBy: key, OrderHow: listoptions.OrderAsc}, nil, nil)

			var got []string
			for page := 0; page < 10; page++ {
				p := finalizeClusterList(clusterTestRows(t), opts, nil, nil)
				if p.Count != 6 {
					t.Fatalf("page %d count = %d, want 6 (count must not shrink under a cursor)", page, p.Count)
				}
				got = append(got, shortUUIDs(p.Results)...)
				cursor := clusterNextCursor(p, opts.OrderBy, opts.OrderHow)
				if cursor == "" {
					if p.HasNext {
						t.Fatalf("page %d has_next with no next_cursor", page)
					}
					break
				}
				ctx := clusterTestCtx(t, "/clusters?after="+cursor)
				next := opts
				if err := applyClusterListCursor(ctx, &next); err != nil {
					t.Fatalf("decode own cursor: %v", err)
				}
				if !next.HasCursor {
					t.Fatalf("cursor from page %d was discarded (sort mismatch)", page)
				}
				opts = next
			}
			if strings.Join(got, ",") != strings.Join(shortUUIDs(full.Results), ",") {
				t.Fatalf("cursor walk = %v, want %v", got, shortUUIDs(full.Results))
			}
		})
	}
}

func TestApplyClusterListCursor_RejectsAndDiscards(t *testing.T) {
	t.Run("garbage", func(t *testing.T) {
		opts := listoptions.ListOptions{Limit: 10, OrderBy: "cluster", OrderHow: listoptions.OrderAsc}
		err := applyClusterListCursor(clusterTestCtx(t, "/clusters?after=not-a-cursor"), &opts)
		if err == nil || !strings.Contains(err.Error(), "invalid after parameter") {
			t.Fatalf("garbage cursor error = %v, want invalid after parameter", err)
		}
	})

	t.Run("changed sort starts from page 1", func(t *testing.T) {
		full := finalizeClusterList(clusterTestRows(t), listoptions.ListOptions{Limit: 2, OrderBy: "stale", OrderHow: listoptions.OrderAsc}, nil, nil)
		cursor := clusterNextCursor(full, "stale", listoptions.OrderAsc)
		if cursor == "" {
			t.Fatal("expected a cursor from the first page")
		}
		opts := listoptions.ListOptions{Limit: 2, OrderBy: "category", OrderHow: listoptions.OrderAsc}
		if err := applyClusterListCursor(clusterTestCtx(t, "/clusters?after="+cursor), &opts); err != nil {
			t.Fatalf("changed-sort cursor must not error: %v", err)
		}
		if opts.HasCursor {
			t.Fatal("a cursor under another order_by must be discarded, not applied")
		}
	})
}

func TestParseClusterListOptions(t *testing.T) {
	t.Run("default is cluster asc", func(t *testing.T) {
		opts, err := parseClusterListOptions(clusterTestCtx(t, "/clusters"))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if opts.OrderBy != "cluster" || opts.OrderHow != listoptions.OrderAsc {
			t.Fatalf("default order = %s %s, want cluster asc", opts.OrderBy, opts.OrderHow)
		}
		if opts.Limit != listoptions.DefaultLimit {
			t.Fatalf("default limit = %d", opts.Limit)
		}
	})

	t.Run("bracket sort carries its own direction", func(t *testing.T) {
		opts, err := parseClusterListOptions(clusterTestCtx(t, "/clusters?order_by[estimated_monthly_savings]=asc"))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if opts.OrderBy != "estimated_monthly_savings" || opts.OrderHow != listoptions.OrderAsc {
			t.Fatalf("order = %s %s", opts.OrderBy, opts.OrderHow)
		}
	})

	t.Run("unknown key is rejected", func(t *testing.T) {
		_, err := parseClusterListOptions(clusterTestCtx(t, "/clusters?order_by[not_a_key]=asc"))
		if err == nil || !strings.Contains(err.Error(), "invalid order_by value") {
			t.Fatalf("error = %v, want invalid order_by value", err)
		}
	})

	t.Run("limit is capped and negative limit is an error", func(t *testing.T) {
		opts, err := parseClusterListOptions(clusterTestCtx(t, "/clusters?limit=2000"))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if opts.Limit != listoptions.MaxLimit {
			t.Fatalf("limit = %d, want cap %d", opts.Limit, listoptions.MaxLimit)
		}
		if _, err := parseClusterListOptions(clusterTestCtx(t, "/clusters?limit=-1")); err == nil {
			t.Fatal("limit=-1 must be an error")
		}
	})

	t.Run("garbage offset falls back to zero", func(t *testing.T) {
		opts, err := parseClusterListOptions(clusterTestCtx(t, "/clusters?offset=garbage"))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if opts.Offset != 0 {
			t.Fatalf("offset = %d, want 0", opts.Offset)
		}
	})
}

func TestClusterRollup(t *testing.T) {
	t.Run("dominant by count", func(t *testing.T) {
		row := ClusterListItem{activeNS: 1, idleNS: 3, zombieNS: 2, catIdle: 1, catUndersize: 4}
		if got := rollupClusterState(row); got != "idle" {
			t.Fatalf("idle_state = %q, want idle", got)
		}
		if got := rollupClusterCategory(row); got != "undersized" {
			t.Fatalf("category = %q, want undersized", got)
		}
	})

	t.Run("ties use the severity order", func(t *testing.T) {
		row := ClusterListItem{activeNS: 2, idleNS: 2, zombieNS: 2, catOptimized: 2, catOversize: 2}
		if got := rollupClusterState(row); got != "zombie" {
			t.Fatalf("idle_state tie = %q, want zombie", got)
		}
		if got := rollupClusterCategory(row); got != "oversized" {
			t.Fatalf("category tie = %q, want oversized", got)
		}
	})

	t.Run("no namespaces reads active and empty category", func(t *testing.T) {
		if got := rollupClusterState(ClusterListItem{}); got != "active" {
			t.Fatalf("idle_state = %q, want active", got)
		}
		if got := rollupClusterCategory(ClusterListItem{}); got != "" {
			t.Fatalf("category = %q, want empty", got)
		}
	})
}

func TestClusterIdleAndCategoryFilters(t *testing.T) {
	rows := clusterTestRows(t)
	out := finalizeClusterList(rows, listoptions.ListOptions{Limit: 100, OrderBy: "cluster", OrderHow: listoptions.OrderAsc}, []string{"zombie"}, nil)
	assertOrder(t, shortUUIDs(out.Results), "u1", "u4")

	out = finalizeClusterList(clusterTestRows(t), listoptions.ListOptions{Limit: 100, OrderBy: "cluster", OrderHow: listoptions.OrderAsc}, nil, []string{"undersized"})
	assertOrder(t, shortUUIDs(out.Results), "u3")
}

func TestClusterRequestParsers(t *testing.T) {
	t.Run("stale modes", func(t *testing.T) {
		cases := map[string]clusterStaleMode{
			"":                              clusterStaleExclude,
			"/clusters?filter[stale]=false": clusterStaleExclude,
			"/clusters?filter[stale]=true":  clusterStaleAll,
			"/clusters?filter[stale]=only":  clusterStaleOnly,
		}
		for target, want := range cases {
			if target == "" {
				target = "/clusters"
			}
			got, err := clusterStaleModeFromRequest(clusterTestCtx(t, target))
			if err != nil {
				t.Fatalf("%s: %v", target, err)
			}
			if got != want {
				t.Fatalf("%s: mode = %v, want %v", target, got, want)
			}
		}
		if _, err := clusterStaleModeFromRequest(clusterTestCtx(t, "/clusters?filter[stale]=nope")); err == nil {
			t.Fatal("invalid filter[stale] must error")
		}
	})

	t.Run("engine and term", func(t *testing.T) {
		eng, term, err := clusterEngineTerm(clusterTestCtx(t, "/clusters"))
		if err != nil || eng != "cost" || term != "medium" {
			t.Fatalf("defaults = %q/%q err=%v, want cost/medium", eng, term, err)
		}
		eng, term, err = clusterEngineTerm(clusterTestCtx(t, "/clusters?filter[term]=short_term&filter[engine]=performance"))
		if err != nil || eng != "performance" || term != "short" {
			t.Fatalf("explicit = %q/%q err=%v, want performance/short", eng, term, err)
		}
		if _, _, err := clusterEngineTerm(clusterTestCtx(t, "/clusters?filter[engine]=bogus")); err == nil {
			t.Fatal("invalid engine must error")
		}
		if _, _, err := clusterEngineTerm(clusterTestCtx(t, "/clusters?filter[term]=bogus")); err == nil {
			t.Fatal("invalid term must error")
		}
	})

	t.Run("idle_state", func(t *testing.T) {
		got, err := clusterIdleStateFilters(clusterTestCtx(t, "/clusters?filter[idle_state]=zombie,idle"))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if strings.Join(got, ",") != "zombie,idle" {
			t.Fatalf("idle states = %v", got)
		}
		if _, err := clusterIdleStateFilters(clusterTestCtx(t, "/clusters?filter[idle_state]=bogus")); err == nil {
			t.Fatal("invalid idle_state must error")
		}
	})

	t.Run("namespaces_limit", func(t *testing.T) {
		cases := map[string]int{
			"":                                  10,
			"/clusters/x?namespaces_limit=3":    3,
			"/clusters/x?namespaces_limit=0":    10,
			"/clusters/x?namespaces_limit=abc":  10,
			"/clusters/x?namespaces_limit=5000": listoptions.MaxLimit,
		}
		for target, want := range cases {
			if target == "" {
				target = "/clusters/x"
			}
			if got := clusterNamespacesLimit(clusterTestCtx(t, target)); got != want {
				t.Fatalf("%s: limit = %d, want %d", target, got, want)
			}
		}
	})
}

func TestClusterAggregateSQL_PlaceholdersAndModes(t *testing.T) {
	maxPlaceholder := func(sql string) int {
		max := 0
		for i := 0; i < len(sql); i++ {
			if sql[i] != '$' {
				continue
			}
			j := i + 1
			n := 0
			for j < len(sql) && sql[j] >= '0' && sql[j] <= '9' {
				n = n*10 + int(sql[j]-'0')
				j++
			}
			if n > max {
				max = n
			}
		}
		return max
	}

	base := clusterAggregate{OrgID: "1234567", Engine: "cost", Term: "medium", Stale: clusterStaleExclude}
	sql, args := clusterAggregateSQL(base)
	if maxPlaceholder(sql) != len(args) {
		t.Fatalf("highest placeholder $%d but %d args: a positional bind drifted", maxPlaceholder(sql), len(args))
	}
	if !strings.Contains(sql, "stale = false") {
		t.Fatal("default (exclude) must filter stale container rows")
	}

	// The census above only proves the highest placeholder matches the arg
	// count: swapping two placeholders of the same class keeps it green while
	// every predicate reads the wrong value. Bind by VALUE, so a term index in
	// an engine predicate fails naming the column it landed on.
	boundValue := func(match []string) interface{} {
		n, err := strconv.Atoi(match[1])
		if err != nil || n < 1 || n > len(args) {
			t.Fatalf("placeholder %s has no argument", match[0])
		}
		return args[n-1]
	}
	for _, m := range regexp.MustCompile(`engine = \$(\d+)`).FindAllStringSubmatch(sql, -1) {
		if got := boundValue(m); got != base.Engine {
			t.Fatalf("%s binds %v, want the engine %q: an engine predicate reads another argument", m[0], got, base.Engine)
		}
	}
	vmStart := strings.Index(sql, "vm_stats AS (")
	if vmStart < 0 {
		t.Fatal("the aggregate must carry a vm_stats CTE")
	}
	vmEnd := strings.Index(sql[vmStart:], "cluster_ns AS (")
	if vmEnd < 0 {
		t.Fatal("the aggregate must carry a cluster_ns CTE after vm_stats")
	}
	vmSQL := sql[vmStart : vmStart+vmEnd]
	for _, m := range regexp.MustCompile(`term = \$(\d+)`).FindAllStringSubmatch(sql, -1) {
		want := base.Term
		if strings.Contains(vmSQL, m[0]) {
			want = savingsSummaryVMTerm(base.Term)
		}
		if got := boundValue(m); got != want {
			t.Fatalf("%s binds %v, want %q: a term predicate reads another argument", m[0], got, want)
		}
	}

	withClusters := base
	withClusters.ClusterUUIDs = []string{"00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"}
	sql, args = clusterAggregateSQL(withClusters)
	if maxPlaceholder(sql) != len(args) {
		t.Fatalf("cluster-scoped: highest placeholder $%d but %d args", maxPlaceholder(sql), len(args))
	}
	if !strings.Contains(sql, "ANY($2::text[])") {
		t.Fatalf("cluster filter must bind the UUID set on $2:\n%s", sql)
	}

	withTags := withClusters
	withTags.TagFilters = []model.TagFilter{{Key: "env", Values: []string{"prod"}}}
	t.Setenv("ROS_TAGS_ENABLED", "true")
	config.ResetForTest()
	sql, args = clusterAggregateSQL(withTags)
	if maxPlaceholder(sql) != len(args) {
		t.Fatalf("tag-filtered: highest placeholder $%d but %d args", maxPlaceholder(sql), len(args))
	}
	if !strings.Contains(sql, "tag_clusters") || !strings.Contains(sql, "JOIN tag_clusters tc") {
		t.Fatal("a tag filter must narrow rec_clusters through the tag_clusters CTE")
	}
	if !strings.Contains(sql, "rc.cluster_uuid::uuid = ock.cluster_uuid") {
		t.Fatalf("the tag EXISTS clause must bind the candidate cluster, not a namespace row:\n%s", sql)
	}
	_ = config.GetConfig()

	all := base
	all.Stale = clusterStaleAll
	if sql, _ = clusterAggregateSQL(all); strings.Contains(sql, "stale = false") {
		t.Fatal("filter[stale]=true must not exclude stale rows")
	}
	only := base
	only.Stale = clusterStaleOnly
	sql, args = clusterAggregateSQL(only)
	if !strings.Contains(sql, " AND FALSE") {
		t.Fatal("filter[stale]=only must drop tables that cannot express staleness")
	}
	if maxPlaceholder(sql) != len(args) {
		t.Fatalf("stale-only: highest placeholder $%d but %d args", maxPlaceholder(sql), len(args))
	}
}

func TestPinNamespaceClusterFilter(t *testing.T) {
	params := map[string]interface{}{
		"c.cluster_uuid = ?":                  "other-uuid",
		"c.cluster_alias ILIKE ? ESCAPE '\\'": "%prod%",
		"LOWER(c.cluster_alias) != LOWER(?)":  "dev",
		"ns.namespace_name IN ?":              []string{"prod"},
	}
	pinNamespaceClusterFilter(params, "resolved-uuid")
	if params["c.cluster_uuid = ?"] != "resolved-uuid" {
		t.Fatalf("pinned cluster = %v", params["c.cluster_uuid = ?"])
	}
	for key := range params {
		if key == "c.cluster_uuid = ?" || key == "ns.namespace_name IN ?" {
			continue
		}
		t.Fatalf("leftover cluster clause %q would narrow the namespace rows twice", key)
	}
}

func TestServeClusterList_MetaUnderCursor(t *testing.T) {
	opts := listoptions.ListOptions{Limit: 2, OrderBy: "cluster", OrderHow: listoptions.OrderAsc}
	page := finalizeClusterList(clusterTestRows(t), opts, nil, nil)
	cursor := clusterNextCursor(page, opts.OrderBy, opts.OrderHow)
	if cursor == "" {
		t.Fatal("first page must advertise a cursor")
	}
	opts.HasCursor = true
	opts.Offset = 37
	opts.AfterClusterUUID = "00000000-0000-0000-0000-000000000001"
	opts.AfterClusterSortValue = "alpha"

	ctx := clusterTestCtx(t, "/clusters?limit=2&after="+cursor)
	rec := ctx.Response().Writer.(*httptest.ResponseRecorder)
	if err := serveClusterList(ctx, page, opts, "USD"); err != nil {
		t.Fatalf("serve: %v", err)
	}
	var body struct {
		Meta Metadata `json:"meta"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Meta.Offset != 0 {
		t.Fatalf("meta.offset = %d under a cursor, want 0", body.Meta.Offset)
	}
	if !body.Meta.HasNext || body.Meta.NextCursor == "" {
		t.Fatalf("meta.has_next=%v next_cursor=%q", body.Meta.HasNext, body.Meta.NextCursor)
	}
	if body.Meta.Count != 6 {
		t.Fatalf("meta.count = %d, want 6", body.Meta.Count)
	}
}

func TestClusterRoutes_StaticPathWinsOverRecommendationID(t *testing.T) {
	t.Setenv("ROS_ENABLED_PLUGINS", "")
	t.Setenv("ROS_DISABLED_PLUGINS", "")
	t.Setenv("ROS_BUSINESS_HOURS_ENABLED", "true")
	t.Setenv("ROS_VISUAL_INSIGHTS_ENABLED", "true")
	config.ResetForTest()
	_ = config.GetConfig()
	engine.InitThresholdDefaults(config.GetConfig())

	restore := database.SuspendForceTestPool()
	defer restore()

	e := echo.New()
	e.Use(echomw.Recover())
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("Identity", identity.XRHID{Identity: identity.Identity{OrgID: "org-cluster-route-test"}})
			c.Set("user.permissions", map[string][]string{"*": {"*"}})
			return next(c)
		}
	})
	v1 := e.Group("/api/cost-management/v1")
	RegisterV1Routes(v1, nil)

	send := func(target string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	base := "/api/cost-management/v1/recommendations/openshift"

	// With no pool the cluster handlers answer 503 "database connection
	// unavailable"; the parameterized handler would answer 400 "bad
	// recommendation-id" before touching the database.
	code, body := send(base + "/clusters")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "database connection unavailable") {
		t.Fatalf("GET /clusters = %d %s, want the cluster list handler (503 unavailable)", code, body)
	}
	code, body = send(base + "/clusters/some-alias")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "database connection unavailable") {
		t.Fatalf("GET /clusters/some-alias = %d %s, want the cluster detail handler (503 unavailable)", code, body)
	}
	code, body = send(base + "/not-a-uuid")
	if code != http.StatusBadRequest || !strings.Contains(body, "bad recommendation_id") {
		t.Fatalf("GET /not-a-uuid = %d %s, want the recommendation detail handler", code, body)
	}
}

// sortedAliases is a small helper used by the order assertions above; keeping
// it here documents that alias order is plain lexicographic (the namespace
// list sorts the same column).
var _ = sort.Strings
