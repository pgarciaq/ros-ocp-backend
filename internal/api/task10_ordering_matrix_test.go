package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/redhatinsights/platform-go-middlewares/identity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	database "github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/testutil"
)

const (
	task10MatrixOrg      = "org-task10-ordering-matrix"
	task10KnownCluster   = "550e8400-e29b-41d4-a716-4466554410a1"
	task10NullCluster    = "550e8400-e29b-41d4-a716-4466554410a2"
	task10CrossClusterA  = "550e8400-e29b-41d4-a716-4466554410b1"
	task10CrossClusterB  = "550e8400-e29b-41d4-a716-4466554410b2"
	task10Above2p53      = int64(9007199254740993)
	task10NextAbove2p53  = int64(9007199254740994)
	task10ThirdAbove2p53 = int64(9007199254740995)
)

type task10OrderRow struct {
	name             string
	risk             string
	recType          string
	cpuUtil, memUtil *int64
	savingsCents     *int64
	savedCPU         *int64
	objectHard       *int64
	objectUsed       *int64
}

func task10Int64(v int64) *int64 { return &v }

func task10MatrixRows() []task10OrderRow {
	return []task10OrderRow{
		{name: "row-a", risk: "none", recType: "tighten", cpuUtil: task10Int64(0), savingsCents: task10Int64(0)},
		{name: "row-b", risk: "low", recType: "tighten", cpuUtil: task10Int64(101), savingsCents: task10Int64(task10Above2p53)},
		{name: "row-c", risk: "low", recType: "tighten", memUtil: task10Int64(101), savingsCents: task10Int64(task10Above2p53)},
		{name: "row-d", risk: "medium", recType: "tighten", cpuUtil: task10Int64(102), savingsCents: task10Int64(task10NextAbove2p53)},
		// Final unknown with public tightening economics: object-count-only
		// unknowns stay savings-eligible when public capacity is complete.
		{name: "row-e", risk: "high", recType: "unknown", cpuUtil: task10Int64(103), savingsCents: task10Int64(task10ThirdAbove2p53), savedCPU: task10Int64(1)},
		// Public utilization is all NULL. Object counts must not make a key.
		{name: "row-f", risk: "unknown", recType: "unknown", objectHard: task10Int64(100), objectUsed: task10Int64(100)},
		{name: "row-g", risk: "unknown", recType: "unknown", objectHard: task10Int64(100), objectUsed: task10Int64(0)},
	}
}

func task10SeedOrderingMatrix(t *testing.T) {
	t.Helper()
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))
	for _, row := range task10MatrixRows() {
		task8aInsertNamespaceGroupRow(t, task10MatrixOrg, task10KnownCluster, task8aNamespaceGroupRow{
			namespace:        row.name,
			usedMarker:       1,
			risk:             row.risk,
			recType:          row.recType,
			cpuUtil:          row.cpuUtil,
			memUtil:          row.memUtil,
			savingsCents:     row.savingsCents,
			savedCPU:         row.savedCPU,
			capacityComplete: true,
			objectHard:       row.objectHard,
			objectUsed:       row.objectUsed,
		})
		task8aInsertClusterGroupRow(t, task10MatrixOrg, task10KnownCluster, task8aClusterGroupRow{
			name:             row.name,
			usedMarker:       1,
			risk:             row.risk,
			recType:          row.recType,
			cpuUtil:          row.cpuUtil,
			memUtil:          row.memUtil,
			savingsCents:     row.savingsCents,
			savedCPU:         row.savedCPU,
			capacityComplete: true,
			objectHard:       row.objectHard,
			objectUsed:       row.objectUsed,
		})
	}
	for _, name := range []string{"null-a", "null-b"} {
		task8aInsertNamespaceGroupRow(t, task10MatrixOrg, task10NullCluster, task8aNamespaceGroupRow{
			namespace:        name,
			usedMarker:       1,
			risk:             "unknown",
			recType:          "unknown",
			capacityComplete: true,
			objectHard:       task10Int64(100),
			objectUsed:       task10Int64(100),
		})
		task8aInsertClusterGroupRow(t, task10MatrixOrg, task10NullCluster, task8aClusterGroupRow{
			name:             name,
			usedMarker:       1,
			risk:             "unknown",
			recType:          "unknown",
			capacityComplete: true,
			objectHard:       task10Int64(100),
			objectUsed:       task10Int64(100),
		})
	}
}

type task10WalkPage struct {
	names         []string
	meta          task10PageMeta
	quotaCursor   *QuotaCursor
	clusterCursor *ClusterQuotaCursor
}

func task10NamespaceQuery(cluster, orderBy, orderHow string, limit int) url.Values {
	return url.Values{
		"filter[cluster]": {cluster},
		"order_by":        {orderBy},
		"order_how":       {orderHow},
		"limit":           {strconv.Itoa(limit)},
	}
}

func task10ClusterQuery(cluster, orderBy, orderHow string, limit int) url.Values {
	return url.Values{
		"filter[cluster]": {cluster},
		"order_by":        {orderBy},
		"order_how":       {orderHow},
		"limit":           {strconv.Itoa(limit)},
	}
}

func task10WalkNamespace(t *testing.T, e http.Handler, query url.Values) []task10WalkPage {
	t.Helper()
	var pages []task10WalkPage
	for i := 0; i < 20; i++ {
		rows, meta := task10GetPage(t, e,
			"/api/cost-management/v1/recommendations/openshift/quota", query)
		page := task10WalkPage{names: task10Names(rows, "namespace"), meta: meta}
		if meta.NextCursor != "" {
			cursor, err := DecodeQuotaCursor(meta.NextCursor)
			require.NoError(t, err)
			page.quotaCursor = &cursor
		}
		pages = append(pages, page)
		if meta.NextCursor == "" {
			return pages
		}
		query.Set("after", meta.NextCursor)
		query.Del("offset")
	}
	t.Fatal("namespace pagination did not terminate")
	return nil
}

func task10WalkCluster(t *testing.T, e http.Handler, query url.Values) []task10WalkPage {
	t.Helper()
	var pages []task10WalkPage
	for i := 0; i < 20; i++ {
		rows, meta := task10GetPage(t, e,
			"/api/cost-management/v1/recommendations/openshift/cluster-quota", query)
		page := task10WalkPage{names: task10Names(rows, "cluster_quota_name"), meta: meta}
		if meta.NextCursor != "" {
			cursor, err := DecodeClusterQuotaCursor(meta.NextCursor)
			require.NoError(t, err)
			page.clusterCursor = &cursor
		}
		pages = append(pages, page)
		if meta.NextCursor == "" {
			return pages
		}
		query.Set("after", meta.NextCursor)
		query.Del("offset")
	}
	t.Fatal("cluster pagination did not terminate")
	return nil
}

func task10AssertPages(t *testing.T, pages []task10WalkPage, want [][]string) {
	t.Helper()
	require.Len(t, pages, len(want))
	for i := range want {
		assert.Equal(t, want[i], pages[i].names, "page %d", i+1)
		assert.Zero(t, pages[i].meta.Offset, "cursor requests must not retain offset")
	}
}

func task10AssertKnownCursor(t *testing.T, cursor *QuotaCursor, sortValue string) {
	t.Helper()
	require.NotNil(t, cursor)
	assert.Equal(t, "known", cursor.SortState)
	assert.JSONEq(t, sortValue, string(cursor.SortValue))
}

func task10AssertNullCursor(t *testing.T, cursor *QuotaCursor) {
	t.Helper()
	require.NotNil(t, cursor)
	assert.Equal(t, "null", cursor.SortState)
	assert.Empty(t, cursor.SortValue)
}

func task10AssertKnownClusterCursor(t *testing.T, cursor *ClusterQuotaCursor, sortValue string) {
	t.Helper()
	require.NotNil(t, cursor)
	assert.Equal(t, "known", cursor.SortState)
	assert.JSONEq(t, sortValue, string(cursor.SortValue))
}

func task10AssertNullClusterCursor(t *testing.T, cursor *ClusterQuotaCursor) {
	t.Helper()
	require.NotNil(t, cursor)
	assert.Equal(t, "null", cursor.SortState)
	assert.Empty(t, cursor.SortValue)
}

var task10MatrixPageExpectations = []struct {
	name            string
	orderBy         string
	asc             [][]string
	desc            [][]string
	ascFirstCursor  string
	descFirstCursor string
}{
	{
		name:            "risk",
		orderBy:         "risk_level",
		asc:             [][]string{{"row-a", "row-b", "row-c"}, {"row-d", "row-e", "row-f"}, {"row-g"}},
		desc:            [][]string{{"row-e", "row-d", "row-b"}, {"row-c", "row-a", "row-f"}, {"row-g"}},
		ascFirstCursor:  `1`,
		descFirstCursor: `1`,
	},
	{
		name:            "utilization",
		orderBy:         "utilization",
		asc:             [][]string{{"row-a", "row-b", "row-c"}, {"row-d", "row-e", "row-f"}, {"row-g"}},
		desc:            [][]string{{"row-e", "row-d", "row-b"}, {"row-c", "row-a", "row-f"}, {"row-g"}},
		ascFirstCursor:  `101`,
		descFirstCursor: `101`,
	},
	{
		name:            "savings",
		orderBy:         "estimated_monthly_savings",
		asc:             [][]string{{"row-a", "row-b", "row-c"}, {"row-d", "row-e", "row-f"}, {"row-g"}},
		desc:            [][]string{{"row-e", "row-d", "row-b"}, {"row-c", "row-a", "row-f"}, {"row-g"}},
		ascFirstCursor:  `9007199254740993`,
		descFirstCursor: `9007199254740993`,
	},
}

func TestTask10NamespaceOrderingBoundaryMatrix(t *testing.T) {
	e := setupQuotaRecommendationsHandler(t, task10MatrixOrg)
	task10SeedOrderingMatrix(t)

	for _, tc := range task10MatrixPageExpectations {
		t.Run(tc.name+" ascending", func(t *testing.T) {
			pages := task10WalkNamespace(t, e,
				task10NamespaceQuery(task10KnownCluster, tc.orderBy, "asc", 3))
			task10AssertPages(t, pages, tc.asc)
			task10AssertKnownCursor(t, pages[0].quotaCursor, tc.ascFirstCursor)
			task10AssertNullCursor(t, pages[1].quotaCursor)
			assert.Nil(t, pages[2].quotaCursor)
		})
		t.Run(tc.name+" descending", func(t *testing.T) {
			pages := task10WalkNamespace(t, e,
				task10NamespaceQuery(task10KnownCluster, tc.orderBy, "desc", 3))
			task10AssertPages(t, pages, tc.desc)
			task10AssertKnownCursor(t, pages[0].quotaCursor, tc.descFirstCursor)
			task10AssertNullCursor(t, pages[1].quotaCursor)
			assert.Nil(t, pages[2].quotaCursor)
		})
		t.Run(tc.name+" known zero cursor", func(t *testing.T) {
			pages := task10WalkNamespace(t, e,
				task10NamespaceQuery(task10KnownCluster, tc.orderBy, "asc", 1))
			require.NotEmpty(t, pages)
			assert.Equal(t, []string{"row-a"}, pages[0].names)
			task10AssertKnownCursor(t, pages[0].quotaCursor, `0`)
		})
	}
}

func TestTask10ClusterOrderingBoundaryMatrix(t *testing.T) {
	e := setupClusterQuotaRecommendationsHandler(t, task10MatrixOrg)
	task10SeedOrderingMatrix(t)

	for _, tc := range task10MatrixPageExpectations {
		t.Run(tc.name+" ascending", func(t *testing.T) {
			pages := task10WalkCluster(t, e,
				task10ClusterQuery(task10KnownCluster, tc.orderBy, "asc", 3))
			task10AssertPages(t, pages, tc.asc)
			task10AssertKnownClusterCursor(t, pages[0].clusterCursor, tc.ascFirstCursor)
			task10AssertNullClusterCursor(t, pages[1].clusterCursor)
			assert.Nil(t, pages[2].clusterCursor)
		})
		t.Run(tc.name+" descending", func(t *testing.T) {
			pages := task10WalkCluster(t, e,
				task10ClusterQuery(task10KnownCluster, tc.orderBy, "desc", 3))
			task10AssertPages(t, pages, tc.desc)
			task10AssertKnownClusterCursor(t, pages[0].clusterCursor, tc.descFirstCursor)
			task10AssertNullClusterCursor(t, pages[1].clusterCursor)
			assert.Nil(t, pages[2].clusterCursor)
		})
		t.Run(tc.name+" known zero cursor", func(t *testing.T) {
			pages := task10WalkCluster(t, e,
				task10ClusterQuery(task10KnownCluster, tc.orderBy, "asc", 1))
			require.NotEmpty(t, pages)
			assert.Equal(t, []string{"row-a"}, pages[0].names)
			task10AssertKnownClusterCursor(t, pages[0].clusterCursor, `0`)
		})
	}
}

func TestTask10AllNullOrderingBothDirections(t *testing.T) {
	t.Run("namespace", func(t *testing.T) {
		e := setupQuotaRecommendationsHandler(t, task10MatrixOrg)
		task10SeedOrderingMatrix(t)
		for _, orderBy := range []string{"risk_level", "utilization", "estimated_monthly_savings"} {
			for _, direction := range []string{"asc", "desc"} {
				pages := task10WalkNamespace(t, e,
					task10NamespaceQuery(task10NullCluster, orderBy, direction, 1))
				task10AssertPages(t, pages, [][]string{{"null-a"}, {"null-b"}})
				task10AssertNullCursor(t, pages[0].quotaCursor)
			}
		}
	})
	t.Run("cluster", func(t *testing.T) {
		e := setupClusterQuotaRecommendationsHandler(t, task10MatrixOrg)
		task10SeedOrderingMatrix(t)
		for _, orderBy := range []string{"risk_level", "utilization", "estimated_monthly_savings"} {
			for _, direction := range []string{"asc", "desc"} {
				pages := task10WalkCluster(t, e,
					task10ClusterQuery(task10NullCluster, orderBy, direction, 1))
				task10AssertPages(t, pages, [][]string{{"null-a"}, {"null-b"}})
				task10AssertNullClusterCursor(t, pages[0].clusterCursor)
			}
		}
	})
}

func task10EchoForOrg(orgID string, cluster bool) *echo.Echo {
	e := echo.New()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			c.Set("Identity", identity.XRHID{Identity: identity.Identity{OrgID: orgID}})
			c.Set("user.permissions", map[string][]string{"*": {}})
			return next(c)
		}
	})
	v1 := e.Group("/api/cost-management/v1")
	if cluster {
		v1.GET("/recommendations/openshift/cluster-quota", GetClusterQuotaRecommendations)
	} else {
		v1.GET("/recommendations/openshift/quota", GetQuotaRecommendations)
	}
	return e
}

func TestTask10CrossTenantCursorKeepsTenantPredicates(t *testing.T) {
	orgA := "org-task10-cursor-a"
	orgB := "org-task10-cursor-b"
	eA := setupQuotaRecommendationsHandler(t, orgA)
	eACluster := task10EchoForOrg(orgA, true)
	require.True(t, testutil.ActivateQuotaUsedWriterFenceForTest(t, database.Pool))

	for _, name := range []string{"aaa-first", "zzz-last"} {
		task8aInsertNamespaceGroupRow(t, orgA, task10CrossClusterA, task8aNamespaceGroupRow{
			namespace: name, usedMarker: 1, risk: "low", recType: "tighten",
		})
		task8aInsertClusterGroupRow(t, orgA, task10CrossClusterA, task8aClusterGroupRow{
			name: name, usedMarker: 1, risk: "low", recType: "tighten",
		})
	}
	_, nsCursor := task10GetPage(t, eA,
		"/api/cost-management/v1/recommendations/openshift/quota",
		task10NamespaceQuery(task10CrossClusterA, "namespace", "asc", 1))
	_, crqCursor := task10GetPage(t, eACluster,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota",
		task10ClusterQuery(task10CrossClusterA, "cluster_quota_name", "asc", 1))
	require.NotEmpty(t, nsCursor.NextCursor)
	require.NotEmpty(t, crqCursor.NextCursor)

	eB := task10EchoForOrg(orgB, false)
	eBCluster := task10EchoForOrg(orgB, true)
	for _, name := range []string{"row-a", "row-b"} {
		task8aInsertNamespaceGroupRow(t, orgB, task10CrossClusterB, task8aNamespaceGroupRow{
			namespace: name, usedMarker: 1, risk: "low", recType: "tighten",
		})
		task8aInsertClusterGroupRow(t, orgB, task10CrossClusterB, task8aClusterGroupRow{
			name: name, usedMarker: 1, risk: "low", recType: "tighten",
		})
	}

	nsQuery := task10NamespaceQuery(task10CrossClusterB, "namespace", "asc", 1)
	nsQuery.Set("after", nsCursor.NextCursor)
	nsQuery.Set("offset", "1")
	nsRows, nsMeta := task10GetPage(t, eB,
		"/api/cost-management/v1/recommendations/openshift/quota", nsQuery)
	assert.Zero(t, nsMeta.Offset)
	assert.Equal(t, 2, nsMeta.Count)
	assert.Equal(t, []string{"row-a"}, task10Names(nsRows, "namespace"))
	for _, row := range nsRows {
		assert.Equal(t, task10CrossClusterB, task10Names([]map[string]json.RawMessage{row}, "cluster_uuid")[0])
	}

	crqQuery := task10ClusterQuery(task10CrossClusterB, "cluster_quota_name", "asc", 1)
	crqQuery.Set("after", crqCursor.NextCursor)
	crqQuery.Set("offset", "1")
	crqRows, crqMeta := task10GetPage(t, eBCluster,
		"/api/cost-management/v1/recommendations/openshift/cluster-quota", crqQuery)
	assert.Zero(t, crqMeta.Offset)
	assert.Equal(t, 2, crqMeta.Count)
	assert.Equal(t, []string{"row-a"}, task10Names(crqRows, "cluster_quota_name"))
	for _, row := range crqRows {
		assert.Equal(t, task10CrossClusterB, task10Names([]map[string]json.RawMessage{row}, "cluster_uuid")[0])
	}
}

func TestTask10InconsistentAndLegacyCursorMetadataRestarts(t *testing.T) {
	e := setupQuotaRecommendationsHandler(t, task10MatrixOrg)
	task10SeedOrderingMatrix(t)

	cases := []struct {
		name   string
		cursor QuotaCursor
	}{
		{
			name: "known state without sort value",
			cursor: QuotaCursor{
				ClusterUUID: task10KnownCluster, Namespace: "row-c", QuotaName: "budget",
				OrderBy: "namespace", SortState: "known", OrderHow: "asc", Mode: "flat",
			},
		},
		{
			name: "null state carrying zero",
			cursor: QuotaCursor{
				ClusterUUID: task10KnownCluster, Namespace: "row-c", QuotaName: "budget",
				SortValue: json.RawMessage(`0`), OrderBy: "namespace",
				SortState: "null", OrderHow: "asc", Mode: "flat",
			},
		},
		{
			name: "legacy cursor without metadata",
			cursor: QuotaCursor{
				ClusterUUID: task10KnownCluster, Namespace: "row-c", QuotaName: "budget",
				SortValue: json.RawMessage(`"row-c"`), OrderBy: "namespace",
			},
		},
		{
			name: "integer above MaxInt64",
			cursor: QuotaCursor{
				ClusterUUID: task10KnownCluster, Namespace: "row-c", QuotaName: "budget",
				SortValue: json.RawMessage(`9223372036854775808`), OrderBy: "utilization",
				SortState: "known", OrderHow: "asc", Mode: "flat",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			query := task10NamespaceQuery(task10KnownCluster, "namespace", "asc", 2)
			if tc.name == "integer above MaxInt64" {
				query.Set("order_by", "utilization")
			}
			query.Set("after", EncodeQuotaCursor(tc.cursor))
			query.Set("offset", "2")
			rows, meta := task10GetPage(t, e,
				"/api/cost-management/v1/recommendations/openshift/quota", query)
			assert.Zero(t, meta.Offset)
			assert.Equal(t, []string{"row-a", "row-b"}, task10Names(rows, "namespace"))
		})
	}
}
